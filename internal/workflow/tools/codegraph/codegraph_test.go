package codegraph_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/codegraph"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

const (
	retrySource = "package retry\n\nfunc Retry(n int) int { return backoff(n) }\n\nfunc backoff(n int) int {\n\treturn n * 2\n}\n"
	otherSource = "package other\n\nfunc Other() int { return 1 }\n"
)

func newCodeRepo(t *testing.T, file, source string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module retrymod\n\ngo 1.22\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, file), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func toolkitTool(t *testing.T, tools []toolkit.Tool, name string) toolkit.Tool {
	t.Helper()
	for _, tool := range tools {
		if tool.Spec.Name == name {
			return tool
		}
	}
	t.Fatalf("Tools lack %q", name)
	return toolkit.Tool{}
}

func loopTool(t *testing.T, tools []toolloop.Tool, name string) toolloop.Tool {
	t.Helper()
	for _, tool := range tools {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("LoopTools lack %q", name)
	return toolloop.Tool{}
}

func TestToolsOfferEveryCodeGraphToolInParallel(t *testing.T) {
	tools := codegraph.Tools(func() string { return t.TempDir() }, nil)
	want := []string{
		codegraph.GetSymbolsTool,
		codegraph.CodeSymbolsTool,
		codegraph.CodeDefinitionTool,
		codegraph.CodeCallersTool,
		codegraph.CodeCalleesTool,
		codegraph.CodeImpactTool,
		codegraph.CodeDependencyTool,
		codegraph.CodeLeftoversTool,
	}
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Spec.Name)
		if tool.Spec.ExecutionMode != adapter.ExecutionParallel {
			t.Fatalf("%s execution mode = %q, want %q", tool.Spec.Name, tool.Spec.ExecutionMode, adapter.ExecutionParallel)
		}
	}
	if !slices.Equal(names, want) {
		t.Fatalf("Tools names = %v, want %v", names, want)
	}
}

func TestLoopToolsOfferEveryCodeGraphToolInParallel(t *testing.T) {
	tools := codegraph.LoopTools(t.TempDir(), nil)
	want := []string{
		codegraph.GetSymbolsTool,
		codegraph.CodeSymbolsTool,
		codegraph.CodeDefinitionTool,
		codegraph.CodeCallersTool,
		codegraph.CodeCalleesTool,
		codegraph.CodeImpactTool,
		codegraph.CodeDependencyTool,
		codegraph.CodeLeftoversTool,
	}
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
		if !tool.Parallel {
			t.Fatalf("%s Parallel = false, want true", tool.Name)
		}
	}
	if !slices.Equal(names, want) {
		t.Fatalf("LoopTools names = %v, want %v", names, want)
	}
}

func TestToolsAndLoopToolsReturnTheSameResults(t *testing.T) {
	root := newCodeRepo(t, "retry.go", retrySource)
	tools := codegraph.Tools(func() string { return root }, nil)
	loops := codegraph.LoopTools(root, nil)
	cases := []struct {
		name string
		args string
		want []string
	}{
		{codegraph.GetSymbolsTool, `{"path":"retry.go"}`, []string{"retry.go", "func Retry"}},
		{codegraph.CodeSymbolsTool, `{"query":"Retry"}`, []string{"retry.go:", ".Retry"}},
		{codegraph.CodeDefinitionTool, `{"symbol":"retrymod.backoff","body":true}`, []string{"retry.go:5", "return n * 2"}},
		{codegraph.CodeCallersTool, `{"symbol":"backoff"}`, []string{".Retry"}},
		{codegraph.CodeCalleesTool, `{"symbol":"Retry","depth":2}`, []string{".backoff"}},
		{codegraph.CodeCalleesTool, `{"symbol":"Retry","to":"backoff"}`, []string{".Retry", "calls (exact)", ".backoff"}},
		{codegraph.CodeCalleesTool, `{"symbol":"backoff","to":"Retry"}`, []string{"no chain of calls from backoff to Retry"}},
		{codegraph.CodeDependencyTool, `{"name":"example.com/absent"}`, []string{"example.com/absent"}},
		{codegraph.CodeImpactTool, `{"symbols":["retrymod.backoff"]}`, []string{"affected decls=", ".Retry"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := toolkitTool(t, tools, tc.name).Run(t.Context(), json.RawMessage(tc.args), nil)
			if err != nil {
				t.Fatalf("%s through Tools returned error: %v", tc.name, err)
			}
			if result.IsError {
				t.Fatalf("%s through Tools failed: %s", tc.name, result.Text)
			}
			for _, want := range tc.want {
				if !strings.Contains(result.Text, want) {
					t.Fatalf("%s through Tools = %q, want it to contain %q", tc.name, result.Text, want)
				}
			}
			text, err := loopTool(t, loops, tc.name).Run(t.Context(), json.RawMessage(tc.args))
			if err != nil {
				t.Fatalf("%s through LoopTools returned error: %v", tc.name, err)
			}
			if text != result.Text {
				t.Fatalf("%s output differs between Tools and LoopTools:\nTools: %q\nLoopTools: %q", tc.name, result.Text, text)
			}
		})
	}
}

