package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/hindsight"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/suggest"
)

// Learning makes the monitor's workers learn from failed calls, and be warned
// by what earlier ones taught, as the session itself is. engine may return nil.
func (m *Monitor) Learning(engine func() *hindsight.Engine) *Monitor {
	m.hindsight = engine
	return m
}

func (m *Monitor) lessons() *hindsight.Engine {
	if m.hindsight == nil {
		return nil
	}
	return m.hindsight()
}

func (m *Monitor) advise(ctx context.Context, loop *toolloop.Loop) (forget func()) {
	names := slices.Clone(loop.Builtins)
	for _, tool := range loop.Tools {
		names = append(names, tool.Name)
	}
	offered := func(name string) bool { return slices.Contains(names, name) }
	session := fmt.Sprintf("worker-%d", metrics.ScopeFromContext(ctx).Worker)
	engine := m.lessons()
	var tracker suggest.Tracker
	loop.Advise = func(tool string, args json.RawMessage) (string, func(string, bool) string) {
		var notes []string
		if engine != nil {
			verdict := engine.Check(session, tool, args)
			if verdict.Refuse {
				return strings.Join(verdict.Notes, "\n"), nil
			}
			notes = verdict.Notes
		}
		return "", func(result string, failed bool) string {
			if engine != nil {
				notes = append(notes, engine.Observe(session, tool, args, result, failed)...)
			}
			if !failed {
				if advice := tracker.After(tool, args, offered); advice != "" {
					notes = append(notes, advice)
				}
			}
			if len(notes) == 0 {
				return ""
			}
			return hindsight.Block(notes)
		}
	}
	return func() {
		if engine != nil {
			engine.Forget(session)
		}
	}
}
