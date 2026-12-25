// Package memory has the tools that read and write what outlives a session:
// rules, instructions and topics about the user and about a repository. Every
// workflow has them, whatever stage it is in.
package memory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// ReadName and WriteName are the two memory tools. Workers only read.
const (
	ReadName  = memory.ReadToolName
	WriteName = "memory_write"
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
	ReadLabel  = "Read persistent memory"
	WriteLabel = "Write persistent memory"

	ErrUnavailable  = "Persistent memory is unavailable: no memory store is open in this session. Continue without it."
	ErrScope        = "memory: scope must be user or repo."
	ErrTarget       = "memory: target must be index, topic, instructions or rules."
	ErrTopicSlug    = "memory: topic needs a slug naming an index entry."
	ErrOp           = "memory: op must be set or delete."
	ErrInstructions = "memory: the instructions are the user's own, which only they change with /instructions. Keep a rule instead."
	ErrCategory     = "memory: a rule needs a category: code, design, workflow, systems or decisions."
	ErrRulePayload  = `memory: a rule payload is an object {"name", "category", "content", "globs"}, and needs a name.`
	ErrTopicPayload = `memory: a topic payload is an object {"slug", "title", "content"}, and needs a slug.`
)

var readDescription = prompt.New("tools/memory/read/description", "Read persistent memory. scope user is machine-wide, repo is this repository. target index (default) lists the learned topic slugs; topic reads one entry by slug; instructions reads the curated rules of the scope; rules lists the path-scoped rules. The rules and the index are in your prompt already: read only a topic it names. Nothing here writes to the repository.")

var writeDescription = prompt.New("tools/memory/write/description", "Keep something for later sessions, outside the repository: target rule (payload {name, category, content, globs}; category is code, design, workflow, systems or decisions; {{lit \"one or two\"}} sentences on one matter, and a rule on the same matter is replaced by its name), or topic (payload {slug, title, content}); op delete removes a rule by name or a topic by slug. Write what a later session should know and cannot find in the project: how the user wants things done, a correction they made, a decision with its reason, how a system is set up. Scope user is for what holds in every project, repo for this one. Not for progress, what the code or Git says, or anything secret.")

func ReadDescription() prompt.Text { return readDescription.Text() }

func WriteDescription() prompt.Text { return writeDescription.Text() }

type memoryReadParams struct {
	Scope  string `json:"scope,omitempty"`
	Target string `json:"target,omitempty"`
	Topic  string `json:"topic,omitempty"`
}

type memoryRulePayload struct {
	Name     string   `json:"name,omitempty"`
	Slug     string   `json:"slug,omitempty"`
	Category string   `json:"category,omitempty"`
	Globs    []string `json:"globs,omitempty"`
	Content  string   `json:"content,omitempty"`
}

type memoryTopicPayload struct {
	Slug    string `json:"slug,omitempty"`
	Name    string `json:"name,omitempty"`
	Title   string `json:"title,omitempty"`
	Content string `json:"content,omitempty"`
}

