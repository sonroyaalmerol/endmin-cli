package diff_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/targets"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools/diff"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools/target"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

const testTimeout = 5 * time.Second

func toolOver(host *targets.Host) toolkit.Tool {
	return diff.Tool(runnerOver(host, false))
}

func runnerOver(host *targets.Host, introduce bool) target.Runner {
	exec := targets.Executor(host, targets.NewVault(nil))
	var mu sync.Mutex
	introduced := map[string]bool{}
	return target.Runner{
		Exec: exec,
		Resolve: func(ctx context.Context, name string) (remote.Target, remote.Profile, string, error) {
			parsed, err := remote.ParseTarget(name)
			if err != nil {
				return remote.Target{}, remote.Profile{}, "", err
			}
			profile, err := exec.Profile(ctx, parsed)
			if err != nil {
				return remote.Target{}, remote.Profile{}, "", err
			}
			if !introduce {
				return parsed, profile, "", nil
			}
			mu.Lock()
			defer mu.Unlock()
			if introduced[parsed.String()] {
				return parsed, profile, "", nil
			}
			introduced[parsed.String()] = true
			return parsed, profile, "Target " + profile.Summary() + "\n\n", nil
		},
		Check: func(dialect remote.Dialect, command string) error {
			return shell.ReadOnly(shell.Dialect(dialect), command)
		},
	}
}

