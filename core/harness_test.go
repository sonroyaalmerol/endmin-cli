package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
)

const hookDeniedPath = "../outside.txt"

type fixtureServer struct{}

func (fixtureServer) Tools() []mcp.Tool {
	return []mcp.Tool{{Name: "echo", InputSchema: json.RawMessage(`{"type":"object"}`)}, {Name: "hidden", InputSchema: json.RawMessage(`{"type":"object"}`)}}
}
func (fixtureServer) Call(_ context.Context, name string, args json.RawMessage, _ func(string)) (mcp.Result, error) {
	return mcp.Result{Text: name + " " + string(args)}, nil
}

func TestHarnessHelper(t *testing.T) {
	if os.Getenv("ENDMIN_TEST_SERVER") == "yes" {
		must.OK(t, mcp.Serve(t.Context(), os.Stdin, os.Stdout, fixtureServer{}, mcp.ServerInfo{Name: "fixture", Version: "1"}))
		return
	}
	if len(os.Args) < 4 || os.Args[len(os.Args)-2] != "--" {
		return
	}
	var input struct {
		Event, Tool string
		Input       map[string]any
	}
	must.OK(t, json.NewDecoder(os.Stdin).Decode(&input))
	f, err := os.OpenFile(os.Args[len(os.Args)-1], os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	must.OK(t, err)
	if _, err := f.WriteString(input.Event + " " + input.Tool + "\n"); err != nil {
		t.Fatal(err)
	}
	must.OK(t, f.Close())
	if input.Input["deny"] == true || input.Input["path"] == hookDeniedPath {
		t.Fatal("denied")
	}
}

func TestHarnessMCPAndHooks(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "hook log")
	exe, err := os.Executable()
	must.OK(t, err)
	path := filepath.Join(dir, "harness.json")
	hooks := map[string][][]string{}
	for _, event := range []string{"SessionStart", "SessionEnd", "PreToolUse", "PostToolUse"} {
		hooks[event] = [][]string{{exe, "-test.run=^TestHarnessHelper$", "--", log}}
	}
	data, err := json.Marshal(map[string]any{"hooks": hooks, "mcpServers": []any{map[string]any{"command": exe, "args": []string{"-test.run=^TestHarnessHelper$"}, "name": "demo", "tools": []string{"echo"}, "env": []string{"ENDMIN_TEST_SERVER"}}}})
	must.OK(t, err)
	must.OK(t, os.WriteFile(path, data, 0600))
	t.Setenv("ENDMIN_HARNESS", path)
	t.Setenv("ENDMIN_TEST_SERVER", "yes")
	f := newFixture(t, func(o *Options) { o.Env = []string{} })
	tools := f.host.toolHandler().Tools()
	if !slices.ContainsFunc(tools, func(tool mcp.Tool) bool { return tool.Name == "mcp__demo__echo" }) || slices.ContainsFunc(tools, func(tool mcp.Tool) bool { return strings.Contains(tool.Name, "__hidden") }) {
		t.Fatal("wrong external tool list")
	}
	if got := f.callTool(t, "mcp__demo__echo", map[string]any{"hello": 1}); !strings.Contains(got, "echo") {
		t.Fatal(got)
	}
	if got := f.callTool(t, "mcp__demo__echo", map[string]any{"deny": true}); !strings.Contains(got, "PreToolUse hook failed") {
		t.Fatal(got)
	}
	must.OK(t, f.host.Close(t.Context()))
	events, err := os.ReadFile(log)
	if err != nil || string(events) != "SessionStart \nPreToolUse mcp__demo__echo\nPostToolUse mcp__demo__echo\nPreToolUse mcp__demo__echo\nSessionEnd \n" {
		t.Fatalf("events %q, %v", events, err)
	}
}
