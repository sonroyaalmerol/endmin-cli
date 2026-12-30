// Package limits holds a session to what its workflow's definition lets it
// do with the agent's own tools.
package limits

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/manifest"
)

const errBudgetFmt = "One request may change %d files directly, and this call would make it %d. Hand the rest to a workflow with %s, with what is done so far in its context, or stop and ask the user."

// Guard checks the tool calls of one session. A nil Guard allows all.
type Guard struct {
	limits manifest.Limits
	cwd    func() string

	mu      sync.Mutex
	changed map[string]bool
}

// New is a guard for a session that works in cwd.
func New(limits manifest.Limits, cwd func() string) *Guard {
	refused := make(map[string]string, len(limits.Refuse))
	for name, reason := range limits.Refuse {
		refused[adapter.NativeToolName(name)] = reason
	}
	limits.Refuse = refused
	return &Guard{limits: limits, cwd: cwd}
}

// Request starts a request of the user: its count of changed files starts
// again.
func (g *Guard) Request() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.changed = nil
}

// Check refuses a call that goes past the limits.
func (g *Guard) Check(_ context.Context, ev adapter.ToolCallEvent) *adapter.Block {
	if g == nil {
		return nil
	}
	if reason := g.limits.ReadOnlyScripts; reason != "" && ev.ToolName == toolloop.RunScriptToolName {
		for key, value := range ev.Input {
			if strings.EqualFold(key, "write") && value != false {
				return &adapter.Block{Block: true, Reason: reason}
			}
		}
	}
	name := adapter.NativeToolName(ev.ToolName)
	if reason, refused := g.limits.Refuse[name]; refused {
		return &adapter.Block{Block: true, Reason: reason}
	}
	if g.limits.EditFiles > 0 && (name == "edit" || name == "write") {
		return g.count(ev.Input)
	}
	return nil
}

// count refuses a change to one more file than a request may change; a
// refused call counts nothing.
func (g *Guard) count(input map[string]any) *adapter.Block {
	paths := toolloop.InputEditPaths(input)
	if len(paths) == 0 {
		path, _ := input["path"].(string)
		paths = []string{path}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	changed := maps.Clone(g.changed)
	if changed == nil {
		changed = map[string]bool{}
	}
	for _, path := range paths {
		if target := workflow.ResolveInput(g.cwd(), strings.TrimPrefix(path, "@")); target != "" {
			changed[target] = true
		}
	}
	if len(changed) > g.limits.EditFiles {
		return &adapter.Block{Block: true, Reason: fmt.Sprintf(errBudgetFmt, g.limits.EditFiles, len(changed), workflow.StartTool)}
	}
	g.changed = changed
	return nil
}
