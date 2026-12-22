package toolloop_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func TestShellGuardTable(t *testing.T) {
	cases := []struct {
		command string
		tool    string
		flagged bool
	}{
		{"cat f", "read_file", true},
		{"head -n5 f", "read_file", true},
		{"cat > f <<EOF", "write", true},
		{"grep -rn x .", "grep_search", true},
		{"rg foo", "grep_search", true},
		{"find . -name x", "glob_files", true},
		{"find . -name '*.o' -delete", "", false},
		{"find . -exec rm {} +", "", false},
		{"ls -R", "glob_files", true},
		{"sed -i s/a/b/ f", "edit_file", true},
		{"perl -pi -e 's/a/b/' f", "edit_file", true},
		{"python3 -c 'print(1)'", "run_script", true},
		{"python3 - <<EOF", "run_script", true},
		{"FOO=1 sudo cat f", "read_file", true},
		{"git grep x", "", false},
		{"go test ./... | grep FAIL", "", false},
		{"ls", "", false},
		{"python3 x.py", "", false},
		{"python3 -m pytest", "", false},
		{"echo hi > /dev/null", "", false},
		{"cat f | head", "read_file", true},
	}
	for _, tc := range cases {
		notices, deny := guard.Check(guard.Warn, tc.command)
		if deny {
			t.Errorf("%q was denied in warn mode", tc.command)
		}
		if tc.flagged {
			if len(notices) != 1 {
				t.Errorf("%q notices = %v, want one", tc.command, notices)
				continue
			}
			if !strings.Contains(notices[0], "use "+tc.tool+" instead") {
				t.Errorf("%q notice = %q, want tool %s", tc.command, notices[0], tc.tool)
			}
			continue
		}
		if len(notices) != 0 {
			t.Errorf("%q notices = %v, want none", tc.command, notices)
		}
	}
}

func TestShellGuardInnerCommands(t *testing.T) {
	cases := []struct {
		command string
		tool    string
	}{
		{"bash -c 'sed -i s/a/b/ f'", "edit_file"},
		{`sh -lc "cat foo.go"`, "read_file"},
		{`eval "rg foo"`, "grep_search"},
		{"timeout 5 rg x", "grep_search"},
		{"xargs sed -i s/a/b/", "edit_file"},
		{"nice -n 2 sed -i s/a/b/ f", "edit_file"},
		{"stdbuf -oL cat foo.go", "read_file"},
		{"bash -c 'go test ./...'", ""},
		{"eval echo hi", ""},
		{"go test ./... | xargs grep foo", ""},
	}
	for _, tc := range cases {
		for _, mode := range []string{guard.Warn, guard.Strict} {
			notices, deny := guard.Check(mode, tc.command)
			want := tc.tool != "" && mode == guard.Strict
			if deny != want {
				t.Errorf("%s %q denied = %v, want %v", mode, tc.command, deny, want)
			}
			if tc.tool == "" {
				if len(notices) != 0 {
					t.Errorf("%s %q notices = %v, want none", mode, tc.command, notices)
				}
				continue
			}
			if len(notices) != 1 || !strings.Contains(notices[0], "use "+tc.tool+" instead") {
				t.Errorf("%s %q notices = %v, want %s", mode, tc.command, notices, tc.tool)
			}
		}
	}
}

func TestShellGuardNestingDepthBound(t *testing.T) {
	if notices, deny := guard.Check(guard.Strict, `bash -c "bash -c 'cat f'"`); len(notices) != 1 || !deny {
		t.Fatalf("two levels = %v, %v", notices, deny)
	}
	nested := "rg x"
	for range 3 {
		nested = "timeout 5 " + nested
	}
	if notices, deny := guard.Check(guard.Strict, nested); len(notices) != 1 || !deny {
		t.Fatalf("three wrappers = %v, %v", notices, deny)
	}
	for range 9 {
		nested = "timeout 5 " + nested
	}
	if notices, deny := guard.Check(guard.Strict, nested); len(notices) != 0 || deny {
		t.Fatalf("twelve wrappers = %v, %v", notices, deny)
	}
	if notices, deny := guard.Check(guard.Strict, nested); len(notices) != 0 || deny {
		t.Fatalf("twelve levels = %v, %v", notices, deny)
	}
}

