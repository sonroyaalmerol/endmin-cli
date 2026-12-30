// Package home is the workflow every conversation starts in and comes back
// to. Its model answers, makes small changes, and hands work that needs a
// process of its own to another workflow, which hands the conversation back
// when it ends.
package home

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/edit/codecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/prosecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance/principles"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/builtin"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/limits"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/call"
	codegraphtools "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/codegraph"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// Name identifies home in settings and run state.
const Name = "home"

// StartName is the tool home hands work to a workflow with.
const StartName = call.Name

const errNotStarted = "home is where a conversation is, not a workflow to start"

var written = builtin.Load(Name, "Workflows", "Roles")

func init() {
	prompt.Value("EditFiles", written.Limits.EditFiles)
}

// Type is home as the host sees it, offering to start each of workflows.
func Type(workflows []adapter.Type) adapter.Type {
	tools := func(deps adapter.Deps) []toolkit.Tool {
		return append(memory.Tools(deps.Memory, deps.Host), codegraphtools.Tools(cwdOf(deps), deps.Env)...)
	}
	return adapter.Type{
		Name:        Name,
		Lead:        written.Role(),
		Title:       written.Document.Title,
		Description: written.Document.Summary,
		Prompt:      prompt.Join(written.System().With(map[string]any{"Workflows": call.List(workflows), "Roles": roles()}), codecheck.Rules.Text(), principles.Rules(principles.ForLeads), prosecheck.WriterRules()),
		Describe: func(spec.ModelConfig) adapter.Description {
			return toolkit.Describe(tools(adapter.Deps{}))
		},
		Tools: toolkit.Names(tools(adapter.Deps{})),
		ToolSets: func(desc adapter.Description) (known, active []string) {
			known, active = adapter.DescribedToolSets(desc)
			return slices.Concat(written.Tools, known), slices.Concat(written.Tools, active)
		},
		New: func(deps adapter.Deps) (adapter.Driver, error) {
			kit, err := toolkit.NewDriver(tools(deps), toolkit.Options{Resume: resumer(deps), Limits: limits.New(written.Limits, cwdOf(deps))})
			if err != nil {
				return nil, err
			}
			return &Driver{kit}, nil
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

// Driver is a home session.
type Driver struct{ *toolkit.Driver }

// Start refuses: home is not started, it is where a conversation is.
func (d *Driver) Start(context.Context, adapter.Brief) error {
	return errors.New(errNotStarted)
}

var _ adapter.Driver = (*Driver)(nil)
