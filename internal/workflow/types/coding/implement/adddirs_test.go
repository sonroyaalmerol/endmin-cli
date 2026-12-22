package implement_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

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
}

func runAddDirsImplementer(t *testing.T, root string, addDirs []string, reply func(index int) string) (implement.ImplementResult, string) {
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
			if message.Role == "tool" {
				script.results = append(script.results, message.Content)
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
	cfg := implement.Config{Models: func() spec.ModelConfig { return spec.ModelConfig{Providers: providers} }}
	feed := worker.NewMonitor(nil, "").Start(spec.Implementer, "test/model", nil)
	result, err := implement.RunImplementer(t.Context(), nil, cfg, client, implement.ImplementInput{Key: "test/model", Prompt: "Change the files.", Cwd: root, AddDirs: addDirs, Feed: feed})
	if err != nil {
		t.Fatal(err)
	}
	script.mu.Lock()
	defer script.mu.Unlock()
	return result, strings.Join(script.results, "\n")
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
	result, results := runAddDirsImplementer(t, root, []string{extra}, func(index int) string {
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
	_, results := runAddDirsImplementer(t, root, []string{extra}, func(index int) string {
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