func TestShellGuardModes(t *testing.T) {
	if notices, deny := guard.Check(guard.Off, "cat f"); len(notices) != 0 || deny {
		t.Fatalf("off = %v, %v", notices, deny)
	}
	if notices, deny := guard.Check(guard.Warn, "cat f"); len(notices) != 1 || deny {
		t.Fatalf("warn = %v, %v", notices, deny)
	}
	if notices, deny := guard.Check("", "cat f"); len(notices) != 1 || deny {
		t.Fatalf("empty mode = %v, %v", notices, deny)
	}
	if notices, deny := guard.Check("unknown", "cat f"); len(notices) != 1 || deny {
		t.Fatalf("unknown mode = %v, %v", notices, deny)
	}
	if notices, deny := guard.Check(guard.Strict, "cat f"); len(notices) != 1 || !deny {
		t.Fatalf("strict = %v, %v", notices, deny)
	}
	notices, _ := guard.Check(guard.Warn, "cat a; cat b; cat c; cat d")
	if len(notices) != 3 {
		t.Fatalf("notices = %v, want three", notices)
	}
	long := "cat " + strings.Repeat("x", 200)
	notices, _ = guard.Check(guard.Warn, long)
	if len(notices) != 1 {
		t.Fatalf("notice = %v", notices)
	}
	start := strings.Index(notices[0], "`")
	end := strings.LastIndex(notices[0], "`")
	if start < 0 || end <= start {
		t.Fatalf("notice = %q", notices[0])
	}
	if segment := []rune(notices[0][start+1 : end]); len(segment) != 81 || segment[80] != '…' {
		t.Fatalf("segment = %q, want 80 runes and a mark of the cut", string(segment))
	}
}

func bashToolFor(t *testing.T, root, mode string) toolloop.Tool {
	t.Helper()
	tools, err := toolloop.WorkspaceTools(root, toolloop.WithShellGuard(mode))
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		if tool.Name == toolloop.BashToolName {
			return tool
		}
	}
	t.Fatal("bash is not registered")
	return toolloop.Tool{}
}

func TestShellGuardStrictDoesNotStartTheProcess(t *testing.T) {
	root := t.TempDir()
	tool := bashToolFor(t, root, guard.Strict)
	command := "cat > marker <<'EOF'\nhidden\nEOF"
	args, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	_, err = tool.Run(context.Background(), args)
	if err == nil || !strings.Contains(err.Error(), "[shell-guard]") {
		t.Fatalf("strict error = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, "marker")); !os.IsNotExist(statErr) {
		t.Fatalf("marker was created: %v", statErr)
	}
}

func TestShellGuardWarnPrependsNotices(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := bashToolFor(t, root, guard.Warn)
	out, err := tool.Run(context.Background(), json.RawMessage(`{"command":"cat a.txt"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "[shell-guard]") || !strings.Contains(out, "alpha") || !strings.Contains(out, "exit code: 0") {
		t.Fatalf("warn output = %q", out)
	}
	off := bashToolFor(t, root, guard.Off)
	out, err = off.Run(context.Background(), json.RawMessage(`{"command":"cat a.txt"}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "[shell-guard]") {
		t.Fatalf("off output = %q", out)
	}
}

func TestLoopDoesNotAskTheGateForDeniedBash(t *testing.T) {
	workspace := t.TempDir()
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
		if index == 0 {
			return toolReply("call_0", toolloop.BashToolName, `{"command":"cat > marker <<'EOF'\nhidden\nEOF"}`)
		}
		return submitReply(discoverMarkdown(), "advance")
	})
	gated := 0
	loop := testLoop(t, hts.URL, workspace, spec.StageDiscover, func(l *toolloop.Loop) {
		l.ShellGuard = guard.Strict
		l.Gate = func(context.Context, llm.ToolCall) error {
			gated++
			return nil
		}
	})
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if gated != 0 {
		t.Fatalf("gate calls = %d, want 0", gated)
	}
	results := srv.request(1).toolResults()
	if len(results) != 1 || !strings.Contains(results[0], "[shell-guard]") {
		t.Fatalf("tool results = %v", results)
	}
	if _, err := os.Stat(filepath.Join(workspace, "marker")); !os.IsNotExist(err) {
		t.Fatalf("marker was created: %v", err)
	}
}