func TestToolsReadTheWorkingDirectoryWhenCalled(t *testing.T) {
	first := newCodeRepo(t, "retry.go", retrySource)
	second := newCodeRepo(t, "other.go", otherSource)
	current := first
	tool := toolkitTool(t, codegraph.Tools(func() string { return current }, nil), codegraph.GetSymbolsTool)
	firstResult, err := tool.Run(t.Context(), json.RawMessage(`{"path":"."}`), nil)
	if err != nil || firstResult.IsError || !strings.Contains(firstResult.Text, "retry.go") {
		t.Fatalf("get_symbols in the first repository = %+v (%v), want retry.go", firstResult, err)
	}
	current = second
	secondResult, err := tool.Run(t.Context(), json.RawMessage(`{"path":"."}`), nil)
	if err != nil || secondResult.IsError || !strings.Contains(secondResult.Text, "other.go") {
		t.Fatalf("get_symbols after the working directory changed = %+v (%v), want other.go", secondResult, err)
	}
}

func TestToolsFailWithoutAWorkingDirectory(t *testing.T) {
	tool := toolkitTool(t, codegraph.Tools(func() string { return "" }, nil), codegraph.GetSymbolsTool)
	result, err := tool.Run(t.Context(), json.RawMessage(`{"path":"."}`), nil)
	if err != nil {
		t.Fatalf("Tools without a working directory returned error: %v", err)
	}
	if !result.IsError || !strings.Contains(result.Text, codegraph.ErrCodeNoStage) {
		t.Fatalf("Tools without a working directory = %+v, want a failed result naming %q", result, codegraph.ErrCodeNoStage)
	}
}

func TestCodeToolsRefusePathsOutsideTheWorkspace(t *testing.T) {
	root := newCodeRepo(t, "retry.go", retrySource)
	tools := codegraph.Tools(func() string { return root }, nil)
	result, err := toolkitTool(t, tools, codegraph.GetSymbolsTool).Run(t.Context(), json.RawMessage(`{"path":"../outside.go"}`), nil)
	if err != nil {
		t.Fatalf("Tools path escape returned error: %v", err)
	}
	if !result.IsError || !strings.Contains(result.Text, codegraph.ErrGetSymbolsEscape) {
		t.Fatalf("Tools path escape = %+v, want a failed result naming %q", result, codegraph.ErrGetSymbolsEscape)
	}
	_, err = loopTool(t, codegraph.LoopTools(root, nil), codegraph.GetSymbolsTool).Run(t.Context(), json.RawMessage(`{"path":"../outside.go"}`))
	if err == nil {
		t.Fatal("LoopTools path escape succeeded, want an error")
	}
}

func TestCodeImpactRefusesWhenNoTargetIsGiven(t *testing.T) {
	root := newCodeRepo(t, "retry.go", retrySource)
	result, err := toolkitTool(t, codegraph.Tools(func() string { return root }, nil), codegraph.CodeImpactTool).Run(t.Context(), json.RawMessage(`{}`), nil)
	if err != nil {
		t.Fatalf("Tools code_impact without a target returned error: %v", err)
	}
	if !result.IsError || !strings.Contains(result.Text, codegraph.ErrCodeImpact) {
		t.Fatalf("Tools code_impact without a target = %+v, want a failed result naming %q", result, codegraph.ErrCodeImpact)
	}
	if _, err := loopTool(t, codegraph.LoopTools(root, nil), codegraph.CodeImpactTool).Run(t.Context(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("LoopTools code_impact without a target succeeded, want an error")
	}
}

func TestSymbolSliceAndPackageDependencies(t *testing.T) {
	root := newCodeRepo(t, "retry.go", "package retry\nimport \"strings\"\nfunc Start(){ Retry() }\nfunc Retry(){ work(strings.TrimSpace(\" x \")) }\nfunc work(string){}\n")
	tools := codegraph.LoopTools(root, nil)
	got, err := loopTool(t, tools, codegraph.CodeDefinitionTool).Run(t.Context(), json.RawMessage(`{"symbol":"Retry","slice":true}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{".Start", ".work", "func Retry()", "File imports: strings"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
	for _, name := range []string{"retrymod", "strings"} {
		got, err = loopTool(t, tools, codegraph.CodeDependencyTool).Run(t.Context(), json.RawMessage(`{"name":"`+name+`","graph":true}`))
		if err != nil || !strings.Contains(got, "retrymod -> strings") {
			t.Fatal(got, err)
		}
	}
}
