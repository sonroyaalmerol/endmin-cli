package core

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/glossary"
	"github.com/sonroyaalmerol/endmin-cli/internal/memory"
)

// Persistent memory injection.
//
// Memory is injected in three places because no single one survives every
// backend: the session system prompt (pinned at history[0] on the API backend),
// a fresh block on every model or driver switch, and a one-shot <memory-reminder> on a tool result. The reminder is
// what covers a compaction the agent performed silently: ACP cannot rewind a
// model's context, so the next tool result carries the block again.

const (
	// memoryReminderOpen and memoryReminderClose delimit the block appended to a
	// tool result, so an injected reminder is distinguishable from tool output.
	memoryReminderOpen  = "<memory-reminder>"
	memoryReminderClose = "</memory-reminder>"
	// memoryReminderNote explains why the block reappeared.
	memoryReminderNote = "Persistent memory was refreshed: the conversation was compacted or persistent memory changed. Treat it as standing instructions again."
	// memoryRulesFmt is the one-shot form for rules that became relevant because
	// this tool call touched matching paths.
	memoryRulesFmt = "Rules for the paths this call touched:\n%s"
)

// memoryTrack is the per-session injection state. It records what the model has
// already been given, so each reminder fires once instead of on every tool call.
type memoryTrack struct {
	injected  bool
	version   uint64
	compacted uint64
	seen      map[string]bool
}

// resetMemory clears the tracking, which a new session does so a fresh agent
// receives the block again.
func (h *Host) resetMemory() {
	// A new session has seen none of the files.
	h.files.Store(edit.New(glossary.Names{Root: h.opts.Cwd}))
	if h.mem == nil {
		return
	}
	h.memMu.Lock()
	h.track = memoryTrack{}
	h.memMu.Unlock()
}

// memoryBlock renders the current block and records it as injected.
func (h *Host) memoryBlock(paths []string, mode string) prompt.Text {
	if h.mem == nil {
		return prompt.Text{}
	}
	block, version := h.mem.RenderFor(paths, mode)
	if block.Empty() {
		return prompt.Text{}
	}
	h.memMu.Lock()
	h.track.injected = true
	h.track.version = version
	h.memMu.Unlock()
	return block
}

// withMemory appends the block to a base prompt. The base text stays first so
// the operator-visible prompt prefix does not move.
func (h *Host) withMemory(base prompt.Text, paths []string) prompt.Text {
	return prompt.Join(base, glossary.Prompt(h.opts.Cwd), h.memoryBlock(paths, memory.ModeMain))
}

// memoryRules returns the curated rules of both scopes with their scope labels.
func (h *Host) memoryRules() []scopedRule {
	if h.mem == nil {
		return nil
	}
	snap, err := h.mem.Snapshot()
	if err != nil {
		return nil
	}
	out := make([]scopedRule, 0, len(snap.UserRules)+len(snap.RepoRules))
	for _, rule := range snap.UserRules {
		out = append(out, scopedRule{scope: memory.ScopeUser, rule: rule})
	}
	for _, rule := range snap.RepoRules {
		out = append(out, scopedRule{scope: memory.ScopeRepo, rule: rule})
	}
	return out
}

type scopedRule struct {
	scope string
	rule  memory.Rule
}

func (r scopedRule) key() string { return r.scope + "\x00" + r.rule.Name }

func (r scopedRule) line() string {
	line := "- [" + r.scope + "] " + r.rule.Name
	if len(r.rule.Globs) > 0 {
		line += " (" + strings.Join(r.rule.Globs, ", ") + ")"
	}
	return line + ": " + strings.Join(strings.Fields(strings.TrimSpace(r.rule.Content)), " ")
}

// memoryReminder returns the one-shot memory text to append to a tool result, or
// "" when the model already has everything relevant. It fires on a compaction
// the agent reported, on any memory write, or on the first tool call touching a
// path that an unseen rule covers.
func (h *Host) memoryReminder(session *agent.Session, toolName string, args json.RawMessage) string {
	if h.mem == nil {
		return ""
	}
	h.memMu.Lock()
	injected := h.track.injected
	h.memMu.Unlock()
	if !injected {
		return ""
	}
	rules := h.memoryRules()
	// Paths matter only to rules that match on paths: without one, the
	// arguments are not decoded.
	var paths []string
	if slices.ContainsFunc(rules, func(r scopedRule) bool { return len(r.rule.Globs) > 0 }) {
		paths = memoryPaths(toolName, args)
	}
	version := h.mem.Version()
	var compaction uint64
	if session != nil {
		compaction = session.CompactionGen()
	}
	h.memMu.Lock()
	stale := version != h.track.version
	compacted := compaction > h.track.compacted
	unseen := h.unseenRules(rules, paths)
	h.memMu.Unlock()
	switch {
	case compacted || stale:
		if block := h.memoryBlock(paths, memory.ModeMain).String(); block != "" {
			h.markSeen(unseen)
			h.memMu.Lock()
			h.track.compacted = compaction
			h.track.seen = nil
			h.memMu.Unlock()
			return memoryReminderOpen + "\n" + memoryReminderNote + "\n" + block + memoryReminderClose
		}
		return ""
	case len(unseen) > 0:
		h.markSeen(unseen)
		lines := make([]string, 0, len(unseen))
		for _, rule := range unseen {
			lines = append(lines, rule.line())
		}
		return memoryReminderOpen + "\n" + fmt.Sprintf(memoryRulesFmt, strings.Join(lines, "\n")) + "\n" + memoryReminderClose
	}
	return ""
}