func call(t *testing.T, tool toolkit.Tool, params string) adapter.ToolResult {
	t.Helper()
	result, err := tool.Run(t.Context(), json.RawMessage(params), nil)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func calledHost(host *targets.Host, name string) bool {
	for _, c := range host.Commands() {
		if slices.Contains(c.Args, name) {
			return true
		}
	}
	return false
}

func TestDiffFilesAcrossTargetsShowsUnifiedHunks(t *testing.T) {
	host := &targets.Host{Respond: func(script string) command.Result {
		if strings.Contains(script, "/etc/left.conf") {
			return command.Result{Stdout: "server {\n  listen 80;\n  root /var/www;\n}\n"}
		}
		if strings.Contains(script, "/etc/right.conf") {
			return command.Result{Stdout: "server {\n  listen 8080;\n  root /var/www;\n}\n"}
		}
		return command.Result{}
	}}
	result := call(t, toolOver(host), `{"left":{"target":"web-1","path":"/etc/left.conf","label":"web-1 nginx"},"right":{"target":"web-2","path":"/etc/right.conf","label":"web-2 nginx"}}`)
	want := "--- web-1 nginx\n+++ web-2 nginx\n@@ -1,4 +1,4 @@\n server {\n-  listen 80;\n+  listen 8080;\n   root /var/www;\n }"
	if result.IsError || result.Text != want {
		t.Fatalf("result = %+v, want:\n%s", result, want)
	}
	if !host.Ran("head -c 1048576 -- '/etc/left.conf'") || !host.Ran("head -c 1048576 -- '/etc/right.conf'") {
		t.Fatalf("commands = %v", host.Commands())
	}
	if !calledHost(host, "web-1") || !calledHost(host, "web-2") {
		t.Fatalf("commands did not reach both targets: %v", host.Commands())
	}
}

func TestDiffCommandsAcrossTargetsShowsUnifiedHunks(t *testing.T) {
	host := &targets.Host{Respond: func(script string) command.Result {
		if strings.Contains(script, "cat /etc/left.ini") {
			return command.Result{Stdout: "key=one\n"}
		}
		if strings.Contains(script, "cat /etc/right.ini") {
			return command.Result{Stdout: "key=two\n"}
		}
		return command.Result{}
	}}
	result := call(t, toolOver(host), `{"left":{"target":"web-1","command":"cat /etc/left.ini"},"right":{"target":"web-2","command":"cat /etc/right.ini"}}`)
	want := "--- web-1:cat /etc/left.ini\n+++ web-2:cat /etc/right.ini\n@@ -1 +1 @@\n-key=one\n+key=two"
	if result.IsError || result.Text != want {
		t.Fatalf("result = %+v, want:\n%s", result, want)
	}
	if !host.Ran("cat /etc/left.ini") || !host.Ran("cat /etc/right.ini") {
		t.Fatalf("commands = %v", host.Commands())
	}
	if !calledHost(host, "web-1") || !calledHost(host, "web-2") {
		t.Fatalf("commands did not reach both targets: %v", host.Commands())
	}
}

func TestDiffIdenticalContentSaysNoDifferences(t *testing.T) {
	host := &targets.Host{Respond: func(string) command.Result {
		return command.Result{Stdout: "same\nlines\n"}
	}}
	result := call(t, toolOver(host), `{"left":{"target":"local","path":"/etc/left"},"right":{"target":"local","path":"/etc/right"}}`)
	if result.IsError || result.Text != "no differences" {
		t.Fatalf("result = %+v, want no differences", result)
	}
}

func TestDiffRefusesCredentialPathOnLeft(t *testing.T) {
	host := &targets.Host{Respond: func(string) command.Result {
		return command.Result{Stdout: "ok\n"}
	}}
	result := call(t, toolOver(host), `{"left":{"target":"local","path":"/home/deploy/.ssh/id_rsa"},"right":{"target":"local","path":"/etc/ok"}}`)
	if !result.IsError || !strings.Contains(result.Text, "credential") || !strings.HasPrefix(result.Text, "left:") {
		t.Fatalf("result = %+v, want a left credential refusal", result)
	}
	if host.Ran("id_rsa") {
		t.Fatalf("the credential file was read: %v", host.Commands())
	}
}

func TestDiffRefusesCredentialPathOnRight(t *testing.T) {
	host := &targets.Host{Respond: func(string) command.Result {
		return command.Result{Stdout: "ok\n"}
	}}
	result := call(t, toolOver(host), `{"left":{"target":"local","path":"/etc/ok"},"right":{"target":"local","path":"/home/deploy/.ssh/id_rsa"}}`)
	if !result.IsError || !strings.Contains(result.Text, "credential") || !strings.HasPrefix(result.Text, "right:") {
		t.Fatalf("result = %+v, want a right credential refusal", result)
	}
	if host.Ran("id_rsa") {
		t.Fatalf("the credential file was read: %v", host.Commands())
	}
}

func TestDiffDefaultContextShowsThreeLinesEachSide(t *testing.T) {
	left := "L1\nL2\nL3\nL4\nL5\nL6\nL7\nL8\nL9\nL10\n"
	right := strings.Replace(left, "L5\n", "X5\n", 1)
	host := &targets.Host{Respond: func(script string) command.Result {
		if strings.Contains(script, "/etc/left") {
			return command.Result{Stdout: left}
		}
		return command.Result{Stdout: right}
	}}
	result := call(t, toolOver(host), `{"left":{"target":"local","path":"/etc/left"},"right":{"target":"local","path":"/etc/right"}}`)
	want := "--- local:/etc/left\n+++ local:/etc/right\n@@ -2,7 +2,7 @@\n L2\n L3\n L4\n-L5\n+X5\n L6\n L7\n L8"
	if result.IsError || result.Text != want {
		t.Fatalf("result = %+v, want:\n%s", result, want)
	}
}

func TestDiffZeroContextLinesOmitsSurroundingLines(t *testing.T) {
	host := &targets.Host{Respond: func(script string) command.Result {
		if strings.Contains(script, "/etc/left") {
			return command.Result{Stdout: "a\nb\nc\n"}
		}
		return command.Result{Stdout: "a\nB\nc\n"}
	}}
	result := call(t, toolOver(host), `{"left":{"target":"local","path":"/etc/left"},"right":{"target":"local","path":"/etc/right"},"context_lines":0}`)
	want := "--- local:/etc/left\n+++ local:/etc/right\n@@ -2 +2 @@\n-b\n+B"
	if result.IsError || result.Text != want {
		t.Fatalf("result = %+v, want:\n%s", result, want)
	}
}

func TestDiffPrintsSeparateHunksForDistantChanges(t *testing.T) {
	base := "L1\nL2\nL3\nL4\nL5\nL6\nL7\nL8\nL9\nL10\nL11\nL12\n"
	right := strings.Replace(strings.Replace(base, "L2\n", "X2\n", 1), "L11\n", "X11\n", 1)
	host := &targets.Host{Respond: func(script string) command.Result {
		if strings.Contains(script, "/etc/left") {
			return command.Result{Stdout: base}
		}
		return command.Result{Stdout: right}
	}}
	result := call(t, toolOver(host), `{"left":{"target":"local","path":"/etc/left"},"right":{"target":"local","path":"/etc/right"}}`)
	want := "--- local:/etc/left\n+++ local:/etc/right\n" +
		"@@ -1,5 +1,5 @@\n L1\n-L2\n+X2\n L3\n L4\n L5\n" +
		"@@ -8,5 +8,5 @@\n L8\n L9\n L10\n-L11\n+X11\n L12"
	if result.IsError || result.Text != want {
		t.Fatalf("result = %+v, want:\n%s", result, want)
	}
}

func TestDiffMarksMissingTrailingNewline(t *testing.T) {
	host := &targets.Host{Respond: func(script string) command.Result {
		if strings.Contains(script, "/etc/left") {
			return command.Result{Stdout: "a"}
		}
		return command.Result{Stdout: "a\n"}
	}}
	result := call(t, toolOver(host), `{"left":{"target":"local","path":"/etc/left"},"right":{"target":"local","path":"/etc/right"}}`)
	want := "--- local:/etc/left\n+++ local:/etc/right\n@@ -1 +1 @@\n-a\n\\ No newline at end of file\n+a"
	if result.IsError || result.Text != want {
		t.Fatalf("result = %+v, want:\n%s", result, want)
	}
}

func TestDiffMarksMissingTrailingNewlineOnSharedContextLine(t *testing.T) {
	host := &targets.Host{Respond: func(script string) command.Result {
		if strings.Contains(script, "/etc/left") {
			return command.Result{Stdout: "a\nb"}
		}
		return command.Result{Stdout: "x\nb"}
	}}
	result := call(t, toolOver(host), `{"left":{"target":"local","path":"/etc/left"},"right":{"target":"local","path":"/etc/right"}}`)
	want := "--- local:/etc/left\n+++ local:/etc/right\n@@ -1,2 +1,2 @@\n-a\n+x\n b\n\\ No newline at end of file"
	if result.IsError || result.Text != want {
		t.Fatalf("result = %+v, want:\n%s", result, want)
	}
}

func TestDiffCutsOutputLongerThanMaxLines(t *testing.T) {
	var left, right strings.Builder
	for i := 1; i <= 15; i++ {
		left.WriteString("old" + strconv.Itoa(i) + "\n")
		right.WriteString("new" + strconv.Itoa(i) + "\n")
	}
	host := &targets.Host{Respond: func(script string) command.Result {
		if strings.Contains(script, "/etc/left") {
			return command.Result{Stdout: left.String()}
		}
		return command.Result{Stdout: right.String()}
	}}
	result := call(t, toolOver(host), `{"left":{"target":"local","path":"/etc/left"},"right":{"target":"local","path":"/etc/right"},"max_lines":10}`)
	if result.IsError || !strings.Contains(result.Text, "… 23 lines omitted …") {
		t.Fatalf("result = %+v, want the omitted-lines marker", result)
	}
	lines := strings.Split(result.Text, "\n")
	if len(lines) != 11 || lines[len(lines)-1] != "+new15" {
		t.Fatalf("lines = %d ending %q, want 11 lines ending +new15", len(lines), lines[len(lines)-1])
	}
}

func TestDiffFetchesBothSidesConcurrently(t *testing.T) {
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	var once sync.Once
	releaseBoth := func() { once.Do(func() { close(release) }) }
	defer releaseBoth()
	host := &targets.Host{Respond: func(script string) command.Result {
		started <- struct{}{}
		<-release
		if strings.Contains(script, "/etc/left") {
			return command.Result{Stdout: "a\n"}
		}
		return command.Result{Stdout: "b\n"}
	}}
	tool := toolOver(host)
	type outcome struct {
		result adapter.ToolResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := tool.Run(t.Context(), json.RawMessage(`{"left":{"target":"local","path":"/etc/left"},"right":{"target":"local","path":"/etc/right"}}`), nil)
		done <- outcome{result: result, err: err}
	}()
	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(testTimeout):
			t.Fatal("the second side did not start before the first finished")
		}
	}
	releaseBoth()
	select {
	case out := <-done:
		if out.err != nil {
			t.Fatal(out.err)
		}
		if out.result.IsError || !strings.Contains(out.result.Text, "-a\n+b") {
			t.Fatalf("result = %+v, want a diff of both sides", out.result)
		}
	case <-time.After(testTimeout):
		t.Fatal("diff did not finish")
	}
}

