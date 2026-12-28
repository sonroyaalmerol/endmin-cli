// Package home is the workflow every conversation starts in and comes back
// to. Its model answers, makes small changes, and hands work that needs a
// process of its own to another workflow, which hands the conversation back
// when it ends.
package home

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/call"

	"github.com/sonroyaalmerol/endmin-cli/internal/edit/codecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/prosecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance/principles"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	codegraphtools "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/codegraph"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/results"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// Name identifies home in settings and run state.
const Name = "home"

// StartName is the tool home hands work to a workflow with.
const StartName = call.Name

// EditFiles is how many files one request may change before the work has to
// go to a workflow.
const EditFiles = 3

//go:embed prompt.md
var promptText string

var homePrompt = prompt.New("home/prompt.md", promptText, "Workflows", "Roles")

const (
	errNotStarted = "home is where a conversation is, not a workflow to start"
	errBudgetFmt  = "One request may change %d files directly, and this call would make it %d. Hand the rest to a workflow with %s, with what is done so far in its context, or stop and ask the user."
)

// Native are the agent's own tools a home session has: it reads, edits a
// little, and runs commands.
var Native = []string{"read", "edit", toolloop.WriteToolName, toolloop.RunProgramToolName, "ls", "grep", "find", toolloop.ReadFileToolName, toolloop.GlobFilesToolName, toolloop.GrepSearchToolName, toolloop.EditFileToolName, toolloop.GitInspectToolName, toolloop.ProjectCheckToolName, toolloop.RunScriptToolName, toolloop.BackgroundToolName, toolloop.WaitUntilToolName}

// Passthrough are the host's tools every home session has.
var Passthrough = []string{guidance.ReadSkillName, workflow.AskUserTool, workflow.TodoTool, workflow.ReadMoreTool, results.Search, results.Read, toolloop.WebSearchToolName, toolloop.WebFetchToolName}

func init() {
	prompt.Value("EditFiles", EditFiles)
}

// Type is home as the host sees it, offering to start each of workflows.
func Type(workflows []adapter.Type) adapter.Type {
	tools := func(deps adapter.Deps) []toolkit.Tool {
		return append(memory.Tools(deps.Memory, deps.Host), codegraphtools.Tools(cwdOf(deps), deps.Env)...)
	}
	return adapter.Type{
		Name:        Name,
		Lead:        spec.Home,
		Title:       "Endmin",
		Description: "The conversation itself: questions, opinions, reviews and small changes, and handing larger work to the workflow it fits.",
		Prompt:      prompt.Join(homePrompt.With(map[string]any{"Workflows": call.List(workflows), "Roles": roles()}), codecheck.Rules.Text(), principles.Rules(principles.ForLeads), prosecheck.WriterRules()),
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

// roles lists the model roles, so that home describes the harness from what
// it is rather than from guesses.
func roles() string {
	lines := make([]string, 0, len(spec.AllRoles))
	for _, role := range spec.AllRoles {
		s := role.Spec()
		lines = append(lines, fmt.Sprintf("- %s (%s): %s", s.Label, s.Scope, s.Hint))
	}
	return strings.Join(lines, "\n")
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
	paths := toolloop.InputEditPaths(ev.Input)
	if len(paths) == 0 {
		path, _ := ev.Input["path"].(string)
		paths = []string{path}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	changed := maps.Clone(d.changed)
	if changed == nil {
		changed = map[string]bool{}
	}
	for _, path := range paths {
		if target := workflow.ResolveInput(d.cwd(), strings.TrimPrefix(path, "@")); target != "" {
			changed[target] = true
		}
	}
	if len(changed) > EditFiles {
		return &adapter.Block{Block: true, Reason: fmt.Sprintf(errBudgetFmt, EditFiles, len(changed), StartName)}, nil
	}
	d.changed = changed
	return nil, nil
}

// Start refuses: home is not started, it is where a conversation is.
func (d *Driver) Start(context.Context, adapter.Brief) error {
	return errors.New(errNotStarted)
}

var _ adapter.Driver = (*Driver)(nil)