// unseenRules returns the rules matching paths whose name this session has not
// surfaced yet, ordered by scope and name so the output is deterministic.
func (h *Host) unseenRules(rules []scopedRule, paths []string) []scopedRule {
	if len(rules) == 0 {
		return nil
	}
	var matched []scopedRule
	for _, rule := range rules {
		if len(rule.rule.Globs) == 0 {
			// An unconditional rule is already in the injected block.
			continue
		}
		if slices.ContainsFunc(paths, func(p string) bool {
			return slices.ContainsFunc(rule.rule.Globs, func(glob string) bool {
				return memory.MatchGlob(glob, p)
			})
		}) {
			matched = append(matched, rule)
		}
	}
	out := matched[:0]
	for _, rule := range matched {
		if h.track.seen[rule.scope+"\x00"+rule.rule.Name] {
			continue
		}
		out = append(out, rule)
	}
	slices.SortFunc(out, func(a, b scopedRule) int { return strings.Compare(a.key(), b.key()) })
	return out
}

func (h *Host) markSeen(rules []scopedRule) {
	if len(rules) == 0 {
		return
	}
	h.memMu.Lock()
	if h.track.seen == nil {
		h.track.seen = make(map[string]bool, len(rules))
	}
	for _, rule := range rules {
		h.track.seen[rule.key()] = true
	}
	h.memMu.Unlock()
}

// memoryPaths extracts the paths a tool call touches so a path-scoped rule can be
// surfaced exactly when its area is first opened.
func memoryPaths(toolName string, args json.RawMessage) []string {
	if len(args) == 0 {
		return nil
	}
	// Most arguments fit this shape, which decodes without a map.
	var shaped struct {
		Path        string   `json:"path"`
		File        string   `json:"file"`
		Files       []string `json:"files"`
		Paths       []string `json:"paths"`
		ReviewPaths []string `json:"reviewPaths"`
		Symbol      string   `json:"symbol"`
	}
	if base.Unmarshal(args, &shaped) == nil {
		var out []string
		for _, list := range [][]string{{shaped.Path}, {shaped.File}, shaped.Files, shaped.Paths, shaped.ReviewPaths, {shaped.Symbol}} {
			for _, one := range list {
				if one != "" {
					out = append(out, one)
				}
			}
		}
		return out
	}
	var raw map[string]any
	if err := json.Unmarshal(args, &raw); err != nil {
		return nil
	}
	var out []string
	for _, key := range []string{"path", "file", "files", "paths", "reviewPaths", "symbol"} {
		switch value := raw[key].(type) {
		case string:
			if value != "" {
				out = append(out, value)
			}
		case []any:
			for _, item := range value {
				if text, ok := item.(string); ok && text != "" {
					out = append(out, text)
				}
			}
		}
	}
	return out
}

// maybeConsolidateMemory spawns one background consolidation pass when the
// repository is due. It is fire-and-forget: the pass runs on its own goroutine,
// is cancelled with the host, and a failure only logs, because memory must never
// block a turn.
func (h *Host) maybeConsolidateMemory() {
	if h.mem == nil || h.driverCtx == nil {
		return
	}
	due, err := h.mem.ConsolidationDue(h.now())
	if err != nil || !due {
		return
	}
	h.memMu.Lock()
	if h.consolidating {
		h.memMu.Unlock()
		return
	}
	h.consolidating = true
	h.memMu.Unlock()
	consolidator := loggedConsolidator{memory.NewModelConsolidator(hostCompleter{h}, h.textModels()), h}
	store, ctx := h.mem, h.driverCtx
	spawned := h.spawn(func() {
		defer func() {
			h.memMu.Lock()
			h.consolidating = false
			h.memMu.Unlock()
		}()
		if err := store.Consolidate(ctx, "", consolidator); err != nil {
			h.log.Warn("workflow: consolidate persistent memory", "error", err)
		}
	})
	if !spawned {
		h.memMu.Lock()
		h.consolidating = false
		h.memMu.Unlock()
	}
}

// loggedConsolidator says why a consolidation fell back to the plain one,
// which the store does without a word.
type loggedConsolidator struct {
	memory.Consolidator
	h *Host
}

func (c loggedConsolidator) Consolidate(ctx context.Context, req memory.ConsolidateRequest) (memory.ConsolidatePlan, error) {
	plan, err := c.Consolidator.Consolidate(ctx, req)
	if err != nil {
		c.h.log.Warn("memory: no model could sum up the finished runs", "error", err)
	}
	return plan, err
}
