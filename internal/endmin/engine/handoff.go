package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/scope"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

const (
	handoffRejectCap = 5
	HandoffRepairCap = 2

	EventOutputRejected = "output_rejected"
	EventOutputAccepted = "output_accepted"
	EventVerdict        = "verdict"
	EventTransition     = "transition"

	VerdictReasonOutcome     = "outcome route"
	NotifyCannotJudgeFmt     = "The workflow could not read the task for the classifier: %v"
	VerdictReasonUnavailable = scope.VerdictReasonUnavailable

	SyntheticBlockedBody = "Stage ended without a valid handoff."
)

var ErrHandoffBudget = errors.New(workflow.ErrHandoffBudget)

type OutputRejectedData struct {
	Stage      string   `json:"stage"`
	Violations []string `json:"violations"`
}

type OutputAcceptedData struct {
	Stage    string `json:"stage"`
	Path     string `json:"path"`
	Outcome  string `json:"outcome"`
	Markdown string `json:"markdown,omitempty"`
}

type VerdictData struct {
	Stage   string `json:"stage"`
	Verdict string `json:"verdict"`
	Reason  string `json:"reason"`
}

// TransitionData announces a gap between turns while the workflow hands one
// stage over to the next. Active flips true while the gap is open and false as
// soon as the workflow settles without starting a new turn, so a front end can
// keep its loading indicator alive across the handover.
type TransitionData struct {
	Active bool   `json:"active"`
	Label  string `json:"label,omitempty"`
}

func stageID(stage int) pipeline.StageID {
	if !workflow.ValidStage(stage) {
		return ""
	}
	return pipeline.StageID(workflow.Stages[stage].Name)
}

func stageName(stage int) string {
	if !workflow.ValidStage(stage) {
		return ""
	}
	return string(stageID(stage))
}

// transitionLabel names the stage a saved handoff moves toward, so a front end
// can say what it is waiting for while the handover runs. It falls back to the
// current stage when the transition does not open a new one.
func transitionLabel(stage int, saved workflow.State) string {
	if !workflow.ValidStage(stage) {
		return ""
	}
	switch step := workflow.PlanTransition(stage, saved.Outcome, saved.Recoveries, false); step.Kind {
	case workflow.TransitionAdvance:
		if workflow.ValidStage(step.Stage) {
			return workflow.Stages[step.Stage].Label
		}
	case workflow.TransitionRecover:
		return workflow.Stages[workflow.StageResearch].Label
	}
	return workflow.Stages[stage].Label
}

func (e *Engine) emit(kind string, data any) {
	if e.cfg.Events == nil {
		return
	}
	e.cfg.Events(kind, data)
}

// emitTransition opens a stage handover gap for the front end.
func (e *Engine) emitTransition(active bool, label string) {
	e.emit(EventTransition, TransitionData{Active: active, Label: label})
}

// endTransition closes the handover gap when no new turn will follow.
func (e *Engine) endTransition() {
	e.emitTransition(false, "")
}

func (e *Engine) run(id string) pipeline.Run {
	return pipeline.Run{Dir: e.store.RunDir(id), Graph: pipeline.MainGraph(), Files: e.files()}
}

func (e *Engine) acceptHandoff(ctx context.Context, marker ports.Marker, outcome workflow.Outcome, markdown string) (string, []pipeline.Violation, error) {
	run := e.run(marker.ID)
	output := pipeline.Output{
		Stage:    stageID(marker.Stage),
		Outcome:  pipeline.Outcome(outcome),
		Markdown: markdown,
	}
	if marker.Stage == workflow.StageExecute && outcome == workflow.OutcomeDone && e.evidenceGateEnabled() {
		schema, err := run.Schema(stageID(marker.Stage))
		if err != nil {
			return "", nil, err
		}
		if violations := schema.Validate(output); len(violations) > 0 {
			return "", violations, nil
		}
		violations, err := e.evidenceGate(ctx, marker, markdown)
		if err != nil {
			return "", nil, err
		}
		if len(violations) > 0 {
			if e.evidenceGateMode() == modelconfig.GateStrict {
				return "", violations, nil
			}
			e.emit(EventEvidence, EvidenceReportData{Stage: stageName(marker.Stage), Reasons: violationDetails(violations)})
		}
	}
	violations, path, err := run.Accept(output)
	if err == nil && len(violations) == 0 {
		e.verifyCitations(ctx, marker, markdown)
	}
	return path, violations, err
}

func (e *Engine) handoffPath(marker ports.Marker) string {
	return e.store.ArtifactPath(marker.ID, marker.Stage)
}

