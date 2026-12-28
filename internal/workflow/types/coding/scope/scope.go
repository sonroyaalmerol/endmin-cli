// Package scope watches the calls of a workflow stage and steers or revises
// the stage when a judge says the agent left its work.
package scope

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/classifier"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/program"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

const (
	scopeCalls       = 40
	scopeCallChars   = 200
	scopeDriftLimit  = 2
	scopeTurnTimeout = 60 * time.Second
	scopeFallback    = 4
	slowScopeFactor  = 4
	scopeCallIDs     = 32
)

const EventScopeDrift = "scope_drift"

const (
	DriftSteered = "steered"
	DriftRevised = "revised"
)

type ScopeDriftData struct {
	Stage  string `json:"stage"`
	Mode   string `json:"mode"`
	Reason string `json:"reason"`
}

type scopeTurnState struct {
	stage              int
	calls              []string
	serial, lastChange uint64
	ids                []string
	last               string
	turns              int
	pending            int
	fallback           int
	seen               bool
	due                bool
	drifts             int
}

type Judge interface {
	Turn(ctx context.Context, stage, contract, summary string) (bool, string, error)
}

type Config struct {
	Settings   func() spec.ScopeConfig
	Judge      Judge
	Store      workflow.Store
	Allowed    func(tool string) bool
	Changes    func(adapter.ToolCallEvent) bool
	LiveMarker func() (spec.Marker, bool)
	Emit       func(kind string, data any)
	Notify     func(level, message string)
	Steer      func(message string)
	Revise     func(marker spec.Marker, reason string)
}

type Tracker struct {
	cfg    Config
	mu     sync.Mutex
	turns  map[string]*scopeTurnState
	checks sync.WaitGroup
	busy   atomic.Bool
	stop   atomic.Pointer[context.CancelFunc]
}

func New(cfg Config) *Tracker { return &Tracker{cfg: cfg} }

func (t *Tracker) Reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.turns = nil
}

func (t *Tracker) Close() {
	if stop := t.stop.Load(); stop != nil {
		(*stop)()
	}
	t.checks.Wait()
}

func (t *Tracker) Block(ctx context.Context, marker spec.Marker, ev adapter.ToolCallEvent) *workflow.Block {
	cfg := t.cfg.Settings()
	if t.cfg.Judge == nil || cfg.Mode == spec.ScopeOff || t.cfg.Allowed(ev.ToolName) {
		return nil
	}
	slow := false
	if checker, ok := t.cfg.Judge.(interface{ Slow() bool }); ok {
		slow = checker.Slow()
	}
	every := cfg.EveryTurns
	if slow {
		every = max(every, 1) * slowScopeFactor
	}
	batch, due := t.recordCall(marker, ev, every)
	if !due || t.handedOff(marker) {
		return nil
	}
	contract, err := t.cfg.Store.ReadFile(t.cfg.Store.ContractPath(marker.Stage))
	if err != nil || strings.TrimSpace(string(contract)) == "" {
		return nil
	}
	label := workflow.Stages[marker.Stage].Label
	if slow {
		t.checkLater(ctx, marker.ID, label, workflow.Stages[marker.Stage].Name, string(contract), batch)
		return nil
	}
	checkCtx, cancel := context.WithTimeout(ctx, scopeTurnTimeout)
	defer cancel()
	inScope, reason, err := t.cfg.Judge.Turn(checkCtx, workflow.Stages[marker.Stage].Name, string(contract), batch.summary)
	if err != nil || reason == classifier.ScopeVerdictReasonUnavailable || checkCtx.Err() != nil {
		return nil
	}
	if !t.finishBatch(marker, batch) {
		return nil
	}
	if inScope {
		t.resetDrift(marker)
		return nil
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "the agent left the stage work"
	}
	steer := fmt.Sprintf(workflow.ErrScopeDriftFmt, label, reason)
	if t.judgedDrift(marker) {
		t.cfg.Notify(spec.LevelWarning, fmt.Sprintf(workflow.NotifyScopeDriftFmt, label, reason))
	}
	if !t.recordDrift(marker, cfg.Mode) {
		t.cfg.Emit(EventScopeDrift, ScopeDriftData{Stage: string(spec.StageID(workflow.Stages[marker.Stage].Name)), Mode: DriftSteered, Reason: reason})
		t.cfg.Steer(steer)
		return nil
	}
	t.cfg.Emit(EventScopeDrift, ScopeDriftData{Stage: string(spec.StageID(workflow.Stages[marker.Stage].Name)), Mode: DriftRevised, Reason: reason})
	t.cfg.Revise(marker, reason)
	return &workflow.Block{Block: true, Reason: steer}
}

