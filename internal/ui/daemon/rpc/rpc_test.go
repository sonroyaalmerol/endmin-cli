package rpc_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/daemon/rpc"
)

func newConfigHarness(t *testing.T) (*harness, *settings.Store) {
	t.Helper()
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open settings: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close settings: %v", err)
		}
	})
	h := newHarnessWithStarter(t, testkit.NewACPHost(), rpc.Options{Settings: store})
	return h, store
}

func entryOf(t *testing.T, frame map[string]any) map[string]any {
	t.Helper()
	return dataOf(t, frame)
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal %v: %v", value, err)
	}
	return string(data)
}

func TestConfigCommands(t *testing.T) {
	h, store := newConfigHarness(t)

	config := h.request(map[string]any{"id": "c0", "type": "get_config"}, "get_config")
	data := entryOf(t, config)
	entries, ok := data["entries"].([]any)
	if !ok || len(entries) == 0 {
		t.Fatalf("get_config entries = %v", data["entries"])
	}

	set := h.request(map[string]any{"id": "c1", "type": "set_config", "key": "log.level", "value": "debug"}, "set_config")
	entry := entryOf(t, set)
	if entry["key"] != "log.level" || entry["value"] != "debug" || entry["source"] != "db" {
		t.Fatalf("set_config data = %v", entry)
	}
	stored, err := store.String("log.level")
	if err != nil || stored != "debug" {
		t.Fatalf("stored log.level = %q, %v", stored, err)
	}

	unset := h.request(map[string]any{"id": "c2", "type": "unset_config", "key": "log.level"}, "unset_config")
	entry = entryOf(t, unset)
	if entry["value"] != "info" || entry["source"] != "default" {
		t.Fatalf("unset_config data = %v", entry)
	}

	warn := h.request(map[string]any{"id": "c3", "type": "set_config", "key": "log.level", "value": "warn"}, "set_config")
	entry = entryOf(t, warn)
	if entry["key"] != "log.level" || entry["value"] != "warn" || entry["source"] != "db" {
		t.Fatalf("set_config log.level data = %v", entry)
	}

	bad := h.request(map[string]any{"id": "c4", "type": "set_config", "key": "log.level", "value": "bogus"}, "set_config")
	if success, _ := bad["success"].(bool); success {
		t.Fatalf("set_config accepted an invalid enum: %v", bad)
	}
	if value, err := store.String("log.level"); err != nil || value != "warn" {
		t.Fatalf("log.level = %q after a rejected write, %v", value, err)
	}

	missing := h.request(map[string]any{"id": "c5", "type": "set_config", "value": "x"}, "set_config")
	if success, _ := missing["success"].(bool); success {
		t.Fatalf("set_config without a key succeeded: %v", missing)
	}

	h.send(map[string]any{"id": "s1", "type": "shutdown"})
	h.wait(5*time.Second, "the shutdown response", response("shutdown"))
}

func TestConfigSecretsAreMasked(t *testing.T) {
	h, store := newConfigHarness(t)
	const secret = "sk-rpc-test-value-9876"

	set := h.request(map[string]any{"id": "k1", "type": "set_secret", "name": "provider/openai", "value": secret}, "set_secret")
	data := entryOf(t, set)
	if data["name"] != "provider/openai" || data["status"] != "…9876" {
		t.Fatalf("set_secret data = %v", data)
	}
	if strings.Contains(mustJSON(t, set), secret) {
		t.Fatalf("set_secret response leaked the value: %v", set)
	}
	if value, ok, err := store.Secret("provider/openai"); err != nil || !ok || value != secret {
		t.Fatalf("stored secret = %q, %v, %v", value, ok, err)
	}

	config := h.request(map[string]any{"id": "k2", "type": "get_config"}, "get_config")
	secrets, ok := entryOf(t, config)["secrets"].(map[string]any)
	if !ok {
		t.Fatalf("get_config secrets = %v", data["secrets"])
	}
	if secrets["provider/openai/default"] != "…9876" {
		t.Fatalf("get_config secrets = %v", secrets)
	}
	if strings.Contains(mustJSON(t, config), secret) {
		t.Fatalf("get_config leaked the value: %v", config)
	}

	bad := h.request(map[string]any{"id": "k3", "type": "set_secret", "name": "OpenAI", "value": secret}, "set_secret")
	if success, _ := bad["success"].(bool); success {
		t.Fatalf("set_secret accepted an invalid name: %v", bad)
	}
	missing := h.request(map[string]any{"id": "k4", "type": "set_secret", "value": secret}, "set_secret")
	if success, _ := missing["success"].(bool); success {
		t.Fatalf("set_secret without a name succeeded: %v", missing)
	}

	del := h.request(map[string]any{"id": "k5", "type": "delete_secret", "name": "provider/openai"}, "delete_secret")
	if success, _ := del["success"].(bool); !success {
		t.Fatalf("delete_secret = %v", del)
	}
	if _, ok, err := store.Secret("provider/openai"); err != nil || ok {
		t.Fatalf("the secret survived delete_secret: %v, %v", ok, err)
	}

	h.send(map[string]any{"id": "s1", "type": "shutdown"})
	h.wait(5*time.Second, "the shutdown response", response("shutdown"))
}

