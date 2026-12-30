package eval_test

import (
	"context"
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/execrun"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/implement"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

const (
	implementerModel = "zai/glm-5.4"
	uncheckedRefusal = "Project files changed after your last passing project_check"
)

type implementation struct {
	model   string
	prompt  string
	dir     string
	models  spec.ModelConfig
	keys    llm.KeySource
	metrics metrics.Recorder
	live    bool

	keepStaleReads bool
}

func implementTask(ctx context.Context, in implementation) (implement.ImplementResult, error) {
	ctx, env, err := evaluationEnv(ctx, in.dir, in.live)
	if err != nil {
		return implement.ImplementResult{}, err
	}
	cfg := implement.Config{Env: env, Models: func() spec.ModelConfig { return in.models }, Metrics: in.metrics, KeepStaleReads: in.keepStaleReads}
	client := llm.NewClient(in.models, in.keys, llm.DefaultDoer(), nil)
	client.Metrics = in.metrics
	feed := worker.NewMonitor(nil, "").Start(spec.Implementer, in.model, nil)
	return implement.RunImplementer(ctx, execrun.Runner{}, cfg, client, implement.ImplementInput{Key: in.model, Prompt: in.prompt, Cwd: in.dir, Feed: feed})
}

func scriptedImplementation(url, dir, prompt string) implementation {
	return implementation{
		model:  implementerModel,
		prompt: prompt,
		dir:    dir,
		models: spec.ModelConfig{Providers: map[string]spec.Provider{"zai": {BaseURL: url, Tools: spec.BoolPtr(true)}}},
		keys:   testkit.Keys{"zai": testkit.TestKey},
	}
}

func scriptedRepository(t *testing.T, files map[string]string) (string, *scriptedModel) {
	t.Helper()
	offlineGo(t)
	t.Setenv("ENDMIN_DIR", t.TempDir())
	return repository(t, files), newScriptedModel(t)
}

func implementScripted(t *testing.T, model *scriptedModel, dir string, scored task) []bool {
	t.Helper()
	in := scriptedImplementation(model.url, dir, scored.prompt)
	recorder := &testkit.MetricsRecorder{}
	in.metrics = recorder
	result, err := implementTask(t.Context(), in)
	must.OK(t, err)
	if !result.OK {
		t.Fatalf("result = %+v, want the implementation accepted", result)
	}
	must.OK(t, score(t, dir, scored))
	var checks []bool
	for _, record := range recorder.ToolRecords() {
		if record.Name == "project_check" {
			checks = append(checks, record.Verifies)
		}
	}
	return checks
}

func TestACrossPackageFixIsAppliedInOneCallAndVerified(t *testing.T) {
	dir, model := scriptedRepository(t, crossPackageTask.files)
	edits, err := json.Marshal(map[string][]map[string]string{"edits": {
		{"path": priceFile, "old": "func Total(cents []int) int {", "new": "func Total(cents []int, off int) int {"},
		{"path": priceFile, "old": "return sum\n", "new": "return sum * (100 - off) / 100\n"},
		{"path": shopFile, "old": "price.Total(cents)", "new": "price.Total(cents, 10)"},
	}})
	must.OK(t, err)
	model.script(inTurn(t, say(call("edit_file", string(edits))), say(checkCall("")), say(submitDone())))
	implementScripted(t, model, dir, crossPackageTask)
	if report := model.answer(2); !strings.HasSuffix(strings.TrimSpace(report), ": pass") {
		t.Errorf("check report = %q, want a pass over both packages", report)
	}
}

func TestAMixedLanguageFixNeedsEveryNestedSuite(t *testing.T) {
	for _, program := range []string{"python3", "pytest", "node"} {
		if _, err := exec.LookPath(program); err != nil {
			t.Skip(program + " unavailable")
		}
	}
	dir, model := scriptedRepository(t, mixedLanguagesTask.files)
	if err := score(t, dir, mixedLanguagesTask); err == nil {
		t.Fatal("the unchanged projects pass the hidden tests")
	}
	model.script(inTurn(t,
		say(editCall(t, "api/price.py", "def total(cents):\n    return sum(cents)", "def total(cents, off=0):\n    return sum(cents) * (100 - off) // 100")),
		say(editCall(t, "web/price.cjs", "exports.total = cents => cents.reduce((sum, c) => sum + c, 0)", "exports.total = (cents, off = 0) => cents.reduce((sum, c) => sum + c, 0) * (100 - off) / 100")),
		say(call("project_check", `{"kind":"test","dir":"api"}`)),
		say(submitDone()),
		say(call("project_check", `{"kind":"test"}`)),
		say(submitDone()),
	))
	if got := implementScripted(t, model, dir, mixedLanguagesTask); !slices.Equal(got, []bool{false, true}) {
		t.Errorf("verification records = %v, want the focused pass refused and the full one accepted", got)
	}
	if refusal := model.answer(4); !strings.Contains(refusal, uncheckedRefusal) {
		t.Errorf("submission after one project's tests answered %q, want it refused", refusal)
	}
}

func TestAnEditedEmbeddedAssetHasToBeCheckedAgain(t *testing.T) {
	dir, model := scriptedRepository(t, embeddedAssetTask.files)
	model.script(inTurn(t,
		say(checkCall("")),
		say(editCall(t, greetingFile, "Hello", "Welcome")),
		say(submitDone()),
		say(checkCall("")),
		say(submitDone()),
	))
	implementScripted(t, model, dir, embeddedAssetTask)
	if refusal := model.answer(3); !strings.Contains(refusal, uncheckedRefusal) {
		t.Errorf("first submission answered %q, want it refused since the asset changed after the check", refusal)
	}
}

func TestASubtleRegressionCannotBeSubmittedAsDone(t *testing.T) {
	dir, model := scriptedRepository(t, regressionTask.files)
	broken := "\treturn max(lo, min(v, hi-1))\n"
	model.script(inTurn(t,
		say(editCall(t, limitFile, clampBody, broken)),
		say(checkCall("")),
		say(submitDone()),
		say(editCall(t, limitFile, "hi-1", "hi")),
		say(checkCall("")),
		say(submitDone()),
	))
	if got := implementScripted(t, model, dir, regressionTask); !slices.Equal(got, []bool{false, true}) {
		t.Errorf("verification records = %v, want failed then passing", got)
	}
	if refusal := model.answer(3); !strings.Contains(refusal, uncheckedRefusal) {
		t.Errorf("submission over a failing test answered %q, want it refused", refusal)
	}
}

func TestACheckThatSelectsNoTestDoesNotVerifyAnEdit(t *testing.T) {
	dir, model := scriptedRepository(t, percentTask.files)
	model.script(inTurn(t,
		say(editCall(t, limitFile, "func Clamp(", "func Percent(v int) int { return Clamp(v, 0, 100) }\n\nfunc Clamp(")),
		say(checkCall("TestClampKeepsBounds")),
		say(submitDone()),
		say(checkCall("")),
		say(submitDone()),
	))
	if got := implementScripted(t, model, dir, percentTask); !slices.Equal(got, []bool{false, true}) {
		t.Errorf("verification records = %v, want empty then passing", got)
	}
	if report := model.answer(2); !strings.Contains(report, "no tests ran") {
		t.Errorf("check report = %q, want it to say that no test ran", report)
	}
	if refusal := model.answer(3); !strings.Contains(refusal, uncheckedRefusal) {
		t.Errorf("submission after an empty selection answered %q, want it refused", refusal)
	}
}

func TestAnUnavailableToolIsReportedAndTheWorkGoesOn(t *testing.T) {
	dir, model := scriptedRepository(t, unavailableToolTask.files)
	model.script(inTurn(t,
		say(call("web_search", `{"query":"go min"}`)),
		say(editCall(t, limitFile, clampBody, "\treturn max(lo, min(v, hi))\n")),
		say(checkCall("")),
		say(submitDone()),
	))
	implementScripted(t, model, dir, unavailableToolTask)
	if answer := model.answer(1); !strings.Contains(answer, "unknown tool: web_search") {
		t.Errorf("web_search answered %q, want the model told that the tool is unknown", answer)
	}
}

func TestAScriptRunsInAnEvaluation(t *testing.T) {
	dir, model := scriptedRepository(t, unavailableToolTask.files)
	model.script(inTurn(t,
		say(call("run_script", `{"code":"fmt.Println(6*7)"}`)),
		say(editCall(t, limitFile, clampBody, "\treturn max(lo, min(v, hi))\n")),
		say(checkCall("")),
		say(submitDone()),
	))
	implementScripted(t, model, dir, unavailableToolTask)
	if answer := model.answer(1); !strings.Contains(answer, "42") {
		t.Errorf("run_script answered %q, want the script's output 42", answer)
	}
}

func TestAStaleEditIsRefusedAndKeepsTheOtherWritersText(t *testing.T) {
	dir, model := scriptedRepository(t, limitFiles)
	const seen, theirs = "if v > hi {", "if v > max(lo, hi) {"
	model.script(inTurn(t,
		say(readCall(limitFile)),
		func() string {
			writeFiles(t, dir, map[string]string{limitFile: strings.Replace(limitFiles[limitFile], seen, theirs, 1)})
			return editCall(t, limitFile, seen, "if v > min(hi, hi) {")
		},
		say(checkCall("")),
		say(submitDone()),
	))
	implementScripted(t, model, dir, task{prompt: "Rewrite the upper comparison.", hidden: clampScore})
	if got := readFile(t, dir, limitFile); !strings.Contains(got, theirs) {
		t.Errorf("file after the stale edit = %q, want the other writer's line kept", got)
	}
	if refusal := model.answer(2); !strings.HasPrefix(refusal, "error:") {
		t.Errorf("stale edit answered %q, want an error", refusal)
	}
}
