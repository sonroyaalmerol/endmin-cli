package workflow

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports/portstest"
	"github.com/sonroyaalmerol/endmin-cli/internal/filelock"
)

func TestGuardrails_Kickoff(t *testing.T) {
	agentDir := t.TempDir()
	store := New(agentDir)
	id := "run-kick01"
	kickRun := store.RunDir(id)
	if _, err := store.WriteNote(id, "state.json", "{}\n"); err != nil {
		t.Fatal(err)
	}
	plain, err := store.Kickoff(id, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plain, "previous handoff: "+filepath.Join(kickRun, "02_design", "output", "design.md")) {
		t.Fatalf("missing previous handoff in kickoff: %q", plain)
	}
	extra, err := store.Kickoff(id, 2, []string{" first ", "  ", "second"})
	if err != nil || extra != plain+" first second" {
		t.Fatal(extra, err)
	}
	if !strings.Contains(plain, "never wait for the operator") {
		t.Fatalf("missing autonomous tail in kickoff: %q", plain)
	}
	if !strings.Contains(plain, fmt.Sprintf(KickoffStoreFmt, store.Workspace())) {
		t.Fatalf("missing the store sentence in kickoff: %q", plain)
	}
	if strings.Contains(plain, "Recovery pass") || strings.Contains(plain, "overrides") {
		t.Fatalf("unexpected recovery or overrides in plain kickoff: %q", plain)
	}
	wantPlain := "Endmin Plan (run-kick01). Read this stage contract: " +
		filepath.Join(agentDir, "workflows", "workflow", "stages", "03_plan", "CONTEXT.md") +
		". Task: " + filepath.Join(kickRun, "task.md") +
		"; previous handoff: " + filepath.Join(kickRun, "02_design", "output", "design.md") +
		". " + fmt.Sprintf(KickoffStoreFmt, store.Workspace()) + " " + fmt.Sprintf(KickoffOutcomesFmt, "advance, blocked") + " " + KickoffTail
	if plain != wantPlain {
		t.Fatalf("plain kickoff mismatch:\ngot:  %q\nwant: %q", plain, wantPlain)
	}

	if _, err := store.WriteNote(id, "recovery-1.md", "blocked\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.WriteNote(id, "overrides.md", "- prefer X\n"); err != nil {
		t.Fatal(err)
	}
	recovering, err := store.Kickoff(id, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(recovering, "Recovery pass: earlier attempts were blocked. Read "+filepath.Join(kickRun, "recovery-1.md")) {
		t.Fatalf("missing recovery pass in kickoff: %q", recovering)
	}
	if !strings.Contains(recovering, "overrides take precedence over contract defaults: read "+filepath.Join(kickRun, "overrides.md")) {
		t.Fatalf("missing overrides in kickoff: %q", recovering)
	}
	if strings.Contains(recovering, "previous handoff") {
		t.Fatalf("unexpected previous handoff in stage 0 kickoff: %q", recovering)
	}
	if strings.Contains(recovering, "continues an earlier run") {
		t.Fatalf("unexpected prior run in kickoff: %q", recovering)
	}

	if _, err := store.WriteNote(id, "prior.md", "audit\n"); err != nil {
		t.Fatal(err)
	}
	withPrior, err := store.Kickoff(id, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(withPrior, "continues an earlier run; its findings are in "+filepath.Join(kickRun, "prior.md")) {
		t.Fatalf("missing prior.md in kickoff: %q", withPrior)
	}
	wantFull := "Endmin Research (run-kick01). Read this stage contract: " +
		filepath.Join(agentDir, "workflows", "workflow", "stages", "01_research", "CONTEXT.md") +
		". Task: " + filepath.Join(kickRun, "task.md") + ". " +
		"Recovery pass: earlier attempts were blocked. Read " + filepath.Join(kickRun, "recovery-1.md") + " and find a different safe approach that resolves those blockers; do not repeat a rejected approach. " +
		"This continues an earlier run; its findings are in " + filepath.Join(kickRun, "prior.md") + ". " +
		"Operator overrides take precedence over contract defaults: read " + filepath.Join(kickRun, "overrides.md") + ". " +
		fmt.Sprintf(KickoffStoreFmt, store.Workspace()) + " " + fmt.Sprintf(KickoffOutcomesFmt, "advance, fast, done, blocked") + " " + KickoffTail
	if withPrior != wantFull {
		t.Fatalf("full kickoff mismatch:\ngot:  %q\nwant: %q", withPrior, wantFull)
	}
}

func TestGuardrails_StageReadProblem(t *testing.T) {
	agentDir := t.TempDir()
	project := t.TempDir()
	outside := t.TempDir()
	store := New(agentDir)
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

	planMarker := ports.Marker{ID: id, Stage: 2}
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

	if got := store.StageReadProblem(project, ports.Marker{ID: id, Stage: 1}, filepath.Join(project, "internal", "workflow.go")); got != "" {
		t.Fatalf("Design StageReadProblem(project file) = %q, want empty", got)
	}

	for _, blocked := range []string{
		".git/config",
		".git",
		filepath.Join(kickRun, "cwd.txt"),
		filepath.Join(kickRun, "state.json"),
		"gitconf.txt",
	} {
		got := store.StageReadProblem(project, planMarker, blocked)
		if got != ErrReadStageBlocked {
			t.Fatalf("Plan StageReadProblem(%q) = %q, want %q", blocked, got, ErrReadStageBlocked)
		}
	}
	if got := store.StageReadProblem(project, planMarker, "escape.txt"); got != "" {
		t.Fatalf("Plan StageReadProblem(a symlink to an outside file) = %q, want empty", got)
	}

	if got := store.StageReadProblem(project, planMarker, filepath.Join(agentDir, "auth.json")); got != ErrReadNotExist {
		t.Fatalf("Plan StageReadProblem(missing) = %q, want %q", got, ErrReadNotExist)
	}

	resMarker := ports.Marker{ID: id, Stage: 0}
	if got := store.StageReadProblem(project, resMarker, "internal/workflow.go"); !strings.Contains(got, "through discover_worker") || got != ErrReadResearchBlocked {
		t.Fatalf("Research StageReadProblem(source) = %q, want %q", got, ErrReadResearchBlocked)
	}
	if got := store.StageReadProblem(project, resMarker, filepath.Join(kickRun, "01_research", "output", "scout-1.md")); got != "" {
		t.Fatalf("Research StageReadProblem(scout-1.md) = %q, want empty", got)
	}
	if got := store.StageReadProblem(project, resMarker, store.ContractPath(0)); got != "" {
		t.Fatalf("Research StageReadProblem(contract) = %q, want empty", got)
	}
	for _, marker := range []ports.Marker{resMarker, {ID: id, Stage: StageDesign}, planMarker} {
		if got := store.StageReadProblem(project, marker, filepath.Join(outside, "secret.txt")); got != "" {
			t.Fatalf("Stage %d StageReadProblem(a file outside the project) = %q, want empty", marker.Stage, got)
		}
	}
	otherRun := filepath.Join(store.RunDir("run-kick02"), "task.md")
	if err := store.WriteFile(otherRun, []byte("other\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, marker := range []ports.Marker{{ID: id, Stage: StageDesign}, planMarker} {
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
	store := New(agentDir)
	id := "run-virt01"
	other := "run-virt02"
	root := store.RunDir(id)
	paths := map[string]string{
		filepath.Join(root, "cwd.txt"):                                project,
		filepath.Join(root, "state.json"):                             "{}\n",
		filepath.Join(root, "task.md"):                                "task\n",
		filepath.Join(root, "01_research", "output", "research.md"):   "findings\n",
		filepath.Join(root, "02_design", "output", "design.md"):       "design\n",
		filepath.Join(root, "knowledge", "index.md"):                  "map\n",
		filepath.Join(root, "knowledge", "entities", "file-store.md"): "entity\n",
		filepath.Join(root, "knowledge", "chunks", "1.md"):            "chunk\n",
		filepath.Join(store.RunDir(other), "task.md"):                 "other\n",
	}
	for path, body := range paths {
		if err := store.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	planMarker := ports.Marker{ID: id, Stage: StagePlan}
	researchMarker := ports.Marker{ID: id, Stage: StageResearch}

	for _, allowed := range []string{
		filepath.Join(root, "task.md"),
		"@" + filepath.Join(root, "task.md"),
		filepath.Join(root, "01_research", "output", "research.md"),
		filepath.Join(root, "02_design", "output", "design.md"),
		filepath.Join(root, "knowledge", "index.md"),
		filepath.Join(root, "knowledge", "entities", "file-store.md"),
		filepath.Join(root, "knowledge", "chunks", "1.md"),
		store.ContractPath(StagePlan),
	} {
		if got := store.StageReadProblem(project, planMarker, allowed); got != "" {
			t.Fatalf("Plan StageReadProblem(%q) = %q, want empty", allowed, got)
		}
		if got := store.VirtualReadProblem(project, planMarker, allowed); got != "" {
			t.Fatalf("VirtualReadProblem(%q) = %q, want empty", allowed, got)
		}
	}
	for _, blocked := range []string{
		filepath.Join(root, "cwd.txt"),
		filepath.Join(root, "state.json"),
		filepath.Join(store.RunDir(other), "task.md"),
	} {
		if got := store.VirtualReadProblem(project, planMarker, blocked); got != ErrReadStageBlocked {
			t.Fatalf("VirtualReadProblem(%q) = %q, want %q", blocked, got, ErrReadStageBlocked)
		}
	}
	for _, researchBlocked := range []string{
		filepath.Join(root, "cwd.txt"),
		filepath.Join(root, "state.json"),
		filepath.Join(store.RunDir(other), "task.md"),
	} {
		if got := store.VirtualReadProblem(project, researchMarker, researchBlocked); got != ErrReadResearchBlocked {
			t.Fatalf("research VirtualReadProblem(%q) = %q, want %q", researchBlocked, got, ErrReadResearchBlocked)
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

	for _, allowed := range []string{root, filepath.Join(root, "knowledge"), filepath.Join(store.Workspace(), "stages"), filepath.Join(store.Workspace(), "stages", "03_plan")} {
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
	store := New(agentDir)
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

	marker := ports.Marker{ID: id, Stage: StageResearch}
	tests := []struct {
		name  string
		tool  string
		input string
		want  string
	}{
		{name: "ls outside", tool: "ls", input: outside},
		{name: "grep outside", tool: "grep", input: outside},
		{name: "find outside", tool: "find", input: filepath.Join(outside, "nested")},
		{name: "ls project", tool: "ls", input: project, want: ErrListResearchBlocked},
		{name: "ls project subdir", tool: "ls", input: filepath.Join(project, "internal"), want: ErrListResearchBlocked},
		{name: "ls empty input defaults to cwd", tool: "ls", want: ErrListResearchBlocked},
		{name: "grep project", tool: "grep", input: project, want: ErrListResearchBlocked},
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
	for _, stage := range []int{StageDesign, StagePlan, StageExecute} {
		if got := store.StageListProblem(project, ports.Marker{ID: id, Stage: stage}, "ls", outside); got != ErrReadStageBlocked {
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
	store := New(agentDir)
	fake := portstest.New(agentDir, t.TempDir())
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
	store := New(agentDir)

	priorFile := filepath.Join(t.TempDir(), "execution.md")
	if err := os.WriteFile(priorFile, []byte("prior findings\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	id, root, err := store.CreateRun(CreateRunOpts{
		Cwd:     project,
		Task:    "Fix retry handling",
		Context: "  Findings from audit  ",
		Stage:   StageDesign,
		Prior:   &PriorRef{ID: "run-5cMuph", Path: priorFile},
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
	wantTask := "Fix retry handling\n\nFollow-up to run-5cMuph. Its final handoff is in prior.md; resolve references such as \"it\" or \"those\" against it.\n"
	if string(taskData) != wantTask {
		t.Fatalf("task.md = %q, want %q", taskData, wantTask)
	}
	priorData, err := store.ReadFile(filepath.Join(root, "prior.md"))
	if err != nil || string(priorData) != "prior findings\n" {
		t.Fatalf("prior.md = %q, err = %v", priorData, err)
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

func TestStatePersistenceAndAssertActive(t *testing.T) {
	store := New(t.TempDir())
	id, root, err := store.CreateRun(CreateRunOpts{Cwd: t.TempDir(), Task: "task"})
	if err != nil {
		t.Fatal(err)
	}

	zero := 0
	initial := State{
		SessionID:  "sess-1",
		Stage:      StageDesign,
		Recoveries: 1,
		Jump:       &zero,
	}
	if err := store.SaveState(id, initial); err != nil {
		t.Fatal(err)
	}
	info, err := store.Stat(filepath.Join(root, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 && runtime.GOOS != "windows" {
		t.Fatalf("state.json mode = %o, want 0600", info.Mode().Perm())
	}
	entries, err := store.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatalf("leftover tmp file: %s", entry.Name())
		}
	}

	got, err := store.ReadState(id)
	if err != nil {
		t.Fatal(err)
	}
	if got.SessionID != "sess-1" || got.Stage != StageDesign || got.Jump == nil || *got.Jump != 0 {
		t.Fatalf("ReadState = %+v", got)
	}

	if _, err := store.AssertActive(ports.Marker{ID: id, Stage: StageDesign}, "sess-1"); err != nil {
		t.Fatalf("expected active session, got %v", err)
	}
	if _, err := store.AssertActive(ports.Marker{ID: id, Stage: StageDesign}, "sess-2"); !errors.Is(err, ErrStageClosed) {
		t.Fatalf("expected closed session error for wrong sessionId, got %v", err)
	}
	if _, err := store.UpdateState(id, func(st *State) { st.Completed = true }); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AssertActive(ports.Marker{ID: id, Stage: StageDesign}, "sess-1"); !errors.Is(err, ErrStageClosed) {
		t.Fatalf("expected closed session error after completed, got %v", err)
	}
}

func TestAssertActiveStageMismatchReturnsSentinel(t *testing.T) {
	store := New(t.TempDir())
	id, _, err := store.CreateRun(CreateRunOpts{Cwd: t.TempDir(), Task: "task"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveState(id, State{SessionID: "sess-1", Stage: StageDesign}); err != nil {
		t.Fatal(err)
	}
	_, err = store.AssertActive(ports.Marker{ID: id, Stage: StagePlan}, "sess-1")
	if !errors.Is(err, ErrStageClosed) || err.Error() != ErrStageSessionClosed {
		t.Fatalf("AssertActive = %v, want ErrStageClosed with the unchanged message", err)
	}
}

func TestUpdateStateSerializesConcurrentPatches(t *testing.T) {
	store := New(t.TempDir())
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
	store := New(t.TempDir())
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

	if _, err := store.AcquireAdvanceLock(id); !errors.Is(err, filelock.ErrLocked) {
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
	store := New(t.TempDir())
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
	store := New(t.TempDir())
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

func TestStageMarker(t *testing.T) {
	fake := portstest.New(t.TempDir(), t.TempDir())
	if _, ok := StageMarker(fake); ok {
		t.Fatal("expected no marker initially")
	}
	fake.AppendEntry(MarkerType, map[string]any{"id": "bad-id", "stage": 0})
	fake.AppendEntry(MarkerType, map[string]any{"id": "run-abc123", "stage": 9})
	if _, ok := StageMarker(fake); ok {
		t.Fatal("expected invalid markers to be ignored")
	}
	fake.AppendEntry(MarkerType, ports.Marker{
		ID:      "run-abc123",
		Stage:   StageResearch,
		Primary: &ports.Current{Provider: "zai", ID: "glm-5.4", Thinking: "high"},
	})
	fake.AppendEntry(MarkerType, ports.Marker{
		ID:    "run-abc123",
		Stage: StagePlan,
	})
	got, ok := StageMarker(fake)
	if !ok || got.ID != "run-abc123" || got.Stage != StagePlan {
		t.Fatalf("StageMarker = %+v, %v", got, ok)
	}
}

func TestStoreSurfacesOpenError(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "agent")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	store := New(blocker)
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