func TestModelConfigCommands(t *testing.T) {
	h, store := newConfigHarness(t)
	const doc = `{"maxTokens":{"zai/glm-5":100}}`

	set := h.request(map[string]any{"id": "m1", "type": "set_model_config", "value": doc}, "set_model_config")
	if got, _ := entryOf(t, set)["doc"].(string); got != doc {
		t.Fatalf("set_model_config doc = %q", got)
	}
	get := h.request(map[string]any{"id": "m2", "type": "get_model_config"}, "get_model_config")
	if got, _ := entryOf(t, get)["doc"].(string); got != doc {
		t.Fatalf("get_model_config doc = %q", got)
	}
	invalid := h.request(map[string]any{"id": "m3", "type": "set_model_config", "value": `{"maxTokens":`}, "set_model_config")
	if success, _ := invalid["success"].(bool); success {
		t.Fatalf("set_model_config accepted invalid json: %v", invalid)
	}
	raw, err := store.ModelConfigDoc()
	if err != nil || strings.TrimSpace(string(raw)) != doc {
		t.Fatalf("stored model config = %q, %v", raw, err)
	}

	h.send(map[string]any{"id": "s1", "type": "shutdown"})
	h.wait(5*time.Second, "the shutdown response", response("shutdown"))
}

func TestConfigUnavailable(t *testing.T) {
	h := newHarness(t, testkit.Script{Delay: 5 * time.Millisecond})
	frame := h.request(map[string]any{"id": "n1", "type": "get_config"}, "get_config")
	if success, _ := frame["success"].(bool); success {
		t.Fatalf("get_config without a store succeeded: %v", frame)
	}
	if text, _ := frame["error"].(string); !strings.Contains(text, rpc.ErrNoSettings.Error()) {
		t.Fatalf("get_config error = %q", frame["error"])
	}
	h.send(map[string]any{"id": "s1", "type": "shutdown"})
	h.wait(5*time.Second, "the shutdown response", response("shutdown"))
}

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
	h.send(map[string]any{"id": "1", "type": "start_run", "message": "Ship the parser rewrite", "workflowType": "coding", "cwd": testkit.GitRepo(t)})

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
		err := rpc.Serve(ctx, inR, outW, c, options)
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
	h.send(map[string]any{"id": "1", "type": "start_run", "message": "Ship the parser rewrite", "workflowType": "coding", "cwd": testkit.GitRepo(t)})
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

func TestStartRunCarriesImages(t *testing.T) {
	starter := testkit.NewACPHost()
	h := newHarnessWithStarter(t, starter)
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 3, 3))); err != nil {
		t.Fatal(err)
	}
	data := base64.StdEncoding.EncodeToString(buf.Bytes())
	bad := h.request(map[string]any{"id": "0", "type": "start_run", "message": "look", "cwd": testkit.GitRepo(t), "workflowType": "ops",
		"images": []map[string]string{{"mediaType": "image/png", "data": "bm90IGFuIGltYWdl"}}}, "start_run")
	if success, _ := bad["success"].(bool); success {
		t.Fatalf("a broken image was taken: %v", bad)
	}
	h.send(map[string]any{"id": "1", "type": "start_run", "message": "what is on screen?", "cwd": testkit.GitRepo(t), "workflowType": "ops",
		"images": []map[string]string{{"mediaType": "image/png", "data": data}}})
	if start := h.wait(10*time.Second, "the start_run response", response("start_run")); start["success"] != true {
		t.Fatalf("start_run = %v", start)
	}
	testkit.WaitFor(t, 10*time.Second, func() bool { return starter.Fake() != nil && len(starter.Fake().Prompts()) > 0 }, "the first prompt")
	blocks := starter.Fake().Prompts()[0].Prompt
	if len(blocks) != 2 || blocks[1].Type != "image" || blocks[1].Data != data {
		t.Fatalf("prompt blocks = %+v", blocks)
	}
}

type taskBackend struct {
	forwardBackend
	tasks chan core.Task
}

func (b taskBackend) StartRun(_ context.Context, task core.Task) (rpc.Run, error) {
	b.tasks <- task
	return b.run, nil
}

func TestStartRunPinsTheModelItNames(t *testing.T) {
	cases := map[string]struct{ named, flag, want string }{
		"named":          {named: "zai/named", want: "zai/named"},
		"named and flag": {named: "zai/named", flag: "zai/flag", want: "zai/named"},
		"flag":           {flag: "zai/flag", want: "zai/flag"},
		"neither":        {},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			backend := taskBackend{forwardBackend{run: &forwardRun{id: "run-1", sub: newForwardStream()}}, make(chan core.Task, 1)}
			in := strings.NewReader(fmt.Sprintf(`{"type":"start_run","message":"go","model":%q}`, tc.named) + "\n")
			if err := rpc.ServeOn(t.Context(), in, io.Discard, backend, rpc.Options{Model: tc.flag}); err != nil {
				t.Fatal(err)
			}
			if task := <-backend.tasks; task.Model != tc.want || task.Pin != tc.want {
				t.Fatalf("model %q, pin %q; want both %q", task.Model, task.Pin, tc.want)
			}
		})
	}
}

