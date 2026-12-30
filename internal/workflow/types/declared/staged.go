package declared

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/flow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/limits"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/manifest"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

//go:embed staged.md
var stagedText string

// stagedPrompt says how a run goes through its stages, before what the
// workflow's author wrote.
var stagedPrompt = prompt.New("declared/staged.md", stagedText, "Title", "Stages")

const errUnknownCommandFmt = "unknown command %q"

func stageNames(def *flow.Definition) string {
	var labels []string
	for i := range def.Stages {
		if def.Valid(i) {
			labels = append(labels, def.Label(i))
		}
	}
	return strings.Join(labels, " → ")
}

// staged is a session of a run: the stage engine, with the tools and limits
// of the definition.
type staged struct {
	*engine.Engine
	def     *flow.Definition
	host    spec.Host
	store   workflow.Store
	limits  *limits.Guard
	own     *toolkit.Driver
	servers *servers
}

func newStaged(m *manifest.Manifest, deps adapter.Deps, contracts fs.FS, offers func(int) []string) (adapter.Driver, error) {
	servers, err := connect(m, deps)
	if err != nil {
		return nil, err
	}
	own, err := toolkit.NewDriver(ownTools(deps, servers.tools), toolkit.Options{})
	if err != nil {
		return nil, errors.Join(err, servers.close())
	}
	agentDir := deps.AgentDir
	if agentDir == "" && deps.Host != nil {
		agentDir = deps.Host.AgentDir()
	}
	store := workflow.New(agentDir, contracts)
	store.Flow = m.Flow()
	return &staged{
		Engine: engine.New(engine.Config{
			Name: m.Document.Name, Title: m.Document.Title, Flow: m.Flow(), Host: deps.Host, Store: store,
			Models: deps.Models, Memory: deps.Memory, Tools: offers, Events: deps.Events, Finish: deps.Finish,
		}),
		def: m.Flow(), host: deps.Host, store: store, limits: guard(m, deps), own: own, servers: servers,
	}, nil
}

func (d *staged) OnToolCall(ctx context.Context, ev adapter.ToolCallEvent) (*adapter.Block, map[string]any) {
	marker, gated := d.GatedMarker()
	if !gated {
		return nil, nil
	}
	d.NoteToolCall(ev)
	if reason := limits.RunFile(d.store, d.host.Cwd(), marker, ev); reason != "" {
		return &adapter.Block{Block: true, Reason: reason}, nil
	}
	return d.limits.Check(ctx, ev), nil
}

func (d *staged) OnInput(ctx context.Context, ev adapter.InputEvent) adapter.InputResult {
	if ev.Source != engine.SourceExtension {
		d.limits.Request()
	}
	return d.Engine.OnInput(ctx, ev)
}

func (d *staged) Changed(context.Context, adapter.ToolCallEvent, []string) ([]string, string) {
	return nil, ""
}

func (d *staged) OnUsage(_ context.Context, ev adapter.UsageEvent) { d.Used(ev) }

func (d *staged) Describe() adapter.Description {
	stage := -1
	if marker, live := d.LiveMarker(); live {
		stage = marker.Stage
	}
	return describe(d.def, stage, d.own.Describe())
}

func (d *staged) Execute(ctx context.Context, tool, callID string, params json.RawMessage, update adapter.Update) (adapter.ToolResult, error) {
	if result, own, err := d.Engine.Execute(ctx, tool, params, update); own {
		return result, err
	}
	return d.own.Execute(ctx, tool, callID, params, update)
}

func (d *staged) RunCommand(ctx context.Context, name, args string) error {
	if own, err := d.Engine.RunCommand(ctx, name, args); own {
		return err
	}
	return fmt.Errorf(errUnknownCommandFmt, name)
}

func (d *staged) Close() error { return errors.Join(d.store.Close(), d.servers.close()) }

var _ adapter.Driver = (*staged)(nil)
