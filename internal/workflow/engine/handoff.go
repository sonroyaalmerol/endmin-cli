package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/progress"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/vfs"
)

// Handoff is what a stage hands on, on its way through the checks.
type Handoff struct {
	Marker   spec.Marker
	Outcome  workflow.Outcome
	Markdown string
	// Saved is the run's state before the handoff.
	Saved workflow.State
	// Note is told to the model with a saved handoff.
	Note string
	// Data is what the hooks of one handoff tell each other.
	Data any
	// Settle changes the run's state with the handoff; nil for nothing.
	Settle func(*workflow.State)
}

type handoffParams struct {
	Markdown string `json:"markdown"`
	Outcome  string `json:"outcome"`
}

type repairRecord struct {
	ID      *string `json:"id"`
	Stage   *int    `json:"stage"`
	Attempt *int    `json:"attempt"`
}

// refusedDetailRunes is how much of a refusal the metrics keep.
const refusedDetailRunes = 160

func (e *Engine) workflowHandoff(ctx context.Context, raw json.RawMessage, onUpdate adapter.Update) (adapter.ToolResult, error) {
	var p handoffParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return adapter.ToolResult{}, err
	}
	host := e.host
	marker, ok := e.marker()
	if !ok {
		return adapter.ToolResult{}, errors.New(ErrNoStageActive)
	}
	saved, err := e.store.AssertActive(marker, host.SessionID())
	if err != nil {
		return adapter.ToolResult{}, err
	}
	outcome, ok := workflow.ParseOutcome(p.Outcome, e.stagePreset(marker).LenientArgs)
	if !ok {
		return adapter.ToolResult{}, errors.New(workflow.ErrOutcomeInvalid)
	}
	if problem := workflow.HandoffProblem(e.flow, marker.Stage, outcome); problem != "" {
		return adapter.ToolResult{}, errors.New(problem)
	}
	if problem := e.hooks.Allow(ctx, marker, saved, outcome); problem != "" {
		return adapter.ToolResult{}, errors.New(problem)
	}
	refused := func(problem string) {
		first, _, _ := strings.Cut(problem, "\n")
		e.Emit(EventOutputRejected, OutputRejectedData{Stage: e.flow.StageName(marker.Stage), Violations: []string{base.Clip(first, refusedDetailRunes)}})
	}
	h := &Handoff{Marker: marker, Outcome: outcome, Markdown: p.Markdown, Saved: saved}
	problem, err := e.hooks.Check(ctx, h, onUpdate)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	if problem != "" {
		refused(problem)
		if e.refusedBefore(ctx, marker, problem) {
			return adapter.ToolResult{}, ErrHandoffBudget
		}
		return adapter.ToolResult{Text: problem, IsError: true}, nil
	}
	violations := e.flow.Stages[marker.Stage].Schema.Validate(e.output(h))
	if len(violations) == 0 {
		if violations, err = e.hooks.Gate(ctx, h); err != nil {
			return adapter.ToolResult{}, err
		}
	}
	path := ""
	if len(violations) == 0 {
		refusal, err := e.hooks.Verify(ctx, h, onUpdate)
		if err != nil {
			return adapter.ToolResult{}, err
		}
		if refusal != "" {
			refused(refusal)
			return adapter.ToolResult{Text: refusal, IsError: true}, nil
		}
		run := e.flow.Run(e.store.RunDir(marker.ID), vfs.StoreFiles{Store: e.store})
		if violations, path, err = run.Accept(e.output(h)); err != nil {
			return adapter.ToolResult{}, err
		}
	}
	if len(violations) > 0 {
		e.Emit(EventOutputRejected, OutputRejectedData{Stage: e.flow.StageName(marker.Stage), Violations: Details(violations)})
		text := e.rejectionText(marker, violations, outcome)
		if e.refusedBefore(ctx, marker, text) {
			return adapter.ToolResult{}, ErrHandoffBudget
		}
		return adapter.ToolResult{Text: text, IsError: true}, nil
	}
	e.hooks.Stored(ctx, h)
	unverified := h.Markdown != p.Markdown
	if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) {
		st.Outcome = outcome
		st.Unverified = unverified
		delete(st.Trails, trailHandoff)
		if h.Settle != nil {
			h.Settle(st)
		}
	}); err != nil {
		return adapter.ToolResult{}, err
	}
	e.Emit(EventOutputAccepted, OutputAcceptedData{Stage: e.flow.StageName(marker.Stage), Path: path, Outcome: string(outcome), Markdown: strings.TrimSpace(h.Markdown)})
	h.Saved.Outcome = outcome
	e.EmitTransition(true, e.transitionLabel(marker.Stage, h.Saved, e.recoveryProgressed(ctx, marker, h.Saved)))
	e.hooks.Accepted(h)
	e.SetHandoffReady(host.SessionID())
	note := e.flow.Stages[marker.Stage].Schema.Over(h.Markdown)
	reply := strings.TrimSpace(note + "\n" + h.Note)
	e.mu.Lock()
	e.overNote = note
	e.mu.Unlock()
	return adapter.ToolResult{Text: strings.TrimSpace(fmt.Sprintf(ReplyHandoffSavedFmt, path, outcome) + "\n" + reply), Terminate: true}, nil
}

func (e *Engine) output(h *Handoff) spec.StageOutput {
	return spec.StageOutput{Stage: spec.StageID(e.flow.StageName(h.Marker.Stage)), Outcome: h.Outcome, Markdown: h.Markdown}
}

