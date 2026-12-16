package coding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/memory"
)

// ToolMemoryRead and ToolMemoryWrite are the two memory tools. Read is available
// in every stage and to workers; write exists only in Execute, so research and
// planning can never mutate persistent memory.
const (
	ToolMemoryRead  = "memory_read"
	ToolMemoryWrite = "memory_write"
)

// Memory targets. The index is the cheap overview; a topic is one learned entry.
const (
	memoryTargetIndex        = "index"
	memoryTargetTopic        = "topic"
	memoryTargetInstructions = "instructions"
	memoryTargetRules        = "rules"
)

// Memory write operations.
const (
	memoryOpSet    = "set"
	memoryOpDelete = "delete"
)

const (
	ToolMemoryReadLabel  = "Read persistent memory"
	ToolMemoryReadDesc   = "Read persistent memory. scope user is machine-wide, repo is this repository. target index (default) lists the learned topic slugs; topic reads one entry by slug; instructions reads the curated rules of the scope; rules lists the path-scoped rules. Nothing here writes to the repository."
	ToolMemoryWriteLabel = "Write persistent memory"
	ToolMemoryWriteDesc  = "Execute stage only. Persist a durable lesson outside the repository: target instructions (payload is text), rule (payload {name, globs, content}), or topic (payload {slug, title, content}); op delete removes a rule by name or a topic by slug. Use it for knowledge that must survive this run and compaction, never for facts already recorded in the run's own files."

	ErrMemoryUnavailable = "Persistent memory is unavailable: no memory store is open in this session. Continue without it."
	ErrMemoryScope       = "memory: scope must be user or repo."
	ErrMemoryTarget      = "memory: target must be index, topic, instructions or rules."
	ErrMemoryTopicSlug   = "memory: topic needs a slug naming an index entry."
	ErrMemoryOp          = "memory: op must be set or delete."
	ErrMemoryPayload     = "memory: the payload does not match the target."
)

type memoryReadParams struct {
	Scope  string `json:"scope,omitempty"`
	Target string `json:"target,omitempty"`
	Topic  string `json:"topic,omitempty"`
}

type memoryRulePayload struct {
	Name    string   `json:"name,omitempty"`
	Globs   []string `json:"globs,omitempty"`
	Content string   `json:"content,omitempty"`
}

type memoryTopicPayload struct {
	Slug    string `json:"slug,omitempty"`
	Title   string `json:"title,omitempty"`
	Content string `json:"content,omitempty"`
}

