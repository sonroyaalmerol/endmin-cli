package workflow

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/working"
)

var NamesUnder = (*VFS).namesUnder

func TestGuardrails_Kickoff(t *testing.T) {
	agentDir := t.TempDir()
	store := newStore(t, agentDir)
	id := "run-kick01"
	kickRun := store.RunDir(id)
	if _, err := store.WriteNote(id, "state.json", "{}\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.WriteNote(id, "task.md", "Speed up the parser\n"); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteFile(store.ArtifactPath(id, 1), []byte("## Approach\nStream the tokens.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	plain, err := store.Kickoff(id, 2, nil, working.Input{})
	if err != nil {
		t.Fatal(err)
	}
	// What the stage starts from is in the message itself, not behind a path.
	for _, want := range []string{
		"Endmin Plan (run-kick01). What the stage starts from is below, whole: its contract, the task and the previous handoff.",
		fmt.Sprintf(KickoffStoreFmt, store.Workspace()), fmt.Sprintf(KickoffOutcomesFmt, "advance, blocked"), KickoffTail,
		fmt.Sprintf("<task path=\"%s\">\nSpeed up the parser\n</task>", filepath.Join(kickRun, "task.md")),
		fmt.Sprintf("<handoff-design path=\"%s\">\n## Approach\nStream the tokens.\n</handoff-design>", store.ArtifactPath(id, 1)),
		"<stage-contract path=",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("no %q in the kickoff:\n%s", want, plain)
		}
	}
	extra, err := store.Kickoff(id, 2, []string{" first ", "  ", "second"}, working.Input{})
	if err != nil || !strings.Contains(extra, KickoffTail+" first second\n\n<stage-contract") {
		t.Fatal(extra, err)
	}
	if strings.Contains(plain, "Recovery pass") || strings.Contains(plain, "<overrides") {
		t.Fatalf("unexpected recovery or overrides in plain kickoff: %q", plain)
	}

	if _, err := store.WriteNote(id, "recovery-1.md", "blocked on the model\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.WriteNote(id, "overrides.md", "- prefer X\n"); err != nil {
		t.Fatal(err)
	}
	// A leftover prior.md from an older run is inert: carry-forward is
	// persistent memory, not a run file.
	if _, err := store.WriteNote(id, "prior.md", "an old prior run\n"); err != nil {
		t.Fatal(err)
	}
	recovering, err := store.Kickoff(id, 0, nil, working.Input{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Endmin Research (run-kick01). What the stage starts from is below, whole: its contract and the task.",
		KickoffRecoveryFmt, KickoffOverridesFmt, "blocked on the model", "- prefer X",
	} {
		if !strings.Contains(recovering, want) {
			t.Fatalf("no %q in the recovery kickoff:\n%s", want, recovering)
		}
	}
	if strings.Contains(recovering, "<handoff-") || strings.Contains(recovering, "an old prior run") {
		t.Fatalf("unexpected handoff or prior run in stage 0 kickoff: %q", recovering)
	}
	planning, err := store.Kickoff(id, StagePlan, nil, working.Input{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(planning, "blocked on the model") {
		t.Fatalf("Plan was not told what blocked the earlier pass:\n%s", planning)
	}
	executing, err := store.Kickoff(id, StageExecute, nil, working.Input{})
	if err != nil || strings.Contains(executing, "blocked on the model") {
		t.Fatalf("Execute got the recovery notes, which its plan already answers: %v\n%s", err, executing)
	}

	if _, err := store.AppendNote(id, RedoNote(Stages[StagePlan]), "- keep it to one flag\n"); err != nil {
		t.Fatal(err)
	}
	redoing, err := store.Kickoff(id, StagePlan, nil, working.Input{})
	if err != nil || !strings.Contains(redoing, KickoffRedoFmt) || !strings.Contains(redoing, "keep it to one flag") {
		t.Fatalf("the redone stage was not told why: %v\n%s", err, redoing)
	}
	if later, _ := store.Kickoff(id, StageExecute, nil, working.Input{}); strings.Contains(later, "keep it to one flag") {
		t.Fatalf("a later stage got the redo note:\n%s", later)
	}
	if err := store.ClearRedo(id, StagePlan); err != nil {
		t.Fatal(err)
	}
	if again, _ := store.Kickoff(id, StagePlan, nil, working.Input{}); strings.Contains(again, "keep it to one flag") {
		t.Fatal("the redo note outlived the stage's handoff")
	}
	if err := store.ClearRedo(id, StagePlan); err != nil {
		t.Fatalf("clearing a missing note = %v, want nil", err)
	}
}

func TestGuardrails_StageReadProblem(t *testing.T) {
	agentDir := t.TempDir()
	project := t.TempDir()
	outside := t.TempDir()
	store := newStore(t, agentDir)
	id := "run-kick01"
	kickRun := store.RunDir(id)

	for _, dir := range []string{
		filepath.Join(project, "internal", ".git-like"),
		filepath.Join(project, ".git"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		filepath.Join(project, "internal", "workflow.go"):          "package x\n",
		filepath.Join(project, "internal", ".git-like", "keep.go"): "package x\n",
		filepath.Join(project, ".git", "config"):                   "secret\n",
		filepath.Join(outside, "secret.txt"):                       "secret\n",
	}
	for path, body := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	virtualFiles := map[string]string{
		filepath.Join(kickRun, "cwd.txt"):                              project,
		filepath.Join(kickRun, "state.json"):                           "{}\n",
		filepath.Join(kickRun, "task.md"):                              "task\n",
		filepath.Join(kickRun, "01_research", "output", "research.md"): "x\n",
		filepath.Join(kickRun, "01_research", "output", "scout-1.md"):  "x\n",
		filepath.Join(kickRun, "02_design", "output", "design.md"):     "x\n",
	}
	for path, body := range virtualFiles {
		if err := store.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(project, "escape.txt")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unsupported: %v", err)
		}
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(project, ".git", "config"), filepath.Join(project, "gitconf.txt")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unsupported: %v", err)
		}
		t.Fatal(err)
	}

	planMarker := spec.Marker{ID: id, Stage: 2}
	for _, allowed := range []string{
		filepath.Join(kickRun, "01_research", "output", "research.md"),
		filepath.Join(kickRun, "01_research", "output", "scout-1.md"),
		filepath.Join(kickRun, "02_design", "output", "design.md"),
		"internal/workflow.go",
		"@internal/workflow.go",
		"internal/.git-like/keep.go",
		store.ContractPath(2),
	} {
		if got := store.StageReadProblem(project, planMarker, allowed); got != "" {
			t.Fatalf("Plan StageReadProblem(%q) = %q, want empty", allowed, got)
		}
	}

	for _, blocked := range []string{
		".git/config",
		".git",
		"gitconf.txt",
	} {
		got := store.StageReadProblem(project, planMarker, blocked)
		if got != ErrReadStageBlocked {
			t.Fatalf("Plan StageReadProblem(%q) = %q, want %q", blocked, got, ErrReadStageBlocked)
		}
	}
	for _, bookkeeping := range []string{filepath.Join(kickRun, "cwd.txt"), filepath.Join(kickRun, "state.json")} {
		if got := store.StageReadProblem(project, planMarker, bookkeeping); got != ErrReadRunBookkeeping {
			t.Fatalf("Plan StageReadProblem(%q) = %q, want %q", bookkeeping, got, ErrReadRunBookkeeping)
		}
	}
	if got := store.StageReadProblem(project, planMarker, "escape.txt"); got != "" {
		t.Fatalf("Plan StageReadProblem(a symlink to an outside file) = %q, want empty", got)
	}

	if got := store.StageReadProblem(project, planMarker, filepath.Join(agentDir, "auth.json")); got != ErrReadNotExist {
		t.Fatalf("Plan StageReadProblem(missing) = %q, want %q", got, ErrReadNotExist)
	}

	resMarker := spec.Marker{ID: id, Stage: 0}
	if got := store.StageReadProblem(project, resMarker, "internal/workflow.go"); got != "" {
		t.Fatalf("Research StageReadProblem(source) = %q, want empty: Research reads the project", got)
	}
	if got := store.StageReadProblem(project, resMarker, filepath.Join(project, ".git", "config")); got != ErrReadResearchBlocked {
		t.Fatalf("Research StageReadProblem(.git) = %q, want %q", got, ErrReadResearchBlocked)
	}
	if got := store.StageReadProblem(project, resMarker, filepath.Join(kickRun, "01_research", "output", "scout-1.md")); got != "" {
		t.Fatalf("Research StageReadProblem(scout-1.md) = %q, want empty", got)
	}
	if got := store.StageReadProblem(project, resMarker, store.ContractPath(0)); got != "" {
		t.Fatalf("Research StageReadProblem(contract) = %q, want empty", got)
	}
	for _, marker := range []spec.Marker{resMarker, planMarker} {
		if got := store.StageReadProblem(project, marker, filepath.Join(outside, "secret.txt")); got != "" {
			t.Fatalf("Stage %d StageReadProblem(a file outside the project) = %q, want empty", marker.Stage, got)
		}
	}
	otherRun := filepath.Join(store.RunDir("run-kick02"), "task.md")
	if err := store.WriteFile(otherRun, []byte("other\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, marker := range []spec.Marker{planMarker} {
		if got := store.StageReadProblem(project, marker, otherRun); got != ErrReadStageBlocked {
			t.Fatalf("Stage %d StageReadProblem(another run's task) = %q, want %q", marker.Stage, got, ErrReadStageBlocked)
		}
		if got := store.StageReadProblem(project, marker, store.Workspace()); got != ErrReadStageBlocked {
			t.Fatalf("Stage %d StageReadProblem(the endmin workspace) = %q, want %q", marker.Stage, got, ErrReadStageBlocked)
		}
	}
}

func TestGuardrails_VirtualPaths(t *testing.T) {
	agentDir := t.TempDir()
	project := t.TempDir()
	store := newStore(t, agentDir)
	id := "run-virt01"
	other := "run-virt02"
	root := store.RunDir(id)
	paths := map[string]string{
		filepath.Join(root, "cwd.txt"):                              project,
		filepath.Join(root, "state.json"):                           "{}\n",
		filepath.Join(root, "task.md"):                              "task\n",
		filepath.Join(root, "01_research", "output", "research.md"): "findings\n",
		filepath.Join(root, "02_design", "output", "design.md"):     "design\n",
		filepath.Join(store.RunDir(other), "task.md"):               "other\n",
	}
	for path, body := range paths {
		if err := store.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	planMarker := spec.Marker{ID: id, Stage: StagePlan}
	researchMarker := spec.Marker{ID: id, Stage: StageResearch}

	for _, allowed := range []string{
		filepath.Join(root, "task.md"),
		"@" + filepath.Join(root, "task.md"),
		filepath.Join(root, "01_research", "output", "research.md"),
		filepath.Join(root, "02_design", "output", "design.md"),
		store.ContractPath(StagePlan),
	} {
		if got := store.StageReadProblem(project, planMarker, allowed); got != "" {
			t.Fatalf("Plan StageReadProblem(%q) = %q, want empty", allowed, got)
		}
		if got := store.VirtualReadProblem(project, planMarker, allowed); got != "" {
			t.Fatalf("VirtualReadProblem(%q) = %q, want empty", allowed, got)
		}
	}
	if got := store.VirtualReadProblem(project, planMarker, filepath.Join(store.RunDir(other), "task.md")); got != ErrReadStageBlocked {
		t.Fatalf("VirtualReadProblem(other run) = %q, want %q", got, ErrReadStageBlocked)
	}
	if got := store.VirtualReadProblem(project, researchMarker, filepath.Join(store.RunDir(other), "task.md")); got != ErrReadResearchBlocked {
		t.Fatalf("research VirtualReadProblem(other run) = %q, want %q", got, ErrReadResearchBlocked)
	}
	// The run's own bookkeeping is refused as such, not as another run's.
	for _, marker := range []spec.Marker{planMarker, researchMarker} {
		for _, bookkeeping := range []string{filepath.Join(root, "cwd.txt"), filepath.Join(root, "state.json")} {
			if got := store.VirtualReadProblem(project, marker, bookkeeping); got != ErrReadRunBookkeeping {
				t.Fatalf("stage %d VirtualReadProblem(%q) = %q, want %q", marker.Stage, bookkeeping, got, ErrReadRunBookkeeping)
			}
		}
	}
	if got := store.StageReadProblem(project, researchMarker, filepath.Join(root, "01_research", "output", "research.md")); got != "" {
		t.Fatalf("research StageReadProblem(research.md) = %q, want empty", got)
	}

	escape := filepath.Join(store.Workspace(), "..", "workflow2", "task.md")
	if got := store.StageReadProblem(project, planMarker, escape); got != ErrReadNotExist {
		t.Fatalf("StageReadProblem(escape) = %q, want %q", got, ErrReadNotExist)
	}
	if got := store.VirtualReadProblem(project, planMarker, escape); got != ErrReadNotExist {
		t.Fatalf("VirtualReadProblem(escape) = %q, want %q", got, ErrReadNotExist)
	}
	if got := store.VirtualReadProblem(project, planMarker, filepath.Join(project, "task.md")); got != ErrReadNotExist {
		t.Fatalf("VirtualReadProblem(disk path) = %q, want %q", got, ErrReadNotExist)
	}
	if got := store.VirtualReadProblem(project, planMarker, filepath.Join(root, "missing.md")); got != ErrReadNotExist {
		t.Fatalf("VirtualReadProblem(missing) = %q, want %q", got, ErrReadNotExist)
	}

	for _, allowed := range []string{root, filepath.Join(store.Workspace(), "stages"), filepath.Join(store.Workspace(), "stages", "03_plan")} {
		if got := store.StageListProblem(project, planMarker, "ls", allowed); got != "" {
			t.Fatalf("StageListProblem(%q) = %q, want empty", allowed, got)
		}
	}
	for _, blocked := range []string{store.Workspace(), store.RunsDir(), store.RunDir(other)} {
		if got := store.StageListProblem(project, planMarker, "ls", blocked); got != ErrReadStageBlocked {
			t.Fatalf("StageListProblem(%q) = %q, want %q", blocked, got, ErrReadStageBlocked)
		}
	}
	for _, blocked := range []string{store.Workspace(), store.RunsDir()} {
		if got := store.StageListProblem(project, researchMarker, "grep", blocked); got != ErrListResearchBlocked {
			t.Fatalf("research StageListProblem(%q) = %q, want %q", blocked, got, ErrListResearchBlocked)
		}
	}
	if got := store.StageListProblem(project, planMarker, "ls", filepath.Join(store.Workspace(), "stages", "missing")); got != ErrReadNotExist {
		t.Fatalf("StageListProblem(missing) = %q, want %q", got, ErrReadNotExist)
	}
}

func TestGuardrails_StageListProblem(t *testing.T) {
	agentDir := t.TempDir()
	project := t.TempDir()
	outside := t.TempDir()
	root := filepath.Dir(project)
	store := newStore(t, agentDir)
	id := "run-list01"
	for _, dir := range []string{
		filepath.Join(project, "internal"),
		filepath.Join(outside, "nested"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.WriteFile(filepath.Join(store.RunDir(id), "cwd.txt"), []byte(project), 0o600); err != nil {
		t.Fatal(err)
	}

	marker := spec.Marker{ID: id, Stage: StageResearch}
	tests := []struct {
		name  string
		tool  string
		input string
		want  string
	}{
		{name: "ls outside", tool: "ls", input: outside},
		{name: "grep outside", tool: "grep", input: outside},
		{name: "find outside", tool: "find", input: filepath.Join(outside, "nested")},
		{name: "ls project", tool: "ls", input: project},
		{name: "ls project subdir", tool: "ls", input: filepath.Join(project, "internal")},
		{name: "ls empty input defaults to cwd", tool: "ls"},
		{name: "grep project", tool: "grep", input: project},
		{name: "grep ancestor of project", tool: "grep", input: root, want: ErrListResearchBlocked},
		{name: "find ancestor of project", tool: "find", input: root, want: ErrListResearchBlocked},
		{name: "ls ancestor of project", tool: "ls", input: root},
		{name: "grep workspace", tool: "grep", input: store.Workspace(), want: ErrListResearchBlocked},
		{name: "ls workspace", tool: "ls", input: store.Workspace(), want: ErrListResearchBlocked},
		{name: "grep runs", tool: "grep", input: store.RunsDir(), want: ErrListResearchBlocked},
		{name: "ls runs", tool: "ls", input: store.RunsDir(), want: ErrListResearchBlocked},
		{name: "missing path", tool: "ls", input: filepath.Join(outside, "missing"), want: ErrReadNotExist},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := store.StageListProblem(project, marker, tt.tool, tt.input); got != tt.want {
				t.Fatalf("StageListProblem(%s, %q) = %q, want %q", tt.tool, tt.input, got, tt.want)
			}
		})
	}
	for _, stage := range []int{StagePlan, StageExecute} {
		if got := store.StageListProblem(project, spec.Marker{ID: id, Stage: stage}, "ls", outside); got != ErrReadStageBlocked {
			t.Fatalf("Stage %d StageListProblem(ls outside) = %q, want %q", stage, got, ErrReadStageBlocked)
		}
	}
}

func TestResolveInputExpandsHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cwd := filepath.Join(t.TempDir(), "cwd")
	absolute := filepath.Join(t.TempDir(), "notes.md")
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "tilde only", raw: "~", want: home},
		{name: "tilde path", raw: "~/notes.md", want: filepath.Join(home, "notes.md")},
		{name: "unknown user", raw: "~someone/notes.md", want: filepath.Join(cwd, "~someone/notes.md")},
		{name: "absolute", raw: absolute, want: absolute},
		{name: "relative", raw: "notes.md", want: filepath.Join(cwd, "notes.md")},
		{name: "empty", raw: "", want: cwd},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ResolveInput(cwd, tt.raw); got != tt.want {
				t.Fatalf("ResolveInput(%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}

func TestGuardrails_ReceiptsAndResearchInputs(t *testing.T) {
	agentDir := t.TempDir()
	store := newStore(t, agentDir)
	fake := testkit.NewFakePorts(agentDir, t.TempDir())
	id := "run-abc123"

	if store.HasWorkerReceipt(fake, id, "discover") {
		t.Fatal("expected false before any receipts")
	}
	fake.AppendEntry(WorkerReceiptType, map[string]any{
		"runId":    id,
		"stage":    "discover",
		"artifact": "research.md",
		"model":    "glm",
	})
	if !store.HasWorkerReceipt(fake, id, "discover") {
		t.Fatal("expected discover receipt to be found")
	}
	if store.HasWorkerReceipt(fake, id, "review") {
		t.Fatal("expected review receipt to be false")
	}
	if store.HasWorkerReceipt(fake, "run-other1", "discover") {
		t.Fatal("expected other runId receipt to be false")
	}

	researchOut := store.StageOutput(id, StageResearch)
	firstPass := filepath.Join(researchOut, "scout.md")
	secondPass := filepath.Join(researchOut, "scout-11111111-2222-4333-8444-555555555555.md")
	for _, artifact := range []string{
		firstPass,
		secondPass,
		firstPass,
		filepath.Join(agentDir, "unrelated.md"),
		filepath.Join(agentDir, "scout.md"),
		filepath.Join(researchOut, "sub", "scout.md"),
		filepath.Join(researchOut, "scout-bad.md"),
	} {
		fake.AppendEntry(WorkerReceiptType, map[string]any{
			"runId":    id,
			"stage":    "discover",
			"artifact": artifact,
			"model":    "glm",
		})
	}
	got := store.ResearchInputs(fake, id)
	want := []string{firstPass, secondPass}
	if !slices.Equal(got, want) {
		t.Fatalf("ResearchInputs = %v, want %v", got, want)
	}
}

func TestCreateRunAndNotes(t *testing.T) {
	agentDir := t.TempDir()
	project := t.TempDir()
	store := newStore(t, agentDir)

	priorFile := filepath.Join(t.TempDir(), "execution.md")
	if err := os.WriteFile(priorFile, []byte("prior findings\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	id, root, err := store.CreateRun(CreateRunOpts{
		Cwd:     project,
		Task:    "Fix retry handling",
		Context: "  Findings from audit  ",
		Stage:   StagePlan,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !ValidRunID(id) {
		t.Fatalf("CreateRun id = %q does not match run-XXXXXX", id)
	}
	info, err := store.Stat(root)
	if err != nil || !info.IsDir() {
		t.Fatalf("run dir stat = %v, %v", info, err)
	}

	cwdData, err := store.ReadFile(filepath.Join(root, "cwd.txt"))
	if err != nil || string(cwdData) != project {
		t.Fatalf("cwd.txt = %q, err = %v", cwdData, err)
	}
	taskData, err := store.ReadFile(filepath.Join(root, "task.md"))
	if err != nil {
		t.Fatal(err)
	}
	wantTask := "Fix retry handling\n"
	if string(taskData) != wantTask {
		t.Fatalf("task.md = %q, want %q", taskData, wantTask)
	}
	// A run never carries a prior handoff file any more: persistent memory is
	// the carry-forward mechanism and it lives outside the project.
	if _, err := store.ReadFile(filepath.Join(root, "prior.md")); err == nil {
		t.Fatalf("CreateRun must not write prior.md")
	}
	seedData, err := store.ReadFile(store.ArtifactPath(id, StageResearch))
	if err != nil || string(seedData) != "Findings from audit\n" {
		t.Fatalf("seed artifact = %q, err = %v", seedData, err)
	}

	if _, err := store.AppendNote(id, "overrides.md", "- (Design) first\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendNote(id, "overrides.md", "- (Plan) second\n"); err != nil {
		t.Fatal(err)
	}
	ovData, err := store.ReadFile(filepath.Join(root, "overrides.md"))
	if err != nil || string(ovData) != "- (Design) first\n- (Plan) second\n" {
		t.Fatalf("overrides.md = %q, err = %v", ovData, err)
	}

	if _, err := store.CopyRecovery(id, 2, priorFile); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CopyRecovery(id, 1, priorFile); err != nil {
		t.Fatal(err)
	}
	recs, err := store.RecoveryPaths(id)
	if err != nil {
		t.Fatal(err)
	}
	wantRecs := []string{
		filepath.Join(root, "recovery-1.md"),
		filepath.Join(root, "recovery-2.md"),
	}
	if !slices.Equal(recs, wantRecs) {
		t.Fatalf("RecoveryPaths = %v, want %v", recs, wantRecs)
	}
}

func TestUpdateStateSerializesConcurrentPatches(t *testing.T) {
	store := newStore(t, t.TempDir())
	id, root, err := store.CreateRun(CreateRunOpts{Cwd: t.TempDir(), Task: "task"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveState(id, State{SessionID: "sess-1"}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	failures := make(chan error, 20)
	for range 20 {
		wg.Go(func() {
			if _, err := store.UpdateState(id, func(st *State) { st.Recoveries++ }); err != nil {
				failures <- err
			}
		})
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}
	got, err := store.ReadState(id)
	if err != nil || got.Recoveries != 20 || got.SessionID != "sess-1" {
		t.Fatalf("ReadState = %+v (%v), want 20 recoveries", got, err)
	}
	for _, name := range []string{"cwd.txt", "task.md"} {
		info, err := store.Stat(filepath.Join(root, name))
		if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
			t.Fatalf("%s mode: %v %v", name, info, err)
		}
	}
	if _, err := store.UpdateState("run-missing", func(st *State) { st.Recoveries++ }); err == nil || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("UpdateState on a missing run = %v, want a not-exist error naming state.json", err)
	}
	if _, err := os.Stat(filepath.Join(store.AgentDir, locksDirName, "run-missing.state.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a missing run must not gain a lock file: %v", err)
	}
}

func TestAdvanceLock(t *testing.T) {
	store := newStore(t, t.TempDir())
	id, _, err := store.CreateRun(CreateRunOpts{Cwd: t.TempDir(), Task: "task"})
	if err != nil {
		t.Fatal(err)
	}

	release, err := store.AcquireAdvanceLock(id)
	if err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(store.AgentDir, locksDirName, id+".advance.lock")
	info, err := os.Stat(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 && runtime.GOOS != "windows" {
		t.Fatalf("advance.lock mode = %o, want 0600", info.Mode().Perm())
	}

	if _, err := store.AcquireAdvanceLock(id); !errors.Is(err, fileio.ErrLocked) {
		t.Fatalf("expected ErrLocked on held lock, got %v", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("the lock file must stay in place: %v", err)
	}

	release2, err := store.AcquireAdvanceLock(id)
	if err != nil {
		t.Fatalf("expected re-acquire after release, got %v", err)
	}
	if err := release2(); err != nil {
		t.Fatal(err)
	}
}

func TestAdvanceLockIgnoresStaleFile(t *testing.T) {
	store := newStore(t, t.TempDir())
	id, _, err := store.CreateRun(CreateRunOpts{Cwd: t.TempDir(), Task: "task"})
	if err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(store.AgentDir, locksDirName, id+".advance.lock")
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	release, err := store.AcquireAdvanceLock(id)
	if err != nil {
		t.Fatalf("a stale lock file must not block: %v", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
}

func TestSaveAndReadHandoff(t *testing.T) {
	store := newStore(t, t.TempDir())
	id, _, err := store.CreateRun(CreateRunOpts{Cwd: t.TempDir(), Task: "task"})
	if err != nil {
		t.Fatal(err)
	}

	largeBody := strings.Repeat("a", 100*1024)
	path := store.ArtifactPath(id, StageResearch)
	if err := store.WriteFile(path, []byte(largeBody+"\n"), 0o600); err != nil {
		t.Fatalf("expected handoff to save, got %v", err)
	}
	info, err := store.Stat(path)
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("handoff stat mode = %v, err = %v", info, err)
	}

	gotPath, gotText, err := store.ReadHandoff(id, StageResearch)
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != path || gotText != largeBody+"\n" {
		t.Fatalf("ReadHandoff mismatch: path=%q len=%d", gotPath, len(gotText))
	}

	if err := store.WriteFile(path, []byte("   \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.ReadHandoff(id, StageResearch); err == nil || err.Error() != ErrReadHandoffInvalid {
		t.Fatalf("expected invalid handoff on whitespace file, got %v", err)
	}

	if err := store.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteFile(filepath.Join(path, "nested.md"), []byte("# ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.ReadHandoff(id, StageResearch); err == nil || err.Error() != ErrReadHandoffInvalid {
		t.Fatalf("expected directory handoff rejection, got %v", err)
	}
}

func TestAppendAndReadMetricsRoundTrip(t *testing.T) {
	store := newStore(t, t.TempDir())
	id, _, err := store.CreateRun(CreateRunOpts{Cwd: t.TempDir(), Task: "task"})
	if err != nil {
		t.Fatal(err)
	}
	ts := time.Unix(1_700_000_000, 0).UTC()
	callData, err := json.Marshal(metrics.CallRecord{PromptTokens: 120, CompletionTokens: 30})
	if err != nil {
		t.Fatal(err)
	}
	toolData, err := json.Marshal(metrics.ToolRecord{Name: "read_file", Status: "ok", ResultBytes: 64})
	if err != nil {
		t.Fatal(err)
	}
	records := []metrics.Envelope{
		{Timestamp: ts, Kind: "call", Scope: metrics.CallScope{RunID: id, SessionID: "sess-1"}, Data: callData},
		{Timestamp: ts.Add(time.Second), Kind: "tool", Scope: metrics.CallScope{RunID: id, SessionID: "sess-1"}, Data: toolData},
	}
	for _, record := range records {
		if err := store.AppendMetric(id, record); err != nil {
			t.Fatalf("AppendMetric(%s): %v", record.Kind, err)
		}
	}
	got, err := store.ReadMetrics(id)
	if err != nil {
		t.Fatalf("ReadMetrics: %v", err)
	}
	if len(got) != len(records) {
		t.Fatalf("ReadMetrics returned %d records, want %d (one per appended line)", len(got), len(records))
	}
	for i, want := range records {
		if got[i].Kind != want.Kind || !got[i].Timestamp.Equal(want.Timestamp) || got[i].Scope != want.Scope {
			t.Fatalf("record %d = %+v, want %+v", i, got[i], want)
		}
		if string(got[i].Data) != string(want.Data) {
			t.Fatalf("record %d data = %s, want %s", i, got[i].Data, want.Data)
		}
	}
}

func TestAppendAndReadMetricsRejectInvalidRunID(t *testing.T) {
	store := newStore(t, t.TempDir())
	for _, id := range []string{"", "../bad"} {
		if err := store.AppendMetric(id, metrics.Envelope{Kind: "call"}); err == nil && id != "" {
			t.Fatalf("AppendMetric(%q) succeeded, want an invalid run id error", id)
		}
		if _, err := store.ReadMetrics(id); err == nil {
			t.Fatalf("ReadMetrics(%q) succeeded, want an invalid run id error", id)
		}
	}
}

func TestReadMetricsWithoutAFileReturnsNothing(t *testing.T) {
	store := newStore(t, t.TempDir())
	id, _, err := store.CreateRun(CreateRunOpts{Cwd: t.TempDir(), Task: "task"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.ReadMetrics(id)
	if err != nil || got != nil {
		t.Fatalf("ReadMetrics on a run with no metrics.jsonl = (%v, %v), want (nil, nil)", got, err)
	}
}

func TestAppendMetricSerializesConcurrentWriters(t *testing.T) {
	store := newStore(t, t.TempDir())
	id, _, err := store.CreateRun(CreateRunOpts{Cwd: t.TempDir(), Task: "task"})
	if err != nil {
		t.Fatal(err)
	}
	const writers = 24
	envelopes := func(worker int) metrics.Envelope {
		data, err := json.Marshal(metrics.CallRecord{PromptTokens: int64(worker + 1)})
		if err != nil {
			t.Fatal(err)
		}
		return metrics.Envelope{Timestamp: time.Unix(int64(worker), 0).UTC(), Kind: "call", Data: data}
	}
	var wg sync.WaitGroup
	failures := make(chan error, writers)
	for worker := range writers {
		wg.Go(func() {
			if err := store.AppendMetric(id, envelopes(worker)); err != nil {
				failures <- err
			}
		})
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}
	got, err := store.ReadMetrics(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != writers {
		t.Fatalf("ReadMetrics returned %d records, want %d (one per concurrent writer)", len(got), writers)
	}
	seen := make(map[int64]bool, writers)
	for i, env := range got {
		var call metrics.CallRecord
		if err := json.Unmarshal(env.Data, &call); err != nil {
			t.Fatalf("record %d data is not a CallRecord (%v): %s", i, err, env.Data)
		}
		seen[call.PromptTokens] = true
	}
	for worker := range writers {
		if !seen[int64(worker+1)] {
			t.Fatalf("the metrics miss the record from writer %d", worker)
		}
	}
}

func TestListRunsReturnsStoredRunIDsSorted(t *testing.T) {
	store := newStore(t, t.TempDir())
	empty, err := store.ListRuns()
	if err != nil || len(empty) != 0 {
		t.Fatalf("ListRuns on a fresh store = (%v, %v), want empty", empty, err)
	}
	idA, _, err := store.CreateRun(CreateRunOpts{Cwd: t.TempDir(), Task: "a"})
	if err != nil {
		t.Fatal(err)
	}
	idB, _, err := store.CreateRun(CreateRunOpts{Cwd: t.TempDir(), Task: "b"})
	if err != nil {
		t.Fatal(err)
	}
	// A stray directory that is not a run id must not show up in the listing.
	if err := store.WriteFile(store.RunsDir()+"/not-a-run/state.json", []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := store.ListRuns()
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	want := []string{idA, idB}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("ListRuns = %v, want %v sorted", got, want)
	}
}

func TestStoreSurfacesOpenError(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "agent")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	store := New(blocker, testContracts(t))
	t.Cleanup(func() {
		if err := store.Close(); err == nil {
			t.Fatal("close without an open store must surface the open error")
		}
	})
	if _, err := store.ReadFile(store.ContractPath(0)); err == nil {
		t.Fatal("ReadFile without a store must surface the open error")
	}
	if _, err := store.Stat(store.RunDir("run-abcdef")); err == nil {
		t.Fatal("Stat without a store must surface the open error")
	}
}

func TestRemovingARunRemovesItsMetrics(t *testing.T) {
	store := newStore(t, t.TempDir())
	id, _, err := store.CreateRun(CreateRunOpts{Cwd: t.TempDir(), Task: "task"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AppendMetric(id, metrics.Envelope{Kind: "call", Data: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if err := store.Remove(store.RunDir(id)); err != nil {
		t.Fatal(err)
	}
	if got, err := store.ReadMetrics(id); err != nil || len(got) != 0 {
		t.Fatalf("ReadMetrics after removing the run = %d records, %v; want none", len(got), err)
	}
}

func BenchmarkAppendMetricToALongRun(b *testing.B) {
	store := newStore(b, b.TempDir())
	id, _, err := store.CreateRun(CreateRunOpts{Cwd: b.TempDir(), Task: "task"})
	if err != nil {
		b.Fatal(err)
	}
	record := metrics.Envelope{Kind: "tool", Scope: metrics.CallScope{RunID: id}, Data: json.RawMessage(`{"name":"read_file","status":"ok","duration":1000,"resultBytes":4096}`)}
	for range 2000 {
		if err := store.AppendMetric(id, record); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := store.AppendMetric(id, record); err != nil {
			b.Fatal(err)
		}
	}
}

func TestMetricHistoryOutlivesRunsAndIsPrunedByAge(t *testing.T) {
	store := newStore(t, t.TempDir())
	id, _, err := store.CreateRun(CreateRunOpts{Cwd: t.TempDir(), Task: "task"})
	if err != nil {
		t.Fatal(err)
	}
	old := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	recent := old.Add(30 * 24 * time.Hour)
	appends := []struct {
		run string
		env metrics.Envelope
	}{
		{id, metrics.Envelope{Timestamp: old, Kind: "call", Scope: metrics.CallScope{RunID: id}, Data: json.RawMessage(`{}`)}},
		{"", metrics.Envelope{Timestamp: recent, Kind: "tool", Scope: metrics.CallScope{SessionID: "chat"}, Data: json.RawMessage(`{}`)}},
	}
	for _, a := range appends {
		if err := store.AppendMetric(a.run, a.env); err != nil {
			t.Fatalf("AppendMetric(%q): %v", a.run, err)
		}
	}
	if err := store.Remove(store.RunDir(id)); err != nil {
		t.Fatalf("Remove run: %v", err)
	}
	got, err := store.ReadMetricHistory(time.Time{})
	if err != nil || len(got) != 2 || got[0].Kind != "call" || got[1].Scope.SessionID != "chat" {
		t.Fatalf("history after the run was removed = %+v (%v), want the run's call and the chat's tool, oldest first", got, err)
	}
	if since, _ := store.ReadMetricHistory(recent); len(since) != 1 {
		t.Fatalf("history since the recent record = %d records, want 1", len(since))
	}
	removed, err := store.PruneMetricHistory(old.Add(24 * time.Hour))
	if err != nil || removed != 1 {
		t.Fatalf("PruneMetricHistory = (%d, %v), want the 1 older record", removed, err)
	}
	if left, _ := store.ReadMetricHistory(time.Time{}); len(left) != 1 || left[0].Kind != "tool" {
		t.Fatalf("history after pruning = %+v, want only the recent tool", left)
	}
}

const (
	standingRun   = "run-stand1"
	standingPlan  = "## Steps\n1. Add alpha-step.\n2. Add beta-step.\n3. Add gamma-step.\n"
	standingCheck = "evidence/2-" + EvidenceCheck + ".md"
)

func saveStanding(t *testing.T, store Store, id string, st State, notes map[string]string) {
	t.Helper()
	if err := store.SaveState(id, st); err != nil {
		t.Fatal(err)
	}
	for name, text := range notes {
		if _, err := store.WriteNote(id, name, text); err != nil {
			t.Fatal(err)
		}
	}
}

func workingContext(t *testing.T, store Store, id string, steered ...working.Correction) string {
	t.Helper()
	text, err := store.WorkingContext(id, working.Input{Steered: steered})
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func planNote(t *testing.T, store Store, id string) string {
	t.Helper()
	name, err := filepath.Rel(store.RunDir(id), store.ArtifactPath(id, StagePlan))
	if err != nil {
		t.Fatal(err)
	}
	return name
}

func TestWorkingContextSurvivesARestart(t *testing.T) {
	agentDir := t.TempDir()
	store := newStore(t, agentDir)
	saveStanding(t, store, standingRun, State{Stage: StageExecute, PlanApprovals: map[int]bool{1: true}, Stalled: "the tree did not change"}, map[string]string{
		TaskNote:                              "Speed up the parser\n",
		OverridesNote:                         "- (Plan) keep the public API\n",
		TouchedNote:                           "parse file.go\n",
		planNote(t, store, standingRun):       standingPlan,
		"evidence/1-" + EvidenceCheck + ".md": "# Old check\n",
		standingCheck:                         "# Checks failed\n- fail parser\n- log noise\n",
	})
	before := workingContext(t, store, standingRun)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := newStore(t, agentDir)
	t.Cleanup(func() { _ = reopened.Close() })
	after := workingContext(t, reopened, standingRun)
	if after != before {
		t.Fatalf("after the restart = %q, want what stood before it: %q", after, before)
	}
	for _, want := range []string{"Speed up the parser", "keep the public API", "step 2 of 3: 2. Add beta-step.\n", "step 3 of 3: 3. Add gamma-step.\n", "- parse file.go\n", "- Checks failed\n- fail parser\n", "the tree did not change", store.ArtifactPath(standingRun, StagePlan)} {
		if !strings.Contains(after, want) {
			t.Errorf("no %q after the restart:\n%s", want, after)
		}
	}
	for _, stale := range []string{"step 1 of 3", "Old check", "log noise"} {
		if strings.Contains(after, stale) {
			t.Errorf("%q is settled or superseded, but is still shown:\n%s", stale, after)
		}
	}
}

func TestARunSavedWithAnApprovedStepCountKeepsThoseStepsSettled(t *testing.T) {
	store := newStore(t, t.TempDir())
	t.Cleanup(func() { _ = store.Close() })
	saveStanding(t, store, standingRun, State{}, map[string]string{
		"state.json":                    `{"stage":3,"planApproved":2}`,
		planNote(t, store, standingRun): standingPlan,
	})
	got := workingContext(t, store, standingRun)
	if !strings.Contains(got, "step 3 of 3: ") || strings.Contains(got, "step 2 of 3: ") {
		t.Fatalf("working context = %q, want the two counted steps settled and the third pending", got)
	}
}

func TestWorkingContextNamesWhatBlockedTheRunBeforeARecovery(t *testing.T) {
	store := newStore(t, t.TempDir())
	t.Cleanup(func() { _ = store.Close() })
	saveStanding(t, store, standingRun, State{Stage: StageResearch, Recoveries: 2}, map[string]string{
		recoveryNote(1): "## Remaining risks\n- the first obstacle\n",
		recoveryNote(2): "## Remaining risks\n- the cache is not locked\n",
	})
	if got := workingContext(t, store, standingRun); !strings.Contains(got, "- the cache is not locked\n") || strings.Contains(got, "the first obstacle") {
		t.Fatalf("working context = %q, want the obstacle of the latest recovery only", got)
	}
}

func TestWorkingContextKeepsRunsApart(t *testing.T) {
	store := newStore(t, t.TempDir())
	t.Cleanup(func() { _ = store.Close() })
	other := "run-stand2"
	saveStanding(t, store, standingRun, State{Stage: StagePlan}, map[string]string{TaskNote: "Speed up the parser\n"})
	saveStanding(t, store, other, State{Stage: StageExecute, Stalled: "foreign stall"}, map[string]string{
		TaskNote: "Rename the logger\n", OverridesNote: "- (Plan) foreign correction\n", TouchedNote: "foreign.go\n", standingCheck: "# Foreign check\n",
	})
	got := workingContext(t, store, standingRun)
	if !strings.Contains(got, "Speed up the parser") || strings.Contains(strings.ToLower(got), "foreign") || strings.Contains(got, "logger") || strings.Contains(got, other) {
		t.Fatalf("working context = %q, want only the records of %s", got, standingRun)
	}
}

func TestWorkingContextStaysWithinOnePartHoweverMuchTheRunRecorded(t *testing.T) {
	spill.Use(spill.Dir(t.TempDir()))
	store := newStore(t, t.TempDir())
	t.Cleanup(func() { _ = store.Close() })
	var record base.TextBuffer
	for i := range 2000 {
		record.Addf("- (Plan) line %d of a record that goes on for a while\n", i)
	}
	long := record.String()
	saveStanding(t, store, standingRun, State{Stage: StageExecute, PassReviewPending: long, PassReviewFiles: strings.Fields(long), Stalled: long}, map[string]string{
		TaskNote: long, OverridesNote: long, TouchedNote: long, RedoNote(Stages[StageExecute]): long,
		planNote(t, store, standingRun): "## Steps\n" + long, standingCheck: "# Checks\n" + strings.Repeat("- fail parser\n", 2000),
	})
	got := workingContext(t, store, standingRun, working.Correction{At: time.Unix(1, 0), Text: "the last word"})
	if len(got) > ReadMorePartBytes-500 {
		t.Fatalf("working context is %d bytes, want it to leave room in the %d of one part", len(got), ReadMorePartBytes)
	}
	if !strings.Contains(got, "- the last word\n") {
		t.Fatalf("working context = %q, want the latest correction kept whole", got)
	}
}

func TestWorkingContextShowsTheDecisionsOfThePlan(t *testing.T) {
	store := newStore(t, t.TempDir())
	t.Cleanup(func() { _ = store.Close() })
	saveStanding(t, store, standingRun, State{Stage: StageExecute}, map[string]string{
		TaskNote: "Speed up the parser\n", planNote(t, store, standingRun): "## Decisions\n- stream the tokens\n",
	})
	if got := workingContext(t, store, standingRun); !strings.Contains(got, "- stream the tokens\n") {
		t.Fatalf("working context = %q, want the decisions of the plan", got)
	}
}

// Earlier releases saved runs in a Design stage, as stage 1.
func TestARunSavedInDesignGoesOnInPlan(t *testing.T) {
	store := newStore(t, t.TempDir())
	t.Cleanup(func() { _ = store.Close() })
	saveStanding(t, store, standingRun, State{Stage: stageDesign, Outcome: OutcomeAdvance, Jump: new(stageDesign)}, map[string]string{TaskNote: "Speed up the parser\n"})
	st, err := store.ReadState(standingRun)
	if err != nil {
		t.Fatal(err)
	}
	if st.Stage != StagePlan || st.Outcome != "" || st.Jump == nil || *st.Jump != StagePlan {
		t.Fatalf("state = %+v, want Plan without the outcome of Design", st)
	}
	marker, ok := MarkerOf([]json.RawMessage{json.RawMessage(`{"id":"` + standingRun + `","stage":1}`)})
	if !ok || marker.Stage != StagePlan {
		t.Fatalf("marker = %+v %t, want Plan", marker, ok)
	}
	if stage, ok := StageIndex("design"); !ok || stage != StagePlan {
		t.Fatalf("StageIndex(design) = %d %t, want Plan", stage, ok)
	}
}

func TestPlanStartsFromTheDesignOfAnOlderRunWhileItStands(t *testing.T) {
	store := newStore(t, t.TempDir())
	t.Cleanup(func() { _ = store.Close() })
	saveStanding(t, store, standingRun, State{Stage: StagePlan}, map[string]string{TaskNote: "Speed up the parser\n"})
	start := time.Unix(1000, 0)
	for _, tc := range []struct {
		name       string
		researched time.Time
		want, not  string
	}{
		{"design after the research", start.Add(-time.Minute), "handoff-design", "handoff-research"},
		{"research done again", start.Add(time.Minute), "handoff-research", "handoff-design"},
	} {
		if err := store.FS.WriteTree([]VFSEntry{
			{Path: store.ArtifactPath(standingRun, StageResearch), Data: []byte("## Findings\nnone\n"), Mode: 0o600, MTime: tc.researched},
			{Path: store.ArtifactPath(standingRun, stageDesign), Data: []byte("## Decisions\n- stream the tokens\n"), Mode: 0o600, MTime: start},
		}); err != nil {
			t.Fatal(err)
		}
		kickoff, err := store.Kickoff(standingRun, StagePlan, nil, working.Input{})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(kickoff, "<"+tc.want) || strings.Contains(kickoff, "<"+tc.not) {
			t.Fatalf("%s: kickoff = %q, want %s and not %s", tc.name, kickoff, tc.want, tc.not)
		}
	}
}

func TestKickoffCarriesWhatItsFilesDoNotSay(t *testing.T) {
	store := newStore(t, t.TempDir())
	t.Cleanup(func() { _ = store.Close() })
	saveStanding(t, store, standingRun, State{Stage: StageExecute, PlanApprovals: map[int]bool{1: true, 2: true}}, map[string]string{
		TaskNote: "Speed up the parser\n", planNote(t, store, standingRun): standingPlan,
	})
	kickoff, err := store.Kickoff(standingRun, StageExecute, nil, working.Input{})
	if err != nil {
		t.Fatal(err)
	}
	_, standing, found := strings.Cut(kickoff, working.Open)
	if !found || !strings.Contains(standing, "step 3 of 3: 3. Add gamma-step.\n") || strings.Contains(standing, "step 2 of 3") {
		t.Fatalf("kickoff ends with %q, want the one step that is left", standing)
	}
	if strings.Contains(standing, "Speed up the parser") {
		t.Fatalf("kickoff ends with %q, want no second copy of the task it already holds", standing)
	}
}
