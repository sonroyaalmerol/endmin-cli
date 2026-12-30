package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

func repeatFixture(t testing.TB, mutate func(*Options)) *hostFixture {
	t.Helper()
	f := newFixture(t, mutate)
	f.host.setEntries(stageEntries(workflow.StageExecute))
	f.host.SetActive([]string{"read"})
	must.OK(t, os.WriteFile(filepath.Join(f.host.Cwd(), "notes.txt"), []byte("normal tool output"), 0o600))
	return f
}

func TestBridgeWarnsWhenItsOwnToolsRepeatATransientOutcome(t *testing.T) {
	cases := map[string]struct{ tool, args, warning string }{
		"empty grep":        {"grep_search", `{"pattern":"absent-from-every-file"}`, "found nothing again"},
		"empty glob":        {"glob_files", `{"pattern":"*.absent"}`, "found nothing again"},
		"absent old string": {"edit_file", `{"path":"notes.txt","old":"absent","new":"present"}`, "missed the file again"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := repeatFixture(t, nil)
			f.host.SetActive([]string{"read", "edit"})
			handler := newBridgeHandler(f.host)
			var result mcp.Result
			for range 2 {
				var err error
				if result, err = handler.Call(t.Context(), c.tool, json.RawMessage(c.args), nil); err != nil {
					t.Fatalf("%s call: %v", c.tool, err)
				}
			}
			if !strings.Contains(result.Text, c.warning) {
				t.Fatalf("second %s result = %q, want the warning %q", c.tool, result.Text, c.warning)
			}
		})
	}
}

func searchAroundAnOutsideWrite(t *testing.T, f *hostFixture) mcp.Result {
	t.Helper()
	handler := newBridgeHandler(f.host)
	search := func() mcp.Result {
		result, err := handler.Call(t.Context(), "grep_search", json.RawMessage(`{"pattern":"absent-from-every-file"}`), nil)
		if err != nil {
			t.Fatalf("grep_search call: %v", err)
		}
		return result
	}
	search()
	must.OK(t, os.WriteFile(filepath.Join(f.host.Cwd(), "outside.txt"), []byte("written by another program"), 0o600))
	return search()
}

func TestBridgeDropsWarningsWhenARepositoryChanges(t *testing.T) {
	f := repeatFixture(t, nil)
	if result := searchAroundAnOutsideWrite(t, f); strings.Contains(result.Text, "found nothing again") {
		t.Fatalf("search after an outside write = %q, want no warning for the new workspace", result.Text)
	}
}

func TestBridgeDropsWarningsWhenADirectoryWithoutGitChanges(t *testing.T) {
	f := repeatFixture(t, func(opts *Options) { opts.Cwd = t.TempDir() })
	if result := searchAroundAnOutsideWrite(t, f); strings.Contains(result.Text, "found nothing again") {
		t.Fatalf("search after an outside write = %q, want no warning for the new workspace", result.Text)
	}
}