type memoryWriteParams struct {
	Scope   string          `json:"scope,omitempty"`
	Target  string          `json:"target"`
	Op      string          `json:"op,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// memoryStore is the engine's handle on persistent memory. A nil store is a
// supported state (unit tests, a read-only host), so every use goes through it.
func (e *Engine) memoryStore() *memory.Store {
	return e.cfg.Memory
}

func memoryScope(raw string) string {
	switch strings.TrimSpace(raw) {
	case memory.ScopeUser:
		return memory.ScopeUser
	default:
		return memory.ScopeRepo
	}
}

func (e *Engine) memoryRead(params json.RawMessage) (ToolResult, error) {
	store := e.memoryStore()
	var parsed memoryReadParams
	if err := json.Unmarshal(params, &parsed); err != nil {
		return ToolResult{}, err
	}
	target := strings.TrimSpace(parsed.Target)
	if target == "" {
		target = memoryTargetIndex
	}
	if parsed.Scope != "" && memoryScope(parsed.Scope) != strings.TrimSpace(parsed.Scope) {
		return ToolResult{}, errors.New(ErrMemoryScope)
	}
	scope := memoryScope(parsed.Scope)
	switch target {
	case memoryTargetIndex, memoryTargetTopic, memoryTargetInstructions, memoryTargetRules:
	default:
		return ToolResult{}, errors.New(ErrMemoryTarget)
	}
	if store == nil {
		return ToolResult{Text: ErrMemoryUnavailable, IsError: true}, nil
	}
	if target == memoryTargetTopic && strings.TrimSpace(parsed.Topic) == "" {
		return ToolResult{}, errors.New(ErrMemoryTopicSlug)
	}
	text, err := readMemoryTarget(store, scope, target, parsed.Topic)
	if err != nil {
		return ToolResult{Text: err.Error(), IsError: true}, nil
	}
	return ToolResult{Text: text}, nil
}

func readMemoryTarget(store *memory.Store, scope, target, topic string) (string, error) {
	switch target {
	case memoryTargetInstructions:
		text, err := store.Instructions(scope)
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(text) == "" {
			return fmt.Sprintf("No %s instructions are stored.", scope), nil
		}
		return text, nil
	case memoryTargetRules:
		rules, err := store.Rules(scope)
		if err != nil {
			return "", err
		}
		if len(rules) == 0 {
			return fmt.Sprintf("No %s rules are stored.", scope), nil
		}
		return formatRuleList(rules), nil
	case memoryTargetTopic:
		entry, found, err := store.Topic(scope, topic)
		if err != nil {
			return "", err
		}
		if !found {
			return "", fmt.Errorf("memory: no %s topic named %q; read the index first.", scope, memory.Slug(topic))
		}
		header := "# " + entry.Title + "\n\n"
		return header + entry.Content, nil
	}
	entries, err := store.Index(scope)
	if err != nil {
		return "", err
	}
	if len(entries) == 0 {
		return fmt.Sprintf("No %s memory index entries yet.", scope), nil
	}
	lines := make([]string, 0, len(entries)+1)
	lines = append(lines, fmt.Sprintf("%s memory index (%d topics); read one with memory_read target=topic:", scope, len(entries)))
	for _, entry := range entries {
		line := "- " + entry.Slug
		if entry.Title != "" && entry.Title != entry.Slug {
			line += " — " + entry.Title
		}
		if entry.Hook != "" {
			line += ": " + entry.Hook
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n") + "\n", nil
}

// formatRuleList renders one rule per line for memory_read target=rules.
func formatRuleList(rules []memory.Rule) string {
	lines := make([]string, 0, len(rules))
	for _, rule := range rules {
		line := "- " + rule.Name
		if len(rule.Globs) > 0 {
			line += " (" + strings.Join(rule.Globs, ", ") + ")"
		}
		lines = append(lines, line+": "+strings.Join(strings.Fields(strings.TrimSpace(rule.Content)), " "))
	}
	return strings.Join(lines, "\n") + "\n"
}

func (e *Engine) memoryWrite(ctx context.Context, params json.RawMessage) (ToolResult, error) {
	store := e.memoryStore()
	if store == nil {
		return ToolResult{Text: ErrMemoryUnavailable, IsError: true}, nil
	}
	if err := ctx.Err(); err != nil {
		return ToolResult{}, err
	}
	var parsed memoryWriteParams
	if err := json.Unmarshal(params, &parsed); err != nil {
		return ToolResult{}, err
	}
	scope := memoryScope(parsed.Scope)
	if parsed.Scope != "" && memoryScope(parsed.Scope) != strings.TrimSpace(parsed.Scope) {
		return ToolResult{}, errors.New(ErrMemoryScope)
	}
	op := strings.TrimSpace(parsed.Op)
	if op == "" {
		op = memoryOpSet
	}
	if op != memoryOpSet && op != memoryOpDelete {
		return ToolResult{}, errors.New(ErrMemoryOp)
	}
	target := strings.TrimSpace(parsed.Target)
	switch target {
	case memoryTargetInstructions, memoryTargetTopic, memoryTargetRules:
	case "rule":
		target = memoryTargetRules
	default:
		return ToolResult{}, errors.New(ErrMemoryTarget)
	}
	detail, err := writeMemoryTarget(store, scope, target, op, parsed.Payload)
	if err != nil {
		if errors.Is(err, memory.ErrTooLarge) || errors.Is(err, memory.ErrInvalid) {
			return ToolResult{Text: err.Error(), IsError: true}, nil
		}
		return ToolResult{Text: err.Error(), IsError: true}, nil
	}
	return ToolResult{Text: detail}, nil
}

func writeMemoryTarget(store *memory.Store, scope, target, op string, payload json.RawMessage) (string, error) {
	switch target {
	case memoryTargetInstructions:
		if op == memoryOpDelete {
			if err := store.SetInstructions(scope, ""); err != nil {
				return "", err
			}
			return fmt.Sprintf("Cleared the %s instructions.", scope), nil
		}
		var text string
		if err := json.Unmarshal(payload, &text); err != nil {
			return "", errors.New(ErrMemoryPayload)
		}
		if err := store.SetInstructions(scope, text); err != nil {
			return "", err
		}
		return fmt.Sprintf("Saved %d bytes of %s instructions.", len(text), scope), nil
	case memoryTargetRules:
		var rule memoryRulePayload
		if err := json.Unmarshal(payload, &rule); err != nil {
			return "", errors.New(ErrMemoryPayload)
		}
		name := strings.TrimSpace(rule.Name)
		if name == "" {
			return "", errors.New(ErrMemoryPayload)
		}
		if op == memoryOpDelete {
			if err := store.DeleteRule(scope, name); err != nil {
				return "", err
			}
			return fmt.Sprintf("Deleted the %s rule %q.", scope, name), nil
		}
		stored := memory.Rule{Name: name, Globs: rule.Globs, Content: rule.Content}
		if err := store.SetRule(scope, stored); err != nil {
			return "", err
		}
		detail := fmt.Sprintf("Saved the %s rule %q", scope, name)
		if len(rule.Globs) > 0 {
			detail += " for " + strings.Join(rule.Globs, ", ")
		}
		return detail + ".", nil
	}
	var topic memoryTopicPayload
	if err := json.Unmarshal(payload, &topic); err != nil {
		return "", errors.New(ErrMemoryPayload)
	}
	slug := memory.Slug(topic.Slug)
	if slug == "" {
		return "", errors.New(ErrMemoryPayload)
	}
	if op == memoryOpDelete {
		if err := store.DeleteTopic(scope, slug); err != nil {
			return "", err
		}
		return fmt.Sprintf("Deleted the %s topic %q.", scope, slug), nil
	}
	stored := memory.Topic{Slug: slug, Title: topic.Title, Content: topic.Content, Kind: memory.TopicCurated}
	if err := store.SetTopic(scope, stored); err != nil {
		return "", err
	}
	return fmt.Sprintf("Saved the %s topic %q; it is now in the memory index.", scope, slug), nil
}

// workerMemoryBlock renders the read-only worker memory slice for a delegated
// pass: the curated repository instructions, the rules matching the paths it was
// handed and the repo topic index. A nil store yields "", so a worker simply gets
// no block.
func workerMemoryBlock(store *memory.Store, paths []string) string {
	if store == nil {
		return ""
	}
	// The renderer already enforces BudgetWorker: Render is capped per mode.
	block, _ := store.RenderFor(paths, memory.ModeWorker)
	return block
}

// memoryBlock renders the slice for this discovery pass.
func (w *DiscoverWorker) memoryBlock(paths []string) string {
	return workerMemoryBlock(w.deps.Memory, paths)
}

// implementerTools is the tool set of one implementation pass: the code graph
// subset, plus a read-only memory tool when a store is open. An implementer never
// gets memory_write, so a delegated pass cannot curate persistent memory.
func implementerTools(cwd string, store *memory.Store, env []string) []llm.Tool {
	tools := implementerCodeTools(cwd, env)
	if store != nil {
		// The implementer can read the rules that apply to the files it changes.
		tools = append(tools, memoryReadTool(store))
	}
	return tools
}

// handoffSummary is the journal's one-line description of a finished run: the
// handoff's first populated body line, clipped. It is what consolidation reads
// months later, so it comes from the accepted output, not from a transcript.
func handoffSummary(markdown string) string {
	for _, line := range strings.Split(markdown, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		return clipRunes(strings.Join(strings.Fields(line), " "), memoryJournalSummaryRunes)
	}
	return ""
}

// handoffPaths collects the repository-relative paths a handoff names, so
// consolidation can attach an observation to the topics it concerns. Every record
// is capped, so one long handoff cannot crowd the journal cap.
func handoffPaths(markdown string) []string {
	out := make([]string, 0, memoryJournalPathLimit)
	seen := make(map[string]bool, memoryJournalPathLimit)
	for _, field := range strings.Fields(markdown) {
		token := strings.Trim(field, "`'\",.;:()[]*")
		if token == "" || len(token) > 240 || seen[token] || !looksLikePath(token) {
			continue
		}
		seen[token] = true
		out = append(out, token)
		if len(out) >= memoryJournalPathLimit {
			break
		}
	}
	return out
}

