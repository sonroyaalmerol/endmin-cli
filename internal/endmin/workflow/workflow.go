package workflow

import (
	"embed"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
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

type StageSpec struct {
	Name     string
	Label    string
	Folder   string
	Artifact string
}

var Stages = [4]StageSpec{
	{Name: "research", Label: "Research", Folder: "01_research", Artifact: "research.md"},
	{Name: "design", Label: "Design", Folder: "02_design", Artifact: "design.md"},
	{Name: "plan", Label: "Plan", Folder: "03_plan", Artifact: "plan.md"},
	{Name: "execute", Label: "Execute", Folder: "04_execute", Artifact: "execution.md"},
}

var StageNames = []string{"research", "design", "plan", "execute"}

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

func HandoffProblem(stage int, outcome Outcome, discover, implement, scoutCapped bool) string {
	if outcome == OutcomeFast && stage != StageResearch {
		return ErrFastResearchOnly
	}
	if stage == StageExecute && outcome != OutcomeBlocked && !implement {
		return ErrExecuteNeedsImplement
	}
	if stage == StageResearch && !discover && !(outcome == OutcomeBlocked && scoutCapped) {
		return ErrResearchNeedsDiscover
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

//go:embed workflows/endmin/CONTEXT.md workflows/endmin/stages workflows/endmin/workers prompts/endmin.md
var AssetFS embed.FS

func AssetFiles() fs.FS {
	return AssetFS
}

const contractsRoot = "workflows/endmin"

func (s Store) seed() error {
	var entries []VFSEntry
	err := fs.WalkDir(AssetFiles(), contractsRoot+"/workers", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		rel := strings.TrimPrefix(path, contractsRoot+"/")
		if _, statErr := s.FS.Stat(rel); statErr == nil {
			return nil
		}
		data, readErr := fs.ReadFile(AssetFiles(), path)
		if readErr != nil {
			return readErr
		}
		entries = append(entries, VFSEntry{Path: rel, Data: data, Mode: 0o644})
		return nil
	})
	if err != nil || len(entries) == 0 {
		return err
	}
	return s.FS.WriteTree(entries)
}

func ImpactedChecks(graph *CodeGraph, diff string, list []Check) []Check {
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

func (s Store) Kickoff(id string, stage int, extra []string) (string, error) {
	if !ValidStage(stage) {
		return "", fmt.Errorf("invalid stage %d", stage)
	}
	prior := ""
	if stage > 0 {
		prior = fmt.Sprintf(KickoffPriorHandoffFmt, s.ArtifactPath(id, stage-1))
	}
	notes, err := s.stageNotes(id)
	if err != nil {
		return "", err
	}
	var recoveries []string
	var overrides []string
	var earlier string
	var fastStop string
	for _, p := range notes {
		base := filepath.Base(p)
		switch {
		case strings.HasPrefix(base, "recovery-"):
			recoveries = append(recoveries, p)
		case base == "overrides.md":
			overrides = append(overrides, p)
		case base == "prior.md" && earlier == "":
			earlier = p
		case base == "fast-stop.md":
			fastStop = p
		}
	}
	parts := []string{
		fmt.Sprintf(
			KickoffHeadFmt,
			Stages[stage].Label,
			id,
			s.ContractPath(stage),
			filepath.Join(s.RunDir(id), "task.md"),
			prior,
		),
	}
	if len(recoveries) > 0 {
		parts = append(parts, fmt.Sprintf(KickoffRecoveryFmt, strings.Join(recoveries, ", ")))
	}
	if earlier != "" {
		parts = append(parts, fmt.Sprintf(KickoffPriorRunFmt, earlier))
	}
	if fastStop != "" {
		parts = append(parts, fmt.Sprintf(KickoffFastStopFmt, fastStop))
	}
	if len(overrides) > 0 {
		parts = append(parts, fmt.Sprintf(KickoffOverridesFmt, overrides[0]))
	}
	if stage >= StageDesign {
		index := filepath.Join(s.RunDir(id), "knowledge", "index.md")
		if _, err := s.Stat(index); err == nil {
			parts = append(parts, fmt.Sprintf(KickoffKnowledgeFmt, index))
		}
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
	return strings.Join(parts, " "), nil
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

func RefusalText(reason, stage string, allowed []string, next string) string {
	return render(reason, stage, allowed, next)
}

var refusalReasons = []string{ErrReadResearchBlocked, ErrReadStageBlocked, ErrListResearchBlocked, ErrPreExecuteToolBlocked}

func IsRefusal(reason string) bool {
	return slices.ContainsFunc(refusalReasons, func(sentinel string) bool {
		return strings.HasPrefix(reason, sentinel)
	})
}

func NextStep(tool string, stage int, allowed []string) string {
	if slices.Contains(mutatingTools, tool) {
		return NextExecuteWrites
	}
	switch stage {
	case StageResearch:
		if slices.Contains(allowed, ToolDiscoverWorker) {
			return NextDiscover
		}
		return NextResearchOutside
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
