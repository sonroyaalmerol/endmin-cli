package toolloop_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/program"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

type programCall struct {
	Action    string            `json:"action,omitempty"`
	Argv      []string          `json:"argv,omitempty"`
	Cwd       string            `json:"cwd,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Stdin     string            `json:"stdin,omitempty"`
	Until     string            `json:"until,omitempty"`
	TimeoutMS int               `json:"timeoutMs,omitempty"`
	Measure   bool              `json:"measure,omitempty"`
}

func workspaceTool(t *testing.T, root, name string, opts ...toolloop.WorkspaceOption) toolloop.Tool {
	t.Helper()
	tools, err := toolloop.WorkspaceTools(root, opts...)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("no %s tool", name)
	return toolloop.Tool{}
}

func runTyped(t *testing.T, tool toolloop.Tool, args programCall) (string, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return tool.Run(t.Context(), raw)
}

func wantOutput(t *testing.T, tool toolloop.Tool, args programCall, parts ...string) {
	t.Helper()
	out, err := runTyped(t, tool, args)
	if err != nil {
		t.Fatalf("%q was not run: %v", args.Argv, err)
	}
	for _, part := range parts {
		if !strings.Contains(out, part) {
			t.Fatalf("%q printed %q, want it to hold %q", args.Argv, out, part)
		}
	}
}

func rootWithSub(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

const runProgramHelperMode = "__endmin_run_program_helper"

func runProgramHelperMain() {
	if len(os.Args) < 3 || os.Args[1] != runProgramHelperMode {
		return
	}
	var err error
	switch os.Args[2] {
	case "args":
		for _, arg := range os.Args[3:] {
			if _, err = fmt.Print(arg, "|"); err != nil {
				break
			}
		}
	case "pwd":
		var wd string
		wd, err = os.Getwd()
		if err == nil {
			_, err = fmt.Println(wd)
		}
	case "env":
		_, err = fmt.Println("got " + os.Getenv(os.Args[3]))
	case "count":
		var n int64
		n, err = io.Copy(io.Discard, os.Stdin)
		if err == nil {
			_, err = fmt.Println(n)
		}
	case "cat":
		for _, name := range os.Args[3:] {
			var f *os.File
			f, err = os.Open(name)
			if err != nil {
				break
			}
			_, err = io.Copy(os.Stdout, f)
			closeErr := f.Close()
			if err == nil {
				err = closeErr
			}
			if err != nil {
				break
			}
		}
	case "secret":
		arg := ""
		if len(os.Args) > 3 {
			arg = os.Args[3]
		}
		envVal := os.Getenv("KEY")
		scanner := bufio.NewScanner(os.Stdin)
		var line string
		if scanner.Scan() {
			line = scanner.Text()
		}
		err = scanner.Err()
		if err == nil {
			_, err = fmt.Printf("argv=%.3s %s\nenv=%.3s %s\nstdin=%.3s %s\n", arg, arg, envVal, envVal, line, line)
		}
	case "fail":
		os.Exit(1)
	case "ok":
	case "sleep":
		time.Sleep(time.Minute)
	case "spawn-sleep":
		var exe string
		exe, err = os.Executable()
		if err != nil {
			break
		}
		cmd := exec.Command(exe, runProgramHelperMode, "sleep")
		cmd.Stdout = os.Stdout
		if err = cmd.Start(); err != nil {
			break
		}
		if _, err = fmt.Println(cmd.Process.Pid); err != nil {
			break
		}
		err = cmd.Wait()
	case "seq":
		var n int
		n, err = strconv.Atoi(os.Args[3])
		if err != nil {
			break
		}
		out := bufio.NewWriter(os.Stdout)
		for i := 1; i <= n; i++ {
			if _, err = fmt.Fprintln(out, i); err != nil {
				break
			}
		}
		if err == nil {
			err = out.Flush()
		}
	case "exit":
		var code int
		code, err = strconv.Atoi(os.Args[3])
		if err == nil && len(os.Args) > 4 {
			_, err = fmt.Fprint(os.Stdout, os.Args[4])
		}
		if err == nil && len(os.Args) > 5 {
			_, err = fmt.Fprint(os.Stderr, os.Args[5])
		}
		if err == nil {
			os.Exit(code)
		}
	default:
		err = fmt.Errorf("unknown helper verb %q", os.Args[2])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func helperArgv(t *testing.T, verb string, args ...string) []string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return append([]string{exe, runProgramHelperMode, verb}, args...)
}

func TestRunProgramPassesArgumentsUninterpretedWithCwdEnvAndStdin(t *testing.T) {
	tool := workspaceTool(t, rootWithSub(t), toolloop.RunProgramToolName)
	wantOutput(t, tool, programCall{Argv: helperArgv(t, "args", "$HOME", "a b", "*")}, "$HOME|a b|*|", "exit code: 0")
	wantOutput(t, tool, programCall{Argv: helperArgv(t, "pwd"), Cwd: "sub"}, string(filepath.Separator)+"sub\n")
	wantOutput(t, tool, programCall{Argv: helperArgv(t, "env", "GREETING"), Env: map[string]string{"GREETING": "hi there"}}, "got hi there")
	wantOutput(t, tool, programCall{Argv: helperArgv(t, "count"), Stdin: "12345"}, "5\n")
	wantOutput(t, tool, programCall{Argv: helperArgv(t, "ok"), Measure: true}, "wall time")
	wantOutput(t, tool, programCall{Argv: helperArgv(t, "sleep"), TimeoutMS: 50}, "command killed: timeout")
}

func runScript(t *testing.T, root, code string) string {
	t.Helper()
	tools, err := toolloop.WorkspaceTools(root)
	if err != nil {
		t.Fatal(err)
	}
	named := func(name string) toolloop.Tool {
		return tools[slices.IndexFunc(tools, func(tool toolloop.Tool) bool { return tool.Name == name })]
	}
	ctx := toolloop.WithScriptHost(t.Context(), func(ctx context.Context, name string, args json.RawMessage) (string, int, error) {
		out, err := named(name).Run(ctx, args)
		return out, 0, err
	})
	args, err := json.Marshal(map[string]string{"code": code})
	if err != nil {
		t.Fatal(err)
	}
	got, err := named(toolloop.RunScriptToolName).Run(ctx, args)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestScriptRunProgramRefusesMeasure(t *testing.T) {
	got := runScript(t, t.TempDir(), `out, _, err := tool("run_program", "{\"argv\":[\"true\"],\"measure\":true}")
fmt.Printf("%q %v", out, err)`)
	if !strings.Contains(got, toolloop.ErrScriptMeasure.Error()) {
		t.Fatalf("run_script = %q, want measure refused, as a script cannot be given the wall time outside stdout", got)
	}
}

func TestScriptRunProgramThatTimesOutSetsErr(t *testing.T) {
	argvJSON, err := json.Marshal(helperArgv(t, "sleep"))
	if err != nil {
		t.Fatal(err)
	}
	argsJSON, err := json.Marshal(fmt.Sprintf(`{"argv":%s,"timeoutMs":50}`, argvJSON))
	if err != nil {
		t.Fatal(err)
	}
	got := runScript(t, t.TempDir(), fmt.Sprintf("_, _, err := tool(\"run_program\", %s)\nfmt.Println(err)", argsJSON))
	if !strings.Contains(got, "command killed: timeout") {
		t.Fatalf("run_script = %q, want err to say the program ran out of time", got)
	}
}

func TestScriptRunPastTheCaptureLimitSetsErr(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "big.txt"), make([]byte, 17<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	argv := helperArgv(t, "cat", "big.txt")
	quoted := make([]string, len(argv))
	for i, arg := range argv {
		raw, err := json.Marshal(arg)
		if err != nil {
			t.Fatal(err)
		}
		quoted[i] = string(raw)
	}
	got := runScript(t, root, fmt.Sprintf("_, _, err := run(%s)\nfmt.Println(err)", strings.Join(quoted, ", ")))
	if !strings.Contains(got, toolloop.CaptureDroppedNote) {
		t.Fatalf("run_script = %q, want err to say output was not kept", got)
	}
}

func TestRunProgramRefusesAWorkingDirectoryOutsideTheWorkspace(t *testing.T) {
	tool := workspaceTool(t, t.TempDir(), toolloop.RunProgramToolName)
	if _, err := runTyped(t, tool, programCall{Argv: []string{"pwd"}, Cwd: t.TempDir()}); !errors.Is(err, toolloop.ErrPathEscape) {
		t.Fatalf("err = %v, want ErrPathEscape", err)
	}
}

func TestRunProgramRefusesAnInlineShell(t *testing.T) {
	tool := workspaceTool(t, t.TempDir(), toolloop.RunProgramToolName)
	if out, err := runTyped(t, tool, programCall{Argv: []string{"sh", "-c", "true"}}); !errors.Is(err, program.ErrInlineShell) {
		t.Fatalf("sh -c gave %q and %v, want ErrInlineShell", out, err)
	}
}

func TestRunProgramNeedsApprovalForDangerousCodeOnStdin(t *testing.T) {
	var asked []string
	approve := func(_ context.Context, command string, assessed shell.Assessment) error {
		asked = append(asked, assessed.Level.String()+" "+command)
		return errors.New("denied by the test")
	}
	tool := workspaceTool(t, t.TempDir(), toolloop.RunProgramToolName, toolloop.WithShellApproval(approve))
	out, err := runTyped(t, tool, programCall{Argv: []string{"python3", "-"}, Stdin: "import shutil\nshutil.rmtree('build')\n"})
	if err == nil || len(asked) != 1 || !strings.HasPrefix(asked[0], risk.High.String()) || !strings.Contains(asked[0], "rmtree") {
		t.Fatalf("got %q and %v after asking %q, want one high risk question that shows the code", out, err, asked)
	}
}

func TestRunProgramGoesThroughTheShellGuards(t *testing.T) {
	tool := workspaceTool(t, t.TempDir(), toolloop.RunProgramToolName, toolloop.WithShellGuard("strict"))
	for _, refused := range []struct {
		argv []string
		want string
	}{
		{[]string{"git", "restore", "README.md"}, "discard-guard"},
		{[]string{"cat", "README.md"}, "shell-guard"},
		{[]string{"nohup", "sleep", "1"}, toolloop.DetachRefusal},
	} {
		out, err := runTyped(t, tool, programCall{Argv: refused.argv})
		if err == nil || !strings.Contains(err.Error(), refused.want) {
			t.Errorf("%q gave %q and %v, want a refusal naming %s", refused.argv, out, err, refused.want)
		}
	}
}

func TestABackgroundJobTakesArgvCwdAndEnv(t *testing.T) {
	jobs := toolloop.NewBackground()
	t.Cleanup(func() {
		if err := jobs.Close(); err != nil {
			t.Error(err)
		}
	})
	tool := workspaceTool(t, rootWithSub(t), toolloop.BackgroundToolName, toolloop.WithBackground(jobs))
	wantOutput(t, tool, programCall{Action: "start", Argv: helperArgv(t, "env", "GREETING"), Env: map[string]string{"GREETING": "$x"}, Until: "never printed"}, "got $x")
	wantOutput(t, tool, programCall{Action: "start", Argv: helperArgv(t, "pwd"), Cwd: "sub", Until: "never printed"}, string(filepath.Separator)+"sub")
	if _, err := runTyped(t, tool, programCall{Action: "start", Argv: []string{"sh", "-c", "true"}}); !errors.Is(err, program.ErrInlineShell) {
		t.Errorf("an inline shell in the background gave %v, want ErrInlineShell", err)
	}
}

func toolCallLoop(t *testing.T, root string, gate toolloop.Gate, calls ...string) string {
	t.Helper()
	var seen []string
	_, srv := newScript(t, func(index int, request wireRequest) string {
		raw, err := json.Marshal(request)
		if err != nil {
			t.Error(err)
		}
		seen = append(seen, string(raw))
		if index < len(calls)/2 {
			return testkit.LLMToolCall("c", calls[2*index], calls[2*index+1])
		}
		return testkit.LLMSubmit(executeMarkdown(), "done")
	})
	loop := testLoop(t, srv.URL, root, spec.StageExecute, func(l *toolloop.Loop) {
		l.Client.Gate = modelio.NewGate(hider{})
		l.Gate = gate
		l.Tools = []toolloop.Tool{{ToolSpec: llm.ToolSpec{Name: "noop", Parameters: json.RawMessage(`{"type":"object"}`)}}}
	})
	if _, err := loop.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	return seen[len(seen)-1]
}

func TestRunProgramGetsHiddenValuesAndTheModelDoesNot(t *testing.T) {
	root := t.TempDir()
	callArgs, err := json.Marshal(programCall{
		Argv:  helperArgv(t, "secret", "{{secret:x}}"),
		Env:   map[string]string{"KEY": "{{secret:x}}"},
		Stdin: "{{secret:x}}\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	last := toolCallLoop(t, root, toolloop.AllowAll, toolloop.RunProgramToolName, string(callArgs))
	for _, reached := range []string{"argv=s3c ", "env=s3c ", "stdin=s3c "} {
		if !strings.Contains(last, reached) {
			t.Errorf("the program did not get the hidden value, want %q in %s", reached, last)
		}
	}
	if strings.Contains(last, "s3cret") {
		t.Errorf("the model saw the hidden value, want it masked: %s", last)
	}
}

func TestRunInAScriptStartsProgramsThroughTheGate(t *testing.T) {
	var gated []string
	gate := func(_ context.Context, call llm.ToolCall) error {
		gated = append(gated, call.Name+" "+call.Arguments)
		return nil
	}
	argv := helperArgv(t, "fail")
	argvJSON, err := json.Marshal(argv)
	if err != nil {
		t.Fatal(err)
	}
	quoted := make([]string, len(argv))
	for i, arg := range argv {
		raw, err := json.Marshal(arg)
		if err != nil {
			t.Fatal(err)
		}
		quoted[i] = string(raw)
	}
	scriptArgs, err := json.Marshal(map[string]string{
		"code": fmt.Sprintf("out, code, err := run(%s)\nfmt.Println(\"got\", code, err == nil, len(out))", strings.Join(quoted, ", ")),
	})
	if err != nil {
		t.Fatal(err)
	}
	last := toolCallLoop(t, t.TempDir(), gate, toolloop.RunScriptToolName, string(scriptArgs))
	if !strings.Contains(last, "got 1 false 0") {
		t.Errorf("the script did not get the exit code of the program: %s", last)
	}
	if want := []string{fmt.Sprintf(`run_program {"argv":%s}`, argvJSON)}; !slices.Equal(gated, want) {
		t.Errorf("the gate saw %q, want %q", gated, want)
	}
}
