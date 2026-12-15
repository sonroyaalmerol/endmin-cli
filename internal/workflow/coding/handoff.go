package coding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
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
	VerdictReasonUnavailable = llm.ScopeVerdictReasonUnavailable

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

func stageID(stage int) spec.StageID {
	if !workflow.ValidStage(stage) {
		return ""
	}
	return spec.StageID(workflow.Stages[stage].Name)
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

func (e *Engine) run(id string) spec.StageRun {
	return spec.StageRun{Dir: e.store.RunDir(id), Graph: spec.MainStageGraph(), Files: e.files()}
}

func (e *Engine) acceptHandoff(ctx context.Context, marker spec.Marker, outcome workflow.Outcome, markdown string) (string, []spec.Violation, error) {
	run := e.run(marker.ID)
	output := spec.StageOutput{
		Stage:    stageID(marker.Stage),
		Outcome:  spec.Outcome(outcome),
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
			if e.evidenceGateMode() == spec.GateStrict {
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

func (e *Engine) handoffPath(marker spec.Marker) string {
	return e.store.ArtifactPath(marker.ID, marker.Stage)
}

func (e *Engine) bumpHandoffReject(marker spec.Marker, attempt int) int {
	key := rejectKey(marker, attempt)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.handoffRejects == nil {
		e.handoffRejects = map[string]int{}
	}
	e.handoffRejects[key]++
	return e.handoffRejects[key]
}

func (e *Engine) clearHandoffRejects(marker spec.Marker, attempt int) {
	key := rejectKey(marker, attempt)
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.handoffRejects, key)
}

func rejectKey(marker spec.Marker, attempt int) string {
	return fmt.Sprintf("%s:%d:%d", marker.ID, marker.Stage, attempt)
}

func (e *Engine) rejectionText(marker spec.Marker, violations []spec.Violation, attempt int, outcome workflow.Outcome) string {
	schema, _ := spec.LookupSchema(stageID(marker.Stage))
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
		attempt,
		handoffRejectCap,
	))
	return strings.Join(lines, "\n")
}

func (e *Engine) repairText(marker spec.Marker) string {
	return workflow.RepairText(marker.Stage, e.handoffPath(marker))
}

func syntheticBlocked(schema spec.Schema, body string) string {
	if len(schema.Headings) == 0 {
		return body
	}
	parts := make([]string, len(schema.Headings))
	for i, heading := range schema.Headings {
		parts[i] = "## " + heading + "\n" + body
	}
	return strings.Join(parts, "\n\n")
}

func (e *Engine) handoffRepairs(marker spec.Marker, attempt int) int {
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

func (e *Engine) recordRepair(marker spec.Marker, attempt int) {
	e.host.AppendEntry(workflow.HandoffRepairType, map[string]any{"id": marker.ID, "stage": marker.Stage, "attempt": attempt})
}

func (e *Engine) handoffRepairCap(marker spec.Marker) int {
	return min(HandoffRepairCap, e.stagePreset(marker).Nudges())
}

func (e *Engine) repairMissingHandoff(ctx context.Context, sess spec.Session, marker spec.Marker, saved workflow.State) {
	if repairs := e.handoffRepairs(marker, saved.Attempt); repairs < e.handoffRepairCap(marker) {
		e.recordRepair(marker, saved.Attempt)
		sess.SendUserMessage(e.repairText(marker), spec.SendOpts{})
		return
	}
	e.finalizeMissingHandoff(ctx, marker, saved)
}

func (e *Engine) finalizeMissingHandoff(ctx context.Context, marker spec.Marker, saved workflow.State) {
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
			host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyCannotAdvanceFmt, err))
			return
		}
		host.SetStatus(workflow.StatusKey, workflow.StatusEscalated(marker.ID))
		host.Notify(spec.LevelWarning, fmt.Sprintf(workflow.NotifyHaltWithoutHandoffFmt, e.handoffPath(marker)))
		return
	}
	schema, ok := spec.LookupSchema(stageID(marker.Stage))
	if !ok {
		host.Notify(spec.LevelWarning, workflow.EndedWithoutHandoffText(marker.Stage))
		return
	}
	markdown := syntheticBlocked(schema, SyntheticBlockedBody)
	path, violations, err := e.acceptHandoff(ctx, marker, workflow.OutcomeBlocked, markdown)
	if err != nil || len(violations) > 0 {
		host.Notify(spec.LevelWarning, workflow.EndedWithoutHandoffText(marker.Stage))
		return
	}
	if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Outcome = workflow.OutcomeBlocked }); err != nil {
		host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyCannotAdvanceFmt, err))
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
	e.host.SendUserMessage(NextAuto, spec.SendOpts{ExpandTemplates: true})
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