type forwardBackend struct {
	run *forwardRun
}

func (b forwardBackend) StartRun(context.Context, core.Task) (rpc.Run, error) {
	return b.run, nil
}

func (b forwardBackend) Run(string) (rpc.Run, error) { return b.run, nil }

func (b forwardBackend) States() []core.State { return nil }

func (b forwardBackend) Models(context.Context) ([]core.Model, error) { return nil, nil }

type forwardRun struct {
	rpc.Run
	id  string
	sub *forwardStream
}

func (r *forwardRun) ID() string { return r.id }

func (r *forwardRun) Subscribe() rpc.Stream { return r.sub }

func (r *forwardRun) Close(context.Context) error { return nil }

type forwardStream struct {
	events chan core.Event
	gone   chan struct{}
	once   sync.Once
}

func newForwardStream() *forwardStream {
	return &forwardStream{events: make(chan core.Event, 1), gone: make(chan struct{})}
}

func (s *forwardStream) Events() <-chan core.Event { return s.events }

func (s *forwardStream) Unsubscribe() { s.once.Do(func() { close(s.gone) }) }

type stopAfterWrite struct {
	mu     sync.Mutex
	writes int
	wrote  chan struct{}
	once   sync.Once
}

func newStopAfterWrite() *stopAfterWrite {
	return &stopAfterWrite{wrote: make(chan struct{})}
}

func (w *stopAfterWrite) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.writes > 0 {
		return 0, errors.New("the output is closed")
	}
	w.writes++
	w.once.Do(func() { close(w.wrote) })
	return len(p), nil
}

func serveForward(t *testing.T) (*forwardStream, *stopAfterWrite, *io.PipeWriter, context.CancelFunc) {
	t.Helper()
	stream := newForwardStream()
	out := newStopAfterWrite()
	inR, inW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- rpc.ServeOn(ctx, inR, out, forwardBackend{run: &forwardRun{id: "run-1", sub: stream}}, rpc.Options{})
	}()
	t.Cleanup(func() {
		cancel()
		_ = inW.Close()
		timer := time.NewTimer(15 * time.Second)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
			t.Error("the rpc server did not stop")
		}
	})
	return stream, out, inW, cancel
}

func waitForwardReady(t *testing.T, inW *io.PipeWriter, out *stopAfterWrite) {
	t.Helper()
	if _, err := fmt.Fprintln(inW, `{"id":"1","type":"start_run","message":"go","cwd":"/tmp"}`); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool {
		select {
		case <-out.wrote:
			return true
		default:
			return false
		}
	}, "the start_run response")
}

func TestForwardUnsubscribesWhenServerContextEnds(t *testing.T) {
	stream, out, inW, cancel := serveForward(t)
	waitForwardReady(t, inW, out)
	cancel()

	testkit.WaitFor(t, 5*time.Second, func() bool {
		select {
		case <-stream.gone:
			return true
		default:
			return false
		}
	}, "forward to unsubscribe when the server context ends")
}

func TestForwardUnsubscribesWhenOutputWriteFails(t *testing.T) {
	stream, out, inW, _ := serveForward(t)
	waitForwardReady(t, inW, out)
	stream.events <- core.Event{RunID: "run-1", Type: "stage_update"}

	testkit.WaitFor(t, 5*time.Second, func() bool {
		select {
		case <-stream.gone:
			return true
		default:
			return false
		}
	}, "forward to unsubscribe when the output write fails")
}

type delayedStartBackend struct {
	forwardBackend
	entered chan struct{}
}

func (b *delayedStartBackend) StartRun(ctx context.Context, _ core.Task) (rpc.Run, error) {
	close(b.entered)
	<-ctx.Done()
	return b.run, nil
}

func TestStartRunAfterServerStopUnsubscribesTheStream(t *testing.T) {
	stream := newForwardStream()
	backend := &delayedStartBackend{forwardBackend: forwardBackend{run: &forwardRun{id: "run-1", sub: stream}}, entered: make(chan struct{})}
	inR, inW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- rpc.ServeOn(context.Background(), inR, io.Discard, backend, rpc.Options{})
	}()
	if _, err := fmt.Fprintln(inW, `{"id":"1","type":"start_run","message":"go","cwd":"/tmp"}`); err != nil {
		t.Fatal(err)
	}
	select {
	case <-backend.entered:
	case <-time.After(30 * time.Second):
		t.Fatal("timed out waiting for the start_run handler")
	}
	if err := inW.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ServeOn returned %v, want nil", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the rpc server did not stop")
	}
	select {
	case <-stream.gone:
	default:
		t.Fatal("the stream is still subscribed after a start_run handled while stopping")
	}
}
