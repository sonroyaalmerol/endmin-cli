package agyhost_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/agyhost"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

type hookResult struct {
	Code   int
	Stdout string
	Stderr string
}

func hookDeps(f *fixture) agyhost.HookDeps {
	return agyhost.HookDeps{
		Getenv: func(key string) string {
			if key == agyhost.StateDirEnv {
				return f.stateDir
			}
			return ""
		},
		Home:   f.stateDir,
		Runner: f.runner,
	}
}

func runHook(t *testing.T, deps agyhost.HookDeps, event, payload string) hookResult {
	t.Helper()
	var stdout, stderr bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	code := agyhost.RunHook(ctx, event, strings.NewReader(payload), &stdout, &stderr, deps)
	return hookResult{Code: code, Stdout: stdout.String(), Stderr: stderr.String()}
}

func (f *fixture) hook(event, payload string) hookResult {
	f.t.Helper()
	return runHook(f.t, hookDeps(f), event, payload)
}

func (f *fixture) common(event string) map[string]any {
	return map[string]any{
		"conversationId":        "conv-1",
		"rootConversationId":    "conv-1",
		"cwd":                   f.repo,
		"hookEventName":         event,
		"workspacePaths":        []string{f.repo},
		"lastUserInput":         "refactor it",
		"modelName":             "gemini",
		"transcriptPath":        filepath.Join(f.stateDir, "transcript.json"),
		"artifactDirectoryPath": filepath.Join(f.stateDir, "artifacts"),
	}
}

func (f *fixture) preToolUse(tool string, args any) string {
	f.t.Helper()
	payload := f.common("PreToolUse")
	payload["toolCall"] = map[string]any{"id": "call-1", "name": tool, "args": args}
	return f.json(payload)
}

func (f *fixture) stopPayload(patch map[string]any) string {
	f.t.Helper()
	payload := f.common("Stop")
	payload["continuationActive"] = false
	payload["fullyIdle"] = true
	payload["terminationReason"] = "end_turn"
	payload["executionNum"] = 1
	payload["error"] = nil
	maps.Copy(payload, patch)
	return f.json(payload)
}

func (f *fixture) json(payload map[string]any) string {
	f.t.Helper()
	data, err := json.Marshal(payload)
	must(f.t, err)
	return string(data)
}

func (f *fixture) stageAt(stage int) (*agyhost.Host, string) {
	f.t.Helper()
	host, h := f.start()
	id := f.startResearch(h)
	if stage != workflow.StageResearch {
		text, isError := f.call(h, "workflow_control", fmt.Sprintf(`{"action":"jump","stage":%q,"brief":"Findings: use approach B"}`, workflow.Stages[stage].Name))
		if isError || !strings.Contains(text, "Switching to "+workflow.Stages[stage].Label) {
			f.t.Fatalf("jump to %s = %q (%v)", workflow.Stages[stage].Name, text, isError)
		}
	}
	if got := f.state(id).Stage; got != stage {
		f.t.Fatalf("stage = %d, want %d", got, stage)
	}
	return host, id
}

func denyJSON(reason string) string {
	data, err := json.Marshal(map[string]string{"decision": "deny", "reason": reason})
	if err != nil {
		panic(err)
	}
	return string(data) + "\n"
}

func contextJSON(text string) string {
	data, err := json.Marshal(map[string]any{"injectSteps": []any{map[string]any{"systemMessage": map[string]string{"systemMessage": text}}}})
	if err != nil {
		panic(err)
	}
	return string(data) + "\n"
}

