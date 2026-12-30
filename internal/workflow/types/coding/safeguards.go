package coding

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/working"
)

// safeguards are what the workflow adds to the stage engine because its work
// is code: Git, the implementation worker, the reviews and the fast path.
type safeguards struct {
	engine.Plain
	e *Engine
}

func (s safeguards) CanStart(ctx context.Context, stage int) error {
	if stage == workflow.StageExecute && !s.e.inGit(ctx, s.e.host.Cwd()) {
		return errors.New(ErrNoGitHead)
	}
	return nil
}

func (s safeguards) Opening(ctx context.Context, marker spec.Marker) {
	if marker.Stage != workflow.StageExecute {
		return
	}
	// What the run changes is told from this. A failure leaves no note,
	// so the implementer's first pass tries again.
	if err := s.e.beginRun(ctx, marker.ID); err != nil {
		s.e.host.Notify(spec.LevelWarning, strings.TrimSpace(fmt.Sprintf(baselineFailedFmt, err)))
	}
}

func (s safeguards) Advice(marker spec.Marker) []string {
	advice := s.e.frontendAdvice(marker)
	if marker.Stage == workflow.StageExecute {
		if note := s.e.executeProgress(marker.ID); note != "" {
			advice = append(advice, note)
		}
	}
	return advice
}

func (s safeguards) WorkingInput(ctx context.Context, id string) working.Input {
	return working.Input{CheckSummary: func(data []byte) []string {
		return s.e.evidence.WorkingChecks(ctx, id, data)
	}}
}

func (s safeguards) Tree(ctx context.Context, id string) string { return s.e.treeKey(ctx, id, nil) }

func (s safeguards) Allow(ctx context.Context, marker spec.Marker, saved workflow.State, outcome workflow.Outcome) string {
	e := s.e
	if marker.Stage == workflow.StageExecute && outcome != workflow.OutcomeBlocked && !e.implemented(ctx, marker) {
		return workflow.ErrExecuteNeedsImplement
	}
	return workflow.FastProblem(marker.Stage, outcome, saved, e.fast.ReturnLabel(saved))
}

// implemented says the implementation worker ran, or that the run changed no
// project file and so had nothing for it to do.
func (e *Engine) implemented(ctx context.Context, marker spec.Marker) bool {
	if e.store.HasWorkerReceipt(e.host, marker.ID, string(spec.Implementer.Spec().Stage)) {
		return true
	}
	if e.baseline(marker.ID) == nil {
		return false
	}
	changed, err := e.runFiles(ctx, marker.ID)
	return err == nil && len(changed) == 0
}

// openReview is what a handoff leaves of the review of the last pass.
type openReview struct {
	// prior are findings the handoff answers, and incomplete is why the pass
	// has no verdict.
	prior, incomplete string
}

func (s safeguards) Check(ctx context.Context, h *engine.Handoff, update adapter.Update) (string, error) {
	e, marker := s.e, h.Marker
	if marker.Stage == workflow.StageExecute && h.Outcome == workflow.OutcomeDone {
		retried, err := e.retryMissedReview(ctx, marker.ID, update)
		if err != nil {
			return "", err
		}
		if retried {
			if h.Saved, err = e.store.ReadState(marker.ID); err != nil {
				return "", err
			}
		}
		if h.Saved.PassReviewPending != "" {
			open, refusal := settleReview(h.Saved, h.Markdown)
			if refusal != "" {
				return refusal, nil
			}
			h.Data = open
			h.Settle = func(st *workflow.State) { st.PassReviewPending = "" }
		}
	}
	if problem := e.unfinishedRecovery(ctx, marker, h.Saved, h.Outcome); problem != "" {
		return problem, nil
	}
	if problem := blockedWithCommits(marker, h.Outcome, h.Markdown); problem != "" {
		return problem, nil
	}
	if problem := e.unexplained(marker, h.Outcome, h.Markdown); problem != "" {
		return problem, nil
	}
	problem, note := e.commitProblem(ctx, marker, h.Outcome, h.Markdown)
	h.Note = note
	return problem, nil
}

// settleReview is what a handoff leaves of a pending pass review, or why it
// cannot end the stage.
func settleReview(saved workflow.State, markdown string) (openReview, string) {
	pending := saved.PassReviewPending
	findings, changes := pendingFindings(pending)
	switch {
	case !changes:
		if !implementExhausted(saved) {
			return openReview{}, pending
		}
		return openReview{incomplete: pendingReason(pending)}, ""
	case !hasDeviations(markdown):
		if implementExhausted(saved) {
			return openReview{}, fmt.Sprintf(passReviewExhaustedFmt, findings)
		}
		return openReview{}, pending
	}
	open := openReview{prior: findings}
	if strings.HasPrefix(pending, PassReviewWaiting) {
		open.incomplete = pendingReason(pending)
	}
	return open, ""
}

