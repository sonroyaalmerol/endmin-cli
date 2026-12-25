package core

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
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/conversation"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

const validHandoff = `## Findings
The parser handles the reviewed syntax.
## Evidence
Parser tests and call sites were read.
## Open questions
None.
## Approach
Rewrite the parser incrementally.

## Decisions
None open; the task settles them.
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
	if len(modes) == 0 || !slices.Contains(modes, ModeDefault) {
		t.Fatalf("modes = %v, want a session set to %s", modes, ModeDefault)
	}
	if slices.Contains(modes, ModePlan) {
		t.Fatalf("modes = %v, want no stage session in %s", modes, ModePlan)
	}
	if f.errs.First() != nil {
		t.Fatal(f.errs.First())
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
		// Home takes over once the run is done, which is no stage of it.
		if live, _ := data["live"].(bool); !ok || !live {
			return
		}
		mu.Lock()
		stages = append(stages, stage)
		mu.Unlock()
	}
	f := newFixture(t, func(opts *Options) { opts.Events = sink })
	host := f.host
	socket := host.bridge.Path
	token := host.bridge.Token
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
			if stage == workflow.StageExecute {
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
	want := []int{workflow.StageResearch, workflow.StageDesign, workflow.StagePlan, workflow.StageExecute}
	if fmt.Sprint(order) != fmt.Sprint(want) {
		t.Fatalf("stage order = %v, want %v", order, want)
	}
	modes := modeIDs(f.fake.ModeCalls())
	wantModes := []string{ModeDefault, ModeDefault, ModeDefault, ModeDefault, ModeDefault}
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
	if got := f.host.LastAssistantStop(); got != coding.StopReasonAborted {
		t.Fatalf("stop reason = %q, want %q", got, coding.StopReasonAborted)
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
	_, baseActive := coding.ToolSets(coding.Describe(spec.ModelConfig{}))
	t.Cleanup(func() { host.SetActive(baseActive) })
	cwd := host.Cwd()
	if err := os.WriteFile(filepath.Join(cwd, "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		stage  int
		kind   string
		path   string
		active []string
		want   agent.Verdict
	}{
		// Research reads the project itself.
		{"research read", workflow.StageResearch, acp.ToolKindRead, "main.go", nil, agent.VerdictAllow},
		{"research search", workflow.StageResearch, acp.ToolKindSearch, "", nil, agent.VerdictAllow},
		{"research edit", workflow.StageResearch, acp.ToolKindEdit, "main.go", nil, agent.VerdictReject},
		{"design execute", workflow.StageDesign, acp.ToolKindExecute, "", nil, agent.VerdictReject},
		{"plan delete", workflow.StagePlan, acp.ToolKindDelete, "main.go", nil, agent.VerdictReject},
		{"execute execute", workflow.StageExecute, acp.ToolKindExecute, "", nil, agent.VerdictDefer},
		// The primary model orchestrates: workers write the code.
		{"execute edit", workflow.StageExecute, acp.ToolKindEdit, "main.go", nil, agent.VerdictReject},
		{"execute read", workflow.StageExecute, acp.ToolKindRead, "main.go", nil, agent.VerdictAllow},
		{"outside read without anyone to ask", workflow.StageExecute, acp.ToolKindRead, "/etc/passwd", nil, agent.VerdictReject},
		{"outside write", workflow.StageExecute, acp.ToolKindEdit, "/tmp/escape.txt", nil, agent.VerdictReject},
		{"inactive tool", workflow.StageExecute, acp.ToolKindExecute, "", []string{"read"}, agent.VerdictReject},
		{"think", workflow.StageResearch, acp.ToolKindThink, "", []string{}, agent.VerdictAllow},
	}
	inside := baseActive
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inRun(t, host, tc.stage)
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

// inRun puts the session in a stage of a run that is under way.
func inRun(t *testing.T, h *Host, stage int) {
	t.Helper()
	store := workflow.New(h.opts.AgentDir, coding.Contracts())
	if err := store.SaveState("run-AbCdEf", workflow.State{Stage: stage, SessionID: h.SessionID()}); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteFile(filepath.Join(store.RunDir("run-AbCdEf"), "cwd.txt"), []byte(h.Cwd()), 0o600); err != nil {
		t.Fatal(err)
	}
	h.setEntries(stageEntries(stage))
}

func stageEntries(stage int) []spec.Entry {
	raw, _ := json.Marshal(spec.Marker{ID: "run-AbCdEf", Stage: stage})
	return []spec.Entry{{Type: workflow.MarkerType, Data: raw}}
}

func TestBridgeRejectsInactiveToolAndBadToken(t *testing.T) {
	f := newFixture(t, nil)
	host := f.host
	host.SetActive([]string{"read"})
	result, err := testkit.CallBridge(context.Background(), host.bridge.Path, host.bridge.Token, "workflow_handoff", map[string]any{"markdown": "x", "outcome": "advance"})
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
	conn, err := net.Dial(network, host.bridge.Path)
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
	marker, ok := workflow.StageMarker(f.host)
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

func TestRunFilesAreReadableByTheFileToolsOnly(t *testing.T) {
	f := newFixture(t, nil)
	gate := holdResearchPrompt(t, f.fake)
	if err := f.host.Start("Refactor the scheduler to inject a clock."); err != nil {
		t.Fatal(err)
	}
	gate.wait(t)
	defer gate.open()
	marker, ok := workflow.StageMarker(f.host)
	if !ok {
		t.Fatal("no stage marker after the kickoff")
	}
	store, err := workflow.Open(f.host.opts.AgentDir, coding.Contracts())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	runDir := store.RunDir(marker.ID)
	task := filepath.Join(runDir, "task.md")
	other := filepath.Join(store.RunDir("run-other1"), "task.md")
	if err := store.WriteFile(other, []byte("scheduler of another run\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	call := func(tool string, args map[string]any) (string, bool) {
		t.Helper()
		result, err := callBridgeTool(t, f.host, tool, args)
		if err != nil {
			t.Fatal(err)
		}
		return result.Text, result.IsError
	}

	if text, isErr := call(toolloop.ListToolName, map[string]any{"path": runDir}); isErr || !strings.Contains(text, "task.md") || strings.Contains(text, "cwd.txt") {
		t.Fatalf("ls(run) = %q (error %v), want task.md without bookkeeping files", text, isErr)
	}
	if text, isErr := call(toolloop.GrepSearchToolName, map[string]any{"pattern": "scheduler", "path": runDir}); isErr || !strings.Contains(text, task+":") {
		t.Fatalf("grep_search(run) = %q (error %v), want a match naming %s", text, isErr, task)
	}
	for _, refused := range []string{other, filepath.Join(runDir, "cwd.txt")} {
		if text, isErr := call(toolloop.ReadFileToolName, map[string]any{"path": refused}); !isErr {
			t.Fatalf("read_file(%s) = %q, want a refusal", refused, text)
		}
	}
	for _, spelled := range []string{"@" + task, tildePath(t, task)} {
		if text, isErr := call(toolloop.ReadFileToolName, map[string]any{"path": spelled}); isErr || !strings.Contains(text, "inject a clock") {
			t.Fatalf("read_file(%s) = %q (error %v), want the task", spelled, text, isErr)
		}
	}
	otherDir := filepath.Dir(other)
	if text, isErr := call(toolloop.ListToolName, map[string]any{"path": otherDir}); !isErr || !strings.Contains(text, workflow.ErrListResearchBlocked) {
		t.Fatalf("ls(other run) = %q (error %v), want %q", text, isErr, workflow.ErrListResearchBlocked)
	}
	if text, isErr := call(toolloop.GrepSearchToolName, map[string]any{"pattern": "scheduler", "path": otherDir}); !isErr || !strings.Contains(text, workflow.ErrListResearchBlocked) {
		t.Fatalf("grep_search(other run) = %q (error %v), want %q", text, isErr, workflow.ErrListResearchBlocked)
	}
	cwdNote, err := store.ReadFile(filepath.Join(runDir, "cwd.txt"))
	if err != nil || strings.TrimSpace(string(cwdNote)) == "" {
		t.Fatalf("cwd.txt = %q (error %v), want the project path to search for", cwdNote, err)
	}
	if text, isErr := call(toolloop.GrepSearchToolName, map[string]any{"pattern": regexp.QuoteMeta(strings.TrimSpace(string(cwdNote))), "path": runDir}); isErr || !strings.Contains(text, "[0 matches") {
		t.Fatalf("grep_search(cwd.txt content) = %q (error %v), want no match in bookkeeping files", text, isErr)
	}
	_, files := f.host.driver.RunFiles()
	for _, hidden := range []string{"runs/run-other1/task.md", "runs/" + marker.ID + "/cwd.txt"} {
		if data, err := fs.ReadFile(files, hidden); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("run files read(%s) = %q (error %v), want not exist", hidden, data, err)
		}
	}
}

func tildePath(t *testing.T, path string) string {
	t.Helper()
	t.Setenv("HOME", filepath.Dir(path))
	t.Setenv("USERPROFILE", filepath.Dir(path))
	return "~/" + filepath.Base(path)
}

func TestRunFilesAreWriteProtectedInExecute(t *testing.T) {
	f := newFixture(t, nil)
	gate := holdResearchPrompt(t, f.fake)
	if err := f.host.Start("Refactor the scheduler to inject a clock."); err != nil {
		t.Fatal(err)
	}
	gate.wait(t)
	defer gate.open()
	marker, ok := workflow.StageMarker(f.host)
	if !ok {
		t.Fatal("no stage marker after the kickoff")
	}
	f.host.AppendEntry(workflow.MarkerType, spec.Marker{ID: marker.ID, Stage: workflow.StageExecute})
	f.host.SetActive([]string{toolloop.WriteToolName, toolloop.EditToolName})
	task := filepath.Join(f.host.opts.AgentDir, "workflows", "workflow", "runs", marker.ID, "task.md")
	for tool, args := range map[string]map[string]any{
		toolloop.WriteToolName:    {"path": task, "content": "changed"},
		toolloop.EditFileToolName: {"path": task, "old": "scheduler", "new": "parser"},
	} {
		result, err := callBridgeTool(t, f.host, tool, args)
		if err != nil {
			t.Fatal(err)
		}
		if !result.IsError || !strings.Contains(result.Text, workflow.ErrNativeVirtual) {
			t.Fatalf("%s(%s) = %+v, want %q", tool, task, result, workflow.ErrNativeVirtual)
		}
	}
}

func TestBareReadsOfRunFilesAreLeftToTheStageGate(t *testing.T) {
	f := newFixture(t, nil)
	gate := holdResearchPrompt(t, f.fake)
	if err := f.host.Start("Refactor the scheduler to inject a clock."); err != nil {
		t.Fatal(err)
	}
	gate.wait(t)
	defer gate.open()
	marker, ok := workflow.StageMarker(f.host)
	if !ok {
		t.Fatal("no stage marker after the kickoff")
	}
	runs := filepath.Join(f.host.opts.AgentDir, "workflows", "workflow", "runs")
	task := filepath.Join(runs, marker.ID, "task.md")
	for tool, input := range map[string]string{
		toolloop.ReadFileToolName:   `{"path":` + quote(task) + `}`,
		toolloop.ListToolName:       `{"path":` + quote(filepath.Dir(task)) + `}`,
		toolloop.GrepSearchToolName: `{"pattern":"scheduler","path":` + quote(filepath.Dir(task)) + `}`,
	} {
		decision := decideBare(t, f.host, acp.ToolCallUpdate{ToolCallID: "call-run-file", Name: tool, RawInput: []byte(input)})
		if decision.Verdict == agent.VerdictReject {
			t.Fatalf("%s(%s) = %+v, want a run file not refused as an agent directory path", tool, input, decision)
		}
	}
	other := filepath.Join(runs, "run-other1", "task.md")
	decision := decideBare(t, f.host, acp.ToolCallUpdate{ToolCallID: "call-other-run", Name: toolloop.ReadFileToolName, RawInput: []byte(`{"path":` + quote(other) + `}`)})
	if decision.Verdict != agent.VerdictReject || !strings.Contains(decision.Reason, workflow.ErrReadNotExist) {
		t.Fatalf("read_file(other run) = %+v, want the stage gate's %q", decision, workflow.ErrReadNotExist)
	}
}

func TestRunFilesAreReadableThroughASymlinkedAgentDir(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "agent")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	resolved, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, func(o *Options) { o.AgentDir = link })
	gate := holdResearchPrompt(t, f.fake)
	if err := f.host.Start("Refactor the scheduler to inject a clock."); err != nil {
		t.Fatal(err)
	}
	gate.wait(t)
	defer gate.open()
	marker, ok := workflow.StageMarker(f.host)
	if !ok {
		t.Fatal("no stage marker after the kickoff")
	}
	for _, root := range []string{link, resolved} {
		task := filepath.Join(root, "workflows", "workflow", "runs", marker.ID, "task.md")
		result, err := callBridgeTool(t, f.host, toolloop.ReadFileToolName, map[string]any{"path": task})
		if err != nil {
			t.Fatal(err)
		}
		if result.IsError || !strings.Contains(result.Text, "inject a clock") {
			t.Fatalf("read_file(%s) = %+v, want the task", task, result)
		}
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
	marker, ok := workflow.StageMarker(f.host)
	if !ok {
		t.Fatal("no stage marker after the kickoff")
	}
	store, err := workflow.Open(f.host.opts.AgentDir, coding.Contracts())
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
	mounted := mountedReads(t, f.host.Cwd(), toolloop.WithMount(store.RunDir(marker.ID), sub), runFiles)
	for index, path := range paths {
		want := wants[index]
		bridge, err := testkit.CallBridge(context.Background(), f.host.bridge.Path, f.host.bridge.Token, "workflow_read", map[string]any{"path": path})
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
		native, err := callBridgeTool(t, f.host, toolloop.ReadFileToolName, map[string]any{"path": path})
		if err != nil {
			t.Fatal(err)
		}
		if native.IsError || !readFileHasContent(native.Text, want) {
			t.Fatalf("read_file(%s) = %q (error %v), want the store bytes %q", path, native.Text, native.IsError, want)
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
	for _, match := range regexp.MustCompile(`path="([^"]+)"`).FindAllStringSubmatch(kickoff, -1) {
		candidate := match[1]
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

