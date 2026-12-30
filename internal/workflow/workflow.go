// Package workflow is the runtime of staged runs: the run store and its virtual files,
// the stage table and project checks. Around it:
//
//   - codegraph is the code graph: declarations and call edges of a workspace
//   - adapter is the contract between the host and a workflow type
//   - types has the workflow types, coding and ops
//   - stages has the stages a type can put together
//   - tools has the tools any type can offer
package workflow

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing/fstest"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/stages/execute"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/stages/plan"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/stages/research"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/working"
)

const (
	MarkerType        = "workflow-stage"
	StageStartedType  = "workflow-stage-started"
	WorkerReceiptType = "workflow-worker-receipt"
	HandoffRepairType = "workflow-handoff-repair"

	HandoffBytes = 16384

	StageResearch = 0
	StagePlan     = 2
	StageExecute  = 3

	// stageDesign is a former stage whose work Plan does now. Saved runs hold
	// stages by number, so its number is not used again.
	stageDesign = 1
)

// StageSpec is one stage as a run uses it: the reusable stage package's
// identity and contract, plus the numbered folder its position gives it.
type StageSpec struct {
	Name     string
	Label    string
	Folder   string
	Artifact string
	Contract *prompt.Source
}

// Stages is the stage sequence the run store, run state and stage indices
// (StageResearch through StageExecute) are built for. Each entry comes from
// its own package under internal/workflow/stages, so a workflow type that
// needs a stage reuses the package instead of copying its contract. Design has
// no contract: no run enters it, and its entry keeps old handoffs readable.
var Stages = [4]StageSpec{
	numbered(1, research.Name, research.Label, research.Artifact, research.Contract),
	numbered(2, "design", "Design", "design.md", nil),
	numbered(3, plan.Name, plan.Label, plan.Artifact, plan.Contract),
	numbered(4, execute.Name, execute.Label, execute.Artifact, execute.Contract),
}

var StageNames = []string{research.Name, plan.Name, execute.Name}

// numbered places a stage at position n of a sequence: its folder is the
// two-digit position and the stage name, such as 01_research.
func numbered(n int, name, label, artifact string, contract *prompt.Source) StageSpec {
	return StageSpec{
		Name:     name,
		Label:    label,
		Folder:   fmt.Sprintf("%02d_%s", n, name),
		Artifact: artifact,
		Contract: contract,
	}
}

// ContractFS lays out the contracts a run store serves to a workflow's
// sessions, rendered: stages/<folder>/CONTEXT.md for each stage, and the
// worker briefs under workers/.
func ContractFS(stages []StageSpec, workers map[string]*prompt.Source) (fs.FS, error) {
	tree := fstest.MapFS{}
	for _, stage := range stages {
		if stage.Contract == nil {
			continue
		}
		text, err := stage.Contract.Render()
		if err != nil {
			return nil, err
		}
		tree[path.Join("stages", stage.Folder, "CONTEXT.md")] = &fstest.MapFile{Data: []byte(text), Mode: 0o644}
	}
	for name, brief := range workers {
		text, err := brief.Render()
		if err != nil {
			return nil, err
		}
		tree[path.Join("workers", name)] = &fstest.MapFile{Data: []byte(text), Mode: 0o644}
	}
	return tree, nil
}

var runIDPattern = regexp.MustCompile(`^run-[A-Za-z0-9]{6}$`)

type Outcome string

const (
	OutcomeAdvance Outcome = "advance"
	OutcomeFast    Outcome = "fast"
	OutcomeDone    Outcome = "done"
	OutcomeBlocked Outcome = "blocked"
)

