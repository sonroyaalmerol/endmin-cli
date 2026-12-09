package rpc_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/snry-agy/acp"
	"github.com/sonroyaalmerol/snry-agy/core"
	"github.com/sonroyaalmerol/snry-agy/internal/acptest"
	"github.com/sonroyaalmerol/snry-agy/rpc"
)

type harness struct {
	t      *testing.T
	core   *core.Core
	in     *io.PipeWriter
	frames chan map[string]any
	done   chan error
	cancel context.CancelFunc
}

func newHarness(t *testing.T, script acptest.Script) *harness {
	t.Helper()
	starter := acptest.NewHost()
	starter.SetScript(script)
	return newHarnessWithStarter(t, starter)
}

func (h *harness) send(value any) {
	h.t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := fmt.Fprintf(h.in, "%s\n", data); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) sendRaw(line string) {
	h.t.Helper()
	if _, err := fmt.Fprintf(h.in, "%s\n", line); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) wait(timeout time.Duration, what string, match func(map[string]any) bool) map[string]any {
	h.t.Helper()
	deadline := time.After(timeout)
	var seen []string
	for {
		select {
		case frame, ok := <-h.frames:
			if !ok {
				h.t.Fatalf("rpc output closed while waiting for %s; seen %v", what, seen)
			}
			kind, _ := frame["type"].(string)
			seen = append(seen, kind)
			if match(frame) {
				return frame
			}
		case <-deadline:
			h.t.Fatalf("timed out waiting for %s; seen %v", what, seen)
		}
	}
}

func frameType(kind string) func(map[string]any) bool {
	return func(frame map[string]any) bool {
		value, _ := frame["type"].(string)
		return value == kind
	}
}

func response(command string) func(map[string]any) bool {
	return func(frame map[string]any) bool {
		kind, _ := frame["type"].(string)
		name, _ := frame["command"].(string)
		return kind == "response" && name == command
	}
}

func dataOf(t *testing.T, frame map[string]any) map[string]any {
	t.Helper()
	data, ok := frame["data"].(map[string]any)
	if !ok {
		t.Fatalf("frame data = %T (%v)", frame["data"], frame)
	}
	return data
}

func gitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q")
	git(t, dir, "-c", "user.email=test@example.com", "-c", "user.name=test", "commit", "-q", "--allow-empty", "-m", "init")
	return dir
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func bridgeFrom(sessions []acp.NewSessionParams) (string, string, bool) {
	if len(sessions) == 0 {
		return "", "", false
	}
	params := sessions[len(sessions)-1]
	for _, server := range params.McpServers {
		if server.Name != "mwp" {
			continue
		}
		path := ""
		for i, arg := range server.Args {
			if arg == "--socket" && i+1 < len(server.Args) {
				path = server.Args[i+1]
			}
		}
		token := ""
		for _, env := range server.Env {
			if env.Name == "SNRY_AGY_BRIDGE_TOKEN" {
				token = env.Value
			}
		}
		return path, token, path != "" && token != ""
	}
	return "", "", false
}

type hookErrors struct {
	mu     sync.Mutex
	errors []error
}

func (h *hookErrors) add(err error) {
	if err == nil {
		return
	}
	h.mu.Lock()
	h.errors = append(h.errors, err)
	h.mu.Unlock()
}

func (h *hookErrors) first() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.errors) == 0 {
		return nil
	}
	return h.errors[0]
}

