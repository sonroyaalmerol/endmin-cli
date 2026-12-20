// Package home is the workflow every conversation starts in and comes back
// to. Its model answers, makes small changes, and hands work that needs a
// process of its own to another workflow, which hands the conversation back
// when it ends.
package home

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/edit/codecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/prosecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance/principles"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// Name identifies home in settings and run state.
const Name = "home"

// StartName is the tool home hands work to a workflow with.
const StartName = "workflow_start"

// EditFiles is how many files one request may change before the work has to
// go to a workflow.
const EditFiles = 3

//go:embed prompt.md
var promptText string

var homePrompt = prompt.New("home/prompt.md", promptText, "Workflows")

const (
	startDescription = "Hand work to a workflow, which starts once this turn settles and hands the conversation back when it ends. For work that needs its own process; answer questions and make small changes yourself."
	paramTask        = "The work, self-contained: goal, constraints, and how to tell it is done. Never secrets or the transcript."
	paramEntry       = "Where the workflow starts; empty is its first entry."
	paramContext     = "What the entry builds on, from this conversation: findings, decisions, constraints, in full."
	paramFrom        = "A run that ended in this conversation which the work builds on; its report goes to the workflow as written."
	startedFmt       = "The %s workflow starts when this turn settles. End your turn now."
	errWorkflowFmt   = "unknown workflow %q: use one of %s"
	errEntryFmt      = "the %s workflow has no entry %q: use one of %s"
	errTask          = "task must say what the work is"
	errBudgetFmt     = "This request already changed %d files, as many as one request may change directly. Hand the rest to a workflow with %s, with what is done so far in its context, or stop and ask the user."
	errNotStarted    = "home is where a conversation is, not a workflow to start"
	workflowLineFmt  = "- %s (%s): %s Entries: %s."
	entryFmt         = "%s, when %s"
)

// Native are the agent's own tools a home session has: it reads, edits a
// little, and runs commands.
var Native = []string{"read", "edit", toolloop.WriteToolName, "bash", "ls", "grep", "find", toolloop.ReadFileToolName, toolloop.GlobFilesToolName, toolloop.GrepSearchToolName, toolloop.EditFileToolName, toolloop.GitInspectToolName, toolloop.ProjectCheckToolName, toolloop.RunScriptToolName, toolloop.BackgroundToolName}

// Passthrough are the host's tools every home session has.
var Passthrough = []string{guidance.ReadSkillName, workflow.AskUserTool, workflow.TodoTool, workflow.ReadMoreTool, toolloop.WebSearchToolName, toolloop.WebFetchToolName}

func init() {
	prompt.Tools(StartName)
	prompt.Value("EditFiles", EditFiles)
}

// Type is home as the host sees it, offering to start each of workflows.
func Type(workflows []adapter.Type) adapter.Type {
	tools := func(deps adapter.Deps) []toolkit.Tool {
		return append([]toolkit.Tool{startTool(workflows, deps.Begin)}, memory.Tools(deps.Memory)...)
	}
	return adapter.Type{
		Name:        Name,
		Lead:        spec.Home,
		Title:       "Endmin",
		Description: "The conversation itself: questions, opinions, reviews and small changes, and handing larger work to the workflow it fits.",
		Prompt:      prompt.Join(homePrompt.With(map[string]any{"Workflows": listWorkflows(workflows)}), codecheck.Rules.Text(), principles.Rules(principles.ForLeads), prosecheck.WriterRules()),
		Describe: func(spec.ModelConfig) adapter.Description {
			return toolkit.Describe(tools(adapter.Deps{}))
		},
		Tools: toolkit.Names(tools(adapter.Deps{})),
		ToolSets: func(desc adapter.Description) (known, active []string) {
			known, active = adapter.DescribedToolSets(desc)
			own := slices.Concat(Native, Passthrough)
			return slices.Concat(own, known), slices.Concat(own, active)
		},
		New: func(deps adapter.Deps) (adapter.Driver, error) {
			kit, err := toolkit.NewDriver(tools(deps), toolkit.Options{Resume: resumer(deps)})
			if err != nil {
				return nil, err
			}
			return &Driver{Driver: kit, cwd: cwdOf(deps)}, nil
		},
	}
}

// resumer opens home's next session, which starts from the transcript, with
// how the call ended in it; home answers the user's next message.
func resumer(deps adapter.Deps) func(context.Context, adapter.Return) error {
	return func(ctx context.Context, _ adapter.Return) error {
		_, err := deps.Host.NewSession(ctx, spec.NewSessionSpec{})
		return err
	}
}

func cwdOf(deps adapter.Deps) func() string {
	return func() string {
		if deps.Host == nil {
			return ""
		}
		return deps.Host.Cwd()
	}
}

// listWorkflows is what home's prompt says of each workflow it can start.
func listWorkflows(workflows []adapter.Type) string {
	lines := make([]string, 0, len(workflows))
	for _, t := range workflows {
		entries := make([]string, 0, len(t.Entries))
		for _, entry := range t.Entries {
			entries = append(entries, fmt.Sprintf(entryFmt, entry.Name, entry.Description))
		}
		if len(entries) == 0 {
			entries = append(entries, "none, it starts from the task")
		}
		lines = append(lines, fmt.Sprintf(workflowLineFmt, t.Name, t.Title, strings.TrimSpace(t.Description), strings.Join(entries, "; ")))
	}
	return strings.Join(lines, "\n")
}