func NormalizeEnum(s string, lenient bool) string {
	if !lenient {
		return s
	}
	s = strings.TrimSpace(s)
	if len(s) >= 2 && strings.ContainsRune("\"'`", rune(s[0])) && s[0] == s[len(s)-1] {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	return strings.ToLower(s)
}

func ParseOutcome(s string, lenient bool) (Outcome, bool) {
	switch outcome := Outcome(NormalizeEnum(s, lenient)); outcome {
	case OutcomeAdvance, OutcomeFast, OutcomeDone, OutcomeBlocked:
		return outcome, true
	}
	return "", false
}

type TransitionKind string

const (
	TransitionAdvance  TransitionKind = "advance"
	TransitionFinish   TransitionKind = "finish"
	TransitionRecover  TransitionKind = "recover"
	TransitionEscalate TransitionKind = "escalate"
)

type Transition struct {
	Kind  TransitionKind
	Stage int
}

type WorkerParams struct {
	Prompt      string   `json:"prompt,omitempty"`
	Model       *string  `json:"model,omitempty"`
	Stage       *string  `json:"stage,omitempty"`
	RunID       *string  `json:"runId,omitempty"`
	ReviewPaths []string `json:"reviewPaths,omitempty"`
}

type Block struct {
	Block  bool   `json:"block"`
	Reason string `json:"reason"`
}

func ValidStage(stage int) bool {
	return stage >= 0 && stage < len(Stages) && stage != stageDesign
}

func StageIndex(name string) (int, bool) {
	idx := slices.IndexFunc(Stages[:], func(stage StageSpec) bool { return stage.Name == name })
	return current(idx), idx >= 0
}

// current is the stage that does the work of a saved or named stage now.
func current(stage int) int {
	if stage == stageDesign {
		return StagePlan
	}
	return stage
}

// priorStage is the stage whose handoff the given one starts from.
func priorStage(stage int) int {
	if stage == StagePlan {
		return StageResearch
	}
	return stage - 1
}

func ValidRunID(id string) bool {
	return runIDPattern.MatchString(id)
}

func PlanTransition(stage int, outcome Outcome, progressed, override bool) Transition {
	if outcome == OutcomeBlocked {
		if progressed || override {
			return Transition{Kind: TransitionRecover}
		}
		return Transition{Kind: TransitionEscalate}
	}
	if outcome == OutcomeFast && stage == StageResearch {
		return Transition{Kind: TransitionAdvance, Stage: StageExecute}
	}
	next := current(stage + 1)
	if outcome == OutcomeDone || !ValidStage(next) {
		return Transition{Kind: TransitionFinish}
	}
	return Transition{Kind: TransitionAdvance, Stage: next}
}

// HandoffProblem is what keeps a handoff from being saved. implemented says
// the implementation worker ran, or that the run changed no project file and
// so had nothing for it to do.
func HandoffProblem(stage int, outcome Outcome, implemented bool) string {
	if outcome == OutcomeFast && stage != StageResearch {
		return ErrFastResearchOnly
	}
	if stage == StageExecute && outcome != OutcomeBlocked && !implemented {
		return ErrExecuteNeedsImplement
	}
	if stage == StagePlan && outcome == OutcomeDone {
		return ErrMidStageCannotEnd
	}
	return ""
}

func FastProblem(stage int, outcome Outcome, st State, target string) string {
	if stage == StageExecute && st.Fast && st.FastTripped {
		return fmt.Sprintf(ErrFastTrippedFmt, target)
	}
	if stage == StageResearch && outcome == OutcomeFast && st.NoFast {
		return ErrFastDisabled
	}
	return ""
}

func JumpProblem(cur, target int, brief *string) string {
	if !ValidStage(target) {
		return ErrJumpNeedsTarget
	}
	if target == cur {
		return ErrJumpCurrentStage
	}
	if target > cur && (brief == nil || strings.TrimSpace(*brief) == "") {
		return JumpNeedsBriefText(target)
	}
	return ""
}

func BindStageWorker(marker spec.Marker, params *WorkerParams) *Block {
	if marker.Stage == StageExecute {
		if params.Stage != nil || params.ReviewPaths != nil || (params.Model != nil && spec.IsAntigravity(*params.Model)) {
			return &Block{Block: true, Reason: ErrExecuteWorkerReview}
		}
		params.RunID = nil
		return nil
	}
	if marker.Stage != StageResearch {
		return &Block{Block: true, Reason: ErrWorkerResearchOnly}
	}
	discover := string(spec.StageDiscover)
	if (params.Stage != nil && *params.Stage != discover) || (params.RunID != nil && *params.RunID != marker.ID) {
		return &Block{Block: true, Reason: ErrWorkerResearchOnly}
	}
	id := marker.ID
	params.Stage = &discover
	params.RunID = &id
	return nil
}

// briefBucket keeps, per brief path, the hash of the stock brief last seeded
// there: a stored copy with that hash is unedited and may be upgraded.
const briefBucket = "briefs"

// OverridesNote is the run note that holds what the operator said while the
// run was paused or escalated.
const OverridesNote = "overrides.md"

// EarlierRunNote is the run note that holds the last handoff of the run a
// follow-up refers to, for Research to resolve what the task points at.
const EarlierRunNote = "earlier-run.md"

// ReturnedNote is the run note that holds how each workflow the run called
// ended, for the stages after the call to build on.
const ReturnedNote = "returned.md"

// shippedBriefs are the briefs shipped before the store recorded what it
// seeded, so those stores can still tell a stock copy from an edited one.
var shippedBriefs = map[string][]string{
	"workers/discover.md": {
		"e137c82c16ec466e35de755067d4b8988c5673efa51a4fd4232be47d1abd4859",
	},
	"workers/review.md": {
		"59d066bd942d72e6b8fcff66dbd68ae3b145cbb022ff57fc4dbcda83e177bc81",
		"938b6fb67b772d645d322dde7da5e14df3cc67b3e42b5331695141259390c541",
		"7930729d2040028d972c74d1770022ac435f03b188fd3f4e180734decb324c1e",
		"8e71c9b083d539efb60e630f894867e516d31fda0a87a776df35925aebeab61a",
	},
}

// seed writes the worker briefs from contracts into the store when they are
// missing or still a stock copy of an older brief, so an upgrade brings new
// briefs while an edited one survives it.
func (s Store) seed(contracts fs.FS) error {
	if contracts == nil {
		return nil
	}
	if _, err := fs.Stat(contracts, "workers"); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	var entries []VFSEntry
	stock := map[string]string{}
	err := fs.WalkDir(contracts, "workers", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		data, err := fs.ReadFile(contracts, path)
		if err != nil {
			return err
		}
		sum := briefHash(data)
		stored, err := s.FS.ReadFile(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return err
		case briefHash(stored) == sum:
			stock[path] = sum
			return nil
		case !s.stockBrief(path, briefHash(stored)):
			return nil
		}
		entries = append(entries, VFSEntry{Path: path, Data: data, Mode: 0o644})
		stock[path] = sum
		return nil
	})
	if err != nil {
		return err
	}
	if err := s.FS.WriteTree(entries); err != nil {
		return err
	}
	return s.FS.db.UpdateTx(tier1.RootContext{}, func(tx *tier1.Tx) error {
		for path, sum := range stock {
			old, ok, err := tx.Get(briefBucket, path)
			if err != nil {
				return err
			}
			if ok && string(old) == sum {
				continue
			}
			if err := tx.Put(briefBucket, path, []byte(sum)); err != nil {
				return err
			}
		}
		return nil
	})
}