func mountedReads(t *testing.T, project string, mount *toolloop.Mount, paths []string) []string {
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
			_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[{"id":"c%d","type":"function","function":{"name":%q,"arguments":%q}}]},"finish_reason":"tool_calls"}]}`, index, toolloop.ReadFileToolName, string(args))
			return
		}
		_, _ = fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[{"id":"submit","type":"function","function":{"name":"submit_output","arguments":"{\"markdown\":\"## Findings\\nthe scheduler is fixed\\n\",\"outcome\":\"advance\",\"value\":{\"paths\":[{\"path\":\"internal/cache.go\"}]}}"}}]},"finish_reason":"tool_calls"}]}`)
	}))
	t.Cleanup(srv.Close)
	loop := &toolloop.Loop{
		Client: &llm.Client{
			Providers: map[string]spec.Provider{"test": {BaseURL: srv.URL, Tools: spec.BoolPtr(true), JSONSchema: spec.BoolPtr(true)}},
			Keys:      channelKeys{},
		},
		Model:        spec.ModelRef{Provider: "test", ID: "test-model"},
		Stage:        spec.StageDiscover,
		SystemPrompt: prompt.Content("You are a worker."),
		Prompt:       "Read the run files.",
		Workspace:    project,
		Mount:        mount,
		Builtins:     []string{toolloop.ReadFileToolName},
		Gate:         toolloop.AllowAll,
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

func waitEvents(t *testing.T, log *eventLog, kind agent.EventType, base int) {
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
	store, err := workflow.Open(f.host.opts.AgentDir, coding.Contracts())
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

func TestResumeInterruptedSameSession(t *testing.T) {
	f := resumeFixture(t, nil, knownResumeHost, func(opts *Options) {
		opts.Resume = &HostResume{SessionID: resumeSession, Entries: stageEntries(workflow.StageResearch), Interrupted: true}
	})
	store := resumeStore(t, f)
	seedResumeRun(t, store, workflow.State{SessionID: resumeSession, Stage: workflow.StageResearch, Attempt: 1})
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
		opts.Resume = &HostResume{SessionID: resumeSession, Entries: stageEntries(workflow.StageResearch)}
	})
	if got := f.host.SessionID(); got == resumeSession {
		t.Fatal("the host must not reattach when resume is unavailable")
	}
	store := resumeStore(t, f)
	seedResumeRun(t, store, workflow.State{SessionID: resumeSession, Stage: workflow.StageResearch})
	notices := log.count(EventUINotify)
	if err := f.host.Resume(); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.Prompts()) > 0 }, "the kickoff prompt")
	state := waitState(t, store, func(state workflow.State) bool {
		return state.SessionID == f.host.SessionID() && state.Attempt == 1
	})
	if state.Stage != workflow.StageResearch {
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
		opts.Resume = &HostResume{SessionID: resumeSession, Entries: stageEntries(workflow.StageResearch)}
	})
	store := resumeStore(t, f)
	seedResumeRun(t, store, workflow.State{SessionID: resumeSession, Stage: workflow.StageResearch, Attempt: 1, Completed: true})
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
		opts.Resume = &HostResume{SessionID: resumeSession, Entries: stageEntries(workflow.StageResearch)}
	})
	store := resumeStore(t, f)
	seedResumeRun(t, store, workflow.State{SessionID: resumeSession, Stage: workflow.StageResearch, Attempt: 1, Outcome: workflow.OutcomeAdvance})
	if err := f.host.Resume(); err != nil {
		t.Fatal(err)
	}
	state := waitState(t, store, func(state workflow.State) bool { return state.Stage == workflow.StageDesign })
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
		opts.Resume = &HostResume{SessionID: resumeSession, Entries: stageEntries(workflow.StageResearch)}
	})
	if got := f.host.SessionID(); got == resumeSession {
		t.Fatal("the host must not reattach when resume is unavailable")
	}
	store := resumeStore(t, f)
	seedResumeRun(t, store, workflow.State{SessionID: resumeSession, Stage: workflow.StageResearch, Attempt: 1, Outcome: workflow.OutcomeAdvance})
	if err := f.host.Resume(); err != nil {
		t.Fatal(err)
	}
	state := waitState(t, store, func(state workflow.State) bool { return state.Stage == workflow.StageDesign })
	if state.SessionID != f.host.SessionID() {
		t.Fatalf("state session = %q, want %q", state.SessionID, f.host.SessionID())
	}
}

