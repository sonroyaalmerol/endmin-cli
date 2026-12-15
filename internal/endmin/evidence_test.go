package endmin_test

import (
	"context"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func initGoProject(t *testing.T, root string) {
	t.Helper()
	for name, body := range map[string]string{
		"go.mod":        "module fixmod\n\ngo 1.27\n",
		"retry_test.go": "package retry\n\nimport \"testing\"\n\nfunc TestRetry(t *testing.T) {}\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	testkit.Git(t, root, "add", "-A")
	testkit.Git(t, root, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "go module")
}

func TestWorkflowCheckStoresEvidence(t *testing.T) {
	testkit.RequireGit(t)
	e := newEnv(t)
	initGoProject(t, e.project)
	id := e.startResearch(startPrompt)
	res, err := e.execute("workflow_check", `{"scope":"all"}`)
	must(t, err)
	if res.IsError || !strings.Contains(res.Text, "evidence: ev-1") {
		t.Fatalf("workflow_check = %+v", res)
	}
	if !slices.Contains(e.eventKinds(), endmin.EventCheckStarted) || !slices.Contains(e.eventKinds(), endmin.EventCheckFinished) {
		t.Fatalf("events = %v", e.eventKinds())
	}

	listed, err := e.execute("workflow_evidence", `{}`)
	must(t, err)
	if !strings.Contains(listed.Text, "001-baseline") {
		t.Fatalf("evidence list = %q", listed.Text)
	}
	record, err := e.execute("workflow_evidence", `{"id":"ev-1"}`)
	must(t, err)
	if !strings.Contains(record.Text, "# ev-1 baseline") || !strings.Contains(record.Text, "- stage: research") {
		t.Fatalf("evidence = %q", record.Text)
	}
	if !strings.Contains(record.Text, id) {
		t.Fatalf("evidence must name the run: %q", record.Text)
	}

	hits, err := e.execute("workflow_knowledge_search", `{"query":"baseline evidence"}`)
	must(t, err)
	if !strings.Contains(hits.Text, "evidence") {
		t.Fatalf("knowledge search = %q", hits.Text)
	}
}

func TestWorkflowCheckCachesBaseline(t *testing.T) {
	testkit.RequireGit(t)
	e := newEnv(t)
	initGoProject(t, e.project)
	e.startResearch(startPrompt)
	first, err := e.execute("workflow_check", `{}`)
	must(t, err)
	second, err := e.execute("workflow_check", `{}`)
	must(t, err)
	if !strings.Contains(first.Text, "ev-1") || !strings.Contains(second.Text, "ev-2") {
		t.Fatalf("first = %q second = %q", first.Text, second.Text)
	}
	if !strings.Contains(second.Text, "checks=3") || !strings.Contains(second.Text, "failed=0") {
		t.Fatalf("second = %q", second.Text)
	}
}

func TestWorkflowCheckBaselineKeyedByCommands(t *testing.T) {
	testkit.RequireGit(t)
	e := newEnv(t)
	initGoProject(t, e.project)
	e.startResearch(startPrompt)
	narrow, err := e.execute("workflow_check", `{"checks":["go-vet"]}`)
	must(t, err)
	if !strings.Contains(narrow.Text, "checks=1") {
		t.Fatalf("narrow = %q", narrow.Text)
	}
	full, err := e.execute("workflow_check", `{"scope":"all"}`)
	must(t, err)
	if !strings.Contains(full.Text, "checks=3") {
		t.Fatalf("a narrowed baseline must not be reused for a full run: %q", full.Text)
	}
}

func TestWorkflowCheckStoresCoverage(t *testing.T) {
	testkit.RequireGit(t)
	e := newEnv(t)
	initGoProject(t, e.project)
	e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	res, err := e.execute("workflow_check", `{"scope":"all","coverage":true}`)
	must(t, err)
	if res.IsError || !strings.Contains(res.Text, "- coverage: covered=") {
		t.Fatalf("workflow_check coverage = %+v", res)
	}
}

func TestWorkflowCheckRejectsProjectChecksOutsideExecute(t *testing.T) {
	testkit.RequireGit(t)
	e := newEnv(t)
	if err := os.MkdirAll(filepath.Join(e.project, ".endmin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.project, ".endmin", "checks.json"), []byte(`[{"name":"noop","argv":["true"],"kind":"build"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	e.startResearch(startPrompt)
	res, err := e.execute("workflow_check", `{}`)
	must(t, err)
	if res.Text != endmin.ErrProjectChecksDenied {
		t.Fatalf("workflow_check = %q", res.Text)
	}
}

func TestWorkflowCheckRejectsInvalidOverride(t *testing.T) {
	testkit.RequireGit(t)
	e := newEnv(t)
	if err := os.MkdirAll(filepath.Join(e.project, ".endmin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.project, ".endmin", "checks.json"), []byte(`[{"name":"noop","argv":[]}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	e.startResearch(startPrompt)
	res, err := e.execute("workflow_check", `{}`)
	must(t, err)
	if !strings.Contains(res.Text, "invalid project check override") {
		t.Fatalf("workflow_check = %q", res.Text)
	}
}

func TestWorkflowCheckRequiresStage(t *testing.T) {
	e := newBareEnv(t)
	_, err := e.execute("workflow_check", `{}`)
	expectError(t, err, endmin.ErrNoActiveStage)
	_, err = e.execute("workflow_evidence", `{}`)
	expectError(t, err, endmin.ErrNoActiveStage)
	_, err = e.execute("workflow_check", `{"scope":"everything"}`)
	expectError(t, err, endmin.ErrCheckScope)
}

func TestAppendReviewEvidenceGolden(t *testing.T) {
	task := "Review the retry change"
	evidence := "Impacted declarations:\n- internal/retry/retry.go:12 retry.Retry\nCheck delta: new=1"
	got := endmin.AppendReviewEvidence(task, evidence)
	want := "Review the retry change\n\n## Evidence\nImpacted declarations:\n- internal/retry/retry.go:12 retry.Retry\nCheck delta: new=1"
	if got != want {
		t.Fatalf("prompt = %q\nwant %q", got, want)
	}
	if got := endmin.AppendReviewEvidence(task, "  \n "); got != task {
		t.Fatalf("an empty evidence block must not change the prompt: %q", got)
	}
	long := strings.Repeat("x", endmin.ReviewEvidenceCap+10)
	capped := endmin.AppendReviewEvidence(task, long)
	if len(capped) > len(task)+len(endmin.ReviewEvidenceFmt)+endmin.ReviewEvidenceCap+len("\n[truncated]") {
		t.Fatalf("capped prompt is %d bytes", len(capped))
	}
	if !strings.Contains(capped, "\n[truncated]") {
		t.Fatalf("capped prompt must mark the truncation")
	}
}

func TestReviewPromptCarriesEvidence(t *testing.T) {
	e := workerNewEnv(t)
	e.stagedRun(true)
	params := endmin.DiscoverParams{
		Prompt:      reviewTask,
		Stage:       "review",
		RunID:       runID,
		ReviewPaths: []string{"retry.go"},
		Evidence:    "Impacted declarations:\n- retry.go:1 retry.Retry",
	}
	if _, err := e.discover.Execute(context.Background(), params, nil); err != nil {
		t.Fatal(err)
	}
	prompt := ""
	for _, call := range e.runner.Calls() {
		if call.Name != "agy" || len(call.Args) == 0 {
			continue
		}
		last := call.Args[len(call.Args)-1]
		if strings.Contains(last, "## Evidence") {
			prompt = last
		}
	}
	if prompt == "" {
		prompt = e.llmPrompt
	}
	if !strings.Contains(prompt, "## Evidence\nImpacted declarations:\n- retry.go:1 retry.Retry") {
		t.Fatalf("review prompt lacks the evidence block: %q", prompt)
	}
}

func strictEnv(t *testing.T) *env {
	t.Helper()
	models := testkit.TestPrefs()
	models.Evidence = &spec.EvidenceConfig{Gate: spec.GateStrict}
	return newEnvWithModels(t, models)
}

func evidenceReports(e *env, stage string) []endmin.EvidenceReportData {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []endmin.EvidenceReportData
	for _, event := range e.events {
		if event.Kind != endmin.EventEvidence {
			continue
		}
		data, ok := event.Data.(endmin.EvidenceReportData)
		if !ok || (stage != "" && data.Stage != stage) {
			continue
		}
		out = append(out, data)
	}
	return out
}

func executeDone(t *testing.T, e *env) string {
	t.Helper()
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	e.receipt(id, "implement", e.store.ArtifactPath(id, workflow.StageExecute))
	return id
}

func TestEvidenceGateStrictRejectsStale(t *testing.T) {
	testkit.RequireGit(t)
	e := strictEnv(t)
	initGoProject(t, e.project)
	id := executeDone(t, e)
	res := e.handoff("# Executed", "done")
	if !res.IsError || !strings.Contains(res.Text, endmin.ErrEvidenceStale) {
		t.Fatalf("handoff = %+v, want the stale evidence violation", res)
	}
	if _, err := e.store.Stat(e.store.ArtifactPath(id, workflow.StageExecute)); !os.IsNotExist(err) {
		t.Fatalf("a gated handoff must not persist: %v", err)
	}
	if st := e.readState(id); st.Outcome != "" {
		t.Fatalf("state after a gated handoff = %+v", st)
	}
}

func TestEvidenceGateStrictRejectsUnmentionedRegression(t *testing.T) {
	testkit.RequireGit(t)
	e := strictEnv(t)
	initGoProject(t, e.project)
	id := executeDone(t, e)
	failing := "package retry\n\nimport \"testing\"\n\nfunc TestRetry(t *testing.T) { t.Fatal(\"boom\") }\n"
	must(t, os.WriteFile(filepath.Join(e.project, "retry_test.go"), []byte(failing), 0o600))
	res, err := e.execute("workflow_check", `{"scope":"all"}`)
	must(t, err)
	if res.IsError || !strings.Contains(res.Text, "new=1") {
		t.Fatalf("workflow_check = %+v", res)
	}
	handoff := e.handoff("# Executed", "done")
	if !handoff.IsError || !strings.Contains(handoff.Text, endmin.ErrEvidenceDeviations) || !strings.Contains(handoff.Text, "TestRetry") {
		t.Fatalf("handoff = %+v, want the unmentioned regression violation", handoff)
	}
	if _, err := e.store.Stat(e.store.ArtifactPath(id, workflow.StageExecute)); !os.IsNotExist(err) {
		t.Fatalf("a gated handoff must not persist: %v", err)
	}
}

func TestEvidenceGateStrictAcceptsClean(t *testing.T) {
	testkit.RequireGit(t)
	e := strictEnv(t)
	initGoProject(t, e.project)
	id := executeDone(t, e)
	res, err := e.execute("workflow_check", `{"scope":"all"}`)
	must(t, err)
	if res.IsError || !strings.Contains(res.Text, "failed=0") {
		t.Fatalf("workflow_check = %+v", res)
	}
	handoff := e.handoff("# Executed", "done")
	if handoff.IsError || !handoff.Terminate {
		t.Fatalf("handoff = %+v", handoff)
	}
	if _, err := e.store.Stat(e.store.ArtifactPath(id, workflow.StageExecute)); err != nil {
		t.Fatalf("an accepted handoff must persist: %v", err)
	}
}

func TestEvidenceGateStrictAcceptsMentionedRegression(t *testing.T) {
	testkit.RequireGit(t)
	e := strictEnv(t)
	initGoProject(t, e.project)
	id := executeDone(t, e)
	failing := "package retry\n\nimport \"testing\"\n\nfunc TestRetry(t *testing.T) { t.Fatal(\"boom\") }\n"
	must(t, os.WriteFile(filepath.Join(e.project, "retry_test.go"), []byte(failing), 0o600))
	if _, err := e.execute("workflow_check", `{"scope":"all"}`); err != nil {
		t.Fatal(err)
	}
	body := "TestRetry fails; accepted as a pre-existing local regression."
	handoff := e.handoff(body, "done")
	if handoff.IsError || !handoff.Terminate {
		t.Fatalf("handoff = %+v", handoff)
	}
	if _, err := e.store.Stat(e.store.ArtifactPath(id, workflow.StageExecute)); err != nil {
		t.Fatalf("an accepted handoff must persist: %v", err)
	}
}

func TestEvidenceGateStrictRejectsSubsetScopeAll(t *testing.T) {
	testkit.RequireGit(t)
	e := strictEnv(t)
	initGoProject(t, e.project)
	id := executeDone(t, e)
	res, err := e.execute("workflow_check", `{"scope":"all","checks":["go-vet"]}`)
	must(t, err)
	if res.IsError || !strings.Contains(res.Text, "checks=1") {
		t.Fatalf("workflow_check = %+v", res)
	}
	handoff := e.handoff("# Executed", "done")
	if !handoff.IsError || !strings.Contains(handoff.Text, endmin.ErrEvidencePartial) {
		t.Fatalf("handoff = %+v, want the partial coverage violation", handoff)
	}
	if !strings.Contains(handoff.Text, "go-build") || !strings.Contains(handoff.Text, "go-test") {
		t.Fatalf("handoff = %+v, want the missing check names", handoff)
	}
	if _, err := e.store.Stat(e.store.ArtifactPath(id, workflow.StageExecute)); !os.IsNotExist(err) {
		t.Fatalf("a gated handoff must not persist: %v", err)
	}
}

func TestEvidenceGateStrictAcceptsSubsetAfterFullRun(t *testing.T) {
	testkit.RequireGit(t)
	e := strictEnv(t)
	initGoProject(t, e.project)
	id := executeDone(t, e)
	if _, err := e.execute("workflow_check", `{"scope":"all"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.execute("workflow_check", `{"scope":"all","checks":["go-vet"]}`); err != nil {
		t.Fatal(err)
	}
	handoff := e.handoff("# Executed", "done")
	if handoff.IsError || !handoff.Terminate {
		t.Fatalf("a full run earlier in the tree must satisfy the gate: %+v", handoff)
	}
	if _, err := e.store.Stat(e.store.ArtifactPath(id, workflow.StageExecute)); err != nil {
		t.Fatalf("an accepted handoff must persist: %v", err)
	}
}

func TestEvidenceGateStrictNoDetectedChecks(t *testing.T) {
	e := strictEnv(t)
	id := executeDone(t, e)
	handoff := e.handoff("# Executed", "done")
	if handoff.IsError || !handoff.Terminate {
		t.Fatalf("a workspace without checks must accept: %+v", handoff)
	}
	if st := e.readState(id); st.Outcome != workflow.OutcomeDone {
		t.Fatalf("state = %+v", st)
	}
	reports := evidenceReports(e, "execute")
	if len(reports) == 0 || !strings.Contains(strings.Join(reports[len(reports)-1].Reasons, " "), "no checks detected") {
		t.Fatalf("evidence_report = %+v, want the no-checks reason", reports)
	}
}

func TestEvidenceGateStrictRejectsInvalidOverride(t *testing.T) {
	testkit.RequireGit(t)
	e := strictEnv(t)
	initGoProject(t, e.project)
	id := executeDone(t, e)
	dir := filepath.Join(e.project, ".endmin")
	must(t, os.MkdirAll(dir, 0o700))
	must(t, os.WriteFile(filepath.Join(dir, "checks.json"), []byte("{not json"), 0o600))
	handoff := e.handoff("# Executed", "done")
	if !handoff.IsError || !strings.Contains(handoff.Text, ".endmin/checks.json") {
		t.Fatalf("handoff = %+v, want the override violation", handoff)
	}
	if _, err := e.store.Stat(e.store.ArtifactPath(id, workflow.StageExecute)); !os.IsNotExist(err) {
		t.Fatalf("a gated handoff must not persist: %v", err)
	}
}

func TestEvidenceGateDisabledAcceptsWithoutEvents(t *testing.T) {
	testkit.RequireGit(t)
	enabled := false
	models := testkit.TestPrefs()
	models.Evidence = &spec.EvidenceConfig{Enabled: &enabled, Gate: spec.GateStrict}
	e := newEnvWithModels(t, models)
	initGoProject(t, e.project)
	id := executeDone(t, e)
	handoff := e.handoff("# Executed", "done")
	if handoff.IsError || !handoff.Terminate {
		t.Fatalf("a disabled gate must accept: %+v", handoff)
	}
	if st := e.readState(id); st.Outcome != workflow.OutcomeDone {
		t.Fatalf("state = %+v", st)
	}
	if reports := evidenceReports(e, "execute"); len(reports) != 0 {
		t.Fatalf("a disabled gate must stay silent: %+v", reports)
	}
}

func TestEvidenceGateWarnAcceptsAndReports(t *testing.T) {
	testkit.RequireGit(t)
	e := newEnv(t)
	initGoProject(t, e.project)
	executeDone(t, e)
	handoff := e.handoff("# Executed", "done")
	if handoff.IsError || !handoff.Terminate {
		t.Fatalf("warn mode must accept: %+v", handoff)
	}
	reports := evidenceReports(e, "execute")
	if len(reports) == 0 {
		t.Fatalf("warn mode must emit evidence_report: %v", e.eventKinds())
	}
	found := false
	for _, report := range reports {
		if strings.Contains(strings.Join(report.Reasons, " "), endmin.ErrEvidenceStale) {
			found = true
		}
	}
	if !found {
		t.Fatalf("evidence_report = %+v, want the stale reason", reports)
	}
}

func TestEvidenceGateSkipsSyntheticBlocked(t *testing.T) {
	e := strictEnv(t)
	id := executeDone(t, e)
	for range 3 {
		e.settle()
	}
	if st := e.readState(id); st.Outcome != workflow.OutcomeBlocked {
		t.Fatalf("state = %+v, want a synthetic blocked handoff", st)
	}
	body := e.readFile(e.store.ArtifactPath(id, workflow.StageExecute))
	if !strings.Contains(body, endmin.SyntheticBlockedBody) {
		t.Fatalf("execute.md = %q", body)
	}
}

func TestEvidenceGateOffAcceptsWithoutRecord(t *testing.T) {
	models := testkit.TestPrefs()
	models.Evidence = &spec.EvidenceConfig{Gate: spec.GateOff}
	e := newEnvWithModels(t, models)
	id := executeDone(t, e)
	handoff := e.handoff("# Executed", "done")
	if handoff.IsError || !handoff.Terminate {
		t.Fatalf("gate off must accept: %+v", handoff)
	}
	if st := e.readState(id); st.Outcome != workflow.OutcomeDone {
		t.Fatalf("state = %+v", st)
	}
}

func TestCitationCheckReportsUnverified(t *testing.T) {
	e := newEnv(t)
	must(t, os.WriteFile(filepath.Join(e.project, "retry_helper.go"), []byte("package retry\n\nfunc Later() {}\n"), 0o600))
	id := e.startResearch(startPrompt)
	e.receipt(id, "discover", e.store.ArtifactPath(id, workflow.StageResearch))
	body := "See retry.go:999, missing.go:1 and retry.Missing. Also t.Fatal, t.Run, t.Parallel, testing.T and fmt.Sprintf."
	res := e.handoff(body, "advance")
	if res.IsError {
		t.Fatalf("a citation problem must not reject the handoff: %+v", res)
	}
	data := e.readFile(e.store.ArtifactPath(id, workflow.StageResearch))
	if !strings.Contains(data, "retry.go:999") {
		t.Fatalf("the output must not be rewritten: %q", data)
	}
	reports := evidenceReports(e, "research")
	if len(reports) == 0 {
		t.Fatalf("missing evidence_report: %v", e.eventKinds())
	}
	joined := strings.Join(reports[0].Unverified, " ")
	for _, want := range []string{"retry.go:999", "missing.go:1", "retry.Missing"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("unverified = %v, want %q", reports[0].Unverified, want)
		}
	}
	for _, skip := range []string{"t.Fatal", "t.Run", "t.Parallel", "testing.T", "fmt.Sprintf"} {
		if slices.Contains(reports[0].Unverified, skip) {
			t.Fatalf("unverified = %v, want no %q", reports[0].Unverified, skip)
		}
	}
}

func TestCitationCheckAcceptsRepoQualifiedSymbols(t *testing.T) {
	e := newEnv(t)
	must(t, os.WriteFile(filepath.Join(e.project, "smoke.go"), []byte("package smoke\n\nfunc Ping() int { return 1 }\n"), 0o600))
	must(t, os.MkdirAll(filepath.Join(e.project, "smoke"), 0o700))
	must(t, os.WriteFile(filepath.Join(e.project, "smoke", "sub_test.go"), []byte("package smoke_test\n\nimport \"testing\"\n\nfunc TestSub(t *testing.T) {\n\tt.Log(Ping)\n}\n"), 0o600))
	id := e.startResearch(startPrompt)
	e.receipt(id, "discover", e.store.ArtifactPath(id, workflow.StageResearch))
	res := e.handoff("See retry.go:1 and smoke.Ping, smoke.TestSub and t.Fatal.", "advance")
	if res.IsError {
		t.Fatalf("handoff = %+v", res)
	}
	if reports := evidenceReports(e, "research"); len(reports) != 0 {
		t.Fatalf("verified citations must be silent: %+v", reports)
	}
}

func TestCitationCheckAcceptsValuesAndMembers(t *testing.T) {
	e := newEnv(t)
	source := "package retry\n\nconst Limit = 3\n\nvar ErrX = 1\n\ntype Config struct {\n\tMax int\n}\n"
	must(t, os.WriteFile(filepath.Join(e.project, "retry.go"), []byte(source), 0o600))
	id := e.startResearch(startPrompt)
	e.receipt(id, "discover", e.store.ArtifactPath(id, workflow.StageResearch))
	res := e.handoff("See retry.go:1, retry.ErrX, retry.Limit, Config.Max and t.Fatal.", "advance")
	if res.IsError {
		t.Fatalf("handoff = %+v", res)
	}
	if reports := evidenceReports(e, "research"); len(reports) != 0 {
		t.Fatalf("verified values and members must be silent: %+v", reports)
	}
}

func TestCitationCheckAcceptsVerifiedCitations(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.receipt(id, "discover", e.store.ArtifactPath(id, workflow.StageResearch))
	res := e.handoff("See retry.go:1.", "advance")
	if res.IsError {
		t.Fatalf("handoff = %+v", res)
	}
	if reports := evidenceReports(e, "research"); len(reports) != 0 {
		t.Fatalf("a verified citation must be silent: %+v", reports)
	}
}

func TestWorkflowCheckDisabled(t *testing.T) {
	enabled := false
	models := testkit.TestPrefs()
	models.Evidence = &spec.EvidenceConfig{Enabled: &enabled}
	e := newEnvWithModels(t, models)
	e.startResearch(startPrompt)
	res, err := e.execute("workflow_check", `{}`)
	must(t, err)
	if res.Text != endmin.ErrChecksDisabled {
		t.Fatalf("workflow_check = %q", res.Text)
	}
}

func TestWorkflowCheckCoverageDefault(t *testing.T) {
	testkit.RequireGit(t)
	models := testkit.TestPrefs()
	models.Evidence = &spec.EvidenceConfig{Coverage: true}
	e := newEnvWithModels(t, models)
	initGoProject(t, e.project)
	e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	res, err := e.execute("workflow_check", `{"scope":"all"}`)
	must(t, err)
	if res.IsError || !strings.Contains(res.Text, "- coverage: covered=") {
		t.Fatalf("workflow_check = %+v", res)
	}
}

func TestEvidenceGateSkipsOutsideGit(t *testing.T) {
	e := strictEnv(t)
	executeDone(t, e)
	must(t, os.RemoveAll(filepath.Join(e.project, ".git")))
	handoff := e.handoff("# Executed", "done")
	if handoff.IsError || !handoff.Terminate {
		t.Fatalf("a non-Git workspace must skip the gate: %+v", handoff)
	}
	reports := evidenceReports(e, "execute")
	if len(reports) == 0 || !strings.Contains(strings.Join(reports[len(reports)-1].Reasons, " "), "not a Git repository") {
		t.Fatalf("evidence_report = %+v", reports)
	}
}
