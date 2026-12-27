package learning

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/glossary"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
)

const (
	ReminderOpen  = "<memory-reminder>"
	ReminderClose = "</memory-reminder>"
)

type Host interface {
	Cwd() string
	SessionID() string
	HasUI() bool
	EmitError(sessionID, message string)
	Notify(level, message string)
	Select(ctx context.Context, title string, options []string) (string, bool)
	ForUser(ctx context.Context) context.Context
	MemoryStore() *memory.Store
	SetLedger(*edit.Ledger)
	Setting(key string) string
	Listener() *Listener
	Spawn(func()) bool
	DriverContext() context.Context
	Logger() *slog.Logger
	Now() time.Time
	Models() spec.Models
	ModelConfig() spec.ModelConfig
	Conversation() string
	ToModelText(ctx context.Context, text string) string
	Complete(ctx context.Context, req spec.CompleteRequest) (spec.CompleteResponse, error)
}

type Memory struct {
	host          Host
	mu            sync.Mutex
	track         memoryTrack
	consolidating bool
	recalling     atomic.Bool
}

func NewMemory(host Host) *Memory {
	return &Memory{host: host}
}

type memoryTrack struct {
	injected  bool
	version   uint64
	compacted uint64
	seen      map[string]bool
	rendered  map[string]string
}

func (m *Memory) Reset() {
	m.host.SetLedger(edit.New(glossary.Names{Root: m.host.Cwd()}))
	if m.host.MemoryStore() == nil {
		return
	}
	m.mu.Lock()
	m.track = memoryTrack{}
	m.mu.Unlock()
}

func (m *Memory) block(paths []string, mode string) prompt.Text {
	store := m.host.MemoryStore()
	if store == nil {
		return prompt.Text{}
	}
	snap, err := store.Snapshot()
	if err != nil {
		return prompt.Text{}
	}
	block := memory.Render(store.Revalidated(snap), paths, mode)
	rules := scopedRules(snap)
	track := memoryTrack{injected: true, version: snap.Version, rendered: renderedRules(rules)}
	if len(paths) > 0 {
		track.seen = make(map[string]bool)
		for _, rule := range rules {
			if rule.matches(paths) {
				track.seen[rule.key()] = true
			}
		}
	}
	m.mu.Lock()
	m.track = track
	m.mu.Unlock()
	return block
}

func (m *Memory) WithMemory(base prompt.Text, paths []string) prompt.Text {
	return prompt.Join(base, glossary.Prompt(m.host.Cwd()), m.block(paths, memory.ModeMain))
}

type ScopedRule struct {
	Scope string
	Rule  memory.Rule
}

func (m *Memory) Rules() []ScopedRule {
	store := m.host.MemoryStore()
	if store == nil {
		return nil
	}
	snap, err := store.Snapshot()
	if err != nil {
		return nil
	}
	return scopedRules(snap)
}

func renderedRules(rules []ScopedRule) map[string]string {
	lines := make(map[string]string, len(rules))
	for _, r := range rules {
		lines[r.key()] = r.line()
	}
	return lines
}

func scopedRules(snap memory.Snapshot) []ScopedRule {
	out := make([]ScopedRule, 0, len(snap.UserRules)+len(snap.RepoRules))
	for _, rule := range snap.UserRules {
		out = append(out, ScopedRule{Scope: memory.ScopeUser, Rule: rule})
	}
	for _, rule := range snap.RepoRules {
		out = append(out, ScopedRule{Scope: memory.ScopeRepo, Rule: rule})
	}
	return out
}

func (r ScopedRule) key() string { return r.Scope + "\x00" + r.Rule.Name }

func (r ScopedRule) matches(paths []string) bool {
	return slices.ContainsFunc(paths, func(p string) bool {
		return slices.ContainsFunc(r.Rule.Globs, func(glob string) bool {
			return memory.MatchGlob(glob, p)
		})
	})
}

func (r ScopedRule) line() string {
	line := "- [" + r.Scope + "] " + r.Rule.Name
	if len(r.Rule.Globs) > 0 {
		line += " (" + strings.Join(r.Rule.Globs, ", ") + ")"
	}
	return line + r.Rule.Mark() + ": " + strings.Join(strings.Fields(strings.TrimSpace(r.Rule.Content)), " ")
}

func (m *Memory) Reminder(session *agent.Session, toolName string, args json.RawMessage) string {
	var compaction uint64
	if session != nil {
		compaction = session.CompactionGen()
	}
	return m.reminder(compaction, toolName, args)
}