func newTestQueue() *conversation.RunQueue {
	return conversation.NewRunQueue(isCommandText, "", "", nil)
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
	host.queue.Push(conversation.Item{Text: "queued follow", User: true, FollowUp: true})
	claimed, ok := host.queue.Next()
	if !ok || claimed.Text != "queued follow" {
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
	if err := host.turn(ctx, claimed.Text); err != nil {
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
	host.sendInput("/workflow-next", spec.SendOpts{}, true)
	testkit.WaitFor(t, 5*time.Second, func() bool {
		return !host.queue.Busy() && host.queue.IsIdle()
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
	host.sendInput("hello", spec.SendOpts{}, true)
	testkit.WaitFor(t, 5*time.Second, func() bool {
		return len(f.fake.Prompts()) > before
	}, "the prompt after an idle abort")
}

func TestHostTakeSteeringRequiresActiveSession(t *testing.T) {
	var log eventLog
	f := newFixture(t, func(opts *Options) { opts.Events = log.sink })
	host := f.host
	stopDriver(t, host)
	host.queue.Push(conversation.Item{Text: "steer", Steer: true, User: true})
	if got := host.takeSteering("other"); len(got) != 0 {
		t.Fatalf("takeSteering not prompting = %q", got)
	}
	session, err := host.sess.currentSession()
	if err != nil {
		t.Fatal(err)
	}
	host.queue.BeginPrompt(session)
	defer host.queue.EndPrompt()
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
	if mid := host.queue.MidTurnTexts(); !slices.Equal(mid, []string{"steer"}) {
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
	host.queue.Push(conversation.Item{Text: "steer", Steer: true, User: true})
	host.queue.Push(conversation.Item{Text: "follow", User: true, FollowUp: true})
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
	f.host.setEntries(stageEntries(workflow.StageResearch))
	f.host.SetActive([]string{toolloop.ReadToolName, "workflow_handoff"})
	result, err := callBridgeTool(t, f.host, coding.ToolCodeSymbols, map[string]any{"query": "scheduler"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatalf("inactive code search = %+v, want an error", result)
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
	answers := &approver{}
	f := newFixture(t, func(opts *Options) { opts.HasUI = true; opts.Events = answers.sink })
	answers.mu.Lock()
	answers.host = f.host
	answers.mu.Unlock()
	f.host.setEntries(stageEntries(workflow.StageResearch))

	decision := decideBare(t, f.host, acp.ToolCallUpdate{
		ToolCallID: "call-outside-notes",
		Name:       toolloop.ReadFileToolName,
		RawInput:   []byte(`{"path":` + quote(notes) + `,"offset":1,"limit":5}`),
	})
	if decision.Verdict != agent.VerdictAllow {
		t.Fatalf("research read of an outside file = %d (%s), want allow", decision.Verdict, decision.Reason)
	}
	answers.mu.Lock()
	asked := slices.Clone(answers.titles)
	answers.mu.Unlock()
	if len(asked) != 1 || !strings.Contains(asked[0], "read access to the folder "+outside) {
		t.Fatalf("questions = %q, want one question for read access to %s", asked, outside)
	}
	hidden := decideBare(t, f.host, acp.ToolCallUpdate{
		ToolCallID: "call-outside-secret",
		Name:       toolloop.ReadFileToolName,
		RawInput:   []byte(`{"path":` + quote(secret) + `,"offset":1,"limit":5}`),
	})
	if hidden.Verdict != agent.VerdictReject || !strings.Contains(hidden.Reason, agent.ErrPathDenied.Error()) {
		t.Fatalf("research read of a hidden path = %d (%s), want a path denial", hidden.Verdict, hidden.Reason)
	}

	result, err := callBridgeTool(t, f.host, toolloop.ReadFileToolName, map[string]any{"path": notes})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || !strings.Contains(result.Text, "outside notes") {
		t.Fatalf("read_file(outside) = %+v", result)
	}
	denied, err := callBridgeTool(t, f.host, toolloop.ReadFileToolName, map[string]any{"path": secret})
	if err != nil {
		t.Fatal(err)
	}
	if !denied.IsError || !strings.Contains(denied.Text, toolloop.ErrPathEscape.Error()) {
		t.Fatalf("read_file(hidden) = %+v, want a path escape", denied)
	}

	f.host.setEntries(stageEntries(workflow.StageDesign))
	design := decideBare(t, f.host, acp.ToolCallUpdate{
		ToolCallID: "call-design-notes",
		Name:       toolloop.ReadFileToolName,
		RawInput:   []byte(`{"path":` + quote(notes) + `,"offset":1,"limit":5}`),
	})
	if design.Verdict != agent.VerdictAllow {
		t.Fatalf("design read of an outside file = %d (%s), want allow: the outside gate asks the user", design.Verdict, design.Reason)
	}
}

func quote(value string) string {
	return `"` + strings.ReplaceAll(value, `\`, `\\`) + `"`
}

func TestResearchOutsideRecursiveToolsAskOncePerFolder(t *testing.T) {
	outside := t.TempDir()
	notes := filepath.Join(outside, "notes.txt")
	if err := os.WriteFile(notes, []byte("needle\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	answers := &approver{}
	f := newFixture(t, func(opts *Options) { opts.HasUI = true; opts.Events = answers.sink })
	answers.mu.Lock()
	answers.host = f.host
	answers.mu.Unlock()
	f.host.setEntries(stageEntries(workflow.StageResearch))
	f.host.SetActive([]string{toolloop.ReadToolName, toolloop.ListToolName, toolloop.GlobFilesToolName, toolloop.GrepSearchToolName, workflow.ToolDiscoverWorker})
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{toolloop.GrepSearchToolName, map[string]any{"pattern": "needle", "path": outside}},
		{toolloop.GlobFilesToolName, map[string]any{"pattern": "*", "path": outside}},
	} {
		result, err := callBridgeTool(t, f.host, tc.tool, tc.args)
		if err != nil {
			t.Fatalf("%s: %v", tc.tool, err)
		}
		if result.IsError || !strings.Contains(result.Text, "notes.txt") {
			t.Fatalf("%s outside = %+v, want the file found", tc.tool, result)
		}
	}
	answers.mu.Lock()
	asked := slices.Clone(answers.titles)
	answers.mu.Unlock()
	if len(asked) != 1 {
		t.Fatalf("questions = %q, want one for the folder", asked)
	}
	list, err := callBridgeTool(t, f.host, toolloop.ListToolName, map[string]any{"path": outside})
	if err != nil {
		t.Fatal(err)
	}
	if list.IsError || !strings.Contains(list.Text, "notes.txt") {
		t.Fatalf("ls(outside) = %+v, want notes.txt listed", list)
	}
	read, err := callBridgeTool(t, f.host, toolloop.ReadFileToolName, map[string]any{"path": notes, "offset": 1, "limit": 5})
	if err != nil {
		t.Fatal(err)
	}
	if read.IsError || !strings.Contains(read.Text, "needle") {
		t.Fatalf("read_file(outside) = %+v", read)
	}
}

func TestHomeAgentDirectoryIsRefusedWithoutAsking(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	agentDir := filepath.Join(home, "endmin-agent")
	if err := os.MkdirAll(filepath.Join(agentDir, "workflows"), 0o700); err != nil {
		t.Fatal(err)
	}
	answers := &approver{}
	f := newFixture(t, func(opts *Options) {
		opts.HasUI = true
		opts.Events = answers.sink
		opts.AgentDir = agentDir
	})
	answers.mu.Lock()
	answers.host = f.host
	answers.mu.Unlock()
	if err := f.host.pathAllowed(t.Context(), "~/endmin-agent/workflows/plan.toml", guard.ReadAccess); err == nil {
		t.Fatal("a read of ~/endmin-agent/workflows/plan.toml was allowed, want a refusal")
	}
	answers.mu.Lock()
	asked := len(answers.titles)
	answers.mu.Unlock()
	if asked != 0 {
		t.Fatalf("a read of the agent directory asked the user %d times, want 0", asked)
	}
}

func TestHomePathsAreRefusedWithoutAskingWhenSecret(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	key := filepath.Join(home, ".ssh", "id_rsa")
	if err := os.MkdirAll(filepath.Dir(key), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	answers := &approver{}
	f := newFixture(t, func(opts *Options) { opts.HasUI = true; opts.Events = answers.sink })
	answers.mu.Lock()
	answers.host = f.host
	answers.mu.Unlock()
	if err := f.host.pathAllowed(t.Context(), "~/.ssh/id_rsa", guard.ReadAccess); err == nil {
		t.Fatal("a read of ~/.ssh/id_rsa was allowed, want a refusal")
	}
	answers.mu.Lock()
	asked := len(answers.titles)
	answers.mu.Unlock()
	if asked != 0 {
		t.Fatalf("a read of ~/.ssh/id_rsa asked the user %d times, want 0", asked)
	}
}

func TestHomePathInsideAnAddedDirectoryIsAllowedWithoutAsking(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	notes := filepath.Join(home, "projects", "notes.md")
	if err := os.MkdirAll(filepath.Dir(notes), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(notes, []byte("needle\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	answers := &approver{}
	dirs := []string{filepath.Join(home, "projects")}
	f := newFixture(t, func(opts *Options) {
		opts.HasUI = true
		opts.Events = answers.sink
		opts.AddDirsNow = func() []string { return dirs }
	})
	answers.mu.Lock()
	answers.host = f.host
	answers.mu.Unlock()
	if err := f.host.pathAllowed(t.Context(), "~/projects/notes.md", guard.ReadAccess); err != nil {
		t.Fatalf("a read of ~/projects/notes.md inside an added directory was refused: %v", err)
	}
	answers.mu.Lock()
	asked := len(answers.titles)
	answers.mu.Unlock()
	if asked != 0 {
		t.Fatalf("a read inside an added directory asked the user %d times, want 0", asked)
	}
	read, err := callBridgeTool(t, f.host, toolloop.ReadFileToolName, map[string]any{"path": "~/projects/notes.md"})
	if err != nil {
		t.Fatal(err)
	}
	if read.IsError || !strings.Contains(read.Text, "needle") {
		t.Fatalf("read_file(~/projects/notes.md) = %+v, want the file content", read)
	}
	answers.mu.Lock()
	asked = len(answers.titles)
	answers.mu.Unlock()
	if asked != 0 {
		t.Fatalf("read_file(~/projects/notes.md) asked the user %d times, want 0", asked)
	}
}

func TestHomePathOutsideTheAddedDirectoryIsAsked(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	notes := filepath.Join(home, "elsewhere", "notes.md")
	if err := os.MkdirAll(filepath.Dir(notes), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(notes, []byte("needle\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	answers := &approver{}
	dirs := []string{filepath.Join(home, "projects")}
	f := newFixture(t, func(opts *Options) {
		opts.HasUI = true
		opts.Events = answers.sink
		opts.AddDirsNow = func() []string { return dirs }
	})
	answers.mu.Lock()
	answers.host = f.host
	answers.mu.Unlock()
	if err := f.host.pathAllowed(t.Context(), "~/elsewhere/notes.md", guard.ReadAccess); err != nil {
		t.Fatalf("a read of ~/elsewhere/notes.md was refused: %v", err)
	}
	answers.mu.Lock()
	asked := len(answers.titles)
	answers.mu.Unlock()
	if asked != 1 {
		t.Fatalf("a read of ~/elsewhere/notes.md outside the added directory asked the user %d times, want 1", asked)
	}
}

func TestResearchOutsidePseudoFilesRefused(t *testing.T) {
	if _, err := os.Stat("/proc/self/environ"); err != nil {
		t.Skip("the pseudo filesystem is unavailable")
	}
	f := newFixture(t, nil)
	f.host.setEntries(stageEntries(workflow.StageResearch))
	result, err := callBridgeTool(t, f.host, toolloop.ReadFileToolName, map[string]any{"path": "/proc/self/environ", "offset": 1, "limit": 5})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || !strings.Contains(result.Text, toolloop.ErrPathEscape.Error()) {
		t.Fatalf("read_file(/proc/self/environ) = %+v, want a path escape", result)
	}
	decision := decideBare(t, f.host, acp.ToolCallUpdate{
		ToolCallID: "call-pseudo",
		Name:       toolloop.ReadFileToolName,
		RawInput:   []byte(`{"path":"/proc/self/environ"}`),
	})
	if decision.Verdict == agent.VerdictAllow {
		t.Fatalf("policy allowed /proc/self/environ")
	}
}

func TestObserveUsageFeedsFastExecuteTokens(t *testing.T) {
	f := newFixture(t, nil)
	host := f.host
	marker := spec.Marker{ID: "run-AbCdEf", Stage: workflow.StageExecute}
	raw, err := json.Marshal(marker)
	if err != nil {
		t.Fatal(err)
	}
	host.setEntries([]spec.Entry{{Type: workflow.MarkerType, Data: raw}})
	store, err := workflow.Open(host.opts.AgentDir, coding.Contracts())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.SaveState(marker.ID, workflow.State{SessionID: host.SessionID(), Stage: workflow.StageExecute, Fast: true}); err != nil {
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
	host.queue.BeginPrompt(nil)
	defer host.queue.EndPrompt()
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
	store, err := workflow.Open(f.host.opts.AgentDir, coding.Contracts())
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
// primary pool is enough, and a pool with none reports *ErrLeadModel.
func TestPreflightPrimaryUniformAcrossBackends(t *testing.T) {
	cfg := uniformConfig()
	cfg.Roles = map[spec.Role][]string{
		spec.Home: {"api-prov/api-model", "antigravity/gemini-4-neon-high", "claude-acp/sonnet"},
	}
	registry := agent.NewBackendRegistry(agent.BackendDeps{
		Config:  cfg,
		Secrets: testSecrets{},
		LookPath: func(string) (string, error) {
			return "/bin/agent", nil
		},
	})
	runnable := registry.Runnable(t.Context())

	if err := preflightLead(t.Context(), cfg, spec.Home, "", runnable); err != nil {
		t.Fatalf("preflight across api, antigravity and acp models: %v", err)
	}

	// A primary pool whose only model resolves to an unknown provider has
	// nothing runnable.
	broken := cfg
	broken.Roles = map[spec.Role][]string{spec.Home: {"nobody/no-such-model"}}
	err := preflightLead(t.Context(), broken, spec.Home, "", runnable)
	var primaryErr *ErrLeadModel
	if !errors.As(err, &primaryErr) {
		t.Fatalf("preflight with no runnable model: got %v, want *ErrLeadModel", err)
	}
	if len(primaryErr.Attempts) != 1 || primaryErr.Attempts[0].Model != "nobody/no-such-model" {
		t.Fatalf("attempts: %+v", primaryErr.Attempts)
	}
	if !strings.Contains(err.Error(), "Home model: no runnable model") {
		t.Fatalf("error = %q", err.Error())
	}

	// An empty pool is a preflight failure too, reported without attempts.
	failed := preflightLead(t.Context(), uniformConfig(), spec.Home, "", runnable)
	var emptyErr *ErrLeadModel
	if !errors.As(failed, &emptyErr) || len(emptyErr.Attempts) != 0 {
		t.Fatalf("empty pool: got %v, want *ErrLeadModel without attempts", failed)
	}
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
	case strings.HasPrefix(modelKey, "gemini-"):
		return "antigravity", modelKey, nil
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
func (m *staticRuntimeManager) Runnable(context.Context) failover.Runnable {
	return nil
}

func (m *staticRuntimeManager) started(key string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.starts[key]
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

// A session that is resumed gets its model by the agent's own name, as a new
// one does: agy knows gemini-x, not antigravity/gemini-x.
func TestAResumedSessionGetsTheModelByTheAgentsName(t *testing.T) {
	mgr := newStaticRuntimeManager(t, poolDefaultKey, "antigravity")
	mgr.hosts["antigravity"].SetScript(testkit.Script{KnownSessions: []string{"session-old"}})
	host := newPoolHost(t, mgr)
	host.sess.setModel("antigravity/gemini-x")
	if _, err := host.NewSession(t.Context(), spec.NewSessionSpec{ResumeID: "session-old"}); err != nil {
		t.Fatal(err)
	}
	session, err := host.sess.currentSession()
	if err != nil || session.ID() != "session-old" || session.Model() != "gemini-x" {
		t.Fatalf("session %v on %q, %v", session.ID(), session.Model(), err)
	}
}

func TestAResumedRunIsToldOfTheBackgroundJobsTheRestartCutOff(t *testing.T) {
	log := &eventLog{}
	f := resumeFixture(t, log, knownResumeHost, func(opts *Options) {
		opts.Resume = &HostResume{SessionID: resumeSession, Entries: stageEntries(workflow.StageExecute), Interrupted: true, Jobs: []string{"implement_worker"}}
	})
	store := resumeStore(t, f)
	seedResumeRun(t, store, workflow.State{SessionID: resumeSession, Stage: workflow.StageExecute, Attempt: 1})
	if err := f.host.Resume(); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.Prompts()) > 0 }, "a prompt after the restore")
	prompts := testkit.PromptTexts(f.fake.Prompts())
	if !strings.Contains(prompts[0], "implement_worker") || !strings.Contains(prompts[0], "will never come") {
		t.Fatalf("prompts = %q, want the model told the worker was cut off", prompts)
	}
}
