package app

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestToolDisplayName(t *testing.T) {
	cases := map[string]string{
		"Run mcp_workflow_workflow_read":            "workflow_read",
		"mcp_fs_read_file":                          "read_file",
		"Run ls -la":                                "Run ls -la",
		"Edit foo.go":                               "Edit foo.go",
		"MCP Tool workflow_read":                    "workflow_read",
		"Run mcp_workflow_workflow_read /README.md": "workflow_read /README.md",
	}
	for input, want := range cases {
		if got := ToolDisplayName(input); got != want {
			t.Fatalf("ToolDisplayName(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestToolArgsLine(t *testing.T) {
	raw := json.RawMessage(`{"path":"README.md","command":"ls\n-la"}`)
	if got := ToolArgsLine(raw); got != "README.md" {
		t.Fatalf("args = %q", got)
	}
	for _, wrapped := range []string{
		`{"Arguments":{"path":"README.md"},"ServerName":"workflow","ToolName":"read_file"}`,
		`{"Arguments":"{\"path\":\"README.md\"}","ServerName":"workflow","ToolName":"read_file"}`,
	} {
		if got := ToolArgsLine(json.RawMessage(wrapped)); got != "README.md" {
			t.Fatalf("args of %s = %q", wrapped, got)
		}
	}
	raw = json.RawMessage(`{"zeta":"z","alpha":"a\nb"}`)
	if got := ToolArgsLine(raw); got != "alpha=a b zeta=z" {
		t.Fatalf("fallback args = %q", got)
	}
}

func TestParseUnifiedDiffNumbersHunksAndFiles(t *testing.T) {
	files, ok := parseUnifiedDiff("diff --git a/a.go b/a.go\nindex 1..2 100644\n--- a/a.go\n+++ b/a.go\n@@ -10,2 +10,2 @@\n ctx\n-old\n+new\n@@ -30 +30,2 @@\n tail\n+more\n\\ No newline at end of file\ndiff --git a/new.go b/new.go\n--- /dev/null\n+++ b/new.go\n@@ -0,0 +1,2 @@\n+package x\n+\nreplaced 1 occurrence(s)")
	if !ok || len(files) != 2 {
		t.Fatalf("files = %+v, ok = %v", files, ok)
	}
	a := files[0]
	if a.path != "a.go" || a.added != 2 || a.removed != 1 || a.created {
		t.Fatalf("a.go = %+v", a)
	}
	want := []diffLine{{' ', 10, 10, "ctx"}, {'-', 11, 0, "old"}, {'+', 0, 11, "new"}, {kind: '~'}, {' ', 30, 30, "tail"}, {'+', 0, 31, "more"}}
	if !slices.Equal(a.lines, want) {
		t.Fatalf("a.go lines = %+v", a.lines)
	}
	if created := files[1]; created.path != "new.go" || !created.created || created.added != 2 {
		t.Fatalf("new.go = %+v", created)
	}
	if _, ok := parseUnifiedDiff("--- FAIL: TestX\nexit code: 1"); ok {
		t.Fatal("test output was taken for a diff")
	}
}
