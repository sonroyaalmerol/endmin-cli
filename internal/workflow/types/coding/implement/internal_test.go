package implement

import (
	"fmt"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
)

func observeBash(g *projectChecked, id, command, result string, failed bool) {
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, ID: id, Name: toolloop.BashToolName, Text: fmt.Sprintf(`{"command":%q}`, command)})
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolResult, ID: id, Name: toolloop.BashToolName, Text: result, Failed: failed})
}

func observeGoEdit(g *projectChecked, id string) {
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, ID: id, Name: toolloop.EditFileToolName, Text: `{"path":"a.go"}`})
}

func TestAPassThatChangedGoAfterItsLastPassingCheckIsSentBackOnce(t *testing.T) {
	g := &projectChecked{}
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, Name: toolloop.EditFileToolName, Text: `{"path":"a.go","old":"x","new":"y"}`})
	if g.problem() == nil {
		t.Fatal("an unchecked Go edit was not sent back")
	}
	if g.problem() != nil {
		t.Fatal("it was sent back twice")
	}
	g = &projectChecked{}
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, Name: toolloop.EditFileToolName, Text: `{"path":"a.go"}`})
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolResult, Name: toolloop.ProjectCheckToolName, Text: "go build ./...: pass"})
	if g.problem() != nil {
		t.Fatal("a checked edit was sent back")
	}
	g = &projectChecked{}
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, Name: toolloop.EditFileToolName, Text: `{"path":"a.go"}`})
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolResult, Name: toolloop.ProjectCheckToolName, Text: "go test ./...: FAIL\n--- FAIL: TestX"})
	if g.problem() == nil {
		t.Fatal("a failing check counted as passing")
	}
}

func TestProjectGateTracksSourcePathsAndInlineWrites(t *testing.T) {
	for _, path := range []string{"calc.py", "src/main.rs", "lib/math.ts"} {
		g := &projectChecked{}
		g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, Name: toolloop.WriteToolName, Text: `{"path":"` + path + `"}`})
		if g.problem() == nil {
			t.Fatalf("%s was not checked", path)
		}
	}
	g := &projectChecked{}
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, Name: toolloop.RunScriptToolName, Text: `{"write":true}`})
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolResult, Name: toolloop.ProjectCheckToolName, Text: "pytest: no tests ran"})
	if g.problem() == nil {
		t.Fatal("an empty test selection cleared the gate")
	}
}

func TestPassingNativeCheckCommandsThroughBashClearTheGate(t *testing.T) {
	for _, command := range []string{"go test ./...", "CGO_ENABLED=0 go vet ./... 2>&1", "go test ./... >/dev/null", "gofmt -l . && go test ./...", "go test -run 'TestFoo' ./...", "pytest -q", "python3 -m pytest", "ruff check .", "uv run ruff check .", "mypy src", "tsc --noEmit", "npm test", "npm run typecheck"} {
		g := &projectChecked{}
		observeGoEdit(g, "e1")
		observeBash(g, "b1", command, "ok\nexit code: 0", false)
		if g.problem() != nil {
			t.Fatalf("%q did not count as a passing check", command)
		}
	}
}

func TestABashGoTestThatRunsATestInOnePackageClearsTheGate(t *testing.T) {
	g := &projectChecked{}
	observeGoEdit(g, "e1")
	observeBash(g, "b1", "go test -run TestX ./...", "ok  \tpkg/a\t0.1s [no tests to run]\nok  \tpkg/c\t0.2s\nexit code: 0", false)
	if g.pending {
		t.Fatal("a bash go test that ran a test in one package did not clear the gate")
	}
}

func TestEditAfterAPassingBashCheckReArmsTheGate(t *testing.T) {
	g := &projectChecked{}
	observeGoEdit(g, "e1")
	observeBash(g, "b1", "go test ./...", "ok\nexit code: 0", false)
	if g.pending {
		t.Fatal("the passing bash check did not clear the gate")
	}
	observeGoEdit(g, "e2")
	if g.problem() == nil {
		t.Fatal("an edit after a passing bash check was not sent back")
	}
}