func TestDiffRejectsBothPathAndCommand(t *testing.T) {
	host := &targets.Host{}
	result := call(t, toolOver(host), `{"left":{"target":"local","path":"/etc/left","command":"cat /etc/left"},"right":{"target":"local","path":"/etc/right"}}`)
	if !result.IsError || !strings.Contains(result.Text, "exactly one") {
		t.Fatalf("result = %+v, want an exactly-one error", result)
	}
	if len(host.Commands()) != 0 {
		t.Fatalf("commands ran for invalid sides: %v", host.Commands())
	}
}

func TestDiffRejectsMissingTarget(t *testing.T) {
	host := &targets.Host{}
	result := call(t, toolOver(host), `{"left":{"path":"/etc/left"},"right":{"target":"local","path":"/etc/right"}}`)
	if !result.IsError || !strings.Contains(result.Text, "left needs a target") {
		t.Fatalf("result = %+v, want a left target error", result)
	}
	if len(host.Commands()) != 0 {
		t.Fatalf("commands ran for invalid sides: %v", host.Commands())
	}
}

func TestDiffRejectsNegativeContextLines(t *testing.T) {
	host := &targets.Host{}
	result := call(t, toolOver(host), `{"left":{"target":"local","path":"/etc/left"},"right":{"target":"local","path":"/etc/right"},"context_lines":-1}`)
	if !result.IsError || !strings.Contains(result.Text, "context_lines") {
		t.Fatalf("result = %+v, want a context_lines error", result)
	}
	if len(host.Commands()) != 0 {
		t.Fatalf("commands ran for an invalid context line count: %v", host.Commands())
	}
}