type startParams struct {
	Workflow string `json:"workflow"`
	Task     string `json:"task"`
	Entry    string `json:"entry,omitempty"`
	Context  string `json:"context,omitempty"`
	From     string `json:"from,omitempty"`
}

func startSchema(workflows []adapter.Type) json.RawMessage {
	names := make([]string, 0, len(workflows))
	var entries []string
	for _, t := range workflows {
		names = append(names, t.Name)
		for _, entry := range t.Entries {
			if !slices.Contains(entries, entry.Name) {
				entries = append(entries, entry.Name)
			}
		}
	}
	entry := map[string]any{"type": "string", "description": paramEntry}
	if len(entries) > 0 {
		entry["enum"] = entries
	}
	schema := map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"workflow", "task"},
		"properties": map[string]any{
			"workflow": map[string]any{"type": "string", "enum": names},
			"task":     map[string]any{"type": "string", "description": paramTask},
			"entry":    entry,
			"context":  map[string]any{"type": "string", "description": paramContext},
			"from":     map[string]any{"type": "string", "description": paramFrom},
		},
	}
	raw, err := json.Marshal(schema)
	if err != nil {
		panic(err) // a map of strings always marshals
	}
	return raw
}

func startTool(workflows []adapter.Type, begin func(string, adapter.Brief) error) toolkit.Tool {
	return toolkit.Tool{
		Spec: adapter.ToolSpec{Name: StartName, Label: "Hand work to a workflow", Description: startDescription, Parameters: startSchema(workflows)},
		Run: func(_ context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			var p startParams
			if err := toolkit.Decode(params, &p); err != nil {
				return toolkit.Fail("%s", err), nil
			}
			t, err := findWorkflow(workflows, p.Workflow)
			if err != nil {
				return toolkit.Fail("%s", err), nil
			}
			entry, err := findEntry(t, p.Entry)
			if err != nil {
				return toolkit.Fail("%s", err), nil
			}
			if strings.TrimSpace(p.Task) == "" {
				return toolkit.Fail("%s", errTask), nil
			}
			if begin == nil {
				return toolkit.Fail("%s", errNoHost), nil
			}
			brief := adapter.Brief{Task: p.Task, Entry: entry, Context: p.Context, From: strings.TrimSpace(p.From)}
			if err := begin(t.Name, brief); err != nil {
				return toolkit.Fail("%s", err), nil
			}
			return adapter.ToolResult{Text: fmt.Sprintf(startedFmt, t.Title), Terminate: true}, nil
		},
	}
}

const errNoHost = "no host can start a workflow here"

func findWorkflow(workflows []adapter.Type, name string) (adapter.Type, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	names := make([]string, 0, len(workflows))
	for _, t := range workflows {
		if t.Name == name || strings.EqualFold(t.Title, name) {
			return t, nil
		}
		names = append(names, t.Name)
	}
	return adapter.Type{}, fmt.Errorf(errWorkflowFmt, name, strings.Join(names, ", "))
}

func findEntry(t adapter.Type, name string) (string, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return "", nil
	}
	names := make([]string, 0, len(t.Entries))
	for _, entry := range t.Entries {
		if entry.Name == name {
			return name, nil
		}
		names = append(names, entry.Name)
	}
	if len(names) == 0 {
		return "", nil
	}
	return "", fmt.Errorf(errEntryFmt, t.Name, name, strings.Join(names, ", "))
}

// Driver is a home session: home's tools, and a limit on how many files one
// request changes directly.
type Driver struct {
	*toolkit.Driver
	cwd func() string

	mu      sync.Mutex
	changed map[string]bool
}

// OnInput starts a request: its count of changed files starts again.
func (d *Driver) OnInput(ctx context.Context, ev adapter.InputEvent) adapter.InputResult {
	d.mu.Lock()
	d.changed = nil
	d.mu.Unlock()
	return d.Driver.OnInput(ctx, ev)
}

// OnToolCall refuses a change to one more file than a request may change.
func (d *Driver) OnToolCall(ctx context.Context, ev adapter.ToolCallEvent) (*adapter.Block, map[string]any) {
	switch adapter.NativeToolName(ev.ToolName) {
	case "edit", "write":
	default:
		return d.Driver.OnToolCall(ctx, ev)
	}
	path, _ := ev.Input["path"].(string)
	target := workflow.ResolveInput(d.cwd(), strings.TrimPrefix(path, "@"))
	if target == "" {
		return nil, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.changed[target] {
		return nil, nil
	}
	if len(d.changed) >= EditFiles {
		return &adapter.Block{Block: true, Reason: fmt.Sprintf(errBudgetFmt, len(d.changed), StartName)}, nil
	}
	if d.changed == nil {
		d.changed = map[string]bool{}
	}
	d.changed[target] = true
	return nil, nil
}

// Start refuses: home is not started, it is where a conversation is.
func (d *Driver) Start(context.Context, adapter.Brief) error {
	return errors.New(errNotStarted)
}

var _ adapter.Driver = (*Driver)(nil)