func TestABashCheckStartedBeforeAnEditCannotClearTheGate(t *testing.T) {
	g := &projectChecked{}
	observeGoEdit(g, "e1")
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, ID: "b1", Name: toolloop.BashToolName, Text: `{"command":"go test ./..."}`})
	observeGoEdit(g, "e2")
	g.observe(toolloop.LoopEvent{Kind: toolloop.LoopToolResult, ID: "b1", Name: toolloop.BashToolName, Text: "ok\nexit code: 0"})
	if g.problem() == nil {
		t.Fatal("a bash check started before an edit cleared the gate")
	}
}

func TestBashResultsThatDoNotProveAPassingCheckKeepTheGate(t *testing.T) {
	cases := []struct {
		command string
		result  string
		failed  bool
	}{
		{"go test ./...", "FAIL\nexit code: 1", false},
		{"go test ./...", "ok\nexit code: 0", true},
		{"go test ./... | tail -n 5", "ok\nexit code: 0", false},
		{"go test ./...", "pipeline exit codes: 1 0 (an earlier stage failed; the exit code is the last stage's)\nexit code: 0", false},
		{"go test ./...", "ok\nexit code: 0\npipeline exit codes: 1 0 (an earlier stage failed; the exit code is the last stage's)", false},
		{"go test ./... || true", "ok\nexit code: 0", false},
		{"go test ./...; echo ok", "ok\nexit code: 0", false},
		{"go test ./... > out.txt", "ok\nexit code: 0", false},
		{"go test ./... >& out.txt", "ok\nexit code: 0", false},
		{"! go test ./...", "ok\nexit code: 0", false},
		{"gofmt -w .", "exit code: 0", false},
		{"ruff format .", "exit code: 0", false},
		{"ruff \"format\" .", "exit code: 0", false},
		{"ruff --version", "exit code: 0", false},
		{"ruff clean", "exit code: 0", false},
		{"uv run ruff format .", "exit code: 0", false},
		{"uv run ruff clean", "exit code: 0", false},
		{"go test -run TestTypo ./...", "ok  \tpkg/a\t0.1s [no tests to run]\n?   \tpkg/b\t[no test files]\nexit code: 0", false},
		{"$CMD && go test ./...", "ok\nexit code: 0", false},
		{"exit 0 && go test ./...", "ok\nexit code: 0", false},
		{"echo ok", "ok\nexit code: 0", false},
		{"go version", "go version go1.24\nexit code: 0", false},
		{"pytest --version", "pytest 8.0\nexit code: 0", false},
		{"pytest --collect-only", "collected 0 items\nexit code: 0", false},
		{"pytest --co", "collected 0 items\nexit code: 0", false},
		{"pytest \"--version\"", "pytest 8.0\nexit code: 0", false},
		{"python -m pytest --version", "pytest 8.0\nexit code: 0", false},
		{"uv run pytest --collect-only", "collected 0 items\nexit code: 0", false},
		{"tsc --version", "Version 5.5.0\nexit code: 0", false},
		{"mypy --help", "usage: mypy\nexit code: 0", false},
		{"uv run mypy --help", "usage: mypy\nexit code: 0", false},
		{"go test -list . ./...", "TestX\nexit code: 0", false},
		{"go test -list=. ./...", "TestX\nexit code: 0", false},
		{"go test -h", "usage: go test\nexit code: 0", false},
	}
	for _, tc := range cases {
		g := &projectChecked{}
		observeGoEdit(g, "e1")
		observeBash(g, "b1", tc.command, tc.result, tc.failed)
		if g.problem() == nil {
			t.Fatalf("%q with %q cleared the gate", tc.command, tc.result)
		}
	}
}
