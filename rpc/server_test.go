package rpc_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/rpc"
)

type harness struct {
	t      *testing.T
	core   *core.Core
	in     *io.PipeWriter
	frames chan map[string]any
	done   chan error
	cancel context.CancelFunc
}

func newHarness(t *testing.T, script testkit.Script) *harness {
	t.Helper()
	starter := testkit.NewACPHost()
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
	return testkit.WaitEvent(h.t, h.frames, timeout, what, func(frame map[string]any) string {
		kind, _ := frame["type"].(string)
		return kind
	}, match)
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

func TestScriptedRun(t *testing.T) {
	starter := testkit.NewACPHost()
	script, errs := testkit.ProbeScript(2*time.Second, "call-edit", starter)
	starter.SetScript(script)
	h := newHarnessWithStarter(t, starter)
	h.send(map[string]any{"id": "1", "type": "start_run", "message": "Ship the parser rewrite", "cwd": testkit.GitRepo(t)})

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
	if err := errs.First(); err != nil {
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

func newHarnessWithStarter(t *testing.T, starter *testkit.ACPHost, opts ...rpc.Options) *harness {
	t.Helper()
	options := rpc.Options{}
	if len(opts) > 0 {
		options = opts[0]
	}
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
		err := rpc.ServeWithOptions(ctx, inR, outW, c, options)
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
		stopTimer := time.NewTimer(15 * time.Second)
		defer stopTimer.Stop()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("rpc server: %v", err)
			}
		case <-stopTimer.C:
			t.Error("rpc server did not stop")
		}
		cancel()
		_ = c.Close(context.Background())
	})
	return h
}

func (h *harness) request(command map[string]any, name string) map[string]any {
	h.t.Helper()
	h.send(command)
	return h.wait(10*time.Second, "the "+name+" response", response(name))
}

func TestStartRunWorkflowType(t *testing.T) {
	h := newHarness(t, testkit.Script{Delay: 5 * time.Millisecond})
	bad := h.request(map[string]any{
		"id":           "w1",
		"type":         "start_run",
		"message":      "Ship the parser rewrite",
		"cwd":          testkit.GitRepo(t),
		"workflowType": "nope",
	}, "start_run")
	if success, _ := bad["success"].(bool); success {
		t.Fatalf("unknown workflowType response = %v", bad)
	}
	if text, _ := bad["error"].(string); !strings.Contains(text, "unknown workflow type") {
		t.Fatalf("unknown workflowType error = %q", text)
	}
	coding := h.request(map[string]any{
		"id":           "w2",
		"type":         "start_run",
		"message":      "Ship the parser rewrite",
		"cwd":          testkit.GitRepo(t),
		"workflowType": "coding",
	}, "start_run")
	if success, _ := coding["success"].(bool); !success {
		t.Fatalf("coding workflowType response = %v", coding)
	}
	runID, _ := dataOf(t, coding)["runId"].(string)
	if runID == "" {
		t.Fatal("start_run response has no run id")
	}
	state := dataOf(t, h.request(map[string]any{"id": "w3", "type": "get_state", "runId": runID}, "get_state"))
	workflowState, ok := state["workflow"].(map[string]any)
	if !ok {
		t.Fatalf("get_state workflow = %v", state["workflow"])
	}
	if workflowState["workflowType"] != "coding" {
		t.Fatalf("workflowType = %v, want coding", workflowState["workflowType"])
	}
	h.send(map[string]any{"id": "w4", "type": "shutdown"})
	h.wait(5*time.Second, "the shutdown response", response("shutdown"))
}

