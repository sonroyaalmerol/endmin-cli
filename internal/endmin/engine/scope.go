package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

const (
	scopeCalls       = 40
	scopeCallChars   = 200
	scopeDriftLimit  = 2
	scopeTurnTimeout = 60 * time.Second
)

type scopeTurnState struct {
	stage  int
	calls  []string
	turns  int
	drifts int
}

func (e *Engine) scopeTurnBlock(ctx context.Context, marker ports.Marker, ev ToolCallEvent) *workflow.Block {
	turn := e.cfg.ScopeTurn
	cfg := e.cfg.Models.ScopeConfig()
	if turn == nil || cfg.Mode == modelconfig.ScopeOff || fastBreakerAllowed(ev.ToolName) {
		return nil
	}
	calls, due := e.recordScopeCall(marker, ev, cfg.EveryTurns)
	if !due {
		return nil
	}
	contract, err := e.store.ReadFile(e.store.ContractPath(marker.Stage))
	if err != nil || strings.TrimSpace(string(contract)) == "" {
		return nil
	}
	checkCtx, cancel := context.WithTimeout(ctx, scopeTurnTimeout)
	defer cancel()
	label := workflow.Stages[marker.Stage].Label
	inScope, reason, err := turn.Turn(checkCtx, workflow.Stages[marker.Stage].Name, string(contract), calls)
	if err != nil || inScope {
		e.resetScopeDrift(marker)
		return nil
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "the agent left the stage work"
	}
	drift := e.recordScopeDrift(marker, cfg.Mode)
	e.host.Notify(ports.LevelWarning, fmt.Sprintf(workflow.NotifyScopeDriftFmt, label, reason))
	if drift {
		if err := e.reviseStage(marker, reason); err != nil {
			e.host.Notify(ports.LevelWarning, fmt.Sprintf(NotifyCannotAdvanceFmt, err))
		}
	}
	return &workflow.Block{Block: true, Reason: fmt.Sprintf(workflow.ErrScopeDriftFmt, label, reason)}
}

func (e *Engine) recordScopeCall(marker ports.Marker, ev ToolCallEvent, every int) (string, bool) {
	entry := scopeCallEntry(ev)
	e.scopeMu.Lock()
	defer e.scopeMu.Unlock()
	st := e.scopeState(marker)
	st.calls = append(st.calls, entry)
	if len(st.calls) > scopeCalls {
		st.calls = append([]string(nil), st.calls[len(st.calls)-scopeCalls:]...)
	}
	st.turns++
	if st.turns < max(every, 1) {
		return "", false
	}
	st.turns = 0
	return strings.Join(st.calls, "\n"), true
}

func (e *Engine) resetScopeDrift(marker ports.Marker) {
	e.scopeMu.Lock()
	defer e.scopeMu.Unlock()
	e.scopeState(marker).drifts = 0
}

func (e *Engine) recordScopeDrift(marker ports.Marker, mode string) bool {
	e.scopeMu.Lock()
	defer e.scopeMu.Unlock()
	st := e.scopeState(marker)
	st.drifts++
	if mode != modelconfig.ScopeEnforce || st.drifts < scopeDriftLimit {
		return false
	}
	st.drifts = 0
	return true
}

func (e *Engine) scopeState(marker ports.Marker) *scopeTurnState {
	if e.scopeTurns == nil {
		e.scopeTurns = map[string]*scopeTurnState{}
	}
	st := e.scopeTurns[marker.ID]
	if st == nil || st.stage != marker.Stage {
		st = &scopeTurnState{stage: marker.Stage}
		e.scopeTurns[marker.ID] = st
	}
	return st
}

func scopeCallEntry(ev ToolCallEvent) string {
	line := ev.ToolName
	if len(ev.Input) > 0 {
		if data, err := json.Marshal(ev.Input); err == nil {
			line += " " + string(data)
		}
	}
	runes := []rune(line)
	if len(runes) <= scopeCallChars {
		return line
	}
	return string(runes[:scopeCallChars])
}