func (e *Engine) judge(ctx context.Context, marker spec.Marker, saved workflow.State, o spec.StageOutput) (spec.Verdict, string) {
	if e.cfg.Scope == nil || saved.Outcome == workflow.OutcomeBlocked {
		return spec.VerdictAccept, VerdictReasonOutcome
	}
	task, err := e.taskText(marker.ID)
	if err != nil {
		e.host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyCannotJudgeFmt, err))
		return spec.VerdictAccept, VerdictReasonUnavailable
	}
	verdict, reason, err := e.cfg.Scope.Judge(ctx, task, o)
	if err != nil {
		return spec.VerdictAccept, VerdictReasonUnavailable
	}
	if _, err := spec.ParseVerdict(string(verdict)); err != nil {
		return spec.VerdictAccept, VerdictReasonUnavailable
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

func (e *Engine) reviseStage(marker spec.Marker, reason string) error {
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
	e.host.SendUserMessage(e.reviseText(marker, reason), spec.SendOpts{})
	return nil
}

func (e *Engine) reviseText(marker spec.Marker, reason string) string {
	parts := []string{
		fmt.Sprintf(workflow.ReviseHeadFmt, workflow.Stages[marker.Stage].Label, reason),
		e.repairText(marker),
	}
	return strings.Join(parts, "\n\n")
}

func (e *Engine) haltWorkflow(marker spec.Marker, reason string) error {
	if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) {
		st.Completed = true
		st.Escalated = false
	}); err != nil {
		return err
	}
	host := e.host
	host.SetStatus(workflow.StatusKey, workflow.StatusComplete(marker.ID))
	host.Notify(spec.LevelWarning, fmt.Sprintf(workflow.NotifyVerdictHaltFmt, reason))
	return nil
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

func (e *Engine) storeBrief(dir, markdown string) error {
	run := spec.StageRun{Dir: dir, Graph: spec.MainStageGraph(), Files: e.files()}
	violations, _, err := run.Accept(spec.StageOutput{
		Stage:    spec.StageBrief,
		Outcome:  spec.OutcomeAdvance,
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

func violationDetails(violations []spec.Violation) []string {
	out := make([]string, len(violations))
	for i, violation := range violations {
		out[i] = violation.Detail
	}
	return out
}

const (
	agyRepairs       = 2
	agyOutcomePrefix = "OUTCOME:"
)

func AgyContract(schema spec.Schema) string {
	headings := "no headings are required"
	if len(schema.Headings) > 0 {
		headings = "`## " + strings.Join(schema.Headings, "`, `## ") + "`"
	}
	return fmt.Sprintf(
		AgyContractFmt,
		schema.Name,
		headings,
		strings.Join(schema.OutcomeEnum(), ", "),
	)
}

func ParseAgyHandoff(text string, stage spec.StageID, schema spec.Schema) (spec.StageOutput, []spec.Violation) {
	lines := strings.Split(strings.TrimRight(text, "\r\n"), "\n")
	outcome := spec.Outcome("")
	end := len(lines)
	for index, line := range slices.Backward(lines) {
		line := strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if rest, ok := strings.CutPrefix(line, agyOutcomePrefix); ok {
			outcome = spec.Outcome(strings.ToLower(strings.TrimSpace(rest)))
			end = index
		}
		break
	}
	output := spec.StageOutput{Stage: stage, Outcome: outcome, Markdown: strings.TrimSpace(strings.Join(lines[:end], "\n"))}
	return output, schema.Validate(output)
}

func HandoffViolationText(violations []spec.Violation) string {
	lines := make([]string, 0, len(violations))
	for _, violation := range violations {
		lines = append(lines, "- "+violation.Detail)
	}
	return strings.Join(lines, "\n")
}

// RunAgyHandoff runs an agy process on prompt, which passes gate first: the
// process reads its model's input from its arguments.
func RunAgyHandoff(ctx context.Context, runner Runner, gate *modelio.Gate, args func(prompt string) []string, prompt string, stage spec.StageID, schema spec.Schema, opts RunOpts, onLine func(string)) (spec.StageOutput, Result, error) {
	prompt = gate.ToModel(ctx, modelio.Input{Source: "the task for a worker", Text: prompt})
	var violations []spec.Violation
	for attempt := 0; ; attempt++ {
		col := &agyCollector{}
		streamed := func(line string) {
			col.line(line)
			if onLine != nil {
				onLine(line)
			}
		}
		text := prompt + "\n\n" + AgyContract(schema)
		if len(violations) > 0 {
			text += AgyRepairFmt + HandoffViolationText(violations)
		}
		result, err := runner.Run(ctx, "agy", args(text), opts, streamed)
		if err != nil {
			return spec.StageOutput{}, result, err
		}
		if result.Killed || result.Code != 0 {
			return spec.StageOutput{}, result, nil
		}
		col.fromStdout(result.Stdout)
		response, ok := col.final["response"].(string)
		if col.malformed || col.final["status"] != "SUCCESS" || !ok || strings.TrimSpace(response) == "" {
			diagnostic := str(col.final["short_error"])
			if diagnostic == "" {
				diagnostic = result.Stderr
			}
			if diagnostic == "" {
				diagnostic = ErrAgyNoResult
			}
			result.Code = 1
			result.Stderr = diagnostic
			return spec.StageOutput{}, result, nil
		}
		output, found := ParseAgyHandoff(response, stage, schema)
		if len(found) == 0 {
			return output, result, nil
		}
		if attempt >= agyRepairs {
			return spec.StageOutput{}, result, fmt.Errorf("%w: %s", spec.ErrInvalidOutput, HandoffViolationText(found))
		}
		violations = found
		result.Stdout = ""
	}
}

func WriteWorkerArtifact(store workflow.Store, output, name, content string) (string, error) {
	path := filepath.Join(output, name+".md")
	err := store.CreateExclusive(path, []byte(content), 0o600)
	if err != nil {
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		path = filepath.Join(output, name+"-"+randomID()+".md")
		if err := store.CreateExclusive(path, []byte(content), 0o600); err != nil {
			return "", err
		}
	}
	return path, nil
}
