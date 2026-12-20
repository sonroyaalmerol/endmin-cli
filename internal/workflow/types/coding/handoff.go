package coding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/classifier"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/execrun"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/frontend"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/design"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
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
	VerdictReasonUnavailable = classifier.ScopeVerdictReasonUnavailable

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
	switch step := runTransition(stage, saved, false); step.Kind {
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
	violations, err := e.gateHandoff(ctx, marker, outcome, markdown)
	if err != nil || len(violations) > 0 {
		return "", violations, err
	}
	return e.saveHandoff(ctx, marker, outcome, markdown)
}

// gateHandoff is what keeps a handoff from being saved that a check without a
// model can find.
func (e *Engine) gateHandoff(ctx context.Context, marker spec.Marker, outcome workflow.Outcome, markdown string) ([]spec.Violation, error) {
	output := spec.StageOutput{
		Stage:    stageID(marker.Stage),
		Outcome:  spec.Outcome(outcome),
		Markdown: markdown,
	}
	run := e.run(marker.ID)
	schema, err := run.Schema(stageID(marker.Stage))
	if err != nil {
		return nil, err
	}
	if violations := schema.Validate(output); len(violations) > 0 {
		return violations, nil
	}
	if marker.Stage == workflow.StageExecute && outcome == workflow.OutcomeDone && e.evidenceGateEnabled() {
		violations, err := e.evidenceGate(ctx, marker, markdown)
		if err != nil {
			return nil, err
		}
		violations = append(violations, e.rulesGate(ctx, marker, markdown)...)
		if len(violations) > 0 {
			if e.evidenceGateMode() == spec.GateStrict {
				return violations, nil
			}
			e.emit(EventEvidence, EvidenceReportData{Stage: stageName(marker.Stage), Reasons: violationDetails(violations)})
		}
	}
	return e.frontendGate(marker, outcome, markdown), nil
}