func (t *Tracker) checkLater(ctx context.Context, id, label, stage, contract string, batch scopeBatch) {
	if !t.busy.CompareAndSwap(false, true) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*scopeTurnTimeout)
	t.stop.Store(&cancel)
	t.checks.Go(func() {
		defer t.busy.Store(false)
		defer cancel()
		inScope, reason, err := t.cfg.Judge.Turn(ctx, stage, contract, batch.summary)
		if err != nil || reason == classifier.ScopeVerdictReasonUnavailable || ctx.Err() != nil {
			return
		}
		marker, live := t.cfg.LiveMarker()
		if !live || marker.ID != id || workflow.Stages[marker.Stage].Name != stage || t.handedOff(marker) || !t.finishBatch(marker, batch) {
			return
		}
		if inScope {
			t.resetDrift(marker)
			return
		}
		reason = cmp.Or(strings.TrimSpace(reason), "the agent left the stage work")
		if t.judgedDrift(marker) {
			t.cfg.Notify(spec.LevelWarning, fmt.Sprintf(workflow.NotifyScopeDriftFmt, label, reason))
		}
		t.recordDrift(marker, spec.ScopeWarn)
		t.cfg.Emit(EventScopeDrift, ScopeDriftData{Stage: stage, Mode: DriftSteered, Reason: reason})
		t.cfg.Steer(fmt.Sprintf(workflow.ErrScopeDriftFmt, label, reason))
	})
}

func (t *Tracker) handedOff(marker spec.Marker) bool {
	saved, err := t.cfg.Store.ReadState(marker.ID)
	return err == nil && saved.Stage == marker.Stage && saved.Outcome != ""
}

type scopeBatch struct {
	state   *scopeTurnState
	through uint64
	summary string
}

func (t *Tracker) finishBatch(marker spec.Marker, batch scopeBatch) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.turns[marker.ID]
	if st != batch.state {
		return false
	}
	keep := min(len(st.calls), int(st.serial-batch.through))
	st.calls = slices.Delete(st.calls, 0, len(st.calls)-keep)
	return true
}

func (t *Tracker) changesWork(ev adapter.ToolCallEvent) bool {
	if ev.ToolName == toolloop.RunProgramToolName {
		if cmd := commandLine(ev.Input); cmd != "" && shell.ReadOnly(shell.Sh, cmd) == nil {
			return false
		}
	}
	return t.cfg.Changes(ev)
}

func commandLine(input map[string]any) string {
	raw, err := json.Marshal(input)
	if err != nil {
		return ""
	}
	return program.Line(raw)
}

func (t *Tracker) recordCall(marker spec.Marker, ev adapter.ToolCallEvent, every int) (scopeBatch, bool) {
	entry := CallEntry(ev)
	changed := t.changesWork(ev)
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.state(marker)
	if ev.ID != "" {
		if slices.Contains(st.ids, ev.ID) {
			return scopeBatch{}, false
		}
		if len(st.ids) == scopeCallIDs {
			st.ids = slices.Delete(st.ids, 0, 1)
		}
		st.ids = append(st.ids, ev.ID)
	} else if entry == st.last {
		return scopeBatch{}, false
	}
	st.last = entry
	if len(st.calls) == scopeCalls {
		st.calls = slices.Delete(st.calls, 0, 1)
	}
	st.calls = append(st.calls, entry)
	st.serial++
	if changed {
		st.lastChange = st.serial
	}
	st.pending++
	if !st.seen {
		st.fallback++
		if st.fallback >= scopeFallback {
			st.fallback = 0
			st.advanceTurn(every)
		}
	}
	if !st.due {
		return scopeBatch{}, false
	}
	st.due = false
	if st.serial-st.lastChange >= uint64(len(st.calls)) {
		return scopeBatch{}, false
	}
	return scopeBatch{state: st, through: st.serial, summary: strings.Join(st.calls, "\n")}, true
}

func (t *Tracker) Usage(marker spec.Marker) {
	cfg := t.cfg.Settings()
	if t.cfg.Judge == nil || cfg.Mode == spec.ScopeOff {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.state(marker)
	st.seen = true
	st.fallback = 0
	if st.pending == 0 {
		return
	}
	st.pending = 0
	st.advanceTurn(cfg.EveryTurns)
}

func (st *scopeTurnState) advanceTurn(every int) {
	st.turns++
	if st.turns < max(every, 1) {
		return
	}
	st.turns = 0
	st.due = true
}

func (t *Tracker) judgedDrift(marker spec.Marker) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.state(marker).drifts == 0
}

func (t *Tracker) resetDrift(marker spec.Marker) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.state(marker).drifts = 0
}

func (t *Tracker) recordDrift(marker spec.Marker, mode string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.state(marker)
	st.drifts++
	if mode != spec.ScopeEnforce || st.drifts < scopeDriftLimit {
		return false
	}
	st.drifts = 0
	return true
}

func (t *Tracker) state(marker spec.Marker) *scopeTurnState {
	if t.turns == nil {
		t.turns = map[string]*scopeTurnState{}
	}
	st := t.turns[marker.ID]
	if st == nil || st.stage != marker.Stage {
		st = &scopeTurnState{stage: marker.Stage}
		t.turns[marker.ID] = st
	}
	return st
}

func CallEntry(ev adapter.ToolCallEvent) string {
	if len(ev.Input) == 0 {
		return ev.ToolName
	}
	data, err := json.Marshal(ev.Input)
	if err != nil {
		return ev.ToolName
	}
	left := scopeCallChars - utf8.RuneCountInString(ev.ToolName) - 1
	n := 0
	for n < len(data) && left > 0 {
		_, width := utf8.DecodeRune(data[n:])
		n += width
		left--
	}
	return ev.ToolName + " " + string(data[:n])
}
