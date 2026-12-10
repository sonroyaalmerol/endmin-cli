package workflow

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/snry-agy/acp"
	"github.com/sonroyaalmerol/snry-agy/agent"
	"github.com/sonroyaalmerol/snry-agy/internal/acptest"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp"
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
		if strings.Contains(prompt, "/mwp-begin") || strings.Contains(prompt, "/mwp-next") || strings.Contains(prompt, "/mwp ") {
			t.Fatalf("command reached the agent as a prompt: %q", prompt)
		}
	}
	first := acptest.PromptTexts(f.fake.Prompts())[0]
	if !strings.Contains(first, "MWP Research (") {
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
		if !strings.Contains(acptest.PromptText(prompt), "MWP Research (") {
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
	if _, err := os.Stat(filepath.Join(agentDir, "workflows", "mwp")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("workspace projected to disk: %v", err)
	}
	if _, err := os.Stat(filepath.Join(agentDir, "mwp-store.db")); err != nil {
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
		case strings.Contains(text, "MWP Research ("):
			f.errs.Add(appendReceipt(host, "discover"))
			f.errs.Add(handoff(socket, token, "advance"))
		case strings.Contains(text, "MWP Design ("), strings.Contains(text, "MWP Plan ("):
			f.errs.Add(handoff(socket, token, "advance"))
		case strings.Contains(text, "MWP Execute ("):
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
			if stage == mwp.StageExecute {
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
	want := []int{mwp.StageResearch, mwp.StageDesign, mwp.StagePlan, mwp.StageExecute}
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
		if !strings.Contains(acptest.PromptText(prompt), "MWP Research (") {
			return
		}
		f.errs.Add(appendReceipt(host, "discover"))
		invalid, err := acptest.CallBridge(context.Background(), socket, token, "mwp_handoff", map[string]any{"markdown": "# Findings", "outcome": "advance"})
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
	rejected, ok := events[0].data.(mwp.OutputRejectedData)
	if !ok || rejected.Stage != "research" || len(rejected.Violations) == 0 {
		t.Fatalf("rejected event = %+v", events[0].data)
	}
	accepted, ok := events[1].data.(mwp.OutputAcceptedData)
	if !ok || accepted.Stage != "research" || accepted.Outcome != "advance" || !strings.HasSuffix(accepted.Path, "research.md") {
		t.Fatalf("accepted event = %+v", events[1].data)
	}
	verdict, ok := events[2].data.(mwp.VerdictData)
	if !ok || verdict.Stage != "research" || verdict.Verdict != "accept" || verdict.Reason != mwp.VerdictReasonUnavailable {
		t.Fatalf("verdict event = %+v", events[2].data)
	}
}

func handoff(socketPath, token, outcome string) error {
	result, err := acptest.CallBridge(context.Background(), socketPath, token, "mwp_handoff", map[string]any{"markdown": validHandoff, "outcome": outcome})
	if err != nil {
		return err
	}
	if result.IsError {
		return fmt.Errorf("mwp_handoff %s: %s", outcome, result.Text)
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
	if got := f.host.LastAssistantStop(); got != mwp.StopReasonAborted {
		t.Fatalf("stop reason = %q, want %q", got, mwp.StopReasonAborted)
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
	_, baseActive := mwp.ToolSets(mwp.Describe(mwp.ModelConfig{}))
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
		{"research read", mwp.StageResearch, acp.ToolKindRead, "main.go", nil, agent.VerdictAllow},
		{"research search", mwp.StageResearch, acp.ToolKindSearch, "", nil, agent.VerdictAllow},
		{"research edit", mwp.StageResearch, acp.ToolKindEdit, "main.go", nil, agent.VerdictReject},
		{"design execute", mwp.StageDesign, acp.ToolKindExecute, "", nil, agent.VerdictReject},
		{"plan delete", mwp.StagePlan, acp.ToolKindDelete, "main.go", nil, agent.VerdictReject},
		{"execute execute", mwp.StageExecute, acp.ToolKindExecute, "", nil, agent.VerdictDefer},
		{"execute edit", mwp.StageExecute, acp.ToolKindEdit, "main.go", nil, agent.VerdictDefer},
		{"execute read", mwp.StageExecute, acp.ToolKindRead, "main.go", nil, agent.VerdictAllow},
		{"outside read", mwp.StageExecute, acp.ToolKindRead, "/etc/passwd", nil, agent.VerdictReject},
		{"outside write", mwp.StageExecute, acp.ToolKindEdit, "/tmp/escape.txt", nil, agent.VerdictReject},
		{"inactive tool", mwp.StageExecute, acp.ToolKindExecute, "", []string{"read"}, agent.VerdictReject},
		{"think", mwp.StageResearch, acp.ToolKindThink, "", []string{}, agent.VerdictAllow},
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

func stageEntries(stage int) []mwp.Entry {
	raw, _ := json.Marshal(mwp.Marker{ID: "run-AbCdEf", Stage: stage})
	return []mwp.Entry{{Type: mwp.MarkerType, Data: raw}}
}

func TestBridgeRejectsInactiveToolAndBadToken(t *testing.T) {
	f := newFixture(t, nil)
	host := f.host
	host.SetActive([]string{"read"})
	result, err := acptest.CallBridge(context.Background(), host.bridge.path, host.bridge.token, "mwp_handoff", map[string]any{"markdown": "x", "outcome": "advance"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatalf("inactive tool result = %+v, want an error", result)
	}
	if !strings.Contains(result.Text, "not active") {
		t.Fatalf("inactive tool text = %q", result.Text)
	}
	conn, err := net.Dial("unix", host.bridge.path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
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