func (e *Engine) saveHandoff(ctx context.Context, marker spec.Marker, outcome workflow.Outcome, markdown string) (string, []spec.Violation, error) {
	run := e.run(marker.ID)
	violations, path, err := run.Accept(spec.StageOutput{
		Stage:    stageID(marker.Stage),
		Outcome:  spec.Outcome(outcome),
		Markdown: markdown,
	})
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

func HandoffSchema(stage int) (json.RawMessage, bool) {
	s, ok := spec.LookupSchema(stageID(stage))
	if !ok {
		return nil, false
	}
	return handoffSchema(s.OutcomeEnum()), true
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
	if _, err := e.store.AppendNote(marker.ID, workflow.OverridesNote, fmt.Sprintf(workflow.ReviseNoteFmt, workflow.Stages[marker.Stage].Label, reason)); err != nil {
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
	e.finish(marker.ID, adapter.OutcomeBlocked)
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

func randomID() string {
	const hex = "0123456789abcdef"
	var b [36]byte
	for i := range b {
		b[i] = hex[rand.IntN(16)]
	}
	b[14] = '4'
	b[19] = hex[8+rand.IntN(4)]
	for _, i := range []int{8, 13, 18, 23} {
		b[i] = '-'
	}
	return string(b[:])
}

const (
	handoverTask   = 1500
	handoverReport = 3000
)

func (e *Engine) Handover(context.Context) string {
	marker, ok := workflow.StageMarker(e.host)
	if !ok {
		return ""
	}
	state, err := e.store.ReadState(marker.ID)
	if err != nil {
		return ""
	}
	run := e.store.RunDir(marker.ID)
	var b base.TextBuffer
	b.Addf("Coding run %s, in %s. ", marker.ID, run)
	switch {
	case state.Completed && !state.Cancelled:
		b.Add("It was finished.\n")
	case state.Cancelled:
		b.Add("It was stopped.\n")
	default:
		b.Addf("It was stopped in its %s stage when the user moved on; its files keep what it did.\n", workflow.StageName(state.Stage))
	}
	if task, err := e.store.ReadFile(run + "/task.md"); err == nil {
		b.Addf("Task:\n%s\n", base.Clip(strings.TrimSpace(string(task)), handoverTask))
	}
	for stage := workflow.StageExecute; stage >= workflow.StageResearch; stage-- {
		report, err := e.store.ReadFile(e.store.ArtifactPath(marker.ID, stage))
		if err != nil {
			continue
		}
		b.Addf("What its %s stage handed on (%s):\n%s\n", workflow.StageName(stage), e.store.ArtifactPath(marker.ID, stage), base.Clip(strings.TrimSpace(string(report)), handoverReport))
		break
	}
	return strings.TrimSpace(b.String())
}

const TaskName = "coding_task"

const (
	lentPurpose      = " Small changes to the project's own files that the work needs, such as its Dockerfile or manifests, are made from here too; features are coding work."
	lentInstructions = "Make the whole change of the task above in the project, then run the checks it names."
	lentDescription  = "Hand a change of the project's own files to a coding worker: its Dockerfile, manifests or chart in the repository, configuration, or a fix in its code. It edits the working tree, runs the checks you name, and reports Changes and Checks; /undo takes it back."
)

var lentSchema = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["task"],"properties":{"task":{"type":"string","description":"The whole change: what, where, why, and how to check it. The worker sees nothing else."}}}`)

var lentPrompt = prompt.New("coding/lend", "## Changes to the project's code\n\n"+
	"When the work needs a change in the project's own files, such as its Dockerfile, its manifests or Helm chart in the repository, its configuration or a fix in its code, hand it to {{tool \"coding_task\"}} instead of editing the files yourself. "+
	"A coding worker makes the change by the rules of the coding workflow and runs the checks you name; /undo takes it back. Give it the whole change and how to check it. "+
	"For a feature or a larger change, call the coding workflow with {{tool \"workflow_start\"}} instead.")

const wholeCodingRefusal = "This reads like a feature or a larger change, which is the coding workflow's whole process: call it with workflow_start, and you carry on with its report and the files it changed. " +
	"If it is one small change after all, call coding_task again with single set to true."

var (
	taskSteps = regexp.MustCompile(`(?m)^\s*(\d+[.)]|[-*])\s+\S`)
	taskFiles = regexp.MustCompile(`[\w./-]+\.(go|py|ts|tsx|js|jsx|rs|java|kt|rb|php|cs|c|h|cpp|swift|md|ya?ml|json|toml|sql|sh)\b`)
	taskNew   = regexp.MustCompile(`(?i)\b(new|add an?|create an?|build an?)\s+(\w+\s+)?(package|module|cli|command|program|service|feature|endpoint|api|subsystem|binary)\b`)
)

// wholeCoding finds tasks for the coding workflow's whole process: as a
// message would read, in three steps or more, over four files or more, or
// adding a package, program or feature of its own.
func wholeCoding(task string) bool {
	if workflow.ShouldStartWorkflowWith(task, nil) || taskNew.MatchString(task) {
		return true
	}
	files := map[string]bool{}
	for _, file := range taskFiles.FindAllString(task, -1) {
		files[file] = true
	}
	return len(taskSteps.FindAllString(task, -1)) >= 3 || len(files) >= 4
}

func Lending() *adapter.Lending {
	return &adapter.Lending{Tool: lent, Prompt: lentPrompt.Text(), Purpose: lentPurpose}
}

func lent(deps adapter.Deps) adapter.Tool {
	lentSpec := adapter.ToolSpec{Name: TaskName, Label: "Hand a change of the project to coding", Description: lentDescription, Parameters: lentSchema}
	return toolkit.WholeWorkflow(adapter.LazyTool(lentSpec, func() adapter.Tool {
		runner := deps.Runner
		if runner == nil {
			runner = execrun.Runner{Env: deps.Env}
		}
		impl := NewImplementWorker(Deps{
			Host: deps.Host, Runner: runner, Doer: deps.Doer, Registry: deps.Registry, Memory: deps.Memory,
			Store:   workflow.New(deps.AgentDir, Contracts()),
			Monitor: worker.NewMonitor(deps.Host, deps.AgentDir).Guided(deps.Guide, Name),
			Config: WorkerConfig{
				Models: deps.Models, Secrets: deps.Secrets, ToModel: deps.ToModel, AgentLoop: deps.AgentLoop,
				Watch: deps.Watch, Env: deps.Env, Registry: deps.Registry, Memory: deps.Memory, Ask: asker(deps.Host),
				Metrics: deps.Metrics,
			},
		})
		return adapter.Tool{
			Spec: lentSpec,
			Run: func(ctx context.Context, params json.RawMessage, update adapter.Update) (adapter.ToolResult, error) {
				var args struct {
					Task string `json:"task"`
				}
				if err := json.Unmarshal(params, &args); err != nil || strings.TrimSpace(args.Task) == "" {
					return adapter.ToolResult{Text: "give the worker the whole change as task", IsError: true}, nil
				}
				cwd := deps.Host.Cwd()
				prompt := ImplementerPrompt(args.Task, NoPlanFile, lentInstructions)
				for _, advice := range []string{frontend.Scan(cwd).Guidance(args.Task), design.Guidance(args.Task)} {
					if advice != "" {
						prompt += "\n\n" + advice
					}
				}
				return impl.pass(ctx, passInput{cwd: cwd, prompt: prompt, brief: args.Task}, adapter.Update(update))
			},
		}
	}), wholeCoding, wholeCodingRefusal)
}
