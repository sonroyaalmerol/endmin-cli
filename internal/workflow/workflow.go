package workflow

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"io/fs"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing/fstest"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/stages/design"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/stages/execute"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/stages/plan"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/stages/research"
)

const (
	MarkerType        = "workflow-stage"
	StageStartedType  = "workflow-stage-started"
	WorkerReceiptType = "workflow-worker-receipt"
	HandoffRepairType = "workflow-handoff-repair"

	HandoffBytes         = 16384
	MaxRecoveries        = 2
	MaxNudges            = 2
	MaxScoutCalls        = 8
	MaxScoutFailures     = 3
	MaxImplementCalls    = 20
	MaxImplementFailures = 3
	MaxRefineCalls       = 2

	StageResearch = 0
	StageDesign   = 1
	StagePlan     = 2
	StageExecute  = 3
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
// needs a stage reuses the package instead of copying its contract.
var Stages = [4]StageSpec{
	numbered(1, research.Name, research.Label, research.Artifact, research.Contract),
	numbered(2, design.Name, design.Label, design.Artifact, design.Contract),
	numbered(3, plan.Name, plan.Label, plan.Artifact, plan.Contract),
	numbered(4, execute.Name, execute.Label, execute.Artifact, execute.Contract),
}

var StageNames = []string{research.Name, design.Name, plan.Name, execute.Name}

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
	return stage >= 0 && stage < len(Stages)
}

func StageIndex(name string) (int, bool) {
	idx := slices.Index(StageNames, name)
	return idx, idx >= 0
}

func ValidRunID(id string) bool {
	return runIDPattern.MatchString(id)
}

