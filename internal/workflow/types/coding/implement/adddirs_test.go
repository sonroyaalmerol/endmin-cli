package implement_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	_ "github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/implement"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

type addDirScript struct {
	mu      sync.Mutex
	calls   int
	results []string
	prompts []string
}

func runAddDirsImplementer(t *testing.T, root string, addDirs []string, reply func(index int) string) (implement.ImplementResult, string, string) {
	t.Helper()
	return runConfigured(t, implement.Config{}, root, addDirs, reply)
}

func runConfigured(t *testing.T, cfg implement.Config, root string, addDirs []string, reply func(index int) string) (implement.ImplementResult, string, string) {
	t.Helper()
	script := &addDirScript{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
			return
		}
		var request struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(body, &request); err != nil {
			t.Errorf("decode body: %v", err)
			return
		}
		script.mu.Lock()
		for _, message := range request.Messages {
			switch message.Role {
			case "tool":
				script.results = append(script.results, message.Content)
			case "system", "user":
				if script.calls == 0 {
					script.prompts = append(script.prompts, message.Content)
				}
			}
		}
		index := script.calls
		script.calls++
		script.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if _, err := io.WriteString(w, reply(index)); err != nil {
			t.Errorf("write reply: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	providers := map[string]spec.Provider{"test": {BaseURL: srv.URL, Tools: spec.BoolPtr(true)}}
	client := &llm.Client{Providers: providers, Keys: testkit.Keys{"test": testkit.TestKey}}
	cfg.Models = func() spec.ModelConfig { return spec.ModelConfig{Providers: providers} }
	feed := worker.NewMonitor(nil, "").Start(spec.Implementer, "test/model", nil)
	result, err := implement.RunImplementer(t.Context(), nil, cfg, client, implement.ImplementInput{Key: "test/model", Prompt: "Change the files.", Cwd: root, AddDirs: addDirs, Feed: feed})
	if err != nil {
		t.Fatal(err)
	}
	script.mu.Lock()
	defer script.mu.Unlock()
	return result, strings.Join(script.results, "\n"), strings.Join(script.prompts, "\n")
}

func TestImplementerReadsAndEditsFilesInAddDirs(t *testing.T) {
	root := t.TempDir()
	extra := t.TempDir()
	read := filepath.Join(extra, "read.txt")
	note := filepath.Join(extra, "note.txt")
	if err := os.WriteFile(read, []byte("alpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(note, []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, results, _ := runAddDirsImplementer(t, root, []string{extra}, func(index int) string {
		if index == 0 {
			return testkit.LLMToolCall("call_read", toolloop.ReadFileToolName, fmt.Sprintf(`{"path":%q}`, read))
		}
		if index == 1 {
			return testkit.LLMToolCall("call_edit", toolloop.EditFileToolName, fmt.Sprintf(`{"path":%q,"old":"one","new":"two"}`, note))
		}
		return testkit.LLMSubmit("## Changes\nEdited note.txt.\n\n## Checks\nnone\n", "done")
	})
	if !result.OK {
		t.Fatalf("result = %+v, want a completed pass", result)
	}
	if !strings.Contains(results, "alpha") {
		t.Fatalf("tool results = %q, want the add-dir file contents", results)
	}
	if data, err := os.ReadFile(note); err != nil || string(data) != "two\n" {
		t.Fatalf("edited add-dir file = %q, err %v", data, err)
	}
}

func TestImplementerRefusesPathsOutsideRootsAndAddDirs(t *testing.T) {
	root := t.TempDir()
	extra := t.TempDir()
	outside := filepath.Join(t.TempDir(), "note.txt")
	if err := os.WriteFile(outside, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, results, _ := runAddDirsImplementer(t, root, []string{extra}, func(index int) string {
		if index == 0 {
			return testkit.LLMToolCall("call_edit", toolloop.EditFileToolName, fmt.Sprintf(`{"path":%q,"old":"secret","new":"changed"}`, outside))
		}
		return testkit.LLMSubmit("## Changes\nEdited note.txt.\n\n## Checks\nnone\n", "done")
	})
	if !strings.Contains(results, toolloop.ErrPathEscape.Error()) {
		t.Fatalf("tool results = %q, want %q", results, toolloop.ErrPathEscape.Error())
	}
	if data, err := os.ReadFile(outside); err != nil || string(data) != "secret\n" {
		t.Fatalf("outside file = %q, err %v", data, err)
	}
}

func TestImplementerPromptNamesAdditionalDirectories(t *testing.T) {
	root := t.TempDir()
	extra := t.TempDir()
	result, _, prompts := runAddDirsImplementer(t, root, []string{" " + extra + " ", extra}, func(int) string {
		return testkit.LLMSubmit("## Changes\nnone\n\n## Checks\nnone\n", "done")
	})
	if !result.OK {
		t.Fatalf("result = %+v, want a completed pass", result)
	}
	if got := strings.Count(prompts, extra); got != 1 {
		t.Fatalf("additional directory %s appears %d times in prompt, want once; prompt = %q", extra, got, prompts)
	}
	if !strings.Contains(prompts, "Inspect and edit only files inside the workspace and any additional allowed directories:") {
		t.Fatalf("prompt = %q, want it to allow files in additional allowed directories", prompts)
	}
}

func TestACPImplementerPassesAddDirsToWorker(t *testing.T) {
	root := t.TempDir()
	extra := t.TempDir()
	host := testkit.NewACPHost()
	host.SetScript(testkit.Script{MessageChunks: []string{"## Changes\nnone\n\n## Checks\nnone\n"}})
	providers := map[string]spec.Provider{"acp": {Kind: spec.ProviderKindACP, Models: []string{"default"}}}
	cfg := implement.Config{
		Models: func() spec.ModelConfig { return spec.ModelConfig{Providers: providers} },
		Registry: agent.NewBackendRegistry(agent.BackendDeps{
			Config:  spec.ModelConfig{Providers: providers},
			Starter: host.Starter(),
		}),
	}
	feed := worker.NewMonitor(nil, "").Start(spec.Implementer, "acp/default", nil)
	result, err := implement.RunImplementer(t.Context(), nil, cfg, nil, implement.ImplementInput{Key: "acp/default", Prompt: "Change the files.", Cwd: root, AddDirs: []string{extra}, Feed: feed})
	if err != nil {
		t.Fatal(err)
	}
	if !result.OK {
		t.Fatalf("result = %+v, want a completed pass", result)
	}
	fake := host.Fake()
	if fake == nil {
		t.Fatal("no ACP agent was started")
	}
	sessions := fake.NewSessions()
	if len(sessions) != 1 {
		t.Fatalf("ACP sessions = %+v, want one", sessions)
	}
	if !slices.Contains(sessions[0].AdditionalDirectories, extra) {
		t.Fatalf("ACP additional directories = %v, want %s", sessions[0].AdditionalDirectories, extra)
	}
	prompts := fake.Prompts()
	if len(prompts) != 1 {
		t.Fatalf("ACP prompts = %+v, want one", prompts)
	}
	if text := testkit.PromptText(prompts[0]); !strings.Contains(text, extra) {
		t.Fatalf("ACP prompt = %q, want it to name the additional directory %s", text, extra)
	}
}

func TestImplementerRunRefusesGitCommitThroughRunProgram(t *testing.T) {
	root := t.TempDir()
	_, results, _ := runAddDirsImplementer(t, root, nil, func(index int) string {
		if index == 0 {
			return testkit.LLMToolCall("call_git", toolloop.RunProgramToolName, `{"argv":["git","commit","-m","msg"]}`)
		}
		return testkit.LLMSubmit("## Changes\nnone\n\n## Checks\nnone\n", "done")
	})
	if !strings.Contains(results, "implementer must not run git commit") {
		t.Fatalf("tool results = %q, want the git commit refusal so the run cannot commit", results)
	}
}

func TestImplementerPromptOmitsAdditionalDirectoriesWhenNoneConfigured(t *testing.T) {
	root := t.TempDir()
	result, _, prompts := runAddDirsImplementer(t, root, nil, func(int) string {
		return testkit.LLMSubmit("## Changes\nnone\n\n## Checks\nnone\n", "done")
	})
	if !result.OK {
		t.Fatalf("result = %+v, want a completed pass", result)
	}
	if strings.Contains(prompts, "Additional allowed directories") {
		t.Fatalf("prompt = %q, want no additional directories section when none are configured", prompts)
	}
}
