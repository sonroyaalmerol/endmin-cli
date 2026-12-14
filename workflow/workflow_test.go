package workflow

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/acptest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	endminworkflow "github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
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
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	if err := f.host.Start("Write a design doc for the parser"); err != nil {
		t.Fatal(err)
	}
	acptest.WaitFor(t, 5*time.Second, func() bool { return len(f.fake.Prompts()) > 0 }, "the research prompt")
	for _, prompt := range acptest.PromptTexts(f.fake.Prompts()) {
		if strings.HasPrefix(strings.TrimSpace(prompt), "/workflow") {
			t.Fatalf("command reached the agent as a prompt: %q", prompt)
		}
	}
	first := acptest.PromptTexts(f.fake.Prompts())[0]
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
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond, PromptHook: func(_ context.Context, prompt acp.PromptParams) {
		if !strings.Contains(acptest.PromptText(prompt), "Endmin Research (") {
			return
		}
		f.errs.Add(appendReceipt(f.host, "discover"))
		f.errs.Add(handoff(f.host.bridge.path, f.host.bridge.token, "advance"))
	}})
	if err := f.host.Start("Ship the parser rewrite"); err != nil {
		t.Fatal(err)
	}
	acptest.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.Prompts()) > 0 }, "the research prompt")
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
	sink := func(event Event) {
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
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond, PromptHook: func(ctx context.Context, prompt acp.PromptParams) {
		text := acptest.PromptText(prompt)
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
	acptest.WaitFor(t, 20*time.Second, func() bool {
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
	for _, prompt := range acptest.PromptTexts(f.fake.Prompts()) {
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
	sink := func(event Event) {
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
	f.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond, PromptHook: func(_ context.Context, prompt acp.PromptParams) {
		if !strings.Contains(acptest.PromptText(prompt), "Endmin Research (") {
			return
		}
		f.errs.Add(appendReceipt(host, "discover"))
		invalid, err := acptest.CallBridge(context.Background(), socket, token, "workflow_handoff", map[string]any{"markdown": "# Findings", "outcome": "advance"})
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
	acptest.WaitFor(t, 20*time.Second, func() bool {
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
	result, err := acptest.CallBridge(context.Background(), socketPath, token, "workflow_handoff", map[string]any{"markdown": validHandoff, "outcome": outcome})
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
	f.fake.SetScript(acptest.Script{Delay: 2 * time.Second})
	if err := f.host.Start("Ship the parser rewrite"); err != nil {
		t.Fatal(err)
	}
	acptest.WaitFor(t, 5*time.Second, func() bool { return f.fake.ActivePrompts() == 1 }, "the research prompt")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := f.host.Abort(ctx); err != nil {
		t.Fatal(err)
	}
	acptest.WaitFor(t, 5*time.Second, func() bool { return f.host.IsIdle() }, "the aborted turn")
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
	result, err := acptest.CallBridge(context.Background(), host.bridge.path, host.bridge.token, "workflow_handoff", map[string]any{"markdown": "x", "outcome": "advance"})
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
	store, err := endminworkflow.Open(f.host.opts.AgentDir)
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
		bridge, err := acptest.CallBridge(context.Background(), f.host.bridge.path, f.host.bridge.token, "workflow_read", map[string]any{"path": path})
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
		block, _ := f.host.engine.OnToolCall(context.Background(), endmin.ToolCallEvent{ToolName: "read", Input: map[string]any{"path": path}})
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

func kickoffFiles(t *testing.T, store endminworkflow.Store, marker ports.Marker) []string {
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
			Providers: map[string]modelconfig.Provider{"test": {BaseURL: srv.URL, Tools: modelconfig.BoolPtr(true), JSONSchema: modelconfig.BoolPtr(true)}},
			Keys:      channelKeys{},
		},
		Model:        ports.ModelRef{Provider: "test", ID: "test-model"},
		Stage:        pipeline.StageDiscover,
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
