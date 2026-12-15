package core

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const validHandoff = `## Findings
The parser handles the reviewed syntax.
## Evidence
Parser tests and call sites were read.
## Open questions
None.
## Approach
Rewrite the parser incrementally.
## Alternatives
Leave the parser unchanged.
## Risks
Regression in the parser.
## Acceptance criteria
Parser tests pass.
## Steps
Split the parser rewrite into two steps.
## Verification
Run the parser tests.
## Changes
The parser rewrite landed.
## Checks
Parser tests pass.
## Deviations
None.
## Remaining risks
The parser edge cases stay untested.
`

func TestCommandInterception(t *testing.T) {
	f := newFixture(t, nil)
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	if err := f.host.Start("Write a design doc for the parser"); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool { return len(f.fake.Prompts()) > 0 }, "the research prompt")
	for _, prompt := range testkit.PromptTexts(f.fake.Prompts()) {
		if strings.HasPrefix(strings.TrimSpace(prompt), "/workflow") {
			t.Fatalf("command reached the agent as a prompt: %q", prompt)
		}
	}
	first := testkit.PromptTexts(f.fake.Prompts())[0]
	if !strings.Contains(first, "Endmin Research (") {
		t.Fatalf("first prompt = %q, want the research kickoff", first)
	}
	if got := len(f.fake.NewSessions()); got < 2 {
		t.Fatalf("sessions = %d, want a fresh session per stage", got)
	}
	if closed := f.fake.ClosedSessions(); len(closed) == 0 {
		t.Fatal("the previous ACP session was not closed")
	}
	modes := modeIDs(f.fake.ModeCalls())
	if !slices.Contains(modes, ModePlan) {
		t.Fatalf("modes = %v, want plan for the research stage", modes)
	}
	if f.errs.First() != nil {
		t.Fatal(f.errs.First())
	}
}

func TestHostKeepsRunFilesInStore(t *testing.T) {
	f := newFixture(t, nil)
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond, PromptHook: func(_ context.Context, prompt acp.PromptParams) {
		if !strings.Contains(testkit.PromptText(prompt), "Endmin Research (") {
			return
		}
		f.errs.Add(appendReceipt(f.host, "discover"))
		f.errs.Add(handoff(f.host.bridge.path, f.host.bridge.token, "advance"))
	}})
	if err := f.host.Start("Ship the parser rewrite"); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.Prompts()) > 0 }, "the research prompt")
	if err := f.errs.First(); err != nil {
		t.Fatal(err)
	}
	agentDir := f.host.opts.AgentDir
	if _, err := os.Stat(filepath.Join(agentDir, "workflows", "workflow")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("workspace projected to disk: %v", err)
	}
	if _, err := os.Stat(filepath.Join(agentDir, "workflow-store.db")); err != nil {
		t.Fatalf("store database: %v", err)
	}
}

func TestFullRunStageOrder(t *testing.T) {
	var mu sync.Mutex
	var stages []int
	sink := func(event HostEvent) {
		if event.Type != "stage_update" {
			return
		}
		data, ok := event.Data.(map[string]any)
		if !ok {
			return
		}
		stage, ok := data["stage"].(int)
		if !ok {
			return
		}
		mu.Lock()
		stages = append(stages, stage)
		mu.Unlock()
	}
	f := newFixture(t, func(opts *Options) { opts.Events = sink })
	host := f.host
	socket := host.bridge.path
	token := host.bridge.token
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond, PromptHook: func(ctx context.Context, prompt acp.PromptParams) {
		text := testkit.PromptText(prompt)
		switch {
		case strings.Contains(text, "Endmin Research ("):
			f.errs.Add(appendReceipt(host, "discover"))
			f.errs.Add(handoff(socket, token, "advance"))
		case strings.Contains(text, "Endmin Design ("), strings.Contains(text, "Endmin Plan ("):
			f.errs.Add(handoff(socket, token, "advance"))
		case strings.Contains(text, "Endmin Execute ("):
			f.errs.Add(appendReceipt(host, "implement"))
			f.errs.Add(handoff(socket, token, "done"))
		}
	}})
	if err := host.Start("Ship the parser rewrite"); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 20*time.Second, func() bool {
		mu.Lock()
		reached := false
		for _, stage := range stages {
			if stage == endmin.StageExecute {
				reached = true
			}
		}
		mu.Unlock()
		return reached && len(f.fake.NewSessions()) >= 5 && host.IsIdle()
	}, "all four stage sessions")
	if err := f.errs.First(); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	seen := append([]int(nil), stages...)
	mu.Unlock()
	var order []int
	for _, stage := range seen {
		if len(order) == 0 || order[len(order)-1] != stage {
			order = append(order, stage)
		}
	}
	want := []int{endmin.StageResearch, endmin.StageDesign, endmin.StagePlan, endmin.StageExecute}
	if fmt.Sprint(order) != fmt.Sprint(want) {
		t.Fatalf("stage order = %v, want %v", order, want)
	}
	modes := modeIDs(f.fake.ModeCalls())
	wantModes := []string{ModeDefault, ModePlan, ModePlan, ModePlan, ModeDefault}
	if fmt.Sprint(modes) != fmt.Sprint(wantModes) {
		t.Fatalf("modes = %v, want %v", modes, wantModes)
	}
	sent := host.lastSent()
	for _, prompt := range testkit.PromptTexts(f.fake.Prompts()) {
		if !slices.Contains(sent, prompt) {
			t.Fatalf("prompt %q was not produced by the engine", prompt)
		}
	}
}

func TestHandoffEvents(t *testing.T) {
	var mu sync.Mutex
	type record struct {
		kind string
		data any
	}
	var got []record
	sink := func(event HostEvent) {
		switch event.Type {
		case EventOutputRejected, EventOutputAccepted, EventVerdict:
			mu.Lock()
			got = append(got, record{kind: string(event.Type), data: event.Data})
			mu.Unlock()
		}
	}
	f := newFixture(t, func(opts *Options) { opts.Events = sink })
	host := f.host
	socket := host.bridge.path
	token := host.bridge.token
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond, PromptHook: func(_ context.Context, prompt acp.PromptParams) {
		if !strings.Contains(testkit.PromptText(prompt), "Endmin Research (") {
			return
		}
		f.errs.Add(appendReceipt(host, "discover"))
		invalid, err := testkit.CallBridge(context.Background(), socket, token, "workflow_handoff", map[string]any{"markdown": "# Findings", "outcome": "advance"})
		if err != nil {
			f.errs.Add(err)
			return
		}
		if !invalid.IsError {
			f.errs.Add(fmt.Errorf("invalid handoff was accepted: %+v", invalid))
			return
		}
		f.errs.Add(handoff(socket, token, "advance"))
	}})
	if err := host.Start("Ship the parser rewrite"); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 20*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(got) >= 3
	}, "handoff validation events")
	if err := f.errs.First(); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	events := append([]record(nil), got[:3]...)
	mu.Unlock()
	want := []string{string(EventOutputRejected), string(EventOutputAccepted), string(EventVerdict)}
	for i, event := range events {
		if event.kind != want[i] {
			t.Fatalf("event %d = %q, want %q", i, event.kind, want[i])
		}
	}
	rejected, ok := events[0].data.(endmin.OutputRejectedData)
	if !ok || rejected.Stage != "research" || len(rejected.Violations) == 0 {
		t.Fatalf("rejected event = %+v", events[0].data)
	}
	accepted, ok := events[1].data.(endmin.OutputAcceptedData)
	if !ok || accepted.Stage != "research" || accepted.Outcome != "advance" || !strings.HasSuffix(accepted.Path, "research.md") {
		t.Fatalf("accepted event = %+v", events[1].data)
	}
	if accepted.Markdown != strings.TrimSpace(validHandoff) {
		t.Fatalf("accepted markdown = %q, want %q", accepted.Markdown, strings.TrimSpace(validHandoff))
	}
	verdict, ok := events[2].data.(endmin.VerdictData)
	if !ok || verdict.Stage != "research" || verdict.Verdict != "accept" || verdict.Reason != endmin.VerdictReasonUnavailable {
		t.Fatalf("verdict event = %+v", events[2].data)
	}
}

func handoff(socketPath, token, outcome string) error {
	result, err := testkit.CallBridge(context.Background(), socketPath, token, "workflow_handoff", map[string]any{"markdown": validHandoff, "outcome": outcome})
	if err != nil {
		return err
	}
	if result.IsError {
		return fmt.Errorf("workflow_handoff %s: %s", outcome, result.Text)
	}
	return nil
}