func promptText(p acp.PromptParams) string {
	var parts []string
	for _, block := range p.Prompt {
		if block.Type == "text" {
			parts = append(parts, block.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func permissionScript(starter *acptest.Host) (acptest.Script, *hookErrors) {
	errs := &hookErrors{}
	script := acptest.Script{
		Delay: 2 * time.Second,
		Permission: &acp.PermissionRequest{
			ToolCall: acp.ToolCallUpdate{ToolCallID: "call-edit", Name: "custom_tool", Kind: acp.ToolKindOther},
		},
	}
	script.PromptHook = func(ctx context.Context, prompt acp.PromptParams) {
		if !strings.Contains(promptText(prompt), "MWP Research (") {
			return
		}
		fake := starter.Fake()
		if fake == nil {
			return
		}
		path, token, ok := bridgeFrom(fake.NewSessions())
		if !ok {
			return
		}
		result, err := acptest.CallBridge(ctx, path, token, "mwp_control", map[string]any{"stage": "execute", "brief": "permission probe"})
		if err != nil {
			errs.add(err)
			return
		}
		if result.IsError {
			errs.add(fmt.Errorf("bridge: %s", result.Text))
		}
	}
	return script, errs
}

func TestScriptedRun(t *testing.T) {
	starter := acptest.NewHost()
	script, errs := permissionScript(starter)
	starter.SetScript(script)
	h := newHarnessWithStarter(t, starter)
	h.send(map[string]any{"id": "1", "type": "start_run", "message": "Ship the parser rewrite", "cwd": gitRepo(t)})

	start := h.wait(10*time.Second, "the start_run response", response("start_run"))
	if start["id"] != "1" {
		t.Fatalf("response id = %v, want 1", start["id"])
	}
	if success, _ := start["success"].(bool); !success {
		t.Fatalf("start_run response = %v", start)
	}
	runID, _ := dataOf(t, start)["runId"].(string)
	if runID == "" {
		t.Fatalf("start_run data = %v", start["data"])
	}

	h.wait(10*time.Second, "a stage event", frameType("stage_update"))
	stateFrame := h.request(map[string]any{"id": "2", "type": "get_state", "runId": runID}, "get_state")
	state := dataOf(t, stateFrame)
	if state["runId"] != runID {
		t.Fatalf("get_state runId = %v, want %s", state["runId"], runID)
	}
	runsFrame := h.request(map[string]any{"id": "3", "type": "get_runs"}, "get_runs")
	runs, ok := dataOf(t, runsFrame)["runs"].([]any)
	if !ok || len(runs) != 1 {
		t.Fatalf("get_runs data = %v", runsFrame["data"])
	}

	permission := h.wait(20*time.Second, "a permission request", frameType("permission_request"))
	permissionData := dataOf(t, permission)
	requestID, _ := permissionData["requestId"].(string)
	if requestID == "" {
		t.Fatalf("permission data = %v", permissionData)
	}
	if err := errs.first(); err != nil {
		t.Fatal(err)
	}
	h.send(map[string]any{"id": "4", "type": "permission_response", "runId": runID, "requestId": requestID, "optionId": "allow-once"})
	permissionResponse := h.wait(5*time.Second, "the permission response", response("permission_response"))
	if success, _ := permissionResponse["success"].(bool); !success {
		t.Fatalf("permission_response = %v", permissionResponse)
	}

	h.send(map[string]any{"id": "5", "type": "abort", "runId": runID})
	turnEnd := h.wait(20*time.Second, "the cancelled turn", func(frame map[string]any) bool {
		if !frameType("turn_end")(frame) {
			return false
		}
		data, ok := frame["data"].(map[string]any)
		if !ok {
			return false
		}
		reason, _ := data["stopReason"].(string)
		return reason == string(acp.StopCancelled)
	})
	if turnEnd["runId"] != runID {
		t.Fatalf("turn_end runId = %v, want %s", turnEnd["runId"], runID)
	}

	h.send(map[string]any{"id": "6", "type": "shutdown"})
	shutdown := h.wait(5*time.Second, "the shutdown response", response("shutdown"))
	if success, _ := shutdown["success"].(bool); !success {
		t.Fatalf("shutdown = %v", shutdown)
	}
}

func newHarnessWithStarter(t *testing.T, starter *acptest.Host) *harness {
	t.Helper()
	c, err := core.New(
		core.WithAgentDir(t.TempDir()),
		core.WithStarter(starter.Starter()),
		core.WithLogger(slog.New(slog.DiscardHandler)),
		core.WithCancelGrace(500*time.Millisecond),
	)
	if err != nil {
		t.Fatal(err)
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		err := rpc.Serve(ctx, inR, outW, c)
		_ = outW.Close()
		done <- err
	}()
	frames := make(chan map[string]any, 512)
	go func() {
		reader := bufio.NewReader(outR)
		for {
			line, err := reader.ReadBytes('\n')
			if len(line) > 0 {
				var frame map[string]any
				if json.Unmarshal(line, &frame) == nil {
					frames <- frame
				}
			}
			if err != nil {
				close(frames)
				return
			}
		}
	}()
	h := &harness{t: t, core: c, in: inW, frames: frames, done: done, cancel: cancel}
	t.Cleanup(func() {
		_ = inW.Close()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Error("rpc server did not stop")
		}
		cancel()
		_ = c.Close()
	})
	return h
}

func (h *harness) request(command map[string]any, name string) map[string]any {
	h.t.Helper()
	h.send(command)
	return h.wait(10*time.Second, "the "+name+" response", response(name))
}

func TestParseUnknownAndPrompt(t *testing.T) {
	h := newHarness(t, acptest.Script{Delay: 5 * time.Millisecond})
	h.sendRaw(`{"type":`)
	parse := h.wait(5*time.Second, "the parse error", response("parse"))
	if success, _ := parse["success"].(bool); success {
		t.Fatalf("parse response = %v", parse)
	}
	if parse["error"] == "" || parse["error"] == nil {
		t.Fatalf("parse response has no error: %v", parse)
	}

	unknown := h.request(map[string]any{"id": "u1", "type": "bogus"}, "bogus")
	if success, _ := unknown["success"].(bool); success {
		t.Fatalf("unknown command response = %v", unknown)
	}
	if unknown["id"] != "u1" {
		t.Fatalf("unknown response id = %v", unknown["id"])
	}

	prompt := h.request(map[string]any{"id": "p1", "type": "prompt", "message": "hello"}, "prompt")
	if success, _ := prompt["success"].(bool); success {
		t.Fatalf("prompt response = %v", prompt)
	}
	text, _ := prompt["error"].(string)
	if !strings.Contains(text, "raw prompts are not supported") {
		t.Fatalf("prompt error = %q", text)
	}

	runs := h.request(map[string]any{"id": "g1", "type": "get_runs"}, "get_runs")
	data := dataOf(t, runs)
	if list, ok := data["runs"].([]any); !ok || len(list) != 0 {
		t.Fatalf("get_runs data = %v", data)
	}

	h.send(map[string]any{"id": "s1", "type": "shutdown"})
	h.wait(5*time.Second, "the shutdown response", response("shutdown"))
}
