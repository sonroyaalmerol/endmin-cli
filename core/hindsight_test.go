package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/hindsight"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

func hindsightFixture(t testing.TB, mutate func(*Options)) *hostFixture {
	t.Helper()
	f := newFixture(t, mutate)
	f.host.setEntries(stageEntries(workflow.StageExecute))
	f.host.SetActive([]string{"read"})
	if err := os.WriteFile(filepath.Join(f.host.Cwd(), "notes.txt"), []byte("normal tool output"), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

func seedHindsightRule(t *testing.T, f *hostFixture, tool, mainArg, hint, action string) string {
	t.Helper()
	store, err := hindsight.Load(hindsight.Path(f.host.opts.AgentDir, f.host.memRepo.ID))
	if err != nil {
		t.Fatalf("load hindsight store: %v", err)
	}
	rule := store.Upsert(hindsight.Rule{
		Tool:       tool,
		ArgPattern: hindsight.ArgPattern(mainArg),
		Signature:  "test-sig",
		Hint:       hint,
		Action:     action,
	})
	if err := store.Set(rule.ID, true, action); err != nil {
		t.Fatalf("enable hindsight rule: %v", err)
	}
	if err := store.Save(); err != nil {
		t.Fatalf("save hindsight rule: %v", err)
	}
	return rule.ID
}

func readFileViaBridge(t *testing.T, host *Host, path string) mcp.Result {
	t.Helper()
	result, err := newBridgeHandler(host).Call(t.Context(), "read_file", json.RawMessage(`{"path":"`+path+`"}`), nil)
	if err != nil {
		t.Fatalf("read_file call: %v", err)
	}
	return result
}

func TestBridgeRefusesCallMatchingRefuseRuleWithoutRunningTool(t *testing.T) {
	f := hindsightFixture(t, nil)
	if f.host.hind == nil {
		t.Fatal("hindsight engine did not open with a non-empty AgentDir")
	}
	seedHindsightRule(t, f, "read_file", "notes.txt", "notes.txt was renamed", hindsight.ActionRefuse)
	result := readFileViaBridge(t, f.host, "notes.txt")
	if !result.IsError {
		t.Fatalf("result = %+v, want an error from the refusing rule", result)
	}
	if !strings.Contains(result.Text, "notes.txt was renamed") {
		t.Fatalf("result text = %q, want the rule hint", result.Text)
	}
	if strings.Contains(result.Text, "normal tool output") {
		t.Fatalf("result text = %q, want the tool not to have run", result.Text)
	}
}

func TestBridgeAppendsHindsightNoteForWarnRule(t *testing.T) {
	f := hindsightFixture(t, nil)
	seedHindsightRule(t, f, "read_file", "notes.txt", "notes.txt holds stale notes", hindsight.ActionWarn)
	result := readFileViaBridge(t, f.host, "notes.txt")
	if result.IsError {
		t.Fatalf("result = %+v, want a warn rule not to fail the call", result)
	}
	if !strings.Contains(result.Text, "normal tool output") {
		t.Fatalf("result text = %q, want the tool's normal output", result.Text)
	}
	if !strings.Contains(result.Text, "<hindsight>") || !strings.Contains(result.Text, "notes.txt holds stale notes") {
		t.Fatalf("result text = %q, want a <hindsight> note with the hint", result.Text)
	}
}

func TestBridgeWarnsWhenItsOwnToolsRepeatATransientOutcome(t *testing.T) {
	cases := map[string]struct{ tool, args, warning string }{
		"empty grep":        {"grep_search", `{"pattern":"absent-from-every-file"}`, "found nothing again"},
		"empty glob":        {"glob_files", `{"pattern":"*.absent"}`, "found nothing again"},
		"absent old string": {"edit_file", `{"path":"notes.txt","old":"absent","new":"present"}`, "missed the file again"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := hindsightFixture(t, nil)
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
	if err := os.WriteFile(filepath.Join(f.host.Cwd(), "outside.txt"), []byte("written by another program"), 0o600); err != nil {
		t.Fatal(err)
	}
	return search()
}

func TestBridgeDropsWarningsWhenARepositoryChanges(t *testing.T) {
	f := hindsightFixture(t, nil)
	if result := searchAroundAnOutsideWrite(t, f); strings.Contains(result.Text, "found nothing again") {
		t.Fatalf("search after an outside write = %q, want no warning for the new workspace", result.Text)
	}
}

func TestBridgeDropsWarningsWhenADirectoryWithoutGitChanges(t *testing.T) {
	f := hindsightFixture(t, func(opts *Options) { opts.Cwd = t.TempDir() })
	if result := searchAroundAnOutsideWrite(t, f); strings.Contains(result.Text, "found nothing again") {
		t.Fatalf("search after an outside write = %q, want no warning for the new workspace", result.Text)
	}
}

func TestBridgeSkipsHindsightWhenModeIsOff(t *testing.T) {
	f := hindsightFixture(t, func(opts *Options) {
		opts.Models = spec.ModelConfig{Hindsight: &spec.Hindsight{Mode: spec.GateOff}}
	})
	if f.host.hind == nil {
		t.Fatal("hindsight engine did not open, want the mode check to skip it")
	}
	seedHindsightRule(t, f, "read_file", "notes.txt", "notes.txt holds stale notes", hindsight.ActionWarn)
	result := readFileViaBridge(t, f.host, "notes.txt")
	if result.IsError {
		t.Fatalf("result = %+v, want the tool to run normally", result)
	}
	if !strings.Contains(result.Text, "normal tool output") {
		t.Fatalf("result text = %q, want the tool's normal output", result.Text)
	}
	if strings.Contains(result.Text, "<hindsight>") {
		t.Fatalf("result text = %q, want no hindsight note while mode is off", result.Text)
	}
}