func PlanTransition(stage int, outcome Outcome, recoveries int, override bool) Transition {
	if outcome == OutcomeBlocked {
		if recoveries < MaxRecoveries || override {
			return Transition{Kind: TransitionRecover}
		}
		return Transition{Kind: TransitionEscalate}
	}
	if outcome == OutcomeFast && stage == StageResearch {
		return Transition{Kind: TransitionAdvance, Stage: StageExecute}
	}
	if outcome == OutcomeDone || stage+1 < 0 || stage+1 >= len(Stages) {
		return Transition{Kind: TransitionFinish}
	}
	return Transition{Kind: TransitionAdvance, Stage: stage + 1}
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
	if (stage == StageDesign || stage == StagePlan) && outcome == OutcomeDone {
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
	return s.FS.db.Update(func(tx *base.Tx) error {
		for path, sum := range stock {
			if old, ok := tx.Get(briefBucket, path); ok && string(old) == sum {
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
	if err := s.FS.db.View(func(tx *base.Tx) error {
		seeded, recorded = tx.Get(briefBucket, path)
		return nil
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

func ImpactedChecks(graph *codegraph.Graph, diff string, list []Check) []Check {
	if graph == nil || strings.TrimSpace(diff) == "" {
		return list
	}
	impact := graph.DiffImpact(diff)
	if len(impact.Tests) == 0 {
		return list
	}
	var names []string
	dirs := make(map[string]bool)
	for _, decl := range impact.Tests {
		if !slices.Contains(names, decl.Name) {
			names = append(names, decl.Name)
		}
		dir := filepath.Dir(decl.File)
		if dir == "" || dir == "." {
			dir = "."
		} else {
			dir = "./" + dir
		}
		dirs[dir] = true
	}
	if len(names) == 0 {
		return list
	}
	slices.Sort(names)
	packages := make([]string, 0, len(dirs))
	for dir := range dirs {
		packages = append(packages, dir)
	}
	slices.Sort(packages)
	pattern := "^(" + strings.Join(names, "|") + ")$"
	out := make([]Check, 0, len(list))
	narrowed := false
	for _, check := range list {
		if !narrowed && check.Kind == CheckTest && isGoTest(check.Argv) {
			argv := []string{"go", "test", "-json", "-count=1", "-run", pattern}
			argv = append(argv, packages...)
			check.Argv = argv
			narrowed = true
		}
		out = append(out, check)
	}
	return out
}

// Kickoff is the first message of a stage. It holds what the stage starts
// from, the contract, the task and the handoff before it, instead of naming
// files to read: an agent may give the model only a link to a long result of
// a tool, and a model may not open it.
func (s Store) Kickoff(id string, stage int, extra []string) (string, error) {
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
	var fastStop, redo string
	for _, p := range notes {
		base := filepath.Base(p)
		switch {
		case strings.HasPrefix(base, "recovery-"):
			// What blocked earlier passes shapes the findings and the
			// approach; Plan and Execute build on the design that answers it.
			if stage <= StageDesign {
				recoveries = append(recoveries, p)
			}
		case base == RedoNote(stage):
			redo = p
		case base == OverridesNote:
			overrides = append(overrides, p)
		case base == "fast-stop.md":
			fastStop = p
		}
	}
	parts := []string{fmt.Sprintf(KickoffHeadFmt, Stages[stage].Label, id, prior)}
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
	files := []struct{ tag, path string }{{"stage-contract", s.ContractPath(stage)}, {"task", filepath.Join(s.RunDir(id), "task.md")}}
	if stage > 0 {
		files = append(files, struct{ tag, path string }{"handoff-" + Stages[stage-1].Name, s.ArtifactPath(id, stage-1)})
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
	return text, nil
}

const ToolDiscoverWorker = "discover_worker"

var mutatingTools = []string{"bash", "write", "edit", "edit_file", "write_file", "apply_patch"}

type guidanceError struct {
	sentinel error
	text     string
}

func (e *guidanceError) Error() string { return e.text }

func (e *guidanceError) Unwrap() error { return e.sentinel }

func StageName(stage int) string {
	if !ValidStage(stage) {
		return "this stage"
	}
	return Stages[stage].Label
}

func SortedTools(allowed []string) []string {
	out := slices.Clone(allowed)
	slices.Sort(out)
	return slices.Compact(out)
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

func Guidance(sentinel error, stage, reason string, allowed []string, next string) error {
	if sentinel == nil {
		sentinel = errors.New("refused")
	}
	return &guidanceError{sentinel: sentinel, text: render(reason, stage, allowed, next)}
}

// AskUserTool is the tool that asks the user a question.
const AskUserTool = "ask_user"

// TodoTool is the tool that keeps the list of steps the user sees.
const TodoTool = "todo"

// ReadMoreTool reads the next part of a tool result that came in parts.
const ReadMoreTool = "read_more"

// ReadMorePartBytes is how much of a long result one part holds, read with
// read_more, with room left for what is said around it under agy's 10 KiB.
const ReadMorePartBytes = 9000

// designQuestions is how many questions the Design stage may ask the user in
// one pass: enough for the choices that shape a design, too few to make the
// user decide what the model can.
const designQuestions = 8

// QuestionBudget is how many questions a stage may ask the user in one pass;
// 0 is no limit.
func QuestionBudget(stage int) int {
	if stage == StageDesign {
		return designQuestions
	}
	return 0
}

func RefusalText(reason, stage string, allowed []string, next string) string {
	return render(reason, stage, allowed, next)
}

var refusalReasons = []string{ErrReadResearchBlocked, ErrReadRunBookkeeping, ErrReadStageBlocked, ErrListResearchBlocked, ErrPreExecuteToolBlocked}

func IsRefusal(reason string) bool {
	return slices.ContainsFunc(refusalReasons, func(sentinel string) bool {
		return strings.HasPrefix(reason, sentinel)
	})
}

// toolWorkflowStart opens a run.
const toolWorkflowStart = "workflow_start"

func NextStep(tool string, stage int, allowed []string) string {
	if slices.Contains(mutatingTools, tool) {
		return NextExecuteWrites
	}
	switch {
	case stage < StageResearch && slices.Contains(allowed, toolWorkflowStart):
		return NextNoRun
	case stage < StageResearch:
		return NextUseAllowed
	}
	switch stage {
	case StageResearch:
		return NextUseAllowed
	case StageDesign, StagePlan:
		return NextResearchHandoff
	}
	return NextResearchHandoff
}

func NextRunFiles(runID string) string {
	if runID == "" {
		return NextResearchHandoff
	}
	return fmt.Sprintf(NextRunFilesFmt, runID)
}
