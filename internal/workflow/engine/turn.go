package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/progress"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/working"
)

const (
	trailRecover = "recover"
	trailHandoff = "handoff"
)

// OnInput steers the run under way. A message with no run under way is the
// stage session's to answer: starting runs is home's.
func (e *Engine) OnInput(_ context.Context, ev adapter.InputEvent) adapter.InputResult {
	if marker, live := e.syncSession(); live {
		if res, ok := e.beginOnInput(marker, ev); ok {
			return res
		}
		e.resumeOnInput(marker, ev)
	}
	return adapter.InputResult{}
}

// OnAgentSettled moves the run on once the turn of its stage is over.
func (e *Engine) OnAgentSettled(ctx context.Context, ev adapter.SettledEvent) {
	host := e.host
	marker, ok := workflow.StageMarker(host)
	if !ok {
		return
	}
	session := host.SessionID()
	if e.TakeHandoffReady(session) {
		if ev.Aborted {
			e.endTransition()
			host.Notify(spec.LevelWarning, workflow.NotifyTurnInterrupted)
			return
		}
		e.hooks.Sending(marker.ID)
		host.SendUserMessage(NextAuto, spec.SendOpts{ExpandTemplates: true})
		return
	}
	if ev.Aborted {
		return
	}
	saved, err := e.store.AssertActive(marker, session)
	if err != nil {
		return
	}
	if saved.Waiting != "" {
		// The turn ended with a call; the run carries on once it ended.
		e.endTransition()
		return
	}
	if saved.Outcome != "" {
		e.advanceSaved(ctx, marker, saved)
		return
	}
	if saved.Escalated || ctx.Err() != nil {
		e.endTransition()
		return
	}
	switch host.LastAssistantStop() {
	case StopReasonError:
		e.endTransition()
		host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyModelStoppedFmt, e.flow.Stages()[marker.Stage].Label))
		return
	case StopReasonAborted:
		return
	}
	if saved.FastTripped && saved.Jump != nil {
		if saved.FastSent {
			return
		}
		if !e.flow.Valid(*saved.Jump) {
			e.endTransition()
			return
		}
		e.EmitTransition(true, e.flow.Stages()[*saved.Jump].Label)
		host.SendUserMessage(NextAuto, spec.SendOpts{ExpandTemplates: true})
		return
	}
	e.EmitTransition(true, e.flow.Stages()[marker.Stage].Label)
	e.repairMissingHandoff(ctx, host, marker, saved)
}

// advanceSaved moves on from a stage whose outcome is saved but whose
// transition never ran, as after an interrupted turn or an escalation: the
// operator's next turn is what resumes it. A pause holds until that turn
// lifts it.
func (e *Engine) advanceSaved(ctx context.Context, marker spec.Marker, saved workflow.State) {
	if saved.Paused {
		return
	}
	next := NextAuto
	if saved.Escalated {
		next = NextOperator
	}
	e.EmitTransition(true, e.transitionLabel(marker.Stage, saved, e.recoveryProgressed(ctx, marker, saved)))
	e.host.SendUserMessage(next, spec.SendOpts{ExpandTemplates: true})
}

// beginOnInput starts a stage that waited for a model once there is one: the
// message is kept as guidance, which the kickoff carries, so it starts the
// stage rather than reaching a session that has no task yet.
func (e *Engine) beginOnInput(marker spec.Marker, ev adapter.InputEvent) (adapter.InputResult, bool) {
	text := strings.TrimSpace(ev.Text)
	if !operatorText(ev, text) || len(e.host.CustomEntries(workflow.StageStartedType)) > 0 || e.host.Current() == nil {
		return adapter.InputResult{}, false
	}
	saved, err := e.store.ReadState(marker.ID)
	if err == nil {
		err = e.appendOverride(marker.ID, e.flow.Stages()[marker.Stage].Label, saved.Attempt, text)
	}
	if err != nil {
		e.host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyCannotResumeFmt, err))
		return adapter.InputResult{}, false
	}
	if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) {
		if st.Outcome == "" {
			st.Escalated = false
		}
	}); err != nil {
		e.host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyCannotResumeFmt, err))
		return adapter.InputResult{Action: adapter.InputHandled}, true
	}
	return adapter.InputResult{Action: adapter.InputHandled, SendAfter: &spec.SendSpec{Text: BeginStage, Opts: spec.SendOpts{ExpandTemplates: true}}}, true
}