func TestAbortCancelsAndDropsQueue(t *testing.T) {
	f := newFixture(t, nil)
	f.fake.SetScript(testkit.Script{Delay: 2 * time.Second})
	if err := f.host.Start("Ship the parser rewrite"); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool { return f.fake.ActivePrompts() == 1 }, "the research prompt")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := f.host.Abort(ctx); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool { return f.host.IsIdle() }, "the aborted turn")
	if got := f.host.LastAssistantStop(); got != endmin.StopReasonAborted {
		t.Fatalf("stop reason = %q, want %q", got, endmin.StopReasonAborted)
	}
	if got := f.host.pending(); got != 0 {
		t.Fatalf("queued messages = %d, want 0", got)
	}
	if got := len(f.fake.NewSessions()); got != 2 {
		t.Fatalf("sessions = %d, want 2 (no stage advance after abort)", got)
	}
}

func TestStagePolicyMatrix(t *testing.T) {
	f := newFixture(t, nil)
	host := f.host
	_, baseActive := endmin.ToolSets(endmin.Describe(endmin.ModelConfig{}))
	t.Cleanup(func() { host.SetActive(baseActive) })
	cwd := host.Cwd()
	cases := []struct {
		name   string
		stage  int
		kind   string
		path   string
		active []string
		want   agent.Verdict
	}{
		{"research read", endmin.StageResearch, acp.ToolKindRead, "main.go", nil, agent.VerdictAllow},
		{"research search", endmin.StageResearch, acp.ToolKindSearch, "", nil, agent.VerdictAllow},
		{"research edit", endmin.StageResearch, acp.ToolKindEdit, "main.go", nil, agent.VerdictReject},
		{"design execute", endmin.StageDesign, acp.ToolKindExecute, "", nil, agent.VerdictReject},
		{"plan delete", endmin.StagePlan, acp.ToolKindDelete, "main.go", nil, agent.VerdictReject},
		{"execute execute", endmin.StageExecute, acp.ToolKindExecute, "", nil, agent.VerdictDefer},
		{"execute edit", endmin.StageExecute, acp.ToolKindEdit, "main.go", nil, agent.VerdictDefer},
		{"execute read", endmin.StageExecute, acp.ToolKindRead, "main.go", nil, agent.VerdictAllow},
		{"outside read", endmin.StageExecute, acp.ToolKindRead, "/etc/passwd", nil, agent.VerdictReject},
		{"outside write", endmin.StageExecute, acp.ToolKindEdit, "/tmp/escape.txt", nil, agent.VerdictReject},
		{"inactive tool", endmin.StageExecute, acp.ToolKindExecute, "", []string{"read"}, agent.VerdictReject},
		{"think", endmin.StageResearch, acp.ToolKindThink, "", []string{}, agent.VerdictAllow},
	}
	inside := baseActive
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host.setEntries(stageEntries(tc.stage))
			if tc.active != nil {
				host.SetActive(tc.active)
			} else {
				host.SetActive(inside)
			}
			call := acp.ToolCallUpdate{ToolCallID: "call-" + tc.name, Kind: tc.kind}
			if tc.path != "" {
				call.Locations = []acp.ToolCallLocation{{Path: tc.path}}
			}
			request := agent.PermissionRequest{
				SessionID: host.SessionID(),
				Request:   acp.PermissionRequest{SessionID: host.SessionID(), ToolCall: call},
			}
			if tc.path != "" && !strings.HasPrefix(tc.path, "/") {
				request.Paths = []string{cwd}
			}
			decision, err := host.policy().Decide(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			if decision.Verdict != tc.want {
				t.Fatalf("verdict = %d (%s), want %d", decision.Verdict, decision.Reason, tc.want)
			}
		})
	}
}

func stageEntries(stage int) []endmin.Entry {
	raw, _ := json.Marshal(endmin.Marker{ID: "run-AbCdEf", Stage: stage})
	return []endmin.Entry{{Type: endmin.MarkerType, Data: raw}}
}

func TestBridgeRejectsInactiveToolAndBadToken(t *testing.T) {
	f := newFixture(t, nil)
	host := f.host
	host.SetActive([]string{"read"})
	result, err := testkit.CallBridge(context.Background(), host.bridge.path, host.bridge.token, "workflow_handoff", map[string]any{"markdown": "x", "outcome": "advance"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatalf("inactive tool result = %+v, want an error", result)
	}
	if !strings.Contains(result.Text, "not active") {
		t.Fatalf("inactive tool text = %q", result.Text)
	}
	network := "unix"
	if runtime.GOOS == "windows" {
		network = "tcp"
	}
	conn, err := net.Dial(network, host.bridge.path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(conn, "wrong-token\n"); err != nil {
		t.Fatal(err)
	}
	_ = writeLine(conn, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	reader := bufio.NewReader(conn)
	if _, err := reader.ReadString('\n'); err == nil {
		t.Fatal("the bridge answered a connection with a bad token")
	}
}

func TestSpawnAfterCloseSkips(t *testing.T) {
	f := newFixture(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := f.host.Close(ctx); err != nil {
		t.Fatal(err)
	}
	ran := make(chan struct{}, 1)
	if f.host.spawn(func() { ran <- struct{}{} }) {
		t.Fatal("spawn after close = true, want false")
	}
	select {
	case <-ran:
		t.Fatal("spawn after close ran the function")
	default:
	}
}

func TestSpawnRacesClose(t *testing.T) {
	f := newFixture(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				f.host.spawn(func() {})
			}
		})
	}
	if err := f.host.Close(ctx); err != nil {
		t.Fatal(err)
	}
	close(stop)
	wg.Wait()
}

func TestHostServesTheVirtualStore(t *testing.T) {
	f := newFixture(t, nil)
	gate := holdResearchPrompt(t, f.fake)
	if err := f.host.Start("Refactor the scheduler to inject a clock."); err != nil {
		t.Fatal(err)
	}
	gate.wait(t)
	defer gate.open()
	marker, ok := endmin.StageMarker(f.host)
	if !ok {
		t.Fatal("no stage marker after the kickoff")
	}
	workspace := filepath.Join(f.host.opts.AgentDir, "workflows", "workflow")
	taskPath := filepath.Join(workspace, "runs", marker.ID, "task.md")
	if !f.host.Contains(taskPath) {
		t.Fatalf("%s is not a virtual path", taskPath)
	}
	data, err := f.host.ReadFile(taskPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "Refactor the scheduler to inject a clock.\n" {
		t.Fatalf("virtual task = %q", data)
	}
	contract, err := f.host.ReadFile(filepath.Join(workspace, "stages", "01_research", "CONTEXT.md"))
	if err != nil || len(contract) == 0 {
		t.Fatalf("virtual contract = %d bytes, %v", len(contract), err)
	}
	other := filepath.Join(workspace, "runs", "run-other1", "task.md")
	if _, err := f.host.ReadFile(other); err == nil {
		t.Fatal("another run's file must not be readable")
	}
	if _, err := os.Stat(workspace); !os.IsNotExist(err) {
		t.Fatalf("the virtual workspace must not exist on disk: %v", err)
	}
}

type channelKeys struct{}

func (channelKeys) APIKey(context.Context, string) (string, error) { return "test-key", nil }

func TestKickoffFilesServeTheSameBytesOnEveryChannel(t *testing.T) {
	f := newFixture(t, nil)
	gate := holdResearchPrompt(t, f.fake)
	if err := f.host.Start("Refactor the scheduler to inject a clock."); err != nil {
		t.Fatal(err)
	}
	session := gate.wait(t)
	defer gate.open()
	marker, ok := endmin.StageMarker(f.host)
	if !ok {
		t.Fatal("no stage marker after the kickoff")
	}
	store, err := workflow.Open(f.host.opts.AgentDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	paths := kickoffFiles(t, store, marker)
	if len(paths) < 2 {
		t.Fatalf("kickoff files = %v, want the contract and the task", paths)
	}
	wants := make([]string, len(paths))
	runFiles := make([]string, 0, len(paths))
	for index, path := range paths {
		data, err := store.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		wants[index] = string(data)
		if strings.HasPrefix(path, store.RunDir(marker.ID)+string(filepath.Separator)) {
			runFiles = append(runFiles, path)
		}
	}
	if len(runFiles) == 0 {
		t.Fatalf("kickoff files = %v, want at least the task", paths)
	}
	sub, err := fs.Sub(store.FS, "runs/"+marker.ID)
	if err != nil {
		t.Fatal(err)
	}
	mounted := mountedReads(t, f.host.Cwd(), llm.WithMount(store.RunDir(marker.ID), sub), runFiles)
	for index, path := range paths {
		want := wants[index]
		bridge, err := testkit.CallBridge(context.Background(), f.host.bridge.path, f.host.bridge.token, "workflow_read", map[string]any{"path": path})
		if err != nil {
			t.Fatal(err)
		}
		if bridge.IsError || bridge.Text != want {
			t.Fatalf("mcp workflow_read(%s) = %q (error %v), want %d bytes", path, bridge.Text, bridge.IsError, len(want))
		}
		var read acp.ReadTextFileResult
		if err := f.fake.Call(context.Background(), acp.MethodReadTextFile, acp.ReadTextFileParams{SessionID: session, Path: path}, &read); err != nil {
			t.Fatalf("acp read(%s): %v", path, err)
		}
		if read.Content != want {
			t.Fatalf("acp read(%s) = %d bytes, want %d bytes", path, len(read.Content), len(want))
		}
		block, _ := f.host.driver.OnToolCall(context.Background(), endmin.ToolCallEvent{ToolName: "read", Input: map[string]any{"path": path}})
		if block == nil || !block.Block || !strings.Contains(block.Reason, "workflow_read") {
			t.Fatalf("native read(%s) = %+v, want a block naming workflow_read", path, block)
		}
	}
	for index, path := range runFiles {
		want := wants[indexOf(paths, path)]
		if !readFileHasContent(mounted[index], want) {
			t.Fatalf("llm mount read(%s) = %q, want the store bytes %q", path, mounted[index], want)
		}
	}
}

func indexOf(paths []string, want string) int {
	for index, path := range paths {
		if path == want {
			return index
		}
	}
	return -1
}

func kickoffFiles(t *testing.T, store workflow.Store, marker spec.Marker) []string {
	t.Helper()
	kickoff, err := store.Kickoff(marker.ID, marker.Stage, nil)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	var out []string
	for field := range strings.FieldsSeq(kickoff) {
		candidate := strings.Trim(strings.TrimPrefix(field, "@"), ".,;:()")
		if !store.FS.Contains(candidate) || seen[candidate] {
			continue
		}
		info, err := store.FS.Stat(candidate)
		if err != nil || info.IsDir() {
			continue
		}
		seen[candidate] = true
		out = append(out, candidate)
	}
	return out
}

func readFileHasContent(text, content string) bool {
	for line := range strings.SplitSeq(content, "\n") {
		if line == "" {
			continue
		}
		if !strings.Contains(text, "\t"+line) {
			return false
		}
	}
	return true
}

func mountedReads(t *testing.T, project string, mount *llm.Mount, paths []string) []string {
	t.Helper()
	requests := make([]map[string]any, 0, len(paths)+1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
			return
		}
		var request map[string]any
		if err := json.Unmarshal(body, &request); err != nil {
			t.Errorf("decode body: %v", err)
		}
		index := len(requests)
		requests = append(requests, request)
		w.Header().Set("Content-Type", "application/json")
		if index < len(paths) {
			args, err := json.Marshal(map[string]string{"path": paths[index]})
			if err != nil {
				t.Errorf("encode read args: %v", err)
				return
			}
			_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[{"id":"c%d","type":"function","function":{"name":%q,"arguments":%q}}]},"finish_reason":"tool_calls"}]}`, index, llm.ReadFileToolName, string(args))
			return
		}
		_, _ = fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[{"id":"submit","type":"function","function":{"name":"submit_output","arguments":"{\"markdown\":\"## Findings\\nthe scheduler is fixed\\n\\n## Paths\\ninternal/cache.go\\n\",\"outcome\":\"advance\"}"}}]},"finish_reason":"tool_calls"}]}`)
	}))
	t.Cleanup(srv.Close)
	loop := &llm.Loop{
		Client: &llm.Client{
			Providers: map[string]spec.Provider{"test": {BaseURL: srv.URL, Tools: spec.BoolPtr(true), JSONSchema: spec.BoolPtr(true)}},
			Keys:      channelKeys{},
		},
		Model:        spec.ModelRef{Provider: "test", ID: "test-model"},
		Stage:        spec.StageDiscover,
		SystemPrompt: "You are a worker.",
		Prompt:       "Read the run files.",
		Workspace:    project,
		Mount:        mount,
		Builtins:     []string{llm.ReadFileToolName},
		Gate:         llm.AllowAll,
		MaxTurns:     len(paths) + 4,
	}
	if _, err := loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(requests) < len(paths)+1 {
		t.Fatalf("llm requests = %d, want %d", len(requests), len(paths)+1)
	}
	var out []string
	messages, _ := requests[len(paths)]["messages"].([]any)
	for _, item := range messages {
		message, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if message["role"] == "tool" {
			content, _ := message["content"].(string)
			out = append(out, content)
		}
	}
	if len(out) != len(paths) {
		t.Fatalf("llm tool results = %d, want %d", len(out), len(paths))
	}
	return out
}