// looksLikePath reports whether a token names a file rather than a symbol: it
// carries a dotted extension and is not a URL.
func looksLikePath(token string) bool {
	if strings.ContainsAny(token, " \t") || strings.Contains(token, "://") {
		return false
	}
	dot := strings.LastIndexByte(token, '.')
	return dot > 0 && dot < len(token)-1
}

const (
	// memoryJournalSummaryRunes bounds the journal line one handoff contributes.
	memoryJournalSummaryRunes = 280
	// memoryJournalPathLimit bounds the paths one journal entry records.
	memoryJournalPathLimit = 16
)

// clipRunes keeps at most limit bytes of text, cutting on a rune boundary.
func clipRunes(text string, limit int) string {
	if limit <= 0 || len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && text[cut]&0xC0 == 0x80 {
		cut--
	}
	return text[:cut]
}

// memoryReadTool is the worker-facing read-only memory tool. Workers never get
// memory_write, so a delegated pass cannot change persistent memory.
func memoryReadTool(store *memory.Store) llm.Tool {
	return llm.Tool{
		Name:        ToolMemoryRead,
		Parallel:    true,
		Description: ToolMemoryReadDesc,
		Parameters:  json.RawMessage(schemaMemoryRead),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var parsed memoryReadParams
			if err := json.Unmarshal(args, &parsed); err != nil {
				return "", err
			}
			if store == nil {
				return ErrMemoryUnavailable, nil
			}
			target := strings.TrimSpace(parsed.Target)
			if target == "" {
				target = memoryTargetIndex
			}
			if target == memoryTargetTopic && strings.TrimSpace(parsed.Topic) == "" {
				return "", errors.New(ErrMemoryTopicSlug)
			}
			switch target {
			case memoryTargetIndex, memoryTargetTopic, memoryTargetInstructions, memoryTargetRules:
			default:
				return "", errors.New(ErrMemoryTarget)
			}
			// A worker may only read curated repository memory, never the
			// machine-wide user scope.
			return readMemoryTarget(store, memory.ScopeRepo, target, parsed.Topic)
		},
	}
}

const (
	schemaMemoryRead  = `{"type":"object","additionalProperties":false,"properties":{"scope":{"type":"string","enum":["user","repo"]},"target":{"type":"string","enum":["index","topic","instructions","rules"]},"topic":{"type":"string","maxLength":64}}}`
	schemaMemoryWrite = `{"type":"object","additionalProperties":false,"required":["target"],"properties":{"scope":{"type":"string","enum":["user","repo"]},"target":{"type":"string","enum":["instructions","rule","rules","topic"]},"op":{"type":"string","enum":["set","delete"]},"payload":{"type":["string","object"]}}}`
)