func (e *Engine) bumpHandoffReject(marker ports.Marker, attempt int) int {
	key := rejectKey(marker, attempt)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.handoffRejects == nil {
		e.handoffRejects = map[string]int{}
	}
	e.handoffRejects[key]++
	return e.handoffRejects[key]
}

func (e *Engine) clearHandoffRejects(marker ports.Marker, attempt int) {
	key := rejectKey(marker, attempt)
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.handoffRejects, key)
}

func rejectKey(marker ports.Marker, attempt int) string {
	return fmt.Sprintf("%s:%d:%d", marker.ID, marker.Stage, attempt)
}

func (e *Engine) rejectionText(marker ports.Marker, violations []pipeline.Violation, attempt int, outcome workflow.Outcome) string {
	schema, _ := pipeline.Lookup(stageID(marker.Stage))
	headings := slices.Clone(schema.Headings)
	for _, heading := range schema.OutcomeHeadings[pipeline.Outcome(outcome)] {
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
		attempt,
		handoffRejectCap,
	))
	return strings.Join(lines, "\n")
}

func (e *Engine) repairText(marker ports.Marker) string {
	return workflow.RepairText(marker.Stage, e.handoffPath(marker))
}

func syntheticBlocked(schema pipeline.Schema, body string) string {
	if len(schema.Headings) == 0 {
		return body
	}
	parts := make([]string, len(schema.Headings))
	for i, heading := range schema.Headings {
		parts[i] = "## " + heading + "\n" + body
	}
	return strings.Join(parts, "\n\n")
}

func (e *Engine) handoffRepairs(marker ports.Marker, attempt int) int {
	count := 0
	for _, raw := range e.host.CustomEntries(workflow.HandoffRepairType) {
		var entry struct {
			ID      *string `json:"id"`
			Stage   *int    `json:"stage"`
			Attempt *int    `json:"attempt"`
		}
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

func (e *Engine) recordRepair(marker ports.Marker, attempt int) {
	e.host.AppendEntry(workflow.HandoffRepairType, map[string]any{"id": marker.ID, "stage": marker.Stage, "attempt": attempt})
}

func (e *Engine) handoffRepairCap(marker ports.Marker) int {
	return min(HandoffRepairCap, e.stagePreset(marker).Nudges())
}

func (e *Engine) repairMissingHandoff(ctx context.Context, sess ports.Session, marker ports.Marker, saved workflow.State) {
	if repairs := e.handoffRepairs(marker, saved.Attempt); repairs < e.handoffRepairCap(marker) {
		e.recordRepair(marker, saved.Attempt)
		sess.SendUserMessage(e.repairText(marker), ports.SendOpts{})
		return
	}
	e.finalizeMissingHandoff(ctx, marker, saved)
}

func (e *Engine) finalizeMissingHandoff(ctx context.Context, marker ports.Marker, saved workflow.State) {
	// Every exit that does not dispatch the next turn closes the handover gap so
	// a front end does not keep a loading indicator alive for a dead transition.
	dispatched := false
	defer func() {
		if !dispatched {
			e.endTransition()
		}
	}()
	if e.host == nil {
		return
	}
	host := e.host
	if saved.Recoveries >= workflow.MaxRecoveries || (marker.Stage == workflow.StageResearch && saved.Recoveries > 0) {
		if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Escalated = true }); err != nil {
			host.Notify(ports.LevelWarning, fmt.Sprintf(NotifyCannotAdvanceFmt, err))
			return
		}
		host.SetStatus(workflow.StatusKey, workflow.StatusEscalated(marker.ID))
		host.Notify(ports.LevelWarning, fmt.Sprintf(workflow.NotifyHaltWithoutHandoffFmt, e.handoffPath(marker)))
		return
	}
	schema, ok := pipeline.Lookup(stageID(marker.Stage))
	if !ok {
		host.Notify(ports.LevelWarning, workflow.EndedWithoutHandoffText(marker.Stage))
		return
	}
	markdown := syntheticBlocked(schema, SyntheticBlockedBody)
	path, violations, err := e.acceptHandoff(ctx, marker, workflow.OutcomeBlocked, markdown)
	if err != nil || len(violations) > 0 {
		host.Notify(ports.LevelWarning, workflow.EndedWithoutHandoffText(marker.Stage))
		return
	}
	if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Outcome = workflow.OutcomeBlocked }); err != nil {
		host.Notify(ports.LevelWarning, fmt.Sprintf(NotifyCannotAdvanceFmt, err))
		return
	}
	e.emit(EventOutputAccepted, OutputAcceptedData{
		Stage:    stageName(marker.Stage),
		Path:     path,
		Outcome:  string(workflow.OutcomeBlocked),
		Markdown: strings.TrimSpace(markdown),
	})
	e.setHandoffReady(e.host.SessionID())
	dispatched = true
	e.host.SendUserMessage(NextAuto, ports.SendOpts{ExpandTemplates: true})
}