func (m *Memory) reminder(compaction uint64, toolName string, args json.RawMessage) string {
	store := m.host.MemoryStore()
	if store == nil {
		return ""
	}
	m.mu.Lock()
	injected := m.track.injected
	m.mu.Unlock()
	if !injected {
		return ""
	}
	snap, err := store.Snapshot()
	if err != nil {
		return ""
	}
	rules := scopedRules(snap)
	var paths []string
	if slices.ContainsFunc(rules, func(r ScopedRule) bool { return len(r.Rule.Globs) > 0 }) {
		paths = memoryPaths(toolName, args)
	}
	claimed := m.claimReminder(snap.Version, compaction, rules, paths)
	if len(claimed) == 0 {
		return ""
	}
	lines := make([]string, 0, len(claimed))
	for _, rule := range claimed {
		rule.Rule.Stale = rule.Scope == memory.ScopeRepo && store.Stale(rule.Rule.Provenance)
		lines = append(lines, rule.line())
	}
	slices.Sort(lines)
	return ReminderOpen + "\nApplicable memory rules:\n" + strings.Join(lines, "\n") + "\n" + ReminderClose
}

func (m *Memory) claimReminder(version, compaction uint64, rules []ScopedRule, paths []string) []ScopedRule {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := &m.track
	if compaction > t.compacted {
		t.compacted = compaction
		t.seen = nil
	}
	if version < t.version {
		return nil
	}
	var claimed []ScopedRule
	if version > t.version {
		rendered := renderedRules(rules)
		for key := range t.seen {
			if rendered[key] != t.rendered[key] {
				delete(t.seen, key)
			}
		}
		for _, rule := range rules {
			key := rule.key()
			if len(rule.Rule.Globs) == 0 && rendered[key] != t.rendered[key] {
				claimed = append(claimed, rule)
			}
		}
		t.rendered = rendered
		t.version = version
	}
	for _, rule := range rules {
		if len(rule.Rule.Globs) == 0 || t.seen[rule.key()] {
			continue
		}
		if rule.matches(paths) {
			if t.seen == nil {
				t.seen = make(map[string]bool)
			}
			t.seen[rule.key()] = true
			claimed = append(claimed, rule)
		}
	}
	return claimed
}

func memoryPaths(toolName string, args json.RawMessage) []string {
	if len(args) == 0 {
		return nil
	}
	if toolName == toolloop.EditFileToolName {
		if edited := toolloop.EditPaths(args); len(edited) > 0 {
			return edited
		}
	}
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
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(args, &raw); err != nil {
		return nil
	}
	var out []string
	for _, key := range []string{"path", "file", "files", "paths", "reviewPaths", "symbol"} {
		value, ok := raw[key]
		if !ok {
			continue
		}
		var text string
		if json.Unmarshal(value, &text) == nil {
			if text != "" {
				out = append(out, text)
			}
			continue
		}
		var items []json.RawMessage
		if json.Unmarshal(value, &items) != nil {
			continue
		}
		for _, item := range items {
			var text string
			if json.Unmarshal(item, &text) == nil && text != "" {
				out = append(out, text)
			}
		}
	}
	return out
}

func (m *Memory) MaybeConsolidate() {
	store, ctx := m.host.MemoryStore(), m.host.DriverContext()
	if store == nil || ctx == nil {
		return
	}
	due, err := store.ConsolidationDue(m.host.Now())
	if err != nil || !due {
		return
	}
	m.mu.Lock()
	if m.consolidating {
		m.mu.Unlock()
		return
	}
	m.consolidating = true
	m.mu.Unlock()
	logger := m.host.Logger()
	consolidator := loggedConsolidator{memory.NewModelConsolidator(hostCompleter{m}, m.textModels()), logger}
	spawned := m.host.Spawn(func() {
		defer func() {
			m.mu.Lock()
			m.consolidating = false
			m.mu.Unlock()
		}()
		if err := store.Consolidate(ctx, "", consolidator); err != nil {
			logger.Warn("workflow: consolidate persistent memory", "error", err)
		}
	})
	if !spawned {
		m.mu.Lock()
		m.consolidating = false
		m.mu.Unlock()
	}
}

type loggedConsolidator struct {
	memory.Consolidator
	log *slog.Logger
}

func (c loggedConsolidator) Consolidate(ctx context.Context, req memory.ConsolidateRequest) (memory.ConsolidatePlan, error) {
	plan, err := c.Consolidator.Consolidate(ctx, req)
	if err != nil {
		c.log.Warn("memory: no model could sum up the finished runs", "error", err)
	}
	return plan, err
}