// stockBrief reports whether a stored brief with this hash is a stock copy:
// the one last seeded at path or, before the store recorded seeding, any brief
// ever shipped there.
func (s Store) stockBrief(path, sum string) bool {
	var seeded []byte
	var recorded bool
	if err := s.FS.db.ViewTx(tier1.RootContext{}, func(tx *tier1.Tx) (err error) {
		seeded, recorded, err = tx.Get(briefBucket, path)
		return err
	}); err != nil {
		return false
	}
	if recorded {
		return string(seeded) == sum
	}
	return slices.Contains(shippedBriefs[path], sum)
}

func briefHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Kickoff is the first message of a stage. It holds what the stage starts
// from, the contract, the task and the handoff before it, instead of naming
// files to read: an agent may give the model only a link to a long result of
// a tool, and a model may not open it.
func (s Store) Kickoff(id string, stage int, extra []string, input working.Input) (string, error) {
	if !ValidStage(stage) {
		return "", fmt.Errorf("invalid stage %d", stage)
	}
	prior := KickoffFirstFmt
	if stage > 0 {
		prior = KickoffPriorHandoffFmt
	}
	notes, err := s.stageNotes(id)
	if err != nil {
		return "", err
	}
	var recoveries, overrides []string
	var fastStop, redo, earlier, returned string
	for _, p := range notes {
		base := filepath.Base(p)
		switch {
		case strings.HasPrefix(base, "recovery-"):
			// What blocked earlier passes shapes the findings and the
			// approach; Execute builds on the plan that answers it.
			if stage < StageExecute {
				recoveries = append(recoveries, p)
			}
		case base == RedoNote(stage):
			redo = p
		case base == OverridesNote:
			overrides = append(overrides, p)
		case base == FastStopNote:
			fastStop = p
		case base == EarlierRunNote && stage == StageResearch:
			earlier = p
		case base == ReturnedNote:
			returned = p
		}
	}
	parts := []string{fmt.Sprintf(KickoffHeadFmt, Stages[stage].Label, id, prior)}
	if earlier != "" {
		parts = append(parts, KickoffEarlierRunFmt)
	}
	if len(recoveries) > 0 {
		parts = append(parts, KickoffRecoveryFmt)
	}
	if fastStop != "" {
		parts = append(parts, KickoffFastStopFmt)
	}
	if redo != "" {
		parts = append(parts, KickoffRedoFmt)
	}
	if len(overrides) > 0 {
		parts = append(parts, KickoffOverridesFmt)
	}
	if returned != "" {
		parts = append(parts, KickoffReturnedFmt)
	}
	parts = append(parts, fmt.Sprintf(KickoffStoreFmt, s.Workspace()))
	if stageSchema, ok := spec.LookupSchema(spec.StageID(Stages[stage].Name)); ok {
		parts = append(parts, fmt.Sprintf(KickoffOutcomesFmt, strings.Join(stageSchema.OutcomeEnum(), ", ")))
	}
	parts = append(parts, KickoffTail)
	for _, line := range extra {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	text := strings.Join(parts, " ")
	files := []struct{ tag, path string }{{"stage-contract", s.ContractPath(stage)}, {"task", filepath.Join(s.RunDir(id), TaskNote)}}
	if stage > 0 {
		before, err := s.stageBefore(id, stage)
		if err != nil {
			return "", err
		}
		files = append(files, struct{ tag, path string }{"handoff-" + Stages[before].Name, s.ArtifactPath(id, before)})
	}
	if earlier != "" {
		files = append(files, struct{ tag, path string }{"earlier-run", earlier})
	}
	for _, p := range recoveries {
		files = append(files, struct{ tag, path string }{"recovery", p})
	}
	if fastStop != "" {
		files = append(files, struct{ tag, path string }{"fast-stop", fastStop})
	}
	if redo != "" {
		files = append(files, struct{ tag, path string }{"redo", redo})
	}
	if len(overrides) > 0 {
		files = append(files, struct{ tag, path string }{"overrides", overrides[0]})
	}
	if returned != "" {
		files = append(files, struct{ tag, path string }{"returned", returned})
	}
	for _, f := range files {
		data, err := s.ReadFile(f.path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("the stage cannot start without %s: %w", f.path, err)
		}
		text += fmt.Sprintf(KickoffFileFmt, f.tag, f.path, strings.TrimSpace(string(data)), f.tag)
	}
	standing, err := s.kickoffContext(id, stage, input)
	if err != nil {
		return "", err
	}
	if standing != "" {
		text += "\n\n" + standing
	}
	return text, nil
}

const ToolDiscoverWorker = "discover_worker"

var mutatingTools = []string{"run_program", "background", "write", "edit", "edit_file", "write_file", "apply_patch"}

func StageName(stage int) string {
	if !ValidStage(stage) {
		return "this stage"
	}
	return Stages[stage].Label
}

var toolAliases = map[string]string{
	"read": "read_file",
	"edit": "edit_file",
	"find": "glob_files",
	"grep": "grep_search",
}

func SortedTools(allowed []string) []string {
	out := slices.Clone(allowed)
	slices.Sort(out)
	out = slices.Compact(out)
	return slices.DeleteFunc(out, func(name string) bool {
		canonical, aliased := toolAliases[name]
		return aliased && slices.Contains(out, canonical)
	})
}

func render(reason, stage string, allowed []string, next string) string {
	head := strings.TrimSuffix(strings.TrimSpace(reason), ".")
	if head == "" {
		head = "That call is not allowed here"
	}
	text := fmt.Sprintf("%s. In %s use: %s.", head, stage, strings.Join(SortedTools(allowed), ", "))
	if next != "" {
		text += " Next: " + next + "."
	}
	return text
}

// AskUserTool is the tool that asks the user a question.
const AskUserTool = "ask_user"

// TodoTool is the tool that keeps the list of steps the user sees.
const TodoTool = "todo"

// ReadMoreTool reads the next part of a tool result that came in parts.
const ReadMoreTool = "read_more"

// ContextInspectTool shows where the run stands, on request.
const ContextInspectTool = "context_inspect"

// ReadMorePartBytes is how much of a long result one part holds, read with
// read_more, with room left for what is said around it under agy's 10 KiB.
const ReadMorePartBytes = 9000

// planQuestions is how many questions the Plan stage may ask the user in one
// pass: enough for the choices that shape a change, too few to make the user
// decide what the model can.
const planQuestions = 8

// QuestionBudget is how many questions a stage may ask the user in one pass;
// 0 is no limit.
func QuestionBudget(stage int) int {
	if stage == StagePlan {
		return planQuestions
	}
	return 0
}

func RefusalText(reason, stage string, allowed []string, next string) string {
	return render(reason, stage, allowed, next)
}

// toolWorkflowStart opens a run.
const toolWorkflowStart = "workflow_start"

func NextStep(tool string, stage int, allowed []string) string {
	switch {
	case stage < StageResearch && slices.Contains(allowed, toolWorkflowStart):
		return NextNoRun
	case stage < StageResearch:
		return NextUseAllowed
	}
	if slices.Contains(mutatingTools, tool) {
		return NextExecuteWrites
	}
	if stage == StageResearch {
		return NextUseAllowed
	}
	return NextResearchHandoff
}

const (
	workingObjectiveBytes    = 500
	workingCorrectionBytes   = 1600
	workingDecisionBytes     = 600
	workingBlockedBytes      = 500
	workingPendingBytes      = 700
	workingChangedBytes      = 400
	workingVerificationBytes = 500
	workingUnresolvedBytes   = 800
	workingRecordBytes       = 900
	workingBudgetBytes       = ReadMorePartBytes * 2 / 3
)

var evidenceDetailRe = regexp.MustCompile(`^- (?:checks|counts|scope|new|unknown|fail|error|flaky)\b`)

func (s Store) WorkingContext(id string, input working.Input) (string, error) {
	st, err := s.ReadState(id)
	if err != nil {
		return "", err
	}
	if !ValidStage(st.Stage) {
		return "", fmt.Errorf("invalid stage %d", st.Stage)
	}
	sections, err := s.workingSections(id, st.Stage, st, input)
	if err != nil {
		return "", err
	}
	allocateContext(sections, st.Stage, input.RemainingTokens)
	return working.Render(id, Stages[st.Stage].Label, sections), nil
}

func (s Store) kickoffContext(id string, stage int, input working.Input) (string, error) {
	st, err := s.ReadState(id)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	sections, err := s.workingSections(id, stage, st, input)
	if err != nil {
		return "", err
	}
	sections = slices.DeleteFunc(sections, func(section working.Section) bool { return section.InKickoff })
	allocateContext(sections, stage, 0)
	return working.Render(id, Stages[stage].Label, sections), nil
}

func allocateContext(sections []working.Section, stage int, remaining int64) {
	priorities := []string{WorkingCorrections, WorkingObjective}
	switch stage {
	case StageExecute:
		priorities = append(priorities, WorkingUnresolved, WorkingVerification, WorkingPending)
	default:
		priorities = append(priorities, WorkingBlocked, WorkingRedo)
	}
	working.Allocate(sections, working.Budget(workingBudgetBytes, remaining), priorities...)
}

func (s Store) workingSections(id string, stage int, st State, input working.Input) ([]working.Section, error) {
	run := s.RunDir(id)
	taskPath, overridesPath := filepath.Join(run, TaskNote), filepath.Join(run, OverridesNote)
	redoPath, recoveryPath := filepath.Join(run, RedoNote(stage)), filepath.Join(run, recoveryNote(st.Recoveries))
	touchedPath := filepath.Join(run, TouchedNote)
	planPath := s.ArtifactPath(id, StagePlan)
	records := map[string]string{taskPath: "", overridesPath: "", redoPath: "", touchedPath: ""}
	if stage < StageExecute && st.Recoveries > 0 {
		records[recoveryPath] = ""
	}
	if stage == StageExecute {
		records[planPath] = ""
	}
	for path := range records {
		data, err := s.ReadFile(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		records[path] = string(data)
	}
	checks, checkPath, err := s.latestChecks(id, input.CheckSummary)
	if err != nil {
		return nil, err
	}
	paths, err := s.workingRecords(id, stage)
	if err != nil {
		return nil, err
	}
	decisions, _ := spec.Section(records[planPath], "Decisions")
	var objective []string
	if task := strings.TrimSpace(records[taskPath]); task != "" {
		objective = []string{task}
	}
	st.AdoptPlan(PlanDigestOf(records[planPath]))
	steps := spec.Steps(records[planPath])
	pending := working.Pending(steps, st.PlanStepApproved)
	return []working.Section{
		{Title: WorkingObjective, Items: objective, Source: taskPath, Limit: workingObjectiveBytes, InKickoff: true},
		{Title: WorkingCorrections, Items: working.Corrections(records[overridesPath], input.Steered), Limit: workingCorrectionBytes, LatestFirst: true, InKickoff: true},
		{Title: WorkingRedo, Items: working.Entries(records[redoPath]), Source: redoPath, Limit: workingBlockedBytes, LatestFirst: true, InKickoff: true},
		{Title: WorkingBlocked, Items: working.Blockers(records[recoveryPath]), Source: recoveryPath, Limit: workingBlockedBytes, InKickoff: true},
		{Title: WorkingDecisions, Items: working.Entries(decisions), Source: planPath, Limit: workingDecisionBytes, InKickoff: true},
		{Title: WorkingPending, Items: pending, Source: planPath, Limit: workingPendingBytes, InKickoff: len(pending) == len(steps)},
		{Title: WorkingChanged, Items: strings.FieldsFunc(records[touchedPath], func(r rune) bool { return r == '\n' }), Limit: workingChangedBytes},
		{Title: WorkingVerification, Items: checks, Source: checkPath, Limit: workingVerificationBytes},
		{Title: WorkingUnresolved, Items: unresolved(st), Limit: workingUnresolvedBytes},
		{Title: WorkingRecords, Items: paths, Limit: workingRecordBytes, InKickoff: true},
	}, nil
}

// stageBefore is the stage whose handoff a stage starts from. A run that went
// through Design before Plan took over its work goes on from its design, as
// long as Research has not been done again since.
func (s Store) stageBefore(id string, stage int) (int, error) {
	before := priorStage(stage)
	if stage != StagePlan {
		return before, nil
	}
	designed, err := s.Stat(s.ArtifactPath(id, stageDesign))
	if errors.Is(err, fs.ErrNotExist) {
		return before, nil
	}
	if err != nil {
		return 0, err
	}
	researched, err := s.Stat(s.ArtifactPath(id, before))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return 0, err
	}
	if err == nil && researched.ModTime().After(designed.ModTime()) {
		return before, nil
	}
	return stageDesign, nil
}

func (s Store) latestChecks(id string, summarize func([]byte) []string) ([]string, string, error) {
	dir := filepath.Join(s.RunDir(id), EvidenceDir)
	entries, err := s.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	latest, seq := "", 0
	for _, entry := range entries {
		prefix, suffix, _ := strings.Cut(entry.Name(), "-")
		structured := suffix == EvidenceCheck+".json" && summarize != nil
		if !structured && suffix != EvidenceCheck+".md" {
			continue
		}
		if n, err := strconv.Atoi(prefix); err == nil && (n > seq || n == seq && structured) {
			latest, seq = entry.Name(), n
		}
	}
	if latest == "" {
		return nil, "", nil
	}
	path := filepath.Join(dir, latest)
	data, err := s.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	if filepath.Ext(latest) == ".json" {
		return summarize(data), path, nil
	}
	title, details, _ := strings.Cut(string(data), "\n")
	items := []string{strings.TrimPrefix(title, "# ")}
	for line := range strings.SplitSeq(details, "\n") {
		if evidenceDetailRe.MatchString(line) {
			items = append(items, strings.TrimPrefix(line, "- "))
		}
	}
	return items, path, nil
}

func (s Store) workingRecords(id string, stage int) ([]string, error) {
	paths := []string{s.ContractPath(stage)}
	if stage > StageResearch {
		before, err := s.stageBefore(id, stage)
		if err != nil {
			return nil, err
		}
		paths = append(paths, s.ArtifactPath(id, before))
	}
	notes, err := s.stageNotes(id)
	if err != nil {
		return nil, err
	}
	for _, note := range notes {
		name := filepath.Base(note)
		if name == ReturnedNote || name == FastStopNote || name == EarlierRunNote && stage == StageResearch {
			paths = append(paths, note)
		}
	}
	return paths, nil
}

func unresolved(st State) []string {
	return working.Unresolved(st.PassReviewPending,
		working.Finding{Format: WorkingUnapprovedFmt, Value: strings.Join(st.PassReviewFiles, ", ")},
		working.Finding{Format: WorkingUnreviewedFmt, Value: st.PassReviewMissed},
		working.Finding{Format: WorkingStalledFmt, Value: st.Stalled},
		working.Finding{Format: WorkingRefineFmt, Value: st.RefineStalled},
	)
}