func TestDiffRejectsContextLinesOverCeiling(t *testing.T) {
	host := &targets.Host{}
	result := call(t, toolOver(host), `{"left":{"target":"local","path":"/etc/left"},"right":{"target":"local","path":"/etc/right"},"context_lines":21}`)
	if !result.IsError || !strings.Contains(result.Text, "context_lines") {
		t.Fatalf("result = %+v, want a context_lines error", result)
	}
	if len(host.Commands()) != 0 {
		t.Fatalf("commands ran for an invalid context line count: %v", host.Commands())
	}
}

func TestDiffRefusesWriteCommand(t *testing.T) {
	host := &targets.Host{Respond: func(string) command.Result {
		return command.Result{Stdout: "ok\n"}
	}}
	result := call(t, toolOver(host), `{"left":{"target":"local","command":"systemctl restart nginx"},"right":{"target":"local","path":"/etc/right"}}`)
	if !result.IsError || !strings.Contains(result.Text, "left: Not run") {
		t.Fatalf("result = %+v, want the write refused", result)
	}
	if host.Ran("systemctl restart nginx") {
		t.Fatalf("the write command ran: %v", host.Commands())
	}
}

func TestDiffReportsCommandFailure(t *testing.T) {
	host := &targets.Host{Respond: func(script string) command.Result {
		if strings.Contains(script, "cat /etc/left") {
			return command.Result{Code: 1, Stderr: "cat: cannot open /etc/left"}
		}
		return command.Result{Stdout: "ok\n"}
	}}
	result := call(t, toolOver(host), `{"left":{"target":"local","command":"cat /etc/left"},"right":{"target":"local","path":"/etc/right"}}`)
	if !result.IsError || !strings.Contains(result.Text, "cat: cannot open /etc/left") || !strings.HasPrefix(result.Text, "left:") {
		t.Fatalf("result = %+v, want the left command failure", result)
	}
}