const (
	resumeRun     = "run-AbCdEf"
	resumeSession = "session-resume-1"
)

func waitEvents(t *testing.T, log *eventLog, kind EventType, base int) {
	t.Helper()
	testkit.WaitFor(t, 10*time.Second, func() bool { return log.count(kind) > base }, string(kind))
}

func resumeFixture(t *testing.T, log *eventLog, prepare func(*testkit.ACPHost), mutate func(*Options)) *hostFixture {
	t.Helper()
	fakeHost := testkit.NewACPHost()
	if prepare != nil {
		prepare(fakeHost)
	}
	return newFixtureWith(t, fakeHost, func(opts *Options) {
		if log != nil {
			opts.Events = log.sink
		}
		if mutate != nil {
			mutate(opts)
		}
	})
}

func resumeStore(t *testing.T, f *hostFixture) workflow.Store {
	t.Helper()
	store, err := workflow.Open(f.host.opts.AgentDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func seedResumeRun(t *testing.T, store workflow.Store, state workflow.State) {
	t.Helper()
	if state.Outcome != "" {
		runDir := store.RunDir(resumeRun)
		if err := store.WriteFile(filepath.Join(runDir, "task.md"), []byte("Ship the parser rewrite\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		artifact := store.ArtifactPath(resumeRun, state.Stage)
		if err := store.WriteFile(artifact, []byte(validHandoff), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := store.WriteFile(artifact+".outcome", []byte(string(state.Outcome)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SaveState(resumeRun, state); err != nil {
		t.Fatal(err)
	}
}

func knownResumeHost(fakeHost *testkit.ACPHost) {
	fakeHost.SetScript(testkit.Script{Delay: 5 * time.Millisecond, KnownSessions: []string{resumeSession}})
}

func waitState(t *testing.T, store workflow.Store, check func(workflow.State) bool) workflow.State {
	t.Helper()
	var got workflow.State
	testkit.WaitFor(t, 10*time.Second, func() bool {
		state, err := store.ReadState(resumeRun)
		if err != nil {
			return false
		}
		got = state
		return check(state)
	}, "the workflow state")
	return got
}

func TestResumeSameSessionIdle(t *testing.T) {
	log := &eventLog{}
	f := resumeFixture(t, log, knownResumeHost, func(opts *Options) {
		opts.Resume = &HostResume{SessionID: resumeSession, Entries: stageEntries(endmin.StageResearch)}
	})
	store := resumeStore(t, f)
	seedResumeRun(t, store, workflow.State{SessionID: resumeSession, Stage: endmin.StageResearch, Attempt: 1})
	if got := f.host.SessionID(); got != resumeSession {
		t.Fatalf("session = %q, want %q", got, resumeSession)
	}
	if got := len(f.fake.Resumes()); got != 1 {
		t.Fatalf("resume calls = %d, want 1", got)
	}
	base := log.count(EventUIStatus)
	if err := f.host.Resume(); err != nil {
		t.Fatal(err)
	}
	waitEvents(t, log, EventUIStatus, base)
	if prompts := f.fake.Prompts(); len(prompts) != 0 {
		t.Fatalf("prompts = %v, want none", testkit.PromptTexts(prompts))
	}
	snapshot := f.host.Snapshot()
	if snapshot.SessionID != resumeSession || snapshot.Stage != endmin.StageResearch || !snapshot.Live {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	if len(snapshot.Entries) != 1 || snapshot.Entries[0].Type != endmin.MarkerType {
		t.Fatalf("snapshot entries = %+v", snapshot.Entries)
	}
}

func TestResumeInterruptedSameSession(t *testing.T) {
	f := resumeFixture(t, nil, knownResumeHost, func(opts *Options) {
		opts.Resume = &HostResume{SessionID: resumeSession, Entries: stageEntries(endmin.StageResearch), Interrupted: true}
	})
	store := resumeStore(t, f)
	seedResumeRun(t, store, workflow.State{SessionID: resumeSession, Stage: endmin.StageResearch, Attempt: 1})
	if err := f.host.Resume(); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 10*time.Second, func() bool {
		return slices.Contains(testkit.PromptTexts(f.fake.Prompts()), continuationPrompt)
	}, "the continuation prompt")
	count := 0
	for _, prompt := range testkit.PromptTexts(f.fake.Prompts()) {
		if prompt == continuationPrompt {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("continuation prompts = %d, want 1", count)
	}
	if got := f.host.SessionID(); got != resumeSession {
		t.Fatalf("session = %q, want %q", got, resumeSession)
	}
}

func TestResumeDisabledRestartsStage(t *testing.T) {
	log := &eventLog{}
	f := resumeFixture(t, log, func(fakeHost *testkit.ACPHost) {
		fakeHost.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
		fakeHost.DisableResume()
	}, func(opts *Options) {
		opts.Resume = &HostResume{SessionID: resumeSession, Entries: stageEntries(endmin.StageResearch)}
	})
	if got := f.host.SessionID(); got == resumeSession {
		t.Fatal("the host must not reattach when resume is unavailable")
	}
	store := resumeStore(t, f)
	seedResumeRun(t, store, workflow.State{SessionID: resumeSession, Stage: endmin.StageResearch})
	notices := log.count(EventUINotify)
	if err := f.host.Resume(); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.Prompts()) > 0 }, "the kickoff prompt")
	state := waitState(t, store, func(state workflow.State) bool {
		return state.SessionID == f.host.SessionID() && state.Attempt == 1
	})
	if state.Stage != endmin.StageResearch {
		t.Fatalf("stage = %d, want research", state.Stage)
	}
	prompts := testkit.PromptTexts(f.fake.Prompts())
	if !strings.Contains(prompts[0], "Endmin Research (") {
		t.Fatalf("prompts = %q, want the research kickoff", prompts)
	}
	testkit.WaitFor(t, 10*time.Second, func() bool { return log.count(EventUINotify) > notices }, "the reattach warning")
}

func TestResumeCompletedRun(t *testing.T) {
	log := &eventLog{}
	f := resumeFixture(t, log, knownResumeHost, func(opts *Options) {
		opts.Resume = &HostResume{SessionID: resumeSession, Entries: stageEntries(endmin.StageResearch)}
	})
	store := resumeStore(t, f)
	seedResumeRun(t, store, workflow.State{SessionID: resumeSession, Stage: endmin.StageResearch, Attempt: 1, Completed: true})
	base := log.count(EventUIStatus)
	if err := f.host.Resume(); err != nil {
		t.Fatal(err)
	}
	waitEvents(t, log, EventUIStatus, base)
	if prompts := f.fake.Prompts(); len(prompts) != 0 {
		t.Fatalf("prompts = %v, want none", testkit.PromptTexts(prompts))
	}
	if got := f.host.SessionID(); got != resumeSession {
		t.Fatalf("session = %q, want %q", got, resumeSession)
	}
}

func TestResumeSavedOutcomeAdvances(t *testing.T) {
	f := resumeFixture(t, nil, knownResumeHost, func(opts *Options) {
		opts.Resume = &HostResume{SessionID: resumeSession, Entries: stageEntries(endmin.StageResearch)}
	})
	store := resumeStore(t, f)
	seedResumeRun(t, store, workflow.State{SessionID: resumeSession, Stage: endmin.StageResearch, Attempt: 1, Outcome: workflow.OutcomeAdvance})
	if err := f.host.Resume(); err != nil {
		t.Fatal(err)
	}
	state := waitState(t, store, func(state workflow.State) bool { return state.Stage == endmin.StageDesign })
	if state.Outcome != "" {
		t.Fatalf("outcome after advancing = %q, want empty", state.Outcome)
	}
	testkit.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.Prompts()) > 0 }, "the design kickoff")
	prompts := testkit.PromptTexts(f.fake.Prompts())
	if !strings.Contains(prompts[0], "Endmin Design (") {
		t.Fatalf("prompts = %q, want the design kickoff", prompts)
	}
}

func TestResumeSavedOutcomeRebinds(t *testing.T) {
	f := resumeFixture(t, nil, func(fakeHost *testkit.ACPHost) {
		fakeHost.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
		fakeHost.DisableResume()
	}, func(opts *Options) {
		opts.Resume = &HostResume{SessionID: resumeSession, Entries: stageEntries(endmin.StageResearch)}
	})
	if got := f.host.SessionID(); got == resumeSession {
		t.Fatal("the host must not reattach when resume is unavailable")
	}
	store := resumeStore(t, f)
	seedResumeRun(t, store, workflow.State{SessionID: resumeSession, Stage: endmin.StageResearch, Attempt: 1, Outcome: workflow.OutcomeAdvance})
	if err := f.host.Resume(); err != nil {
		t.Fatal(err)
	}
	state := waitState(t, store, func(state workflow.State) bool { return state.Stage == endmin.StageDesign })
	if state.SessionID != f.host.SessionID() {
		t.Fatalf("state session = %q, want %q", state.SessionID, f.host.SessionID())
	}
}

func newTestQueue() *runQueue {
	return &runQueue{wake: make(chan struct{}, 1)}
}

func drainQueue(q *runQueue) []string {
	var got []string
	for {
		item, ok := q.next()
		if !ok {
			return got
		}
		got = append(got, item.text)
	}
}

func TestQueuePushFIFOForSteers(t *testing.T) {
	q := newTestQueue()
	q.push(queueItem{text: "steer-1", steer: true, user: true})
	q.push(queueItem{text: "steer-2", steer: true, user: true})
	q.push(queueItem{text: "steer-3", steer: true, user: true})
	got := drainQueue(q)
	want := []string{"steer-1", "steer-2", "steer-3"}
	if !slices.Equal(got, want) {
		t.Fatalf("popped = %q, want %q", got, want)
	}
}

func TestQueuePushClassPriority(t *testing.T) {
	q := newTestQueue()
	q.push(queueItem{text: "follow-1", user: true, followUp: true})
	q.push(queueItem{text: "steer-1", steer: true, user: true})
	q.push(queueItem{text: "governance", governance: true})
	q.push(queueItem{text: "engine-steer", steer: true})
	q.push(queueItem{text: "follow-2", user: true, followUp: true})
	q.push(queueItem{text: "steer-2", steer: true, user: true})
	got := drainQueue(q)
	want := []string{"governance", "steer-1", "engine-steer", "steer-2", "follow-1", "follow-2"}
	if !slices.Equal(got, want) {
		t.Fatalf("popped = %q, want %q", got, want)
	}
}

func TestParseDeliveryMode(t *testing.T) {
	mode, err := ParseDeliveryMode("")
	if err != nil || mode != DeliveryOneAtATime {
		t.Fatalf("empty mode = %q, %v", mode, err)
	}
	mode, err = ParseDeliveryMode("all")
	if err != nil || mode != DeliveryAll {
		t.Fatalf("all mode = %q, %v", mode, err)
	}
	if _, err := ParseDeliveryMode("bogus"); !errors.Is(err, ErrDeliveryMode) {
		t.Fatalf("bogus mode error = %v, want ErrDeliveryMode", err)
	}
}

func TestQueueNextMergesInAllMode(t *testing.T) {
	q := newTestQueue()
	q.setModes(DeliveryAll, DeliveryAll)
	q.push(queueItem{text: "first", user: true, followUp: true})
	q.push(queueItem{text: "second", user: true, followUp: true})
	q.push(queueItem{text: "third", user: true, followUp: true})
	item, ok := q.next()
	if !ok || item.text != "first\n\nsecond\n\nthird" {
		t.Fatalf("merged item = %q, %v", item.text, ok)
	}
	if _, ok := q.next(); ok {
		t.Fatal("all-mode merge left extra items behind")
	}
}

func TestQueueNextOneAtATime(t *testing.T) {
	q := newTestQueue()
	q.push(queueItem{text: "first", user: true, followUp: true})
	q.push(queueItem{text: "second", user: true, followUp: true})
	first, ok := q.next()
	if !ok || first.text != "first" {
		t.Fatalf("first item = %q, %v", first.text, ok)
	}
	second, ok := q.next()
	if !ok || second.text != "second" {
		t.Fatalf("second item = %q, %v", second.text, ok)
	}
}

func TestQueueNextDoesNotMergeCommands(t *testing.T) {
	q := newTestQueue()
	q.setModes(DeliveryAll, DeliveryAll)
	q.push(queueItem{text: "first", user: true, followUp: true})
	q.push(queueItem{text: "/workflow-next", user: true, followUp: true})
	item, ok := q.next()
	if !ok || item.text != "first" {
		t.Fatalf("first item = %q, %v", item.text, ok)
	}
	next, ok := q.next()
	if !ok || next.text != "/workflow-next" {
		t.Fatalf("command item = %q, %v", next.text, ok)
	}
}

func TestQueueClearUserKeepsGovernanceAndCommands(t *testing.T) {
	q := newTestQueue()
	q.push(queueItem{text: "steer", steer: true, user: true})
	q.push(queueItem{text: "governance", governance: true})
	q.push(queueItem{command: endmin.CmdWorkflowNext})
	q.push(queueItem{text: "follow", user: true, followUp: true})
	cleared := q.clearUser()
	if !slices.Equal(cleared.Steering, []string{"steer"}) || !slices.Equal(cleared.FollowUp, []string{"follow"}) {
		t.Fatalf("cleared queue = %+v", cleared)
	}
	if q.pending() != 2 {
		t.Fatalf("pending = %d, want 2", q.pending())
	}
	governance, ok := q.next()
	if !ok || !governance.governance {
		t.Fatalf("first remaining = %+v, %v", governance, ok)
	}
	command, ok := q.next()
	if !ok || command.command != endmin.CmdWorkflowNext {
		t.Fatalf("second remaining = %+v, %v", command, ok)
	}
	if _, ok := q.next(); ok {
		t.Fatal("clearUser dropped non-user items unexpectedly")
	}
	data, err := json.Marshal(cleared)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"steering":["steer"],"followUp":["follow"]}` {
		t.Fatalf("cleared json = %s", data)
	}
	empty := q.clearUser()
	data, err = json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"steering":[],"followUp":[]}` {
		t.Fatalf("empty cleared json = %s", data)
	}
}

func TestQueueAbortRestoresClaimedItem(t *testing.T) {
	q := newTestQueue()
	q.push(queueItem{text: "claimed follow", user: true, followUp: true})
	item, ok := q.next()
	if !ok || item.text != "claimed follow" {
		t.Fatalf("claimed item = %q, %v", item.text, ok)
	}
	session, prompting, removed := q.abort()
	if session != nil || prompting {
		t.Fatalf("abort state = %v, %v", session, prompting)
	}
	if len(removed) != 1 || removed[0].text != "claimed follow" {
		t.Fatalf("removed = %+v", removed)
	}
	if !q.takeAborted() {
		t.Fatal("abort after claim did not set the aborted flag")
	}
	cleared := q.clearUser()
	if len(cleared.Steering) != 0 || len(cleared.FollowUp) != 0 {
		t.Fatalf("queue after abort = %+v, want empty", cleared)
	}
}

func TestQueueReleaseClearsStaleClaimAndAbort(t *testing.T) {
	q := newTestQueue()
	q.push(queueItem{text: "claimed follow", user: true, followUp: true})
	if _, ok := q.next(); !ok {
		t.Fatal("next did not pop the queued item")
	}
	q.abort()
	if !q.takeAborted() {
		t.Fatal("abort did not set the aborted flag")
	}
	q.release()
	q.push(queueItem{text: "next prompt", user: true})
	if _, ok := q.next(); !ok {
		t.Fatal("next did not pop the next prompt")
	}
	if q.takeAborted() {
		t.Fatal("release left the aborted flag set")
	}
	q.release()
	if _, prompting, removed := q.abort(); prompting || len(removed) != 0 {
		t.Fatalf("abort after release = %v, %+v", prompting, removed)
	}
}

func stopDriver(t *testing.T, host *Host) {
	t.Helper()
	host.driverCancel()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-host.driverDone:
	case <-timer.C:
		t.Fatal("driver did not stop")
	}
}

func TestHostAbortRestoresClaimedAndSkipsPrompt(t *testing.T) {
	var log eventLog
	f := newFixture(t, func(opts *Options) { opts.Events = log.sink })
	host := f.host
	stopDriver(t, host)
	host.queue.mu.Lock()
	host.queue.items = append(host.queue.items, queueItem{text: "queued follow", user: true, followUp: true})
	host.queue.mu.Unlock()
	claimed, ok := host.queue.next()
	if !ok || claimed.text != "queued follow" {
		t.Fatalf("claimed = %+v, %v", claimed, ok)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := host.Abort(ctx); err != nil {
		t.Fatal(err)
	}
	restored, ok := log.first(EventQueueRestored)
	if !ok {
		t.Fatal("abort did not emit queue_restored")
	}
	queue, ok := restored.Data.(Queue)
	if !ok || !slices.Equal(queue.FollowUp, []string{"queued follow"}) {
		t.Fatalf("restored data = %+v", restored.Data)
	}
	if log.count(EventQueueUpdate) == 0 {
		t.Fatal("abort did not emit queue_update")
	}
	before := len(f.fake.Prompts())
	if err := host.turn(ctx, claimed.text); err != nil {
		t.Fatal(err)
	}
	if got := len(f.fake.Prompts()); got != before {
		t.Fatalf("prompts = %d, want %d", got, before)
	}
}

func TestHostAbortIdleAfterCommandReleaseDoesNotSkipPrompt(t *testing.T) {
	var log eventLog
	f := newFixture(t, func(opts *Options) { opts.Events = log.sink })
	host := f.host
	host.sendInput("/workflow-next", endmin.SendOpts{}, true)
	testkit.WaitFor(t, 5*time.Second, func() bool {
		host.queue.mu.Lock()
		defer host.queue.mu.Unlock()
		return len(host.queue.items) == 0 && host.queue.claimed == nil && !host.queue.prompting
	}, "the command run to settle")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := host.Abort(ctx); err != nil {
		t.Fatal(err)
	}
	if log.count(EventQueueRestored) != 0 {
		t.Fatal("idle abort restored an already finished command")
	}
	before := len(f.fake.Prompts())
	host.sendInput("hello", endmin.SendOpts{}, true)
	testkit.WaitFor(t, 5*time.Second, func() bool {
		return len(f.fake.Prompts()) > before
	}, "the prompt after an idle abort")
}

func TestHostTakeSteeringRequiresActiveSession(t *testing.T) {
	var log eventLog
	f := newFixture(t, func(opts *Options) { opts.Events = log.sink })
	host := f.host
	stopDriver(t, host)
	host.queue.mu.Lock()
	host.queue.items = append(host.queue.items, queueItem{text: "steer", steer: true, user: true})
	host.queue.mu.Unlock()
	if got := host.takeSteering("other"); len(got) != 0 {
		t.Fatalf("takeSteering not prompting = %q", got)
	}
	session, err := host.sess.currentSession()
	if err != nil {
		t.Fatal(err)
	}
	host.queue.beginPrompt(session)
	defer host.queue.endPrompt()
	if got := host.takeSteering("other"); len(got) != 0 {
		t.Fatalf("takeSteering wrong session = %q", got)
	}
	got := host.takeSteering(session.ID())
	if !slices.Equal(got, []string{"steer"}) {
		t.Fatalf("takeSteering = %q, want [steer]", got)
	}
	if log.count(EventUserMessage) == 0 {
		t.Fatal("takeSteering did not emit user_message")
	}
	if log.count(EventQueueUpdate) == 0 {
		t.Fatal("takeSteering did not emit queue_update")
	}
	if mid := host.queue.midTurnTexts(); !slices.Equal(mid, []string{"steer"}) {
		t.Fatalf("midTurnTexts = %q", mid)
	}
}

func TestHostQueueStateAndClear(t *testing.T) {
	var log eventLog
	f := newFixture(t, func(opts *Options) {
		opts.Events = log.sink
		opts.SteeringMode = string(DeliveryAll)
	})
	host := f.host
	stopDriver(t, host)
	state := host.State()
	if state.SteeringMode != string(DeliveryAll) || state.FollowUpMode != string(DeliveryOneAtATime) {
		t.Fatalf("state modes = %q, %q", state.SteeringMode, state.FollowUpMode)
	}
	if err := host.SetSteeringMode("bogus"); !errors.Is(err, ErrDeliveryMode) {
		t.Fatalf("bogus steering mode error = %v", err)
	}
	if err := host.SetFollowUpMode(string(DeliveryAll)); err != nil {
		t.Fatal(err)
	}
	host.queue.mu.Lock()
	host.queue.items = append(host.queue.items,
		queueItem{text: "steer", steer: true, user: true},
		queueItem{text: "follow", user: true, followUp: true},
	)
	host.queue.mu.Unlock()
	queue := host.Queue()
	if !slices.Equal(queue.Steering, []string{"steer"}) || !slices.Equal(queue.FollowUp, []string{"follow"}) {
		t.Fatalf("queue = %+v", queue)
	}
	cleared := host.ClearQueue()
	if !slices.Equal(cleared.Steering, []string{"steer"}) || !slices.Equal(cleared.FollowUp, []string{"follow"}) {
		t.Fatalf("cleared = %+v", cleared)
	}
	if log.count(EventQueueUpdate) == 0 {
		t.Fatal("clear did not emit queue_update")
	}
	state = host.State()
	if len(state.Pending.Steering) != 0 || len(state.Pending.FollowUp) != 0 {
		t.Fatalf("pending after clear = %+v", state.Pending)
	}
}

func TestNewRejectsInvalidDeliveryMode(t *testing.T) {
	fakeHost := testkit.NewACPHost()
	rt, err := agent.New(t.Context(), agent.Options{Starter: fakeHost.Starter(), FileSystem: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := rt.Close(closeCtx); err != nil {
			t.Error(err)
		}
	})
	_, err = NewHost(t.Context(), rt, Options{AgentDir: t.TempDir(), Cwd: testkit.GitRepo(t), SteeringMode: "bogus"})
	if !errors.Is(err, ErrDeliveryMode) {
		t.Fatalf("New error = %v, want ErrDeliveryMode", err)
	}
}

func TestCommands(t *testing.T) {
	got := Commands()
	if len(got) == 0 {
		t.Fatal("Commands() returned no commands")
	}
	if !slices.IsSorted(got) {
		t.Fatalf("Commands() is not sorted: %v", got)
	}
	if !slices.Contains(got, endmin.CmdWorkflow) {
		t.Fatalf("Commands() does not contain %q: %v", endmin.CmdWorkflow, got)
	}
	for _, name := range got {
		if !commandNames[name] {
			t.Fatalf("Commands() returned an unknown command %q", name)
		}
	}
	if len(got) != len(commandNames) {
		t.Fatalf("Commands() returned %d names, want %d", len(got), len(commandNames))
	}
}

func decideBare(t *testing.T, host *Host, call acp.ToolCallUpdate) agent.Decision {
	t.Helper()
	decision, err := host.policy().Decide(context.Background(), agent.PermissionRequest{
		SessionID: host.SessionID(),
		Request:   acp.PermissionRequest{SessionID: host.SessionID(), ToolCall: call},
	})
	if err != nil {
		t.Fatal(err)
	}
	return decision
}

func TestInactiveToolGuidanceNamesOnlyActiveTools(t *testing.T) {
	f := newFixture(t, nil)
	f.host.setEntries(stageEntries(endmin.StageResearch))
	f.host.SetActive([]string{llm.ReadToolName, "workflow_handoff"})
	result, err := callBridgeTool(t, f.host, endmin.ToolWorkflowKnowledgeSearch, map[string]any{"query": "scheduler", "path": "knowledge/index.md"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatalf("inactive knowledge search = %+v, want an error", result)
	}
	text := result.Text
	if !strings.Contains(text, ErrInactiveTool.Error()) {
		t.Fatalf("inactive text %q lacks the sentinel", text)
	}
	if !strings.Contains(text, ". In Research use: ") || !strings.Contains(text, ". Next: ") {
		t.Fatalf("inactive text %q lacks the stage guidance", text)
	}
	if !strings.Contains(text, "read, workflow_handoff") {
		t.Fatalf("inactive text %q does not list the active tools", text)
	}
	if strings.Contains(text, "discover_worker") {
		t.Fatalf("inactive text %q names an inactive tool", text)
	}
}

func TestPolicyGuidanceForInactiveWorkspaceTool(t *testing.T) {
	f := newFixture(t, nil)
	f.host.setEntries(stageEntries(endmin.StageExecute))
	f.host.SetActive([]string{llm.ReadToolName})
	decision := decideBare(t, f.host, acp.ToolCallUpdate{
		ToolCallID: "call-guide-edit",
		Name:       llm.EditFileToolName,
		RawInput:   []byte(`{"path":"main.go","old":"a","new":"b"}`),
	})
	if decision.Verdict != agent.VerdictReject {
		t.Fatalf("inactive edit_file = %d (%s), want reject", decision.Verdict, decision.Reason)
	}
	if !strings.Contains(decision.Reason, ErrInactiveTool.Error()) || !strings.Contains(decision.Reason, ". In Execute use: read. ") {
		t.Fatalf("inactive edit_file reason = %q", decision.Reason)
	}
	if !strings.Contains(decision.Reason, "Next: "+workflow.NextExecuteWrites) {
		t.Fatalf("inactive edit_file reason = %q", decision.Reason)
	}
}

func TestResearchReadsOutsideTheWorkspace(t *testing.T) {
	outside := t.TempDir()
	notes := filepath.Join(outside, "notes.md")
	if err := os.WriteFile(notes, []byte("outside notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(outside, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(outside, ".ssh", "id_rsa")
	if err := os.WriteFile(secret, []byte("key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, nil)
	f.host.setEntries(stageEntries(endmin.StageResearch))

	decision := decideBare(t, f.host, acp.ToolCallUpdate{
		ToolCallID: "call-outside-notes",
		Name:       llm.ReadFileToolName,
		RawInput:   []byte(`{"path":` + quote(notes) + `,"offset":1,"limit":5}`),
	})
	if decision.Verdict != agent.VerdictAllow {
		t.Fatalf("research read of an outside file = %d (%s), want allow", decision.Verdict, decision.Reason)
	}
	hidden := decideBare(t, f.host, acp.ToolCallUpdate{
		ToolCallID: "call-outside-secret",
		Name:       llm.ReadFileToolName,
		RawInput:   []byte(`{"path":` + quote(secret) + `,"offset":1,"limit":5}`),
	})
	if hidden.Verdict != agent.VerdictReject || !strings.Contains(hidden.Reason, agent.ErrPathDenied.Error()) {
		t.Fatalf("research read of a hidden path = %d (%s), want a path denial", hidden.Verdict, hidden.Reason)
	}

	result, err := callBridgeTool(t, f.host, llm.ReadFileToolName, map[string]any{"path": notes})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || !strings.Contains(result.Text, "outside notes") {
		t.Fatalf("read_file(outside) = %+v", result)
	}
	denied, err := callBridgeTool(t, f.host, llm.ReadFileToolName, map[string]any{"path": secret})
	if err != nil {
		t.Fatal(err)
	}
	if !denied.IsError || !strings.Contains(denied.Text, llm.ErrPathEscape.Error()) {
		t.Fatalf("read_file(hidden) = %+v, want a path escape", denied)
	}

	f.host.setEntries(stageEntries(endmin.StageDesign))
	design := decideBare(t, f.host, acp.ToolCallUpdate{
		ToolCallID: "call-design-notes",
		Name:       llm.ReadFileToolName,
		RawInput:   []byte(`{"path":` + quote(notes) + `,"offset":1,"limit":5}`),
	})
	if design.Verdict != agent.VerdictReject {
		t.Fatalf("design read of an outside file = %d (%s), want reject", design.Verdict, design.Reason)
	}
}

func TestBridgeToolsDropKnowledgeSearchWithoutAMap(t *testing.T) {
	f := newFixture(t, nil)
	f.host.setEntries(stageEntries(endmin.StageResearch))
	names := func() []string {
		out := make([]string, 0, 32)
		for _, tool := range (&bridgeHandler{host: f.host}).Tools() {
			out = append(out, tool.Name)
		}
		return out
	}
	if slices.Contains(names(), endmin.ToolWorkflowKnowledgeSearch) {
		t.Fatalf("tools/list advertises knowledge search without a map: %v", names())
	}
	store, err := workflow.Open(f.host.opts.AgentDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.WriteFile(filepath.Join(store.RunDir("run-AbCdEf"), "knowledge", "index.md"), []byte("map\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(names(), endmin.ToolWorkflowKnowledgeSearch) {
		t.Fatalf("tools/list hides knowledge search despite a map: %v", names())
	}
}

func quote(value string) string {
	return `"` + strings.ReplaceAll(value, `\`, `\\`) + `"`
}

func TestInactiveToolGuidanceNamesDiscoverWorkerWhenActive(t *testing.T) {
	f := newFixture(t, nil)
	f.host.setEntries(stageEntries(endmin.StageResearch))
	f.host.SetActive([]string{llm.ReadToolName, workflow.ToolDiscoverWorker})
	result, err := callBridgeTool(t, f.host, endmin.ToolWorkflowKnowledgeSearch, map[string]any{"query": "scheduler", "path": "knowledge/index.md"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatalf("inactive knowledge search = %+v, want an error", result)
	}
	if !strings.Contains(result.Text, ". In Research use: discover_worker, read. ") {
		t.Fatalf("inactive text %q does not list discover_worker", result.Text)
	}
	if !strings.Contains(result.Text, "Next: "+workflow.NextDiscover) {
		t.Fatalf("inactive text %q lacks the discover next step", result.Text)
	}
}

func TestResearchOutsideRecursiveToolsRefused(t *testing.T) {
	outside := t.TempDir()
	notes := filepath.Join(outside, "notes.txt")
	if err := os.WriteFile(notes, []byte("needle\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, nil)
	f.host.setEntries(stageEntries(endmin.StageResearch))
	f.host.SetActive([]string{llm.ReadToolName, llm.ListToolName, llm.GlobFilesToolName, llm.GrepSearchToolName, workflow.ToolDiscoverWorker})
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{llm.GrepSearchToolName, map[string]any{"pattern": "needle", "path": outside}},
		{llm.GlobFilesToolName, map[string]any{"pattern": "*", "path": outside}},
	} {
		result, err := callBridgeTool(t, f.host, tc.tool, tc.args)
		if err != nil {
			t.Fatalf("%s: %v", tc.tool, err)
		}
		if !result.IsError || !strings.Contains(result.Text, llm.ErrPathEscape.Error()) {
			t.Fatalf("%s outside = %+v, want a path escape", tc.tool, result)
		}
		if !strings.Contains(result.Text, "Next: ") {
			t.Fatalf("%s outside refusal %q lacks guidance", tc.tool, result.Text)
		}
	}
	read, err := callBridgeTool(t, f.host, llm.ReadFileToolName, map[string]any{"path": notes, "offset": 1, "limit": 5})
	if err != nil {
		t.Fatal(err)
	}
	if read.IsError || !strings.Contains(read.Text, "needle") {
		t.Fatalf("read_file(outside) = %+v", read)
	}
	list, err := callBridgeTool(t, f.host, llm.ListToolName, map[string]any{"path": outside})
	if err != nil {
		t.Fatal(err)
	}
	if list.IsError || !strings.Contains(list.Text, "notes.txt") {
		t.Fatalf("ls(outside) = %+v", list)
	}
}

func TestResearchOutsidePseudoFilesRefused(t *testing.T) {
	if _, err := os.Stat("/proc/self/environ"); err != nil {
		t.Skip("the pseudo filesystem is unavailable")
	}
	f := newFixture(t, nil)
	f.host.setEntries(stageEntries(endmin.StageResearch))
	result, err := callBridgeTool(t, f.host, llm.ReadFileToolName, map[string]any{"path": "/proc/self/environ", "offset": 1, "limit": 5})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || !strings.Contains(result.Text, llm.ErrPathEscape.Error()) {
		t.Fatalf("read_file(/proc/self/environ) = %+v, want a path escape", result)
	}
	decision := decideBare(t, f.host, acp.ToolCallUpdate{
		ToolCallID: "call-pseudo",
		Name:       llm.ReadFileToolName,
		RawInput:   []byte(`{"path":"/proc/self/environ"}`),
	})
	if decision.Verdict == agent.VerdictAllow {
		t.Fatalf("policy allowed /proc/self/environ")
	}
}

func TestObserveUsageFeedsFastExecuteTokens(t *testing.T) {
	f := newFixture(t, nil)
	host := f.host
	marker := endmin.Marker{ID: "run-AbCdEf", Stage: endmin.StageExecute}
	raw, err := json.Marshal(marker)
	if err != nil {
		t.Fatal(err)
	}
	host.setEntries([]endmin.Entry{{Type: endmin.MarkerType, Data: raw}})
	store, err := workflow.Open(host.opts.AgentDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.SaveState(marker.ID, workflow.State{SessionID: host.SessionID(), Stage: endmin.StageExecute, Fast: true}); err != nil {
		t.Fatal(err)
	}
	host.observe(agent.Event{Type: agent.EventUsage, SessionID: host.SessionID(), Data: acp.UsageUpdate{Size: 128000, Meta: &acp.UsageMeta{PromptTokens: 7, CompletionTokens: 5}}})
	st, err := store.ReadState(marker.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st.FastTokens != 12 || st.FastContext != 7 {
		t.Fatalf("fast tokens = %d, context = %d, want 12 and 7", st.FastTokens, st.FastContext)
	}
	host.queue.beginPrompt(nil)
	defer host.queue.endPrompt()
	host.observe(agent.Event{Type: agent.EventUsage, SessionID: host.SessionID(), Data: acp.UsageUpdate{Size: 40000, Meta: &acp.UsageMeta{PromptTokens: 32000}}})
	st, err = store.ReadState(marker.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !st.FastTripped || st.FastReason != "context reached 32000 tokens, the 32000-token red limit" {
		t.Fatalf("state at 80%% of a 40000-token window = %+v, want a red trip", st)
	}
	host.observe(agent.Event{Type: agent.EventUsage, SessionID: host.SessionID(), Data: acp.UsageUpdate{}})
	host.observe(agent.Event{Type: agent.EventUsage, SessionID: "other", Data: acp.UsageUpdate{Meta: &acp.UsageMeta{PromptTokens: 100}}})
	st, err = store.ReadState(marker.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st.FastTokens != 32012 {
		t.Fatalf("fast tokens = %d, want usage without meta or from another session ignored", st.FastTokens)
	}
}

func TestTurnReplacesFailedSession(t *testing.T) {
	f := newFixture(t, nil)
	f.fake.SetScript(testkit.Script{IgnoreCancel: true, Delay: 2 * time.Second})
	if err := f.host.Start("Ship the parser rewrite"); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool { return f.fake.ActivePrompts() == 1 }, "the research prompt")
	abortCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := f.host.Abort(abortCtx); !errors.Is(err, agent.ErrCancelTimeout) {
		t.Fatalf("abort error = %v", err)
	}
	failed, err := f.host.sess.currentSession()
	if err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 3*time.Second, func() bool { return failed.State() == agent.StateFailed }, "the failed session")
	testkit.WaitFor(t, 5*time.Second, func() bool { return f.host.IsIdle() }, "the aborted turn")
	before := len(f.fake.NewSessions())
	f.fake.SetScript(testkit.Script{})
	if err := f.host.turn(context.Background(), "continue the work"); err != nil {
		t.Fatalf("turn: %v", err)
	}
	if got := len(f.fake.NewSessions()); got <= before {
		t.Fatalf("sessions = %d, want a replacement after %d", got, before)
	}
	if !slices.Contains(testkit.PromptTexts(f.fake.Prompts()), "continue the work") {
		t.Fatalf("prompts = %v", testkit.PromptTexts(f.fake.Prompts()))
	}
	current, err := f.host.sess.currentSession()
	if err != nil {
		t.Fatal(err)
	}
	if current.ID() == failed.ID() {
		t.Fatal("host kept prompting the failed session")
	}
	marker, ok := workflow.StageMarker(f.host)
	if !ok {
		t.Fatal("no stage marker")
	}
	store, err := workflow.Open(f.host.opts.AgentDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.AssertActive(marker, current.ID()); err != nil {
		t.Fatalf("stage not rebound to the replacement session: %v", err)
	}
}

// testSecrets answers every API key lookup, so an api provider is runnable
// without touching the machine.
type testSecrets struct{}

func (testSecrets) Secret(string) (string, bool, error) { return "test-key", true, nil }

// uniformConfig declares one provider per kind so the registry has an api, an
// antigravity and an acp backend to answer for.
func uniformConfig() spec.ModelConfig {
	return spec.ModelConfig{
		Providers: map[string]spec.Provider{
			"api-prov": {
				Kind:    spec.ProviderKindAPI,
				BaseURL: "https://api.example.test/v1",
				Models:  []string{"api-model"},
			},
			"claude-acp": {
				Kind:    spec.ProviderKindACP,
				Command: "claude-acp",
				Models:  []string{"sonnet"},
			},
		},
	}
}

// TestPreflightPrimaryUniformAcrossBackends checks that preflight treats api,
// antigravity and acp models identically: one runnable model anywhere in the
// primary pool is enough, and a pool with none reports *ErrPrimaryModel.
func TestPreflightPrimaryUniformAcrossBackends(t *testing.T) {
	cfg := uniformConfig()
	cfg.Roles = map[spec.Role][]string{
		spec.Primary: {"api-prov/api-model", "antigravity/gemini-4-neon-high", "claude-acp/sonnet"},
	}
	registry := agent.NewBackendRegistry(agent.BackendDeps{
		Config:  cfg,
		Secrets: testSecrets{},
		LookPath: func(string) (string, error) {
			return "/bin/agent", nil
		},
	})
	runnable := registry.Runnable(t.Context())

	if err := preflightPrimaryWithRegistry(t.Context(), cfg, "", runnable); err != nil {
		t.Fatalf("preflight across api, antigravity and acp models: %v", err)
	}

	// A primary pool whose only model resolves to an unknown provider has
	// nothing runnable.
	broken := cfg
	broken.Roles = map[spec.Role][]string{spec.Primary: {"nobody/no-such-model"}}
	err := preflightPrimaryWithRegistry(t.Context(), broken, "", runnable)
	var primaryErr *ErrPrimaryModel
	if !errors.As(err, &primaryErr) {
		t.Fatalf("preflight with no runnable model: got %v, want *ErrPrimaryModel", err)
	}
	if len(primaryErr.Attempts) != 1 || primaryErr.Attempts[0].Model != "nobody/no-such-model" {
		t.Fatalf("attempts: %+v", primaryErr.Attempts)
	}
	if !strings.Contains(err.Error(), "Primary model: no runnable model") {
		t.Fatalf("error = %q", err.Error())
	}

	// An empty pool is a preflight failure too, reported without attempts.
	failed := preflightPrimaryWithRegistry(t.Context(), uniformConfig(), "", runnable)
	var emptyErr *ErrPrimaryModel
	if !errors.As(failed, &emptyErr) || len(emptyErr.Attempts) != 0 {
		t.Fatalf("empty pool: got %v, want *ErrPrimaryModel without attempts", failed)
	}
}

// TestWithProviderRegistersACPBackend checks that a provider registered for one
// Core only is an ordinary model: it resolves, it is listed, and WithoutACP
// refuses it.
func TestWithProviderRegistersACPBackend(t *testing.T) {
	acpProvider := spec.Provider{
		Kind:    spec.ProviderKindACP,
		Command: "claude-acp",
		Models:  []string{"sonnet"},
	}
	core, err := New(
		WithAgentDir(t.TempDir()),
		WithProvider("claude-acp", acpProvider),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = core.Close(t.Context()) }()

	b, ref, err := core.Registry(spec.ModelConfig{}).Resolve("claude-acp/sonnet")
	if err != nil {
		t.Fatalf("resolve claude-acp/sonnet: %v", err)
	}
	if b.Kind() != agent.KindACP || b.Name() != "claude-acp" {
		t.Fatalf("backend: got %s/%s, want acp/claude-acp", b.Name(), b.Kind())
	}
	if ref.Provider != "claude-acp" || ref.ID != "sonnet" {
		t.Fatalf("ref: got %+v, want claude-acp/sonnet", ref)
	}

	models, err := core.Models(t.Context())
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	if !containsModel(models, "claude-acp/sonnet") {
		t.Fatalf("Models: %v does not list claude-acp/sonnet", models)
	}

	blocked, err := New(
		WithAgentDir(t.TempDir()),
		WithoutACP(),
		WithProvider("claude-acp", acpProvider),
	)
	if err != nil {
		t.Fatalf("New blocked: %v", err)
	}
	defer func() { _ = blocked.Close(t.Context()) }()

	if _, _, err := blocked.Registry(spec.ModelConfig{}).Resolve("claude-acp/sonnet"); err == nil {
		t.Fatal("resolve with WithoutACP: got no error, want refusal")
	}
	blockedModels, err := blocked.Models(t.Context())
	if err != nil {
		t.Fatalf("Models blocked: %v", err)
	}
	if containsModel(blockedModels, "claude-acp/sonnet") {
		t.Fatalf("Models with WithoutACP: %v still lists claude-acp/sonnet", blockedModels)
	}
}

func containsModel(models []Model, id string) bool {
	for _, model := range models {
		if model.ID == id {
			return true
		}
	}
	return false
}

// poolDefaultKey is the placeholder runtime key the host asks for when it opens
// its first session before any model is known. The static manager serves it from
// its own fake backend so the placeholder start never counts as a model backend.
const poolDefaultKey = workflowDefaultRuntimeKey

// staticRuntimeManager is a RuntimeManager backed by one fake agent process per
// runtime key. It records how often each backend was started and cleaned up, so
// tests can prove runtimes start lazily on first use and are released exactly
// once when the run ends.
type staticRuntimeManager struct {
	mu      sync.Mutex
	hosts   map[string]*testkit.ACPHost
	starts  map[string]int
	cleanup map[string]int
}

func newStaticRuntimeManager(t *testing.T, keys ...string) *staticRuntimeManager {
	t.Helper()
	mgr := &staticRuntimeManager{
		hosts:   make(map[string]*testkit.ACPHost, len(keys)),
		starts:  make(map[string]int, len(keys)),
		cleanup: make(map[string]int, len(keys)),
	}
	for _, key := range keys {
		mgr.hosts[key] = testkit.NewACPHost()
	}
	return mgr
}

// Resolve maps a canonical <provider>/<id> model key to the runtime that serves
// it and the bare model id the transport expects.
func (m *staticRuntimeManager) Resolve(modelKey string) (string, string, error) {
	switch {
	case modelKey == "claude/default":
		return "acp:claude", "", nil
	case len(modelKey) > len("antigravity/") && modelKey[:len("antigravity/")] == "antigravity/":
		return "antigravity", modelKey[len("antigravity/"):], nil
	case len(modelKey) > len("zai/") && modelKey[:len("zai/")] == "zai/":
		return "api", modelKey, nil
	case len(modelKey) > len("claude/") && modelKey[:len("claude/")] == "claude/":
		return "acp:claude", modelKey[len("claude/"):], nil
	}
	return "", "", fmt.Errorf("static runtime manager: no runtime serves the model %q", modelKey)
}

// Start spawns the fake agent process for a runtime key and records the start.
// The cleanup it returns records the release, which is how the tests assert that
// every started backend is closed exactly once by Host.Close.
func (m *staticRuntimeManager) Start(ctx context.Context, runtimeKey, _ string) (RuntimeHandle, error) {
	key := runtimeKey
	if key == "" {
		key = poolDefaultKey
	}
	m.mu.Lock()
	host, ok := m.hosts[key]
	if ok {
		m.starts[key]++
	}
	m.mu.Unlock()
	if !ok {
		return RuntimeHandle{}, fmt.Errorf("static runtime manager: no backend for the runtime %q", key)
	}
	rt, err := agent.New(ctx, agent.Options{Starter: host.Starter(), FileSystem: true, CancelGrace: 500 * time.Millisecond})
	if err != nil {
		return RuntimeHandle{}, fmt.Errorf("static runtime manager: start %q: %w", key, err)
	}
	return RuntimeHandle{
		Runtime: rt,
		Key:     key,
		Cleanup: func() {
			m.mu.Lock()
			m.cleanup[key]++
			m.mu.Unlock()
		},
	}, nil
}

// Models returns no model table: these tests exercise runtime routing only.
func (m *staticRuntimeManager) Models(context.Context) ([]spec.Model, error) {
	return nil, nil
}

// Runnable accepts every model so the host never filters a key under test.
func (m *staticRuntimeManager) Runnable(context.Context) llm.FailoverRunnable {
	return nil
}

func (m *staticRuntimeManager) started(key string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.starts[key]
}

func (m *staticRuntimeManager) cleaned(key string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cleanup[key]
}

// newPoolHost builds a host that owns no runtime of its own and starts every
// backend through the manager.
func newPoolHost(t *testing.T, mgr *staticRuntimeManager) *Host {
	t.Helper()
	host, err := NewHost(t.Context(), nil, Options{AgentDir: t.TempDir(), Cwd: t.TempDir(), Runtimes: mgr})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := host.Close(ctx); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return host
}

// TestRuntimePoolStartsBackendsLazily proves one pool serves api, antigravity and
// acp models: no backend starts before a model needs it, each starts exactly once
// on first use, and every backend keeps its own wire model.
func TestRuntimePoolStartsBackendsLazily(t *testing.T) {
	backends := []string{"antigravity", "api", "acp:claude"}
	mgr := newStaticRuntimeManager(t, append([]string{poolDefaultKey}, backends...)...)
	host := newPoolHost(t, mgr)

	// The placeholder runtime opens the run's first session, before any model has
	// been chosen. No model backend may start that early.
	if got := mgr.started(poolDefaultKey); got != 1 {
		t.Fatalf("placeholder runtime started %d times, want 1", got)
	}
	for _, key := range backends {
		if got := mgr.started(key); got != 0 {
			t.Fatalf("%s backend started %d times before a model used it, want 0", key, got)
		}
	}

	cases := []struct {
		model string
		key   string
		wire  string
	}{
		{model: "antigravity/gemini-4-neon", key: "antigravity", wire: "gemini-4-neon"},
		{model: "zai/glm-5", key: "api", wire: "zai/glm-5"},
		{model: "claude/default", key: "acp:claude", wire: ""},
	}
	for _, tc := range cases {
		hr, wire, err := host.runtimeForModel(t.Context(), tc.model)
		if err != nil {
			t.Fatalf("%s: runtimeForModel: %v", tc.model, err)
		}
		if hr == nil || hr.runtime() == nil {
			t.Fatalf("%s: runtimeForModel returned no runtime", tc.model)
		}
		if wire != tc.wire {
			t.Fatalf("%s: wire model = %q, want %q", tc.model, wire, tc.wire)
		}
		if got := mgr.started(tc.key); got != 1 {
			t.Fatalf("%s: backend started %d times, want 1", tc.key, got)
		}
		for _, other := range backends {
			if other == tc.key {
				continue
			}
			// An earlier case may already have started this backend; what matters
			// is that using this model never starts another one.
			if got := mgr.started(other); got > 1 {
				t.Fatalf("%s: started %d times while %s was in use, want at most 1", other, got, tc.key)
			}
		}
	}

	// A second model on an already started acp backend reuses that runtime.
	_, wire, err := host.runtimeForModel(t.Context(), "claude/sonnet")
	if err != nil {
		t.Fatalf("claude/sonnet: runtimeForModel: %v", err)
	}
	if wire != "sonnet" {
		t.Fatalf("claude/sonnet: wire model = %q, want %q", wire, "sonnet")
	}
	if got := mgr.started("acp:claude"); got != 1 {
		t.Fatalf("acp:claude backend started %d times, want 1", got)
	}
}

// TestRuntimePoolCloseCleansUpEveryStartedRuntime proves the pool releases every
// backend a run started and never touches one it did not.
func TestRuntimePoolCloseCleansUpEveryStartedRuntime(t *testing.T) {
	backends := []string{"antigravity", "api", "acp:claude"}
	mgr := newStaticRuntimeManager(t, append([]string{poolDefaultKey}, backends...)...)
	host := newPoolHost(t, mgr)

	for _, model := range []string{"antigravity/gemini-4-neon", "zai/glm-5"} {
		if _, _, err := host.runtimeForModel(t.Context(), model); err != nil {
			t.Fatalf("%s: runtimeForModel: %v", model, err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := host.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}

	want := map[string]int{
		poolDefaultKey: 1,
		"antigravity":  1,
		"api":          1,
		"acp:claude":   0,
	}
	for key, wantCleanups := range want {
		if got := mgr.cleaned(key); got != wantCleanups {
			t.Fatalf("%s: cleanup ran %d times, want %d", key, got, wantCleanups)
		}
	}
}
