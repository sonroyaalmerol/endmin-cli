package routing

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/conversation"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

// Crossing between workflows is normal: a coding session changes data in a
// test database, an ops session fixes the Dockerfile it deploys, and home
// hands larger work to either. Every type lends one tool to
// the others (adapter.Lending), and every handing over carries what the
// session knows: the project, and what its workflow did (adapter.Handover).

// Crossed gives every type the tools the others lend, those own gives it
// alone, such as a call tool that names every type but itself, and the
// shared ones that belong to no workflow.
func Crossed(types []adapter.Type, own func(adapter.Type) []adapter.Lending, shared ...adapter.Lending) []adapter.Type {
	out := make([]adapter.Type, len(types))
	for i, t := range types {
		lent := slices.Clone(shared)
		if own != nil {
			lent = append(lent, own(t)...)
		}
		for _, other := range types {
			if other.Name != t.Name && other.Lends != nil {
				lent = append(lent, *other.Lends)
			}
		}
		out[i] = Borrowing(t, lent)
	}
	return out
}

// borrowing is a type with the tools of lent beside its own.
func Borrowing(t adapter.Type, lent []adapter.Lending) adapter.Type {
	if len(lent) == 0 {
		return t
	}
	var specs []adapter.ToolSpec
	for _, l := range lent {
		spec := l.Tool(adapter.Deps{}).Spec
		specs = append(specs, spec)
		t.Tools = append(t.Tools, spec.Name)
		t.Prompt = prompt.Join(t.Prompt, l.Prompt)
		t.Description += l.Purpose
	}
	describe := t.Describe
	t.Describe = func(models spec.ModelConfig) adapter.Description {
		description := describe(models)
		description.Tools = append(description.Tools, specs...)
		return description
	}
	build := t.New
	t.New = func(deps adapter.Deps) (adapter.Driver, error) {
		driver, err := build(deps)
		if err != nil {
			return nil, err
		}
		g := &guestDriver{Driver: driver, guests: map[string]adapter.Tool{}, specs: specs, deps: deps, from: t.Title}
		for _, l := range lent {
			tool := l.Tool(deps)
			g.guests[tool.Spec.Name] = tool
		}
		return g, nil
	}
	return t
}

// guestDriver serves borrowed tools beside a driver's own. The driver's stage
// rules do not apply to them: their own rules do.
type guestDriver struct {
	adapter.Driver
	guests map[string]adapter.Tool
	specs  []adapter.ToolSpec
	deps   adapter.Deps
	from   string
}

func (g *guestDriver) borrows(tool string) bool {
	_, ok := g.guests[tool]
	return ok
}

func (g *guestDriver) Describe() adapter.Description {
	description := g.Driver.Describe()
	description.Tools = append(description.Tools, g.specs...)
	return description
}

// Changed leaves a borrowed tool's changes to the workflow it comes from.
func (g *guestDriver) Changed(ctx context.Context, ev adapter.ToolCallEvent, files []string) ([]string, string) {
	if _, guest := g.guests[ev.ToolName]; guest {
		return nil, ""
	}
	return g.Driver.Changed(ctx, ev, files)
}

func (g *guestDriver) OnToolCall(ctx context.Context, ev adapter.ToolCallEvent) (*adapter.Block, map[string]any) {
	if _, guest := g.guests[ev.ToolName]; guest {
		return nil, nil
	}
	return g.Driver.OnToolCall(ctx, ev)
}

// lentContextFmt is how a borrowed tool's task carries what the session knows.
const lentContextFmt = "%s\n\n<from-the-%s-workflow>\nWhat the session that hands this over knows, gathered by the harness:\n%s\n</from-the-%s-workflow>"

func (g *guestDriver) Execute(ctx context.Context, tool, callID string, params json.RawMessage, onUpdate adapter.Update) (adapter.ToolResult, error) {
	guest, ok := g.guests[tool]
	if !ok {
		return g.Driver.Execute(ctx, tool, callID, params, onUpdate)
	}
	if onUpdate == nil {
		onUpdate = func(string) {}
	}
	return guest.Run(ctx, g.withContext(ctx, params), onUpdate)
}

// withContext adds the session's handover to the task of a borrowed tool, so
// that the other workflow does not start from nothing.
func (g *guestDriver) withContext(ctx context.Context, params json.RawMessage) json.RawMessage {
	var args map[string]any
	if json.Unmarshal(params, &args) != nil {
		return params
	}
	task, ok := args["task"].(string)
	if !ok {
		return params
	}
	known := g.Handover(ctx)
	if g.deps.Host != nil {
		if project := conversation.ProjectFacts(ctx, g.deps.Host.Cwd(), g.deps.Env); project != "" {
			known = project + "\n\n" + known
		}
	}
	if known == "" {
		return params
	}
	args["task"] = fmt.Sprintf(lentContextFmt, task, g.from, base.ClipBytes(known, conversation.HandoverBudget), g.from)
	if out, err := json.Marshal(args); err == nil {
		return out
	}
	return params
}

// Handover passes the driver's handover on, when it has one.
func (g *guestDriver) Handover(ctx context.Context) string {
	if h, ok := g.Driver.(adapter.Handover); ok {
		return h.Handover(ctx)
	}
	return ""
}