type memoryWriteParams struct {
	Scope   string          `json:"scope,omitempty"`
	Target  string          `json:"target"`
	Op      string          `json:"op,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

func memoryScope(raw string) string {
	switch strings.TrimSpace(raw) {
	case memory.ScopeUser:
		return memory.ScopeUser
	default:
		return memory.ScopeRepo
	}
}

// Read is memory_read on a store; a nil one holds nothing.
func Read(store *memory.Store, params json.RawMessage) (adapter.ToolResult, error) {
	var parsed memoryReadParams
	if err := json.Unmarshal(params, &parsed); err != nil {
		return adapter.ToolResult{}, err
	}
	target := strings.TrimSpace(parsed.Target)
	if target == "" {
		target = memoryTargetIndex
	}
	if parsed.Scope != "" && memoryScope(parsed.Scope) != strings.TrimSpace(parsed.Scope) {
		return adapter.ToolResult{}, errors.New(ErrScope)
	}
	scope := memoryScope(parsed.Scope)
	switch target {
	case memoryTargetIndex, memoryTargetTopic, memoryTargetInstructions, memoryTargetRules:
	default:
		return adapter.ToolResult{}, errors.New(ErrTarget)
	}
	if store == nil {
		return adapter.ToolResult{Text: ErrUnavailable, IsError: true}, nil
	}
	if target == memoryTargetTopic && strings.TrimSpace(parsed.Topic) == "" {
		return adapter.ToolResult{}, errors.New(ErrTopicSlug)
	}
	text, err := readMemoryTarget(store, scope, target, parsed.Topic)
	if err != nil {
		return adapter.ToolResult{Text: err.Error(), IsError: true}, nil
	}
	return adapter.ToolResult{Text: text}, nil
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

// Write is memory_write on a store.
func Write(ctx context.Context, store *memory.Store, params json.RawMessage) (adapter.ToolResult, error) {
	if store == nil {
		return adapter.ToolResult{Text: ErrUnavailable, IsError: true}, nil
	}
	if err := ctx.Err(); err != nil {
		return adapter.ToolResult{}, err
	}
	var parsed memoryWriteParams
	if err := json.Unmarshal(params, &parsed); err != nil {
		return adapter.ToolResult{}, err
	}
	scope := memoryScope(parsed.Scope)
	if parsed.Scope != "" && memoryScope(parsed.Scope) != strings.TrimSpace(parsed.Scope) {
		return adapter.ToolResult{}, errors.New(ErrScope)
	}
	op := strings.TrimSpace(parsed.Op)
	if op == "" {
		op = memoryOpSet
	}
	if op != memoryOpSet && op != memoryOpDelete {
		return adapter.ToolResult{}, errors.New(ErrOp)
	}
	target := strings.TrimSpace(parsed.Target)
	switch target {
	case memoryTargetInstructions:
		return adapter.ToolResult{}, errors.New(ErrInstructions)
	case memoryTargetTopic, memoryTargetRules:
	case "rule":
		target = memoryTargetRules
	default:
		return adapter.ToolResult{}, errors.New(ErrTarget)
	}
	detail, err := writeMemoryTarget(store, scope, target, op, parsed.Payload)
	if err != nil {
		if errors.Is(err, memory.ErrTooLarge) || errors.Is(err, memory.ErrInvalid) {
			return adapter.ToolResult{Text: err.Error(), IsError: true}, nil
		}
		return adapter.ToolResult{Text: err.Error(), IsError: true}, nil
	}
	return adapter.ToolResult{Text: detail}, nil
}

func writeMemoryTarget(store *memory.Store, scope, target, op string, payload json.RawMessage) (string, error) {
	switch target {
	case memoryTargetRules:
		var rule memoryRulePayload
		if err := decodePayload(payload, &rule); err != nil {
			return "", errors.New(ErrRulePayload)
		}
		name := strings.TrimSpace(cmp.Or(rule.Name, rule.Slug))
		if name == "" {
			return "", errors.New(ErrRulePayload)
		}
		if op == memoryOpDelete {
			if err := store.DeleteRule(scope, name); err != nil {
				return "", err
			}
			return fmt.Sprintf("Deleted the %s rule %q.", scope, name), nil
		}
		if rule.Category == "" {
			return "", errors.New(ErrCategory)
		}
		stored := memory.Rule{Name: name, Category: rule.Category, Globs: rule.Globs, Content: rule.Content}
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
	if err := decodePayload(payload, &topic); err != nil {
		return "", errors.New(ErrTopicPayload)
	}
	slug := memory.Slug(cmp.Or(topic.Slug, topic.Name))
	if slug == "" {
		return "", errors.New(ErrTopicPayload)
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

// decodePayload takes the payload as an object or as that object encoded in a
// JSON string, which the schema allows and models send.
func decodePayload(payload json.RawMessage, into any) error {
	var text string
	if json.Unmarshal(payload, &text) == nil {
		payload = json.RawMessage(text)
	}
	return json.Unmarshal(payload, into)
}

// WorkerRead is the worker-facing read-only memory tool. Workers never get
// memory_write, so a delegated pass cannot change persistent memory.
func WorkerRead(store *memory.Store) toolloop.Tool {
	return toolloop.Tool{
		Name:        ReadName,
		Parallel:    true,
		Description: ReadDescription().String(),
		Parameters:  json.RawMessage(ReadSchema),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var parsed memoryReadParams
			if err := json.Unmarshal(args, &parsed); err != nil {
				return "", err
			}
			if store == nil {
				return ErrUnavailable, nil
			}
			target := strings.TrimSpace(parsed.Target)
			if target == "" {
				target = memoryTargetIndex
			}
			if target == memoryTargetTopic && strings.TrimSpace(parsed.Topic) == "" {
				return "", errors.New(ErrTopicSlug)
			}
			switch target {
			case memoryTargetIndex, memoryTargetTopic, memoryTargetInstructions, memoryTargetRules:
			default:
				return "", errors.New(ErrTarget)
			}
			// A worker may only read curated repository memory, never the
			// machine-wide user scope.
			return readMemoryTarget(store, memory.ScopeRepo, target, parsed.Topic)
		},
	}
}

const (
	ReadSchema  = `{"type":"object","additionalProperties":false,"properties":{"scope":{"type":"string","enum":["user","repo"]},"target":{"type":"string","enum":["index","topic","instructions","rules"]},"topic":{"type":"string","maxLength":64}}}`
	WriteSchema = `{"type":"object","additionalProperties":false,"required":["target"],"properties":{"scope":{"type":"string","enum":["user","repo"]},"target":{"type":"string","enum":["rule","topic"]},"op":{"type":"string","enum":["set","delete"]},"payload":{"type":["string","object"],"description":"object keys for rule: name, category, content, globs; for topic: slug, title, content"}}}`
)

var (
	readSpec  = adapter.Register(adapter.ToolSpec{Name: ReadName, Label: ReadLabel, Description: ReadDescription(), ExecutionMode: adapter.ExecutionParallel, Parameters: json.RawMessage(ReadSchema)})
	writeSpec = adapter.Register(adapter.ToolSpec{Name: WriteName, Label: WriteLabel, Description: WriteDescription(), Parameters: json.RawMessage(WriteSchema)})
)

// Tools are both tools on a store, for a workflow to offer.
func Tools(store *memory.Store) []toolkit.Tool {
	return []toolkit.Tool{
		{
			Spec: readSpec,
			Run: func(_ context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
				return answered(Read(store, params))
			},
		},
		{
			Spec: writeSpec,
			Run: func(ctx context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
				return answered(Write(ctx, store, params))
			},
		},
	}
}

// answered makes a mistake in the arguments an answer the model can act on.
func answered(result adapter.ToolResult, err error) (adapter.ToolResult, error) {
	if err != nil {
		return toolkit.Fail("%v", err), nil
	}
	return result, nil
}
