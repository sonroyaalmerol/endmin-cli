// Package call is workflow_start, the tool home and every workflow hand work
// to another workflow with. The callee comes in front, the caller waits, and
// once the callee ended the caller carries on with its report. Each type
// gets it with the others in its schema and its prompt, so a new type can
// call, and be called, with nothing to wire.
package call

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// Name is the tool.
const Name = workflow.StartTool

// Home is the type that holds the conversation; it calls, but is never
// called, and needs no reason to.
const Home = "home"

const (
	paramTask       = "The work, self-contained: goal, constraints, and how to tell it is done. The workflow sees nothing else of yours. Never secrets or the transcript."
	paramEntry      = "Where the workflow starts; empty is its first entry."
	paramContext    = "What the entry builds on: findings, decisions, constraints, in full."
	paramFrom       = "A run that ended in this conversation which the work builds on; its report goes to the workflow as written."
	paramWhy        = "Why your work needs it, in one sentence: the user sees it, and you read it again when you carry on."
	paramArgs       = "The arguments the workflow's input schema, listed with it, asks for, as a JSON object."
	startedFmt      = "The %s workflow starts when this turn settles. End your turn now; you carry on once it ended."
	errWorkflowFmt  = "unknown workflow %q: use one of %s"
	errEntryFmt     = "the %s workflow has no entry %q: use one of %s"
	errTask         = "task must say what the work is"
	errWhy          = "why must say what your work needs it for"
	errNoHost       = "no host can start a workflow here"
	errNoArgsFmt    = "the %s workflow takes no args"
	noArgs          = "{}"
	nullArgs        = "null"
	workflowLineFmt = "- %s (%s): %s Entries: %s."
	inputLineFmt    = " Args: %s."
	entryFmt        = "%s, when %s"
	noEntries       = "none, it starts from the task"
)

var description = prompt.New("call/description", "Hand work to another workflow. It comes in front once this turn settles, talks to the user while it runs, and when it ends you carry on, in a new session, with its report. Use it for work that needs that workflow's own process; do single tasks yourself or with the tools other workflows lend.")

var callPrompt = prompt.New("call/prompt", "## Calling another workflow\n\n"+
	"When your work needs what another workflow does as a whole, such as deploying to a test environment, a change to the code larger than a few files, or work on systems in many steps, call it with {{tool \"workflow_start\"}}. "+
	"It comes in front of you and talks to the user; when it ends, you carry on where you called it, in a new session, with its report and the files it changed. "+
	"Give it the whole task and say in {{arg \"workflow_start\" \"why\"}} what you need it for. A workflow that is waiting for you already cannot be called: finish, with what it needs in your report, and it carries on. "+
	"A single task on another workflow's ground stays with the tool that workflow lends.\n\n"+
	"The workflows you can call:\n\n{{.Workflows}}", "Workflows")

func init() {
	prompt.Tools(Name)
}

// Lending is workflow_start for borrower, which can call every one of
// workflows but itself.
func Lending(workflows []adapter.Type, borrower string) adapter.Lending {
	callable := slices.DeleteFunc(slices.Clone(workflows), func(t adapter.Type) bool { return t.Name == borrower })
	return adapter.Lending{Tool: func(deps adapter.Deps) adapter.Tool { return Tool(callable, borrower, deps.Call) }}
}

func borrowerPrompt(workflows []adapter.Type, borrower string) prompt.Text {
	if borrower == Home {
		return prompt.Text{}
	}
	return callPrompt.With(map[string]any{"Workflows": List(workflows)})
}

// List is what a prompt says of each workflow that can be called.
func List(workflows []adapter.Type) string {
	lines := make([]string, 0, len(workflows))
	for _, t := range workflows {
		entries := make([]string, 0, len(t.Entries))
		for _, entry := range t.Entries {
			if entry.Description == "" {
				entries = append(entries, entry.Name)
				continue
			}
			entries = append(entries, fmt.Sprintf(entryFmt, entry.Name, entry.Description))
		}
		if len(entries) == 0 {
			entries = append(entries, noEntries)
		}
		line := fmt.Sprintf(workflowLineFmt, t.Name, t.Title, strings.TrimSpace(t.Description), strings.Join(entries, "; "))
		if !t.Input.IsZero() {
			line += fmt.Sprintf(inputLineFmt, t.Input.Raw())
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

type params struct {
	Workflow string          `json:"workflow"`
	Task     string          `json:"task"`
	Entry    string          `json:"entry,omitempty"`
	Context  string          `json:"context,omitempty"`
	From     string          `json:"from,omitempty"`
	Why      string          `json:"why,omitempty"`
	Args     json.RawMessage `json:"args,omitempty"`
}

func schema(workflows []adapter.Type, borrower string) json.RawMessage {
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
	required := []string{"workflow", "task"}
	if borrower != Home {
		required = append(required, "why")
	}
	raw, err := json.Marshal(map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             required,
		"properties": map[string]any{
			"workflow": map[string]any{"type": "string", "enum": names},
			"task":     map[string]any{"type": "string", "description": paramTask},
			"entry":    entry,
			"context":  map[string]any{"type": "string", "description": paramContext},
			"from":     map[string]any{"type": "string", "description": paramFrom},
			"why":      map[string]any{"type": "string", "description": paramWhy},
			"args":     map[string]any{"type": "object", "description": paramArgs},
		},
	})
	if err != nil {
		panic(err) // a map of strings always marshals
	}
	return raw
}

// Tool is workflow_start for borrower, calling one of workflows through
// call, which the host gives.
func Tool(workflows []adapter.Type, borrower string, call func(adapter.Call) error) toolkit.Tool {
	return toolkit.Tool{
		Spec: adapter.ToolSpec{Name: Name, Label: "Hand work to a workflow", Description: description.Text(), Parameters: schema(workflows, borrower), Prompt: borrowerPrompt(workflows, borrower)},
		Run: func(_ context.Context, raw json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			var p params
			if err := toolkit.Decode(raw, &p); err != nil {
				return toolkit.Fail("%s", err), nil
			}
			t, err := find(workflows, p.Workflow)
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
			if borrower != Home && strings.TrimSpace(p.Why) == "" {
				return toolkit.Fail("%s", errWhy), nil
			}
			args, err := checkArgs(t, p.Args)
			if err != nil {
				return toolkit.Fail("%s", err), nil
			}
			if call == nil {
				return toolkit.Fail("%s", errNoHost), nil
			}
			brief := adapter.Brief{Task: p.Task, Entry: entry, Context: p.Context, From: strings.TrimSpace(p.From), Args: args}
			if err := call(adapter.Call{Workflow: t.Name, Why: strings.TrimSpace(p.Why), Brief: brief}); err != nil {
				return toolkit.Fail("%s", err), nil
			}
			return adapter.ToolResult{Text: fmt.Sprintf(startedFmt, t.Title), Terminate: true}, nil
		},
	}
}

func checkArgs(t adapter.Type, args json.RawMessage) (json.RawMessage, error) {
	if string(args) == nullArgs {
		args = nil
	}
	if t.Input.IsZero() {
		if len(args) > 0 && string(args) != noArgs {
			return nil, fmt.Errorf(errNoArgsFmt, t.Name)
		}
		return nil, nil
	}
	if len(args) == 0 {
		args = json.RawMessage(noArgs)
	}
	if err := t.Input.Validate(args); err != nil {
		return nil, err
	}
	return args, nil
}

func find(workflows []adapter.Type, name string) (adapter.Type, error) {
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
