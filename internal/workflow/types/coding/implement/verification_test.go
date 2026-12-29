package implement_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/sandbox"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/gorun"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/implement"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

const (
	moduleFile       = "go.mod"
	moduleText       = "module example.com/site\n"
	unverifiedPrefix = "Implementation unverified: "
)

func TestMain(m *testing.M) {
	sandbox.Main()
	gorun.Main()
	os.Exit(m.Run())
}

func writeModule(t *testing.T, root string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, moduleFile), []byte(moduleText), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAWorkersCommandCannotReadCredentialsWhileConfined(t *testing.T) {
	if !sandbox.Enforced() {
		t.Skip("this system enforces no policy")
	}
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	key := filepath.Join(home, ".ssh", "id_ed25519")
	if err := os.MkdirAll(filepath.Dir(key), 0o700); err != nil {
		t.Fatal(err)
	}
	for path, text := range map[string]string{key: "private words", filepath.Join(root, "show.sh"): "cat " + key + "\n"} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, confined := range []bool{true, false} {
		_, results, _ := runConfigured(t, implement.Config{Confined: func() bool { return confined }}, root, nil, func(index int) string {
			if index == 0 {
				return testkit.LLMToolCall("call_show", toolloop.RunProgramToolName, `{"argv":["sh","show.sh"]}`)
			}
			return testkit.LLMSubmit("## Changes\nnone\n\n## Checks\nnone\n", "blocked")
		})
		if read := strings.Contains(results, "private words"); read == confined || strings.Contains(results, sandbox.DeniedNote) != confined {
			t.Errorf("confined %v: results = %q", confined, results)
		}
	}
}

func submitUncheckedEdit(t *testing.T, outcomes ...string) (implement.ImplementResult, string) {
	t.Helper()
	root := t.TempDir()
	writeModule(t, root)
	result, results, _ := runAddDirsImplementer(t, root, nil, func(index int) string {
		if index == 0 {
			return testkit.LLMToolCall("call_write", toolloop.WriteToolName, `{"path":"prompt.md","content":"embedded"}`)
		}
		return testkit.LLMSubmit("## Changes\nWrote prompt.md.\n\n## Checks\nnone\n", outcomes[min(index, len(outcomes))-1])
	})
	return result, results
}

func TestImplementerCanSubmitBlockedWhenItsEditCannotBeChecked(t *testing.T) {
	result, results := submitUncheckedEdit(t, "done", "done", "blocked")
	if !strings.Contains(results, "Project files changed after your last passing") {
		t.Fatalf("tool results = %q, want the unchecked submissions sent back first", results)
	}
	if result.OK || !strings.HasPrefix(result.Error, "Implementation blocked: ") {
		t.Fatalf("result = %+v, want the blocked outcome accepted without a check", result)
	}
}

func TestImplementerThatNeverChecksItsEditDoesNotSucceed(t *testing.T) {
	result, _ := submitUncheckedEdit(t, "done")
	if result.OK || !strings.HasPrefix(result.Error, unverifiedPrefix) {
		t.Fatalf("result = %+v, want an unverified failure once the worker runs out of turns", result)
	}
}

func mixedWorkers(t *testing.T, root string, reply func() string) func(key string) implement.ImplementResult {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if _, err := io.WriteString(w, reply()); err != nil {
			t.Errorf("write reply: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	host := testkit.NewACPHost()
	host.SetScript(testkit.Script{MessageChunks: []string{"## Changes\nnone\n\n## Checks\nnone\n"}})
	models := spec.ModelConfig{Providers: map[string]spec.Provider{
		"test": {BaseURL: srv.URL, Tools: spec.BoolPtr(true)},
		"acp":  {Kind: spec.ProviderKindACP, Models: []string{"default"}},
	}}
	cfg := implement.Config{
		Models:   func() spec.ModelConfig { return models },
		Registry: agent.NewBackendRegistry(agent.BackendDeps{Config: models, Starter: host.Starter()}),
	}
	client := &llm.Client{Providers: models.Providers, Keys: testkit.Keys{"test": testkit.TestKey}}
	checked := implement.NewProjectChecked(t.Context(), root)
	return func(key string) implement.ImplementResult {
		feed := worker.NewMonitor(nil, "").Start(spec.Implementer, key, nil)
		result, err := implement.RunImplementer(t.Context(), nil, cfg, client, implement.ImplementInput{Key: key, Prompt: "Change the files.", Cwd: root, Feed: feed, Checked: checked})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
}

func submitDone() string {
	return testkit.LLMSubmit("## Changes\nnone\n\n## Checks\nnone\n", "done")
}

func committedModule(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	testkit.GitInitEmpty(t, root)
	writeModule(t, root)
	testkit.GitCommitAll(t, root, "init")
	return root
}

func TestANativeWorkerMustCheckWhatAnACPWorkerLeft(t *testing.T) {
	root := committedModule(t)
	run := mixedWorkers(t, root, submitDone)
	if result := run("acp/default"); !result.OK {
		t.Fatalf("ACP result = %+v, want a completed pass", result)
	}
	if err := os.WriteFile(filepath.Join(root, "left.go"), []byte("package site\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if result := run("test/model"); result.OK || !result.Unverified {
		t.Fatalf("native result = %+v, want the file of the ACP worker to need a check", result)
	}
}

func TestAnACPWorkerCannotTakeOverUncheckedNativeEdits(t *testing.T) {
	wrote := false
	run := mixedWorkers(t, committedModule(t), func() string {
		if !wrote {
			wrote = true
			return testkit.LLMToolCall("call_write", toolloop.WriteToolName, `{"path":"prompt.md","content":"embedded"}`)
		}
		return submitDone()
	})
	if result := run("test/model"); !result.Unverified {
		t.Fatalf("native result = %+v, want an unverified edit", result)
	}
	if result := run("acp/default"); result.OK || !result.Unverified {
		t.Fatalf("ACP result = %+v, want the pass refused since ACP workers report no checks", result)
	}
}

func TestARenameByAProgramThatAReadOnlyScriptRunsNeedsACheck(t *testing.T) {
	testkit.RequireGit(t)
	root := t.TempDir()
	testkit.GitInitEmpty(t, root)
	writeModule(t, root)
	if err := os.WriteFile(filepath.Join(root, "page.html"), []byte("embedded"), 0o600); err != nil {
		t.Fatal(err)
	}
	testkit.GitCommitAll(t, root, "init")
	result, results, _ := runAddDirsImplementer(t, root, nil, func(index int) string {
		if index == 0 {
			return testkit.LLMToolCall("call_script", toolloop.RunScriptToolName, `{"code":"fmt.Println(run(\"git\", \"mv\", \"page.html\", \"renamed.html\"))"}`)
		}
		return testkit.LLMSubmit("## Changes\nRenamed the page.\n\n## Checks\nnone\n", "done")
	})
	if _, err := os.Stat(filepath.Join(root, "renamed.html")); err != nil {
		t.Fatalf("the script did not rename the page: %v; tool results = %q", err, results)
	}
	if result.OK || !strings.HasPrefix(result.Error, unverifiedPrefix) {
		t.Fatalf("result = %+v, want a rename by a nested program sent back until a check passes", result)
	}
}
