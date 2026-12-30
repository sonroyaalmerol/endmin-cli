package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/repeat"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/suggest"
)

// Guarded makes the monitor's workers be warned when they repeat a failing
// call, as the session itself is. guard may be nil.
func (m *Monitor) Guarded(guard *repeat.Guard) *Monitor {
	m.repeats = guard
	return m
}

func (m *Monitor) advise(ctx context.Context, loop *toolloop.Loop) (forget func()) {
	names := slices.Clone(loop.Builtins)
	for _, tool := range loop.Tools {
		names = append(names, tool.Name)
	}
	offered := func(name string) bool { return slices.Contains(names, name) }
	session := fmt.Sprintf("worker-%d", metrics.ScopeFromContext(ctx).Worker)
	guard := m.repeats
	var tracker suggest.Tracker
	loop.Advise = func(tool string, args json.RawMessage) (string, func(string, bool) string) {
		return "", func(result string, failed bool) string {
			notes := guard.Observe(session, tool, args, result, failed)
			if !failed {
				if advice := tracker.After(tool, args, offered); advice != "" {
					notes = append(notes, advice)
				}
			}
			if len(notes) == 0 {
				return ""
			}
			return repeat.Block(notes)
		}
	}
	return func() { guard.Forget(session) }
}