func TestParseUnknownAndPrompt(t *testing.T) {
	h := newHarness(t, testkit.Script{Delay: 5 * time.Millisecond})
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

func TestQueueCommands(t *testing.T) {
	gate := make(chan struct{})
	closed := false
	closeGate := func() {
		if closed {
			return
		}
		closed = true
		close(gate)
	}
	defer closeGate()
	starter := testkit.NewACPHost()
	starter.SetScript(testkit.Script{
		Delay: 5 * time.Millisecond,
		PromptHook: func(ctx context.Context, p acp.PromptParams) {
			select {
			case <-gate:
			case <-ctx.Done():
			}
		},
	})
	h := newHarnessWithStarter(t, starter)
	h.send(map[string]any{"id": "1", "type": "start_run", "message": "Ship the parser rewrite", "cwd": testkit.GitRepo(t)})
	start := h.wait(10*time.Second, "the start_run response", response("start_run"))
	if success, _ := start["success"].(bool); !success {
		t.Fatalf("start_run response = %v", start)
	}
	runID, _ := dataOf(t, start)["runId"].(string)
	if runID == "" {
		t.Fatal("start_run response has no run id")
	}

	initial := dataOf(t, h.request(map[string]any{"id": "2", "type": "get_state", "runId": runID}, "get_state"))
	workflowState, ok := initial["workflow"].(map[string]any)
	if !ok {
		t.Fatalf("get_state workflow = %v", initial["workflow"])
	}
	if workflowState["steeringMode"] != "one-at-a-time" || workflowState["followUpMode"] != "one-at-a-time" {
		t.Fatalf("initial modes = %v, %v", workflowState["steeringMode"], workflowState["followUpMode"])
	}

	steeringAll := h.request(map[string]any{"id": "3", "type": "set_steering_mode", "runId": runID, "mode": "all"}, "set_steering_mode")
	if success, _ := steeringAll["success"].(bool); !success {
		t.Fatalf("set_steering_mode all = %v", steeringAll)
	}
	steeringBad := h.request(map[string]any{"id": "4", "type": "set_steering_mode", "runId": runID, "mode": "bogus"}, "set_steering_mode")
	if success, _ := steeringBad["success"].(bool); success {
		t.Fatalf("set_steering_mode bogus = %v", steeringBad)
	}
	if text, _ := steeringBad["error"].(string); !strings.Contains(text, "invalid delivery mode") {
		t.Fatalf("set_steering_mode bogus error = %q", text)
	}
	followAll := h.request(map[string]any{"id": "5", "type": "set_follow_up_mode", "runId": runID, "mode": "all"}, "set_follow_up_mode")
	if success, _ := followAll["success"].(bool); !success {
		t.Fatalf("set_follow_up_mode all = %v", followAll)
	}
	followBad := h.request(map[string]any{"id": "6", "type": "set_follow_up_mode", "runId": runID, "mode": "bogus"}, "set_follow_up_mode")
	if success, _ := followBad["success"].(bool); success {
		t.Fatalf("set_follow_up_mode bogus = %v", followBad)
	}

	empty := dataOf(t, h.request(map[string]any{"id": "7", "type": "clear_queue", "runId": runID}, "clear_queue"))
	for _, key := range []string{"steering", "followUp"} {
		if items, ok := empty[key].([]any); !ok || len(items) != 0 {
			t.Fatalf("clear_queue %s = %v, want an empty array", key, empty[key])
		}
	}

	h.send(map[string]any{"id": "8", "type": "steer", "runId": runID, "message": "focus on tests"})
	steer := h.wait(10*time.Second, "the steer response", response("steer"))
	if success, _ := steer["success"].(bool); !success {
		t.Fatalf("steer response = %v", steer)
	}
	h.send(map[string]any{"id": "9", "type": "follow_up", "runId": runID, "message": "then summarize"})
	follow := h.wait(10*time.Second, "the follow_up response", response("follow_up"))
	if success, _ := follow["success"].(bool); !success {
		t.Fatalf("follow_up response = %v", follow)
	}

	queued := dataOf(t, h.request(map[string]any{"id": "10", "type": "get_state", "runId": runID}, "get_state"))
	workflowState, ok = queued["workflow"].(map[string]any)
	if !ok {
		t.Fatalf("get_state workflow = %v", queued["workflow"])
	}
	if workflowState["steeringMode"] != "all" || workflowState["followUpMode"] != "all" {
		t.Fatalf("modes = %v, %v, want all", workflowState["steeringMode"], workflowState["followUpMode"])
	}
	pending, ok := workflowState["pending"].(map[string]any)
	if !ok {
		t.Fatalf("get_state pending = %v", workflowState["pending"])
	}
	steering, ok := pending["steering"].([]any)
	if !ok || len(steering) != 1 || steering[0] != "focus on tests" {
		t.Fatalf("pending steering = %v", pending["steering"])
	}
	followUps, ok := pending["followUp"].([]any)
	if !ok || len(followUps) != 1 || followUps[0] != "then summarize" {
		t.Fatalf("pending followUp = %v", pending["followUp"])
	}

	cleared := dataOf(t, h.request(map[string]any{"id": "11", "type": "clear_queue", "runId": runID}, "clear_queue"))
	steering, ok = cleared["steering"].([]any)
	if !ok || len(steering) != 1 || steering[0] != "focus on tests" {
		t.Fatalf("cleared steering = %v", cleared["steering"])
	}
	followUps, ok = cleared["followUp"].([]any)
	if !ok || len(followUps) != 1 || followUps[0] != "then summarize" {
		t.Fatalf("cleared followUp = %v", cleared["followUp"])
	}
	after := dataOf(t, h.request(map[string]any{"id": "12", "type": "get_state", "runId": runID}, "get_state"))
	workflowState, ok = after["workflow"].(map[string]any)
	if !ok {
		t.Fatalf("get_state workflow = %v", after["workflow"])
	}
	pending, ok = workflowState["pending"].(map[string]any)
	if !ok {
		t.Fatalf("get_state pending = %v", workflowState["pending"])
	}
	if items, ok := pending["steering"].([]any); !ok || len(items) != 0 {
		t.Fatalf("pending steering after clear = %v", pending["steering"])
	}
	if items, ok := pending["followUp"].([]any); !ok || len(items) != 0 {
		t.Fatalf("pending followUp after clear = %v", pending["followUp"])
	}

	closeGate()
	h.send(map[string]any{"id": "13", "type": "shutdown"})
	shutdown := h.wait(5*time.Second, "the shutdown response", response("shutdown"))
	if success, _ := shutdown["success"].(bool); !success {
		t.Fatalf("shutdown = %v", shutdown)
	}
}