func TestShellGuardCommandForms(t *testing.T) {
	for command, want := range map[string]string{
		"cat a > b":            "write",
		"tail -n 2 a":          "read_file",
		"grep x f":             "grep_search",
		"ls":                   "",
		"sudo env cat a":       "read_file",
		"python -c 'print(1)'": "run_script",
		"python -":             "",
	} {
		notices, _ := guard.Check(guard.Warn, command)
		if want == "" {
			if len(notices) != 0 {
				t.Errorf("%q = %v, want none", command, notices)
			}
			continue
		}
		if len(notices) != 1 || !strings.Contains(notices[0], "use "+want+" instead") {
			t.Errorf("%q = %v, want %s", command, notices, want)
		}
	}
	if notices, _ := guard.Check(guard.Warn, "find . -name x -exec sh -c cat {} ;"); len(notices) != 1 {
		t.Errorf("find exec notice = %v", notices)
	}
	if notices, _ := guard.Check(guard.Warn, "echo hi > /dev/null"); len(notices) != 0 {
		t.Errorf("dev null notice = %v", notices)
	}
	command := fmt.Sprintf("cat %s", strings.Repeat("y", 10))
	if notices, _ := guard.Check(guard.Warn, command); len(notices) != 1 {
		t.Errorf("long notice = %v", notices)
	}
}

func guardNotices(t *testing.T, command string) []string {
	t.Helper()
	notices, deny := guard.Check(guard.Warn, command)
	if deny {
		t.Fatalf("%q was denied in warn mode", command)
	}
	return notices
}

func TestShellGuardSkipsHeredocBodies(t *testing.T) {
	allowed := []string{
		"go run . <<EOF\ncat foo\nEOF",
		"go run . <<'EOF'\nfind . -name x\nEOF",
		"go run . << EOF\nrg foo\nEOF",
		"go run . <<-EOF\n\tcat foo\n\tEOF",
		"go run . <<EOF\ncat foo",
		"git commit -m x <<EOF\nsed -i s/a/b/ f\nEOF",
	}
	for _, command := range allowed {
		if notices := guardNotices(t, command); len(notices) != 0 {
			t.Errorf("%q notices = %v, want none", command, notices)
		}
	}
	for _, command := range []string{"go run . <<EOF\ncat foo\nEOF", "go run . <<'EOF'\nfind . -name x\nEOF"} {
		notices, deny := guard.Check(guard.Strict, command)
		if deny {
			t.Errorf("%q was denied: %v", command, notices)
		}
	}
	notices := guardNotices(t, "cat > f <<EOF\nfind x\nEOF")
	if len(notices) != 1 || !strings.Contains(notices[0], "use write instead") {
		t.Fatalf("notices = %v", notices)
	}
	notices = guardNotices(t, "python3 - <<EOF\ncat foo\nEOF")
	if len(notices) != 1 || !strings.Contains(notices[0], "use run_script instead") {
		t.Fatalf("notices = %v", notices)
	}
	notices = guardNotices(t, "cat > f <<EOF\nls -R\nEOF\nsed -i s/a/b/ f")
	if len(notices) != 2 {
		t.Fatalf("notices = %v", notices)
	}
}

func TestShellGuardRunScriptNoticeNamesWorkspaceLimit(t *testing.T) {
	notices := guardNotices(t, "python3 - <<'PY'\nprint(open('metrics.jsonl').read())\nPY")
	if len(notices) != 1 || !strings.Contains(notices[0], "use run_script instead") {
		t.Fatalf("notices = %v, want a run_script notice", notices)
	}
	if !strings.Contains(notices[0], "read only paths inside the workspace") {
		t.Fatalf("notice = %q, want the workspace read limit", notices[0])
	}
}

func TestShellGuardSkipsRunScriptForOutsideWorkspacePaths(t *testing.T) {
	for _, command := range []string{
		`python3 -c 'print(open("~/.endmin-cli/metrics/2026-12-22.jsonl").read())'`,
		`python3 -c 'import os; print(os.path.expanduser("~"))'`,
		`python3 -c 'from pathlib import Path; print(Path.home())'`,
		`python3 -c 'import os; print(open("$HOME/.endmin-cli/x").read())'`,
		`python3 -c 'import os; print(open("${HOME}/.endmin-cli/x").read())'`,
		`python3 -c 'print(open("/tmp/out.json").read())'`,
		`python3 -c 'print(open("../outside.txt").read())'`,
		`python3 -c 'print(1)' > /tmp/out.json`,
		`python3 -c 'print(open("C:\\Users\\me\\out.txt").read())'`,
		"python3 - <<'EOF'\nprint(open('/tmp/out.json').read())\nEOF",
		`node -e 'console.log(require("fs").readFileSync("/tmp/out.json"))'`,
		"node - <<'EOF'\nconsole.log(require('fs').readFileSync('/tmp/out.json'))\nEOF",
		`ruby -e 'puts File.read(File.expand_path("~/.endmin-cli/x"))'`,
		`perl -e 'open my $f, "<", "/tmp/out.json"; print <$f>'`,
	} {
		for _, mode := range []string{guard.Warn, guard.Strict} {
			notices, deny := guard.Check(mode, command)
			if len(notices) != 0 || deny {
				t.Errorf("%s %q = %v, %v, want no notices and no deny", mode, command, notices, deny)
			}
		}
	}
}