func TestDiffReportsCommandFailureWithoutStderrAsExitCode(t *testing.T) {
	host := &targets.Host{Respond: func(script string) command.Result {
		if strings.Contains(script, "cat /etc/left") {
			return command.Result{Code: 2}
		}
		return command.Result{Stdout: "ok\n"}
	}}
	result := call(t, toolOver(host), `{"left":{"target":"local","command":"cat /etc/left"},"right":{"target":"local","path":"/etc/right"}}`)
	if !result.IsError || !strings.Contains(result.Text, "exit 2") {
		t.Fatalf("result = %+v, want the exit code in the error", result)
	}
}

func TestDiffReportsCommandTimeout(t *testing.T) {
	host := &targets.Host{Respond: func(script string) command.Result {
		if strings.Contains(script, "cat /etc/left") {
			return command.Result{Killed: true}
		}
		return command.Result{Stdout: "ok\n"}
	}}
	result := call(t, toolOver(host), `{"left":{"target":"local","command":"cat /etc/left"},"right":{"target":"local","path":"/etc/right"}}`)
	if !result.IsError || !strings.Contains(result.Text, "timed out") {
		t.Fatalf("result = %+v, want a timeout", result)
	}
}

func TestDiffReportsFilePathFailure(t *testing.T) {
	host := &targets.Host{Respond: func(script string) command.Result {
		if strings.Contains(script, "/etc/left") {
			return command.Result{Code: 1, Stderr: "head: cannot open '/etc/left'"}
		}
		return command.Result{Stdout: "ok\n"}
	}}
	result := call(t, toolOver(host), `{"left":{"target":"local","path":"/etc/left"},"right":{"target":"local","path":"/etc/right"}}`)
	if !result.IsError || !strings.Contains(result.Text, "cannot open") || !strings.HasPrefix(result.Text, "left:") {
		t.Fatalf("result = %+v, want the left file failure", result)
	}
}

func TestDiffPrecedesResultWithTargetIntroduction(t *testing.T) {
	host := &targets.Host{Respond: func(script string) command.Result {
		if strings.Contains(script, "/etc/left") {
			return command.Result{Stdout: "a\n"}
		}
		return command.Result{Stdout: "b\n"}
	}}
	result := call(t, diff.Tool(runnerOver(host, true)), `{"left":{"target":"local","path":"/etc/left"},"right":{"target":"local","path":"/etc/right"}}`)
	if result.IsError || !strings.HasPrefix(result.Text, "Target local: ") || strings.Count(result.Text, "Target local") != 1 || !strings.Contains(result.Text, "-a\n+b") {
		t.Fatalf("result = %+v, want one target introduction before the diff", result)
	}
}

func TestDiffPrecedesErrorWithTargetIntroduction(t *testing.T) {
	host := &targets.Host{Respond: func(script string) command.Result {
		if strings.Contains(script, "/etc/left") {
			return command.Result{Code: 1, Stderr: "cannot open"}
		}
		return command.Result{Stdout: "b\n"}
	}}
	result := call(t, diff.Tool(runnerOver(host, true)), `{"left":{"target":"local","path":"/etc/left"},"right":{"target":"local","path":"/etc/right"}}`)
	if !result.IsError || !strings.HasPrefix(result.Text, "Target local: ") || strings.Count(result.Text, "Target local") != 1 || !strings.Contains(result.Text, "left:") {
		t.Fatalf("result = %+v, want one target introduction before the error", result)
	}
}

func TestDiffReturnsContextErrorWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	result, err := toolOver(&targets.Host{}).Run(ctx, json.RawMessage(`{"left":{"target":"local","path":"/etc/left"},"right":{"target":"local","path":"/etc/right"}}`), nil)
	if result.IsError {
		t.Fatalf("result = %+v, want no tool error result", result)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run error = %v, want context.Canceled", err)
	}
}