func TestHookPreToolUseWithoutStageAllowsQuietly(t *testing.T) {
	f := newFixture(t)
	t.Chdir(f.repo)
	cases := map[string]string{
		"agy toolCall":   f.preToolUse("write_to_file", map[string]any{"TargetFile": filepath.Join(f.repo, "retry.go")}),
		"claude aliases": f.json(map[string]any{"tool_name": "write_file", "tool_input": map[string]any{"file_path": "x"}, "cwd": f.repo}),
		"workspacePaths": f.json(map[string]any{"hookEventName": "PreToolUse", "workspacePaths": []string{f.repo}, "toolCall": map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": "ls"}}}),
		"process cwd":    f.json(map[string]any{"tool_name": "edit", "tool_input": map[string]any{"file_path": "x"}}),
		"outside a repo": f.json(map[string]any{"cwd": t.TempDir(), "tool_name": "bash", "tool_input": map[string]any{"command": "ls"}}),
	}
	for name, payload := range cases {
		if got := f.hook("pre-tool-use", payload); got.Code != 0 || got.Stdout != "" || got.Stderr != "" {
			t.Errorf("%s: hook = %+v, want exit 0 and no output", name, got)
		}
	}
	if got := f.hook("pre-tool-use", f.json(map[string]any{"cwd": f.repo, "toolCall": map[string]any{"id": "call-1"}})); got.Code != 0 || got.Stdout != "" || got.Stderr != "endmin: hook: the pre-tool-use payload names no tool; the call is allowed\n" {
		t.Fatalf("a payload without a tool = %+v", got)
	}
	if _, err := os.Stat(filepath.Join(f.stateDir, "sessions")); !os.IsNotExist(err) {
		t.Fatalf("a hook without a session file must not create one: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.stateDir, "workflows", "workflow", "runs")); !os.IsNotExist(err) {
		t.Fatalf("no run expected: %v", err)
	}
	for _, event := range []string{"PreToolUse", "PRE_TOOL_USE", "pretooluse", "SessionStart", "STOP", "after-agent"} {
		if got := f.hook(event, f.preToolUse("write_to_file", nil)); got.Code != 0 || got.Stdout != "" || got.Stderr != "" {
			t.Errorf("%s: hook = %+v, want exit 0 and no output", event, got)
		}
	}
	want := "endmin: hook: unknown event \"sub-agent-stop\"; expected pre-tool-use, session-start or stop\n"
	if got := f.hook("sub-agent-stop", f.preToolUse("write_to_file", nil)); got.Code != 0 || got.Stdout != "" || got.Stderr != want {
		t.Fatalf("unknown event = %+v, want stderr %q", got, want)
	}
}

func TestHookLogsRepoRootLookupFailure(t *testing.T) {
	f := newFixture(t)
	f.runner.Handler = killRepoRootProbe(f.runner.Handler)
	want := hookResult{Stderr: fmt.Sprintf("endmin: hook: %s; using %s as the repo root\n", agyhost.RepoRootUnfinishedErr, f.repo)}
	for event, payload := range map[string]string{
		"pre-tool-use":  f.preToolUse("write_to_file", map[string]any{"TargetFile": filepath.Join(f.repo, "retry.go")}),
		"session-start": f.json(f.common("SessionStart")),
		"stop":          f.stopPayload(nil),
	} {
		if got := f.hook(event, payload); got != want {
			t.Errorf("%s: hook = %+v, want %+v", event, got, want)
		}
	}
}

func TestHookPreToolUseGatesByStage(t *testing.T) {
	f := newFixture(t)
	design, id := f.stageAt(workflow.StageDesign)
	outside := filepath.Join(f.repo, "retry.go")
	taskMD := filepath.Join(f.store.RunDir(id), "task.md")
	executionMD := filepath.Join(f.store.RunDir(id), "execution.md")
	stranger := filepath.Join(t.TempDir(), "elsewhere.go")
	must(t, os.WriteFile(stranger, []byte("package elsewhere\n"), 0o600))
	cases := []struct {
		name  string
		stage int
		tool  string
		args  any
		deny  string
	}{
		{name: "design write_to_file", stage: workflow.StageDesign, tool: "write_to_file", args: map[string]any{"TargetFile": outside, "CodeMarkdownContent": "x"}, deny: workflow.ErrPreExecuteToolBlocked},
		{name: "design write_file", stage: workflow.StageDesign, tool: "write_file", args: map[string]any{"file_path": "retry.go"}, deny: workflow.ErrPreExecuteToolBlocked},
		{name: "design create_file", stage: workflow.StageDesign, tool: "create_file", args: map[string]any{"path": "retry.go"}, deny: workflow.ErrPreExecuteToolBlocked},
		{name: "design replace_file_content", stage: workflow.StageDesign, tool: "replace_file_content", args: map[string]any{"TargetFile": outside}, deny: workflow.ErrPreExecuteToolBlocked},
		{name: "design run_command", stage: workflow.StageDesign, tool: "run_command", args: map[string]any{"CommandLine": "ls"}, deny: workflow.ErrPreExecuteToolBlocked},
		{name: "design unknown tool", stage: workflow.StageDesign, tool: "grep_search", args: map[string]any{"Query": "x"}, deny: workflow.ErrPreExecuteToolBlocked},
		{name: "design view_file outside the project", stage: workflow.StageDesign, tool: "view_file", args: map[string]any{"AbsolutePath": stranger}},
		{name: "design view_file of a project file", stage: workflow.StageDesign, tool: "view_file", args: map[string]any{"AbsolutePath": outside, "IncludeLineNumbers": true}},
		{name: "design view_file of the task", stage: workflow.StageDesign, tool: "view_file", args: map[string]any{"absolute_path": taskMD}, deny: workflow.ErrNativeVirtual},
		{name: "design read_file", stage: workflow.StageDesign, tool: "read_file", args: map[string]any{"path": outside}},
		{name: "design mcp handoff", stage: workflow.StageDesign, tool: "mcp_endmin_workflow_workflow_handoff", args: map[string]any{"markdown": "x"}},
		{name: "design mcp implement worker", stage: workflow.StageDesign, tool: "mcp_endmin_workflow_implement_worker", args: map[string]any{"prompt": "x"}},
		{name: "design mcp control", stage: workflow.StageDesign, tool: "mcp__endmin__workflow_control", args: map[string]any{"action": "stop"}},
		{name: "design other mcp tool", stage: workflow.StageDesign, tool: "mcp_other_server_tool", args: map[string]any{}, deny: workflow.ErrPreExecuteToolBlocked},
		{name: "execute replace outside the run", stage: workflow.StageExecute, tool: "replace_file_content", args: map[string]any{"TargetFile": outside}, deny: workflow.ErrExecuteDirectWrite},
		{name: "execute multi_replace outside the run", stage: workflow.StageExecute, tool: "multi_replace_file_content", args: map[string]any{"targetFile": outside}, deny: workflow.ErrExecuteDirectWrite},
		{name: "execute replace inside the run", stage: workflow.StageExecute, tool: "replace_file_content", args: map[string]any{"AbsolutePath": executionMD}, deny: workflow.ErrNativeVirtual},
		{name: "execute write inside the run", stage: workflow.StageExecute, tool: "write_to_file", args: map[string]any{"TargetFile": executionMD, "CodeMarkdownContent": "x"}, deny: workflow.ErrNativeVirtual},
		{name: "execute write outside the run", stage: workflow.StageExecute, tool: "write_to_file", args: map[string]any{"TargetFile": outside}, deny: workflow.ErrExecuteDirectWrite},
		{name: "execute run_command", stage: workflow.StageExecute, tool: "run_command", args: map[string]any{"CommandLine": "go test ./...", "Cwd": f.repo, "Blocking": true}},
		{name: "execute run_shell_command", stage: workflow.StageExecute, tool: "run_shell_command", args: map[string]any{"command": "ls"}},
		{name: "execute other tools", stage: workflow.StageExecute, tool: "browser", args: map[string]any{}},
	}
	before := f.saved(design).SessionID
	current := workflow.StageDesign
	for _, c := range cases {
		if c.stage != current {
			text, isError := f.call(f.newHandler(design), "workflow_control", fmt.Sprintf(`{"action":"jump","stage":%q,"brief":"Findings: use approach B"}`, workflow.Stages[c.stage].Name))
			if isError || !strings.Contains(text, "Switching to "+workflow.Stages[c.stage].Label) {
				t.Fatalf("jump to %s = %q (%v)", workflow.Stages[c.stage].Name, text, isError)
			}
			current = c.stage
		}
		path := design.SessionPath()
		data, err := os.ReadFile(path)
		must(t, err)
		got := f.hook("pre-tool-use", f.preToolUse(c.tool, c.args))
		want := hookResult{}
		if c.deny != "" {
			want.Stdout = denyJSON(c.deny)
			want.Stderr = "endmin: hook: denied: " + c.deny + "\n"
		}
		if got.Code != 0 || got != want {
			t.Errorf("%s: hook = %+v, want %+v", c.name, got, want)
		}
		if after, err := os.ReadFile(path); err != nil || string(after) != string(data) {
			t.Errorf("%s: the hook changed the session file: %v", c.name, err)
		}
	}
	if got := f.state(id).Stage; got != workflow.StageExecute {
		t.Fatalf("stage = %d", got)
	}
	if f.saved(design).SessionID == before {
		t.Fatal("the jump must rotate the session")
	}
}

func TestHookPreToolUseAcceptsPayloadAliases(t *testing.T) {
	f := newFixture(t)
	f.stageAt(workflow.StageDesign)
	outside := filepath.Join(f.repo, "retry.go")
	want := hookResult{Stdout: denyJSON(workflow.ErrPreExecuteToolBlocked), Stderr: "endmin: hook: denied: " + workflow.ErrPreExecuteToolBlocked + "\n"}
	encodedArgs, err := json.Marshal(map[string]any{"TargetFile": outside})
	must(t, err)
	cases := map[string]map[string]any{
		"toolCall.toolName + input":      {"toolCall": map[string]any{"id": "c", "toolName": "write_to_file", "input": map[string]any{"AbsolutePath": outside}}},
		"toolCall.tool_name + arguments": {"toolCall": map[string]any{"id": "c", "tool_name": "write_to_file", "arguments": map[string]any{"TargetFile": outside}}},
		"toolCall.toolArgs":              {"toolCall": map[string]any{"toolName": "write_to_file", "toolArgs": map[string]any{"TargetFile": outside}}},
		"toolCall.parameters":            {"toolCall": map[string]any{"name": "write_to_file", "parameters": map[string]any{"TargetFile": outside}}},
		"args as a JSON string":          {"toolCall": map[string]any{"name": "write_to_file", "args": string(encodedArgs)}},
		"tool_input as a JSON string":    {"tool_name": "write_file", "tool_input": string(encodedArgs)},
		"top-level name + args":          {"name": "write_to_file", "args": map[string]any{"TargetFile": outside}},
		"top-level toolName + toolInput": {"toolName": "write_to_file", "toolInput": map[string]any{"TargetFile": outside}},
		"toolCall without a name":        {"toolCall": map[string]any{"id": "c", "args": map[string]any{"TargetFile": outside}}, "tool_name": "write_to_file"},
	}
	for name, patch := range cases {
		payload := f.common("PreToolUse")
		delete(payload, "workspacePaths")
		maps.Copy(payload, patch)
		if got := f.hook("pre-tool-use", f.json(payload)); got != want {
			t.Errorf("%s: hook = %+v, want %+v", name, got, want)
		}
	}
	t.Chdir(f.repo)
	for name, payload := range map[string]string{
		"no cwd falls back to the process cwd": f.json(map[string]any{"toolCall": map[string]any{"name": "write_to_file", "args": map[string]any{"TargetFile": outside}}}),
		"nested cwd resolves to the repo root": f.json(map[string]any{"cwd": filepath.Join(f.repo, "nested", "deeper"), "toolCall": map[string]any{"name": "write_to_file", "args": map[string]any{"TargetFile": outside}}}),
	} {
		if got := f.hook("pre-tool-use", payload); got != want {
			t.Errorf("%s: hook = %+v, want %+v", name, got, want)
		}
	}
	for name, payload := range map[string]string{
		"workspace alias":  f.json(map[string]any{"workspace": f.repo, "toolCall": map[string]any{"name": "write_to_file", "args": map[string]any{"TargetFile": outside}}}),
		"projectDir alias": f.json(map[string]any{"projectDir": f.repo, "tool_name": "write_file", "tool_input": map[string]any{"path": outside}}),
	} {
		if got := f.hook("pre-tool-use", payload); got != want {
			t.Errorf("%s: hook = %+v, want %+v", name, got, want)
		}
	}
	if got := f.hook("pre-tool-use", f.json(map[string]any{"cwd": t.TempDir(), "toolCall": map[string]any{"name": "write_to_file", "args": map[string]any{"TargetFile": outside}}})); got != (hookResult{}) {
		t.Fatalf("another workspace has no stage: %+v", got)
	}
	if got := f.hook("pre-tool-use", f.json(map[string]any{"cwd": f.repo, "toolCall": map[string]any{"name": "write_to_file", "args": "not json"}})); got != want {
		t.Fatalf("args that are not an object still gate the tool: %+v", got)
	}
}

func TestHookPreToolUseFailures(t *testing.T) {
	f := newFixture(t)
	host, id := f.stageAt(workflow.StageDesign)
	outside := filepath.Join(f.repo, "retry.go")
	write := f.preToolUse("write_to_file", map[string]any{"TargetFile": outside})
	denied := hookResult{Stdout: denyJSON(workflow.ErrPreExecuteToolBlocked), Stderr: "endmin: hook: denied: " + workflow.ErrPreExecuteToolBlocked + "\n"}

	for name, payload := range map[string]string{"malformed": "{", "array": "[]", "empty": "", "blank": "  \n"} {
		got := f.hook("pre-tool-use", payload)
		if got.Code != 0 || got.Stdout != "" || !strings.HasPrefix(got.Stderr, "endmin: hook: ") {
			t.Errorf("%s payload = %+v, want exit 0, no stdout and a stderr note", name, got)
		}
	}
	if got := runHook(t, hookDeps(f), "pre-tool-use", write); got != denied {
		t.Fatalf("the stage must still gate after malformed payloads: %+v", got)
	}

	path := host.SessionPath()
	data, err := os.ReadFile(path)
	must(t, err)
	must(t, os.WriteFile(path, []byte("{not json"), 0o600))
	if got := f.hook("pre-tool-use", write); got.Code != 0 || got.Stdout != "" || !strings.HasPrefix(got.Stderr, "endmin: hook: read session file "+path+": ") {
		t.Fatalf("corrupt session file = %+v", got)
	}
	must(t, os.WriteFile(path, data, 0o600))
	if got := f.hook("pre-tool-use", write); got != denied {
		t.Fatalf("restoring the session file must restore gating: %+v", got)
	}

	statePath := filepath.Join(f.store.RunDir(id), "state.json")
	must(t, f.store.Remove(statePath))
	reason := fmt.Sprintf(agyhost.HookStoreDenyFmt, id, "read "+statePath+": file does not exist", path)
	store := hookResult{Stdout: denyJSON(reason), Stderr: "endmin: hook: denied: " + reason + "\n"}
	if got := f.hook("pre-tool-use", write); got != store {
		t.Fatalf("store error = %+v, want %+v", got, store)
	}
	if got := f.hook("session-start", f.json(f.common("SessionStart"))); got.Code != 0 || got.Stdout != "" {
		t.Fatalf("session-start with a store error = %+v", got)
	}
	if got := f.hook("stop", f.stopPayload(nil)); got.Code != 0 || got.Stdout != "" {
		t.Fatalf("stop with a store error = %+v", got)
	}

	must(t, f.store.WriteFile(statePath, []byte(`{"sessionId":"other","stage":1}`), 0o600))
	if got := f.hook("pre-tool-use", write); got != (hookResult{}) {
		t.Fatalf("a stage bound to another session is closed, so allow: %+v", got)
	}

	f2 := newFixture(t)
	f2.stageAt(workflow.StageDesign)
	must(t, os.WriteFile(filepath.Join(f2.stateDir, modelconfig.FileName), []byte(`{"scouts": "nope"}`), 0o600))
	got := f2.hook("pre-tool-use", f2.preToolUse("write_to_file", map[string]any{"TargetFile": filepath.Join(f2.repo, "retry.go")}))
	if got.Stdout == "" || !strings.HasPrefix(got.Stderr, "endmin: hook: denied: workflow stage gating is unavailable: workflow-models.json: ") || !strings.Contains(got.Stdout, f2.stateDir) {
		t.Fatalf("engine failure with a live marker must deny: %+v", got)
	}

	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	noDir := agyhost.HookDeps{Runner: f.runner}
	got = runHook(t, noDir, "pre-tool-use", write)
	if got.Code != 0 || got.Stdout != "" || got.Stderr != fmt.Sprintf("endmin: hook: %v; no stage is enforced\n", agyhost.ErrNoStateDir) {
		t.Fatalf("without a state dir = %+v", got)
	}
	for _, event := range []string{"session-start", "stop"} {
		payload := f.json(f.common("x"))
		if got := runHook(t, noDir, event, payload); got.Code != 0 || got.Stdout != "" || got.Stderr != fmt.Sprintf("endmin: hook: %v; no stage is enforced\n", agyhost.ErrNoStateDir) {
			t.Fatalf("%s without a state dir = %+v", event, got)
		}
	}
}

func TestHookSessionStartAddsContext(t *testing.T) {
	f := newFixture(t)
	if got := f.hook("session-start", f.json(f.common("SessionStart"))); got != (hookResult{}) {
		t.Fatalf("without a stage = %+v", got)
	}
	host, id := f.stageAt(workflow.StageDesign)
	want := hookResult{Stdout: contextJSON(fmt.Sprintf(agyhost.HookContextFmt, "Design", id))}
	for _, event := range []string{"session-start", "SessionStart", "SESSION_START"} {
		if got := f.hook(event, f.json(f.common("SessionStart"))); got != want {
			t.Fatalf("%s = %+v, want %+v", event, got, want)
		}
	}
	if got := f.hook("session-start", f.json(map[string]any{"cwd": filepath.Join(f.repo, "nested"), "conversationId": "c"})); got != want {
		t.Fatalf("a nested cwd = %+v", got)
	}
	if got := f.hook("session-start", "{"); got.Code != 0 || got.Stdout != "" || !strings.Contains(got.Stderr, "parse the session-start payload") {
		t.Fatalf("malformed = %+v", got)
	}
	text, isError := f.call(f.newHandler(host), "workflow_control", `{"action":"stop"}`)
	if isError || text != engine.ReplyStopped {
		t.Fatalf("stop = %q (%v)", text, isError)
	}
	if got := f.hook("session-start", f.json(f.common("SessionStart"))); got != (hookResult{}) {
		t.Fatalf("a closed stage adds no context: %+v", got)
	}
}

func TestHookStopNudgesUntilTheCap(t *testing.T) {
	f := newFixture(t)
	if got := f.hook("stop", f.stopPayload(nil)); got != (hookResult{}) {
		t.Fatalf("without a stage = %+v", got)
	}
	host, designID := f.stageAt(workflow.StageDesign)
	session := host.SessionID()
	nudge := func(text string) hookResult {
		data, err := json.Marshal(map[string]string{"decision": "continue", "reason": text})
		must(t, err)
		return hookResult{Stdout: string(data) + "\n"}
	}
	text := workflow.RepairText(workflow.StageDesign, f.store.ArtifactPath(designID, workflow.StageDesign))
	if !strings.Contains(text, "Design stage has no accepted handoff") {
		t.Fatalf("repair text = %q", text)
	}
	for i, event := range []string{"stop", "Stop", "after-agent"} {
		want := nudge(text)
		if i == workflow.MaxNudges {
			want = hookResult{}
		}
		if got := f.hook(event, f.stopPayload(map[string]any{"continuationActive": i > 0})); got != want {
			t.Fatalf("stop %d = %+v, want %+v", i+1, got, want)
		}
		if count := f.saved(host).Nudges[session]; count != min(i+1, workflow.MaxNudges) {
			t.Fatalf("nudges after stop %d = %d", i+1, count)
		}
	}
	if got := f.hook("stop", f.stopPayload(nil)); got != (hookResult{}) {
		t.Fatalf("a fourth stop must stay quiet: %+v", got)
	}

	other := initRepo(t)
	f.roots[other] = other
	deps := hookDeps(f)
	payload := f.stopPayload(map[string]any{"cwd": other})
	if got := runHook(t, deps, "stop", payload); got != (hookResult{}) {
		t.Fatalf("another workspace has no stage: %+v", got)
	}

	for name, patch := range map[string]map[string]any{
		"error":      {"error": "rate limited"},
		"error code": {"error": 429},
		"malformed":  nil,
	} {
		if got := f.hook("stop", f.stopPayload(patch)); got.Code != 0 || got.Stdout != "" {
			t.Errorf("%s: hook = %+v, want exit 0 and no stdout", name, got)
		}
	}
	if got := f.hook("stop", "{"); got.Code != 0 || got.Stdout != "" || !strings.Contains(got.Stderr, "parse the stop payload") {
		t.Fatalf("malformed = %+v", got)
	}

	f2 := newFixture(t)
	host2, id2 := f2.stageAt(workflow.StageDesign)
	h2 := f2.newHandler(host2)
	text2, isError := f2.call(h2, "workflow_control", `{"action":"pause"}`)
	if isError || text2 != replyPausing("Design") {
		t.Fatalf("pause = %q (%v)", text2, isError)
	}
	text2, isError = f2.call(h2, "workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"advance"}`, handoffDoc(workflow.StageDesign, "# Design")))
	if isError || !strings.Contains(text2, "The workflow paused after Design.") {
		t.Fatalf("handoff while paused = %q (%v)", text2, isError)
	}
	if st := f2.state(id2); st.Outcome != workflow.OutcomeAdvance || st.Stage != workflow.StageDesign || !st.Paused {
		t.Fatalf("state = %+v", st)
	}
	if got := f2.hook("stop", f2.stopPayload(nil)); got != (hookResult{}) {
		t.Fatalf("a saved handoff needs no nudge: %+v", got)
	}
	if got := f2.hook("session-start", f2.json(f2.common("SessionStart"))); got.Stdout != contextJSON(fmt.Sprintf(agyhost.HookContextFmt, "Design", id2)) {
		t.Fatalf("a paused stage with a handoff is still live: %+v", got)
	}
}