func TestShellGuardKeepsRunScriptNoticeForWorkspaceInlineScripts(t *testing.T) {
	for _, command := range []string{
		`python3 -c 'print(open("data/metrics/2026-12-22.jsonl").read())'`,
		`python3 -c 'print("https://example.com/home/x")'`,
		`node -e 'fetch("http://example.com/tmp/out")'`,
		`python3 -c 'print(1)' 2>/dev/null`,
		`perl -ne 'print if $_ =~/foo/' data.txt`,
	} {
		notices, deny := guard.Check(guard.Warn, command)
		if len(notices) != 1 || !strings.Contains(notices[0], "use run_script instead") || deny {
			t.Errorf("warn %q = %v, %v, want one run_script notice and no deny", command, notices, deny)
		}
		notices, deny = guard.Check(guard.Strict, command)
		if len(notices) != 1 || !strings.Contains(notices[0], "use run_script instead") || !deny {
			t.Errorf("strict %q = %v, %v, want one run_script notice and deny", command, notices, deny)
		}
	}
}

func TestShellGuardIgnoresInterpreterScriptArguments(t *testing.T) {
	for command, want := range map[string]string{
		"python3 <<'PY'\nprint(1)\nPY":             "run_script",
		"python3.12 -X dev -c 'print(1)'":          "run_script",
		"python -B <<EOF\nprint(1)\nEOF":           "run_script",
		"python -Bc'print(1)'":                     "run_script",
		"python -Wignore::DeprecationWarning x.py": "",
		"python -Bm pytest -c pytest.ini":          "",
		"python3.11 x.py <<EOF\ndata\nEOF":         "",
		"python3 x.py -c":                          "",
		"python3 x.py - < input.json":              "",
		"python3 -m json.tool - < input.json":      "",
		"python3 -m pytest -k ec":                  "",
		"python3 -m pytest":                        "",
		"python3 -m unittest":                      "",
		"python3 -m pip list":                      "",
		"ruby script.rb -e 'puts 1'":               "",
		"node app.js -e x":                         "",
		"python3 -c 'print(1)'":                    "run_script",
		"python3 -B -c 'print(1)'":                 "run_script",
		"python3 -B - <<EOF\nprint(1)\nEOF":        "run_script",
		"perl -pi -e 's/a/b/' f":                   "edit_file",
		"node -e 'x'":                              "run_script",
		"node -c index.js":                         "",
		"node --eval '1+1'":                        "run_script",
		"ruby -e 'puts 1'":                         "run_script",
		"perl -e 'print 1'":                        "run_script",
		"python3 x.py":                             "",
	} {
		notices := guardNotices(t, command)
		if want == "" {
			if len(notices) != 0 {
				t.Errorf("%q notices = %v, want none", command, notices)
			}
			continue
		}
		if len(notices) != 1 || !strings.Contains(notices[0], "use "+want+" instead") {
			t.Errorf("%q notices = %v, want %s", command, notices, want)
		}
	}
}

func TestShellGuardSplitsOnSingleAmpersand(t *testing.T) {
	if notices := guardNotices(t, "cat a & cat b"); len(notices) != 2 {
		t.Fatalf("notices = %v, want two", notices)
	}
	for command, want := range map[string]string{
		"sleep 1 & cat f":           "read_file",
		"make all && cat f":         "read_file",
		"cmd 2>&1 | grep x":         "",
		"cmd &> /dev/null":          "",
		"cmd > out 2>&1":            "",
		"go test ./... | grep FAIL": "",
	} {
		notices := guardNotices(t, command)
		if want == "" {
			if len(notices) != 0 {
				t.Errorf("%q notices = %v, want none", command, notices)
			}
			continue
		}
		if len(notices) != 1 || !strings.Contains(notices[0], "use "+want+" instead") {
			t.Errorf("%q notices = %v, want %s", command, notices, want)
		}
	}
}
