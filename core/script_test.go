package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/sandbox"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/gorun"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/hindsight"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/ops"
)

func TestMain(m *testing.M) {
	sandbox.Main()
	gorun.Main()
	os.Exit(m.Run())
}

func bridgeScript(t *testing.T, host *Host, code string) string {
	t.Helper()
	args, err := json.Marshal(map[string]string{"code": code})
	if err != nil {
		t.Fatal(err)
	}
	result, err := newBridgeHandler(host).Call(t.Context(), toolloop.RunScriptToolName, args, nil)
	if err != nil {
		t.Fatal(err)
	}
	return result.Text
}

func TestBridgeScriptCallsWorkspaceAndBorrowedTools(t *testing.T) {
	f := newFixture(t, nil)
	if err := os.WriteFile(filepath.Join(f.host.Cwd(), "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := bridgeScript(t, f.host, `read, _, err := tool("read_file", "{\"path\":\"main.go\"}")
if err != nil { panic(err) }
_, _, err = tool("history", "{\"action\":\"sessions\"}")
fmt.Println(strings.Contains(read, "package main"), err)`)
	if !strings.Contains(got, "true <nil>") {
		t.Fatalf("run_script = %q, want read_file and history to answer the script", got)
	}
}

func TestBridgeScriptCallIsRefusedByTheStageGate(t *testing.T) {
	f := newFixture(t, nil)
	inRun(t, f.host, workflow.StagePlan)
	got := bridgeScript(t, f.host, `_, _, err := tool("read_file", "{\"path\":\"missing.go\"}")
fmt.Println(err)`)
	if want := fmt.Sprintf(workflow.ErrRunNotExistFmt, "missing.go"); !strings.Contains(got, want) {
		t.Fatalf("run_script = %q, want the stage gate's refusal %q in place of the tool's own error", got, want)
	}
}

func TestBridgeScriptCallIsRefusedWithoutApproval(t *testing.T) {
	f := newFixture(t, nil)
	outside := filepath.Join(filepath.Dir(f.host.Cwd()), "outside.txt")
	if err := os.WriteFile(outside, []byte("private-line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	inRun(t, f.host, workflow.StagePlan)
	asked := denyOutside(f.host)
	got := bridgeScript(t, f.host, `out, _, err := tool("read_file", "{\"path\":\"../outside.txt\"}")
fmt.Printf("%q %v", out, err)`)
	resolved, err := filepath.EvalSymlinks(outside)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(*asked, []string{resolved}) {
		t.Fatalf("approval requests = %v, want one for %s", *asked, resolved)
	}
	if !strings.Contains(got, errOutsideDenied.Error()) || strings.Contains(got, "private-line") {
		t.Fatalf("run_script = %q, want the denial to reach the script without the content", got)
	}
}

var errOutsideDenied = errors.New("denied by the test")

func denyOutside(host *Host) *[]string {
	asked := new([]string)
	host.workspaces = host.newWorkspaces(func(_ context.Context, path string, _ guard.Access) error {
		*asked = append(*asked, path)
		return errOutsideDenied
	})
	return asked
}

func TestBridgeScriptCallFitsAliasedArgumentsBeforeTheStageGate(t *testing.T) {
	f := newFixture(t, nil)
	inRun(t, f.host, workflow.StagePlan)
	if _, err := os.Stat(filepath.Join(f.host.Cwd(), ".git", "config")); err != nil {
		t.Fatal(err)
	}
	got := bridgeScript(t, f.host, `out, _, err := tool("read_file", "{\"file\":\".git/config\"}")
fmt.Printf("%q %v", out, err)`)
	if !strings.Contains(got, workflow.ErrReadStageBlocked) {
		t.Fatalf("run_script = %q, want the stage gate to refuse .git/config named by an alias of path", got)
	}
}

const readOutsideScript = `out, _, err := tool("read_file", "{\"path\":\"` + hookDeniedPath + `\"}")
fmt.Printf("%q %v", out, err)`

func TestBridgeScriptCallRefusedByPreToolUseHookNeverRuns(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	config := filepath.Join(dir, "harness.json")
	data, err := json.Marshal(map[string]map[string][][]string{"hooks": {
		"PreToolUse": {{exe, "-test.run=^TestHarnessHelper$", "--", filepath.Join(dir, "hooks.log")}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ENDMIN_HARNESS", config)
	f := newFixture(t, nil)
	asked := denyOutside(f.host)
	got := bridgeScript(t, f.host, readOutsideScript)
	if !strings.Contains(got, "PreToolUse hook failed") || len(*asked) != 0 {
		t.Fatalf("run_script = %q, approval requests = %v, want the hook to refuse before the tool runs", got, *asked)
	}
}

func TestBridgeScriptCallRefusedByHindsightNeverRuns(t *testing.T) {
	f := newFixture(t, nil)
	seedHindsightRule(t, f, "read_file", hookDeniedPath, "outside.txt was renamed", hindsight.ActionRefuse)
	asked := denyOutside(f.host)
	got := bridgeScript(t, f.host, readOutsideScript)
	if !strings.Contains(got, "outside.txt was renamed") || len(*asked) != 0 {
		t.Fatalf("run_script = %q, approval requests = %v, want the rule to refuse before the tool runs", got, *asked)
	}
}

func TestBridgeScriptCallToAnInactiveDriverToolNeverRuns(t *testing.T) {
	f := newFixture(t, func(opts *Options) { opts.WorkflowType = ops.Name })
	f.host.SetActive([]string{toolloop.RunScriptToolName})
	got := bridgeScript(t, f.host, `out, _, err := tool("ops_exec", "{\"target\":\"local\",\"command\":\"echo ran-on-target\"}")
fmt.Printf("%q %v", out, err)`)
	if !strings.Contains(got, ErrInactiveTool.Error()+": ops_exec") || strings.Contains(got, "ran-on-target") {
		t.Fatalf("run_script = %q, want the inactive ops_exec refused without running its command", got)
	}
}

func TestBridgeScriptCallFillsSecretsAndRedactsTheOutput(t *testing.T) {
	f := newFixture(t, nil)
	if _, ok := f.host.vault.Keep("service", "k3y-9fA2bC7d"); !ok {
		t.Fatal("the vault did not keep the value the script's placeholder stands for")
	}
	if err := os.WriteFile(filepath.Join(f.host.Cwd(), "app.conf"), []byte("token = k3y-9fA2bC7d\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := bridgeScript(t, f.host, `out, _, err := tool("grep_search", "{\"pattern\":\"{{sec" + "ret:service}}\"}")
fmt.Println(strings.Contains(out, "token = {{sec" + "ret:service"), strings.Contains(out, "k3y-9f" + "A2bC7d"), err)`)
	if !strings.Contains(got, "true false <nil>") {
		t.Fatalf("run_script = %q, want the placeholder searched as its value and the match redacted", got)
	}
}

func TestBridgeScriptRunKeepsThePutBackNoticeOutOfStdout(t *testing.T) {
	f := newFixture(t, nil)
	inRun(t, f.host, workflow.StageExecute)
	got := bridgeScript(t, f.host, `out, code, err := tool("run_program", "{\"argv\":[\"tee\",\"new.txt\"],\"stdin\":\"own line\"}")
fmt.Printf("%q %d\n%v", out, code, err)`)
	if !strings.HasPrefix(got, "\"own line\" 0\n") || !strings.Contains(got, "were put back") {
		t.Fatalf("run_script = %q, want stdout to hold only what the program printed and err to say the change was put back", got)
	}
}

func TestBridgeScriptRunRedactsTheStderrOfAFailedProgram(t *testing.T) {
	f := newFixture(t, nil)
	if _, ok := f.host.vault.Keep("service", "k3y-9fA2bC7d"); !ok {
		t.Fatal("the vault did not keep the value the script's placeholder stands for")
	}
	got := bridgeScript(t, f.host, `_, _, err := run("go", "help", "{{sec" + "ret:service}}")
fmt.Println(strings.Contains(err.Error(), "help {{sec" + "ret:service"), strings.Contains(err.Error(), "k3y-9f" + "A2bC7d"))`)
	if !strings.Contains(got, "true false") {
		t.Fatalf("run_script = %q, want the error to hold the program's stderr with the value redacted", got)
	}
}

func TestOpsScriptOnlyReads(t *testing.T) {
	f := newFixture(t, opsLead)
	got := bridgeScript(t, f.host, `out, _, err := tool("ops_exec", "{\"command\":\"echo read-from-ops\"}")
fmt.Println(out, err)
_, _, err = tool("ops_exec", "{\"command\":\"echo change\",\"why\":\"test\",\"check\":\"true\"}")
fmt.Println(err)`)
	if !strings.Contains(got, "read-from-ops") || !strings.Contains(got, "Scripts may only read") {
		t.Fatalf("run_script = %q, want a read and a refusal", got)
	}
	for _, args := range []string{`{"code":"fmt.Println(1)","write":true}`, `{"code":"fmt.Println(1)","Write":true}`} {
		result, err := newBridgeHandler(f.host).Call(t.Context(), toolloop.RunScriptToolName, json.RawMessage(args), nil)
		if err != nil || !result.IsError || !strings.Contains(result.Text, "read-only") {
			t.Errorf("run_script with %s = %+v, %v, want writes refused", args, result, err)
		}
	}
}