func handoffSchema(enum []string) json.RawMessage {
	return schema(schemaWorkflowHandoff, outcomeEnumJSON(enum), handoffOutcomeDesc(enum))
}

func outcomeEnumJSON(enum []string) json.RawMessage {
	quoted := make([]string, len(enum))
	for i, value := range enum {
		quoted[i] = jsonString(value)
	}
	return json.RawMessage("[" + strings.Join(quoted, ",") + "]")
}

func (e *Engine) judge(ctx context.Context, marker ports.Marker, saved workflow.State, o pipeline.Output) (pipeline.Verdict, string) {
	if e.cfg.Scope == nil || saved.Outcome == workflow.OutcomeBlocked {
		return pipeline.VerdictAccept, VerdictReasonOutcome
	}
	task, err := e.taskText(marker.ID)
	if err != nil {
		e.host.Notify(ports.LevelWarning, fmt.Sprintf(NotifyCannotJudgeFmt, err))
		return pipeline.VerdictAccept, VerdictReasonUnavailable
	}
	verdict, reason, err := e.cfg.Scope.Judge(ctx, task, o)
	if err != nil {
		return pipeline.VerdictAccept, VerdictReasonUnavailable
	}
	if _, err := pipeline.ParseVerdict(string(verdict)); err != nil {
		return pipeline.VerdictAccept, VerdictReasonUnavailable
	}
	return verdict, reason
}

func (e *Engine) taskText(id string) (string, error) {
	data, err := e.store.ReadFile(filepath.Join(e.store.RunDir(id), "task.md"))
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func (e *Engine) reviseStage(marker ports.Marker, reason string) error {
	if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) {
		st.Outcome = ""
		st.Attempt++
		st.Revises++
	}); err != nil {
		return err
	}
	if _, err := e.store.AppendNote(marker.ID, "overrides.md", fmt.Sprintf(workflow.ReviseNoteFmt, workflow.Stages[marker.Stage].Label, reason)); err != nil {
		return err
	}
	e.host.SendUserMessage(e.reviseText(marker, reason), ports.SendOpts{})
	return nil
}

func (e *Engine) reviseText(marker ports.Marker, reason string) string {
	parts := []string{
		fmt.Sprintf(workflow.ReviseHeadFmt, workflow.Stages[marker.Stage].Label, reason),
		e.repairText(marker),
	}
	return strings.Join(parts, "\n\n")
}

func (e *Engine) haltWorkflow(marker ports.Marker, reason string) error {
	if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) {
		st.Completed = true
		st.Escalated = false
	}); err != nil {
		return err
	}
	host := e.host
	host.SetStatus(workflow.StatusKey, workflow.StatusComplete(marker.ID))
	host.Notify(ports.LevelWarning, fmt.Sprintf(workflow.NotifyVerdictHaltFmt, reason))
	return nil
}

func (e *Engine) reopenStage(marker ports.Marker, gateErr error) error {
	saved, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Outcome = "" })
	if err != nil {
		return errors.Join(gateErr, err)
	}
	e.recordRepair(marker, saved.Attempt)
	e.host.SendUserMessage(e.repairText(marker), ports.SendOpts{})
	return gateErr
}

func (e *Engine) storeBrief(dir, markdown string) error {
	run := pipeline.Run{Dir: dir, Graph: pipeline.MainGraph(), Files: e.files()}
	violations, _, err := run.Accept(pipeline.Output{
		Stage:    pipeline.StageBrief,
		Outcome:  pipeline.OutcomeAdvance,
		Markdown: markdown,
	})
	if err != nil {
		return err
	}
	if len(violations) > 0 {
		return errors.New(violations[0].Detail)
	}
	return nil
}

func (e *Engine) jumpBrief(dir string, target int, brief *string) error {
	if brief == nil {
		return nil
	}
	if err := e.storeBrief(dir, *brief); err != nil {
		return fmt.Errorf("%w: %s", err, workflow.JumpNeedsBriefText(target))
	}
	return nil
}

func violationDetails(violations []pipeline.Violation) []string {
	out := make([]string, len(violations))
	for i, violation := range violations {
		out[i] = violation.Detail
	}
	return out
}