func (s safeguards) Gate(ctx context.Context, h *engine.Handoff) ([]spec.Violation, error) {
	e, marker := s.e, h.Marker
	if marker.Stage == workflow.StageExecute && h.Outcome == workflow.OutcomeDone && e.evidenceGateEnabled() {
		violations, err := e.evidenceGate(ctx, marker, h.Markdown)
		if err != nil {
			return nil, err
		}
		violations = append(violations, e.rulesGate(ctx, marker, h.Markdown)...)
		if len(violations) > 0 {
			if e.evidenceGateMode() == spec.GateStrict {
				return violations, nil
			}
			e.Emit(EventEvidence, EvidenceReportData{Stage: stageName(marker.Stage), Reasons: engine.Details(violations)})
		}
	}
	return e.frontendGate(marker, h.Outcome, h.Markdown), nil
}

func (s safeguards) Verify(ctx context.Context, h *engine.Handoff, update adapter.Update) (string, error) {
	open, _ := h.Data.(openReview)
	refusal, markdown, err := s.e.verifyHandoff(ctx, h.Marker, h.Outcome, h.Markdown, open.prior, open.incomplete, update)
	if err == nil && refusal == "" {
		h.Markdown = markdown
	}
	return refusal, err
}

func (s safeguards) Stored(ctx context.Context, h *engine.Handoff) {
	s.e.verifyCitations(ctx, h.Marker, h.Markdown)
}

func (s safeguards) Accepted(h *engine.Handoff) {
	s.e.recordMemoryObservation(h.Marker, h.Outcome, h.Markdown)
	s.e.fast.Complete(h.Marker, h.Saved, h.Outcome)
}

func (s safeguards) Sending(id string) { s.e.fast.MarkSent(id) }

func (s safeguards) Escalates(stage int, saved workflow.State) bool {
	return stage == workflow.StageExecute && saved.NoImplementer
}

func (s safeguards) EscalatedText(saved workflow.State, handoff string) string {
	if !saved.NoImplementer {
		return ""
	}
	return fmt.Sprintf(NotifyNoImplementerFmt, handoff)
}

func (s safeguards) Carry(ctx context.Context, marker spec.Marker, saved workflow.State, step workflow.Transition, markdown string, carry *workflow.State) error {
	e := s.e
	switch step.Kind {
	case workflow.TransitionJump:
		carry.NoFast = saved.NoFast || saved.FastTripped
	case workflow.TransitionRecover:
		carry.NoFast = saved.NoFast || (saved.Fast && saved.FastTripped)
	case workflow.TransitionAdvance:
		if marker.Stage != workflow.StageResearch || saved.Outcome != workflow.OutcomeFast || step.Stage != workflow.StageExecute {
			return nil
		}
		if err := e.store.WriteFile(e.store.ArtifactPath(marker.ID, workflow.StagePlan), []byte(strings.TrimSpace(markdown)+"\n"), 0o600); err != nil {
			return err
		}
		carry.Fast = true
		if tuned, samples := e.fast.TunedConfig(); samples > 0 {
			carry.FastYellowTokens = int64(tuned.YellowTokens)
			carry.FastRedTokens = int64(tuned.RedTokens)
			carry.FastYellowTurns = tuned.YellowTurns
			carry.FastRedTurns = tuned.RedTurns
			carry.FastTuneSamples = samples
		}
		e.fast.CaptureBaseline(ctx, marker.ID)
	}
	return nil
}

func (s safeguards) Leaving(ctx context.Context, marker spec.Marker, target int, brief string) string {
	if marker.Stage != workflow.StageExecute {
		return ""
	}
	if saved, err := s.e.store.ReadState(marker.ID); err == nil && saved.Fast {
		s.e.fast.WriteStopReport(ctx, marker, saved, target, brief, true)
		return ""
	}
	if target >= marker.Stage {
		return ""
	}
	return s.e.executeRecord(ctx, marker.ID)
}

func (s safeguards) RecoveryRecord(ctx context.Context, id string, saved workflow.State) string {
	return s.e.recoverySummary(ctx, id, saved)
}

func (s safeguards) Restore(ctx context.Context, id string, saved workflow.State) (workflow.State, error) {
	if saved.Stage != workflow.StageExecute {
		return saved, nil
	}
	return s.e.reconcileWorker(ctx, id, saved)
}

func (s safeguards) Returned(id string, changed []string) error {
	return s.e.keeper().AddTouched(id, changed)
}

func (s safeguards) Finishing(ctx context.Context, marker spec.Marker, saved workflow.State, markdown string) {
	if marker.Stage == workflow.StageExecute && saved.Outcome == workflow.OutcomeDone && (!saved.Unverified || s.e.commitUnverified(ctx, markdown)) {
		s.e.commitRun(ctx, marker)
	}
}

func (s safeguards) Finished(done *adapter.Finished) {
	done.Value = remainingValue(done.Report)
	done.Checks = s.e.evidence.LatestChecks(done.RunID)
}

func (s safeguards) Reset() {
	s.e.discover.ClearAwaiting()
	s.e.discover.ClearSkipped()
	s.e.impl.ClearSkipped()
	s.e.scope.Reset()
}