func operatorText(ev adapter.InputEvent, text string) bool {
	return ev.Source != SourceExtension && text != "" && !strings.HasPrefix(text, "/")
}

// resumeOnInput lifts an escalation, or a pause that took hold, when the
// operator writes to a stopped stage; a pause still waiting for its stage to
// end stays. The message is kept as guidance for every later stage, since
// the run goes on in fresh sessions that would not see it.
func (e *Engine) resumeOnInput(marker spec.Marker, ev adapter.InputEvent) {
	text := strings.TrimSpace(ev.Text)
	if !operatorText(ev, text) {
		return
	}
	saved, err := e.store.ReadState(marker.ID)
	if err != nil || !(saved.Escalated || (saved.Paused && saved.Outcome != "")) {
		return
	}
	if err := e.appendOverride(marker.ID, e.flow.Stages()[marker.Stage].Label, saved.Attempt, text); err != nil {
		e.host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyCannotResumeFmt, err))
		return
	}
	if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) {
		st.Paused = false
		if st.Outcome == "" {
			st.Escalated = false
		}
	}); err != nil {
		e.host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyCannotResumeFmt, err))
	}
}

func (e *Engine) appendOverride(id, label string, attempt int, text string) error {
	note := working.Correction{At: time.Now(), Label: label, Attempt: attempt, Text: text}.Note()
	_, err := e.store.AppendNote(id, workflow.OverridesNote, note)
	return err
}

// NoteToolCall takes a call for progress when the stage had none like it, so
// that a stage which still works is asked for its handoff once more.
func (e *Engine) NoteToolCall(ev adapter.ToolCallEvent) {
	raw, err := json.Marshal(ev.Input)
	if err != nil {
		raw = []byte(fmt.Sprintf("%v", ev.Input))
	}
	key := progress.Key(ev.ToolName, string(raw))
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.seenCalls == nil {
		e.seenCalls = map[string]struct{}{}
	}
	if _, ok := e.seenCalls[key]; !ok {
		e.seenCalls[key] = struct{}{}
		e.repairFresh = true
	}
}

func recoverTrails(trails map[string]progress.Trail) map[string]progress.Trail {
	if len(trails[trailRecover]) == 0 {
		return nil
	}
	return map[string]progress.Trail{trailRecover: slices.Clone(trails[trailRecover])}
}

func (e *Engine) recoveryProgressed(ctx context.Context, marker spec.Marker, saved workflow.State) bool {
	if saved.Outcome != workflow.OutcomeBlocked {
		return true
	}
	return !slices.Contains(saved.Trails[trailRecover], e.hooks.Tree(ctx, marker.ID))
}

// AddTrail puts key on a trail of the run; false when it was there.
func AddTrail(s *workflow.State, name, key string) bool {
	if s.Trails == nil {
		s.Trails = map[string]progress.Trail{}
	}
	trail := s.Trails[name]
	fresh := trail.Add(key)
	s.Trails[name] = trail
	return fresh
}

// EmitTransition opens a stage handover gap for the front end.
func (e *Engine) EmitTransition(active bool, label string) {
	e.Emit(EventTransition, TransitionData{Active: active, Label: label})
}

// endTransition closes the handover gap when no new turn will follow.
func (e *Engine) endTransition() {
	e.EmitTransition(false, "")
}

// TakeHandoffReady says whether the session has a saved handoff to act on, once.
func (e *Engine) TakeHandoffReady(sessionID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.handoffReady != sessionID {
		return false
	}
	e.handoffReady = ""
	return true
}

// SetHandoffReady also drops the steering queued for the stage: each would
// start a turn after the handoff, and the agent answers it by handing off again.
func (e *Engine) SetHandoffReady(sessionID string) {
	e.mu.Lock()
	e.handoffReady = sessionID
	e.mu.Unlock()
	e.host.DropSteering()
}