func (e *Engine) handoffPath(marker spec.Marker) string {
	return e.store.ArtifactPath(marker.ID, marker.Stage)
}

func (e *Engine) refusedBefore(ctx context.Context, marker spec.Marker, problem string) bool {
	tree := e.hooks.Tree(ctx, marker.ID)
	repeat := false
	if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) {
		repeat = !AddTrail(st, trailHandoff, progress.Key(progress.Normalize(problem), tree))
	}); err != nil {
		return false
	}
	return repeat
}

func (e *Engine) rejectionText(marker spec.Marker, violations []spec.Violation, outcome workflow.Outcome) string {
	schema := e.flow.Stages[marker.Stage].Schema
	headings := slices.Clone(schema.Headings)
	for _, heading := range schema.OutcomeHeadings[spec.Outcome(outcome)] {
		if !slices.Contains(headings, heading) {
			headings = append(headings, heading)
		}
	}
	lines := []string{workflow.HandoffRejectedHead}
	for _, violation := range violations {
		lines = append(lines, "- "+violation.Detail)
	}
	lines = append(lines, fmt.Sprintf(
		workflow.HandoffRejectedTailFmt,
		strings.Join(headings, ", "),
		strings.Join(schema.OutcomeEnum(), ", "),
		e.handoffPath(marker),
	))
	return strings.Join(lines, "\n")
}

func (e *Engine) repairText(marker spec.Marker) string {
	return workflow.RepairText(e.flow.Stages[marker.Stage], e.handoffPath(marker))
}

func (e *Engine) repairCount(marker spec.Marker, attempt int) int {
	count := 0
	for _, raw := range e.host.CustomEntries(workflow.HandoffRepairType) {
		var entry repairRecord
		if err := json.Unmarshal(raw, &entry); err != nil {
			continue
		}
		if entry.ID == nil || *entry.ID != marker.ID || entry.Stage == nil || *entry.Stage != marker.Stage {
			continue
		}
		if entry.Attempt == nil || *entry.Attempt != attempt {
			continue
		}
		count++
	}
	return count
}

func (e *Engine) recordRepair(marker spec.Marker, attempt int) {
	e.mu.Lock()
	e.repairFresh = false
	e.mu.Unlock()
	e.host.AppendEntry(workflow.HandoffRepairType, repairRecord{ID: &marker.ID, Stage: &marker.Stage, Attempt: &attempt})
}

func (e *Engine) repairProgressed() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.repairFresh
}

func (e *Engine) repairMissingHandoff(ctx context.Context, sess spec.Session, marker spec.Marker, saved workflow.State) {
	repairs := e.repairCount(marker, saved.Attempt)
	if limit := e.stagePreset(marker).MaxNudges; limit != nil && repairs >= *limit {
		e.haltMissingHandoff(marker, saved)
		return
	}
	if repairs == 0 || e.repairProgressed() {
		e.recordRepair(marker, saved.Attempt)
		sess.SendUserMessage(e.repairText(marker), spec.SendOpts{})
		return
	}
	e.haltMissingHandoff(marker, saved)
}

func (e *Engine) haltMissingHandoff(marker spec.Marker, saved workflow.State) {
	// A missing tool call says nothing about the task's outcome. Only the
	// handoff tool can supply evidence and authorize a transition.
	defer e.endTransition()
	changed := false
	_, err := e.store.UpdateState(marker.ID, func(st *workflow.State) {
		if st.SessionID == saved.SessionID && st.Attempt == saved.Attempt && st.Stage == marker.Stage &&
			st.Outcome == "" && !st.Completed && !st.Cancelled && !st.Escalated {
			st.Escalated = true
			changed = true
		}
	})
	if err != nil {
		e.host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyCannotAdvanceFmt, err))
	} else if changed {
		e.host.SetStatus(workflow.StatusKey, workflow.StatusEscalated(marker.ID))
		e.host.Notify(spec.LevelWarning, fmt.Sprintf(workflow.NotifyHaltWithoutHandoffFmt, e.handoffPath(marker)))
	}
}

// ReviseStage sends a stage back to work for reason.
func (e *Engine) ReviseStage(marker spec.Marker, reason string) error {
	saved, err := e.store.UpdateState(marker.ID, func(st *workflow.State) {
		st.Outcome = ""
		st.Attempt++
		st.Revises++
	})
	if err != nil {
		return err
	}
	if err := e.appendOverride(marker.ID, fmt.Sprintf(workflow.ReviseLabelFmt, e.flow.Stages[marker.Stage].Label), saved.Attempt, reason); err != nil {
		return err
	}
	e.host.SendUserMessage(e.reviseText(marker, reason), spec.SendOpts{})
	return nil
}

func (e *Engine) reviseText(marker spec.Marker, reason string) string {
	parts := []string{
		fmt.Sprintf(workflow.ReviseHeadFmt, e.flow.Stages[marker.Stage].Label, reason),
		e.repairText(marker),
	}
	return strings.Join(parts, "\n\n")
}

func (e *Engine) reopenStage(marker spec.Marker, gateErr error) error {
	saved, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Outcome = "" })
	if err != nil {
		return errors.Join(gateErr, err)
	}
	e.recordRepair(marker, saved.Attempt)
	e.host.SendUserMessage(e.repairText(marker), spec.SendOpts{})
	return gateErr
}

// Details are what the violations say.
func Details(violations []spec.Violation) []string {
	out := make([]string, len(violations))
	for i, violation := range violations {
		out[i] = violation.Detail
	}
	return out
}
