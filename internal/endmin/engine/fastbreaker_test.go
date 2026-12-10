package engine_test

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/endmintest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/vfs"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker/workertest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

func startFastExecute(t *testing.T, e *env) string {
	t.Helper()
	return startFastExecuteWith(t, e, nil)
}

func startFastExecuteWith(t *testing.T, e *env, before func()) string {
	t.Helper()
	id := e.startResearch(startPrompt)
	e.receipt(id, "discover", e.store.ArtifactPath(id, workflow.StageResearch))
	doc := handoffMarkdown(t, workflow.StageResearch, "# Findings") + "\n\n## Plan\n\nEdit retry.go, then run go test ./...\n"
	if before != nil {
		before()
	}
	res, err := e.execute("workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"fast"}`, doc))
	must(t, err)
	if res.IsError || !res.Terminate {
		t.Fatalf("fast handoff = %+v, want a terminating success", res)
	}
	e.nextAuto()
	e.beginStage()
	st := e.readState(id)
	if st.Stage != workflow.StageExecute || !st.Fast {
		t.Fatalf("state after a fast Research handoff = %+v, want a fast Execute", st)
	}
	return id
}

func newFastBreakerEnv(t *testing.T, breaker modelconfig.FastBreaker) *env {
	t.Helper()
	models := endmintest.TestPrefs()
	models.FastBreaker = &breaker
	return newEnvWithModels(t, models)
}

func fastToolCall(e *env) *workflow.Block {
	block, _ := e.engine.OnToolCall(e.ctx, engine.ToolCallEvent{ToolName: "bash", Input: map[string]any{"command": "go test ./..."}})
	return block
}

func expectBlock(t *testing.T, block *workflow.Block, want string) {
	t.Helper()
	if block == nil || !block.Block || block.Reason != want {
		t.Fatalf("block = %+v, want %q", block, want)
	}
}

func fastStopPath(e *env, id string) string {
	return filepath.Join(e.store.RunDir(id), "fast-stop.md")
}

func fastStoppedReason(e *env, id, reason string, target int) string {
	return fmt.Sprintf(workflow.ErrFastBreakerFmt, reason, workflow.Stages[target].Label, fastStopPath(e, id))
}

func expectFastTrip(t *testing.T, e *env, id, reason string, target int) workflow.State {
	t.Helper()
	st := e.readState(id)
	if !st.FastTripped || st.FastReason != reason || st.Jump == nil || *st.Jump != target {
		t.Fatalf("state after the trip = %+v, want tripped with jump %d", st, target)
	}
	brief := fmt.Sprintf(workflow.FastStopBriefFmt, reason, fastStopPath(e, id))
	if got := e.readFile(filepath.Join(e.store.RunDir(id), "overrides.md")); !strings.Contains(got, brief) {
		t.Fatalf("overrides.md = %q, want the trip brief %q", got, brief)
	}
	expectBlock(t, fastToolCall(e), fastStoppedReason(e, id, reason, target))
	return st
}

func expectFastBreakerEvent(t *testing.T, e *env, reason, target string, tokens, context int64, turns int) {
	t.Helper()
	for _, event := range e.events {
		if event.Kind != engine.EventFastBreaker {
			continue
		}
		data, ok := event.Data.(engine.FastBreakerData)
		if !ok || data.Stage != "execute" || data.Level != "red" || data.Reason != reason || data.Target != target || data.Tokens != tokens || data.Context != context || data.Turns != turns {
			t.Fatalf("fast breaker event = %+v", event.Data)
		}
		return
	}
	t.Fatalf("events = %v, want %s", e.eventKinds(), engine.EventFastBreaker)
}

func TestFastBreakerYellowByContextSteersOnce(t *testing.T) {
	e := newEnv(t)
	id := startFastExecute(t, e)
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 32000})
	reason := "context reached 32000 tokens, the 32000-token yellow limit"
	st := e.readState(id)
	if !st.FastYellow || st.FastWarned || st.FastTripped || st.FastContext != 32000 {
		t.Fatalf("state after yellow usage = %+v", st)
	}
	e.expectNotify("warning", fmt.Sprintf(workflow.NotifyFastYellowFmt, reason))
	expectBlock(t, fastToolCall(e), fmt.Sprintf(workflow.ErrFastYellowFmt, reason))
	st = e.readState(id)
	if !st.FastWarned || st.FastTripped || st.FastTurns != 1 {
		t.Fatalf("state after the steering block = %+v", st)
	}
	if block := fastToolCall(e); block != nil {
		t.Fatalf("a call after the yellow steering = %+v, want allowed", block)
	}
	if st := e.readState(id); st.FastTripped || st.FastTurns != 2 {
		t.Fatalf("state after a passing call = %+v", st)
	}
}

func TestFastBreakerRedByContextReturnsToDesign(t *testing.T) {
	e := newEnv(t)
	id := startFastExecute(t, e)
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000, CompletionTokens: 10})
	reason := "context reached 64000 tokens, the 64000-token red limit"
	st := expectFastTrip(t, e, id, reason, workflow.StageDesign)
	if st.FastTokens != 64010 || st.FastContext != 64000 || st.FastTurns != 0 {
		t.Fatalf("state after the trip = %+v", st)
	}
	e.expectNotify("warning", fmt.Sprintf(workflow.NotifyFastBreakerFmt, reason, "Design"))
	expectFastBreakerEvent(t, e, reason, "design", 64010, 64000, 0)
	if block, _ := e.engine.OnToolCall(e.ctx, engine.ToolCallEvent{ToolName: "workflow_control"}); block != nil {
		t.Fatalf("workflow_control after the trip = %+v, want allowed", block)
	}
	e.nextAuto()
	e.expectNotify("info", "Switching to Design as requested.")
	e.beginStage()
	st = e.readState(id)
	if st.Stage != workflow.StageDesign || st.Fast || !st.NoFast {
		t.Fatalf("state after the trip transition = %+v, want Design with NoFast", st)
	}
	if marker := e.marker(); marker.Stage != workflow.StageDesign {
		t.Fatalf("marker = %+v, want Design", marker)
	}
}

func TestFastBreakerTrippedHandoffRejectedAndControlJumpAccepted(t *testing.T) {
	e := newEnv(t)
	id := startFastExecute(t, e)
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000})
	reason := "context reached 64000 tokens, the 64000-token red limit"
	expectFastTrip(t, e, id, reason, workflow.StageDesign)
	for _, tool := range []string{"bash", "workflow_handoff", "mwp_handoff"} {
		expectBlock(t, func() *workflow.Block {
			block, _ := e.engine.OnToolCall(e.ctx, engine.ToolCallEvent{ToolName: tool})
			return block
		}(), fastStoppedReason(e, id, reason, workflow.StageDesign))
	}
	for _, tool := range []string{"workflow_control", "mwp_control"} {
		if block, _ := e.engine.OnToolCall(e.ctx, engine.ToolCallEvent{ToolName: tool}); block != nil {
			t.Fatalf("%s after the trip = %+v, want allowed", tool, block)
		}
	}
	e.receipt(id, "implement", e.store.ArtifactPath(id, workflow.StageExecute))
	_, err := e.execute("workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"done"}`, handoffMarkdown(t, workflow.StageExecute, "# Executed")))
	expectError(t, err, fmt.Sprintf(workflow.ErrFastTrippedFmt, "Design"))
	res, err := e.execute("workflow_control", `{"action":"jump","stage":"plan","brief":"Keep the retry change, then plan the verification."}`)
	must(t, err)
	if res.Text != "Switching to Plan when this turn settles. Stop now." || !res.Terminate {
		t.Fatalf("jump to plan = %+v", res)
	}
	st := e.readState(id)
	if st.Jump == nil || *st.Jump != workflow.StagePlan {
		t.Fatalf("state after the jump = %+v, want Jump Plan", st)
	}
	e.nextAuto()
	e.expectNotify("info", "Switching to Plan as requested.")
	e.beginStage()
	st = e.readState(id)
	if st.Stage != workflow.StagePlan || st.Fast || !st.NoFast {
		t.Fatalf("state after the jump transition = %+v, want Plan with NoFast", st)
	}
}

func TestFastBreakerNoFastRecoveryRejectsFastResearchHandoff(t *testing.T) {
	e := newEnv(t)
	id := startFastExecute(t, e)
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000})
	reason := "context reached 64000 tokens, the 64000-token red limit"
	expectFastTrip(t, e, id, reason, workflow.StageDesign)
	e.nextAuto()
	e.beginStage()
	if st := e.readState(id); st.Stage != workflow.StageDesign || !st.NoFast {
		t.Fatalf("state after the trip transition = %+v, want Design with NoFast", st)
	}
	if res := e.handoff("# Blocked", "blocked"); !res.Terminate {
		t.Fatalf("design blocked handoff = %+v, want a terminating reply", res)
	}
	e.nextAuto()
	e.beginStage()
	st := e.readState(id)
	if st.Stage != workflow.StageResearch || !st.NoFast || st.Recoveries != 1 {
		t.Fatalf("state after the blocked design = %+v, want a recovery Research with NoFast", st)
	}
	e.receipt(id, "discover", e.store.ArtifactPath(id, workflow.StageResearch))
	doc := handoffMarkdown(t, workflow.StageResearch, "# Findings")
	_, err := e.execute("workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"fast"}`, doc))
	expectError(t, err, workflow.ErrFastDisabled)
	res, err := e.execute("workflow_handoff", fmt.Sprintf(`{"markdown":%q,"outcome":"advance"}`, doc))
	must(t, err)
	if res.IsError || !res.Terminate {
		t.Fatalf("advance handoff in the recovery pass = %+v, want a terminating success", res)
	}
}

func TestFastBreakerRedByTurnsWithoutUsage(t *testing.T) {
	e := newEnv(t)
	id := startFastExecute(t, e)
	for turn := 1; turn < 12; turn++ {
		if block := fastToolCall(e); block != nil {
			t.Fatalf("turn %d = %+v, want allowed", turn, block)
		}
	}
	yellow := "12 tool turns, the 12-turn yellow limit"
	expectBlock(t, fastToolCall(e), fmt.Sprintf(workflow.ErrFastYellowFmt, yellow))
	for turn := 13; turn < 24; turn++ {
		if block := fastToolCall(e); block != nil {
			t.Fatalf("turn %d = %+v, want allowed", turn, block)
		}
	}
	red := "24 tool turns, the 24-turn red limit"
	expectBlock(t, fastToolCall(e), fastStoppedReason(e, id, red, workflow.StageDesign))
	e.expectNotify("warning", fmt.Sprintf(workflow.NotifyFastBreakerFmt, red, "Design"))
	st := e.readState(id)
	if !st.FastTripped || st.FastReason != red || st.FastTurns != 24 || st.FastTokens != 0 || st.FastContext != 0 || st.Jump == nil || *st.Jump != workflow.StageDesign {
		t.Fatalf("state after the turn trip = %+v", st)
	}
	if got := e.readFile(filepath.Join(e.store.RunDir(id), "overrides.md")); !strings.Contains(got, fmt.Sprintf(workflow.FastStopBriefFmt, red, fastStopPath(e, id))) {
		t.Fatalf("overrides.md = %q, want the trip brief", got)
	}
}

func TestFastBreakerTripsOnSpendBudget(t *testing.T) {
	e := newFastBreakerEnv(t, modelconfig.FastBreaker{SpendBudget: 1000})
	id := startFastExecute(t, e)
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 500})
	st := e.readState(id)
	if st.FastTripped || !st.FastYellow || st.FastTokens != 500 {
		t.Fatalf("state at half spend = %+v", st)
	}
	e.expectNotify("warning", fmt.Sprintf(workflow.NotifyFastYellowFmt, "500 tokens spent, half of the 1000-token budget"))
	expectBlock(t, fastToolCall(e), fmt.Sprintf(workflow.ErrFastYellowFmt, "500 tokens spent, half of the 1000-token budget"))
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 500})
	reason := "1000 tokens spent, the 1000-token budget"
	st = expectFastTrip(t, e, id, reason, workflow.StageDesign)
	if st.FastTokens != 1000 {
		t.Fatalf("state over the spend budget = %+v", st)
	}
}

func TestFastBreakerRedStagePlan(t *testing.T) {
	e := newFastBreakerEnv(t, modelconfig.FastBreaker{RedStage: modelconfig.FastStagePlan})
	id := startFastExecute(t, e)
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000})
	reason := "context reached 64000 tokens, the 64000-token red limit"
	expectFastTrip(t, e, id, reason, workflow.StagePlan)
	e.expectNotify("warning", fmt.Sprintf(workflow.NotifyFastBreakerFmt, reason, "Plan"))
	expectFastBreakerEvent(t, e, reason, "plan", 64000, 64000, 0)
	e.nextAuto()
	e.beginStage()
	st := e.readState(id)
	if st.Stage != workflow.StagePlan || st.Fast || !st.NoFast {
		t.Fatalf("state after a redStage plan trip = %+v, want Plan with NoFast", st)
	}
}

func TestFastBreakerScalesContextThresholdsToWindow(t *testing.T) {
	e := newEnv(t)
	id := startFastExecute(t, e)
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 16000, ContextWindow: 32000})
	st := e.readState(id)
	if !st.FastYellow || st.FastTripped {
		t.Fatalf("state at half the window = %+v, want yellow", st)
	}
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 25600, ContextWindow: 32000})
	reason := "context reached 25600 tokens, the 25600-token red limit"
	st = expectFastTrip(t, e, id, reason, workflow.StageDesign)
	if st.FastWindow != 32000 {
		t.Fatalf("fast window = %d, want 32000", st.FastWindow)
	}
}

func TestFastBreakerPersistsWindowForToolPath(t *testing.T) {
	e := newEnv(t)
	id := startFastExecute(t, e)
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 1000, ContextWindow: 40000})
	if st := e.readState(id); st.FastWindow != 40000 || st.FastTripped {
		t.Fatalf("state after a usage event with a window = %+v", st)
	}
	_, err := e.store.UpdateState(id, func(st *workflow.State) { st.FastContext = 30000 })
	must(t, err)
	expectBlock(t, fastToolCall(e), fmt.Sprintf(workflow.ErrFastYellowFmt, "context reached 30000 tokens, the 20000-token yellow limit"))
	if st := e.readState(id); st.FastWindow != 40000 || st.FastTripped {
		t.Fatalf("state after the tool path = %+v, want the persisted window", st)
	}
}

func TestFastBreakerWarnModeNeverTrips(t *testing.T) {
	e := newFastBreakerEnv(t, modelconfig.FastBreaker{Mode: modelconfig.GateWarn})
	id := startFastExecute(t, e)
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 32000})
	yellow := "context reached 32000 tokens, the 32000-token yellow limit"
	expectBlock(t, fastToolCall(e), fmt.Sprintf(workflow.ErrFastYellowFmt, yellow))
	if block := fastToolCall(e); block != nil {
		t.Fatalf("a second yellow call = %+v, want allowed", block)
	}
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000})
	red := "context reached 64000 tokens, the 64000-token red limit"
	e.expectNotify("warning", fmt.Sprintf(workflow.NotifyFastWarnFmt, red, "Design"))
	expectBlock(t, fastToolCall(e), fmt.Sprintf(workflow.ErrFastWarnFmt, red, "Design"))
	if block := fastToolCall(e); block != nil {
		t.Fatalf("a second red call = %+v, want allowed", block)
	}
	st := e.readState(id)
	if st.FastTripped || st.FastReason != red || st.Jump != nil {
		t.Fatalf("warn mode state = %+v, want no trip", st)
	}
	e.settle()
	if last := e.lastMessage(); last.Text == "/workflow-next --auto" {
		t.Fatalf("warn mode sent %q, want no automatic transition", last.Text)
	}
}

func TestFastBreakerOffModeDoesNothing(t *testing.T) {
	e := newFastBreakerEnv(t, modelconfig.FastBreaker{Mode: modelconfig.GateOff})
	id := startFastExecute(t, e)
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000})
	for range 30 {
		if block := fastToolCall(e); block != nil {
			t.Fatalf("off mode block = %+v, want allowed", block)
		}
	}
	st := e.readState(id)
	if st.FastTokens != 0 || st.FastTurns != 0 || st.FastTripped || st.FastYellow || st.Jump != nil {
		t.Fatalf("off mode state = %+v, want untouched", st)
	}
	if strings.Contains(strings.Join(e.eventKinds(), ","), engine.EventFastBreaker) {
		t.Fatalf("events = %v, want no fast breaker", e.eventKinds())
	}
}

func TestFastBreakerLeavesNonFastExecuteUntouched(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	if st := e.readState(id); st.Fast {
		t.Fatalf("state = %+v, want a non-fast Execute", st)
	}
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000})
	for range 30 {
		if block := fastToolCall(e); block != nil {
			t.Fatalf("a non-fast call = %+v, want allowed", block)
		}
	}
	st := e.readState(id)
	if st.FastTokens != 0 || st.FastTurns != 0 || st.FastContext != 0 || st.FastTripped || st.Jump != nil {
		t.Fatalf("state after non-fast usage = %+v, want no fast accounting", st)
	}
	if strings.Contains(strings.Join(e.eventKinds(), ","), engine.EventFastBreaker) {
		t.Fatalf("events = %v, want no fast breaker", e.eventKinds())
	}
}

func TestFastBreakerHonorsConfigOverrides(t *testing.T) {
	e := newFastBreakerEnv(t, modelconfig.FastBreaker{YellowTokens: 100, RedTokens: 200, YellowTurns: 2, RedTurns: 4, SpendBudget: 10000})
	id := startFastExecute(t, e)
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 100})
	if st := e.readState(id); !st.FastYellow || st.FastTripped {
		t.Fatalf("state at the custom yellow = %+v", st)
	}
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 200})
	reason := "context reached 200 tokens, the 200-token red limit"
	expectFastTrip(t, e, id, reason, workflow.StageDesign)
}

func TestFastBreakerHonorsTurnOverrides(t *testing.T) {
	e := newFastBreakerEnv(t, modelconfig.FastBreaker{YellowTurns: 2, RedTurns: 4})
	id := startFastExecute(t, e)
	if block := fastToolCall(e); block != nil {
		t.Fatalf("turn 1 = %+v, want allowed", block)
	}
	expectBlock(t, fastToolCall(e), fmt.Sprintf(workflow.ErrFastYellowFmt, "2 tool turns, the 2-turn yellow limit"))
	if block := fastToolCall(e); block != nil {
		t.Fatalf("turn 3 = %+v, want allowed", block)
	}
	red := "4 tool turns, the 4-turn red limit"
	expectBlock(t, fastToolCall(e), fastStoppedReason(e, id, red, workflow.StageDesign))
	st := e.readState(id)
	if !st.FastTripped || st.Jump == nil || *st.Jump != workflow.StageDesign {
		t.Fatalf("state after the custom turn trip = %+v", st)
	}
}

func TestFastBreakerSettleAfterTripSendsNextAuto(t *testing.T) {
	e := newEnv(t)
	id := startFastExecute(t, e)
	_, err := e.store.UpdateState(id, func(st *workflow.State) {
		st.FastTripped = true
		st.FastReason = "context reached 64000 tokens, the 64000-token red limit"
		st.Jump = new(workflow.StageDesign)
	})
	must(t, err)
	e.settle()
	e.expectMessage("/workflow-next --auto", true)
}

type fastGitState struct {
	stash    string
	status   string
	diffStat string
	diffName string
	fail     bool
}

func useFastGit(e *env, state *fastGitState) {
	e.runner.Handler = func(call workertest.Call) (worker.Result, error) {
		if call.Name != "git" || len(call.Args) == 0 {
			return e.route(call)
		}
		args := call.Args
		switch {
		case slices.Equal(args, []string{"stash", "create"}):
			if state.fail {
				return worker.Result{Code: 1, Stderr: "cannot stash"}, nil
			}
			return workertest.OK(state.stash), nil
		case slices.Equal(args, []string{"rev-parse", "HEAD"}):
			if state.fail {
				return worker.Result{Code: 128, Stderr: "not a git repository"}, nil
			}
			return workertest.OK("head123\n"), nil
		case args[0] == "status":
			if state.fail {
				return worker.Result{Code: 128, Stderr: "not a git repository"}, nil
			}
			return workertest.OK(state.status), nil
		case args[0] == "diff" && slices.Contains(args, "--stat"):
			if state.fail {
				return worker.Result{Code: 128, Stderr: "bad revision"}, nil
			}
			return workertest.OK(state.diffStat), nil
		case args[0] == "diff" && slices.Contains(args, "--name-status"):
			if state.fail {
				return worker.Result{Code: 128, Stderr: "bad revision"}, nil
			}
			return workertest.OK(state.diffName), nil
		}
		return e.route(call)
	}
}

func TestFastExecuteStartCapturesBaseline(t *testing.T) {
	e := newEnv(t)
	git := &fastGitState{stash: "stash123\n", status: "?? old.txt\n M retry.go\n"}
	id := startFastExecuteWith(t, e, func() { useFastGit(e, git) })
	data := e.readFile(filepath.Join(e.store.RunDir(id), "fast-baseline.json"))
	if !strings.Contains(data, `"stash123"`) || !strings.Contains(data, "old.txt") {
		t.Fatalf("baseline = %q, want the stash ref and the untracked file", data)
	}
	if !strings.Contains(data, `"capturedAt"`) {
		t.Fatalf("baseline = %q, want the capture time", data)
	}
	if strings.Contains(data, "retry.go") {
		t.Fatalf("baseline = %q, want only untracked entries", data)
	}
}

func TestFastExecuteStartBaselineFallsBackToHead(t *testing.T) {
	e := newEnv(t)
	id := startFastExecuteWith(t, e, func() { useFastGit(e, &fastGitState{status: ""}) })
	data := e.readFile(filepath.Join(e.store.RunDir(id), "fast-baseline.json"))
	if !strings.Contains(data, `"head123"`) {
		t.Fatalf("baseline = %q, want the HEAD fallback", data)
	}
}

func TestFastStopReportForForcedTrip(t *testing.T) {
	e := newEnv(t)
	git := &fastGitState{
		stash:    "base123\n",
		status:   "?? old.txt\n M retry.go\n",
		diffStat: " retry.go | 2 +-\n 1 file changed, 1 insertion(+), 1 deletion(-)\n",
		diffName: "M\tretry.go\n",
	}
	id := startFastExecuteWith(t, e, func() { useFastGit(e, git) })
	git.status = "?? old.txt\n?? new.go\n M retry.go\n"
	output := e.store.StageOutput(id, workflow.StageExecute)
	must(t, e.store.WriteFile(filepath.Join(output, "implement.md"), []byte("Model: x\n\nChanged retry.go and added the backoff.\n"), 0o600))
	must(t, e.store.WriteFile(e.store.ArtifactPath(id, workflow.StageExecute), []byte("Notes: retry.go compiles, the retry test still fails.\n"), 0o600))
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000})
	report := e.readFile(fastStopPath(e, id))
	for _, want := range []string{
		"# Fast stop 1",
		"## What happened",
		"forced the jump out of Execute",
		"context reached 64000 tokens",
		"- Counters: context 64000 tokens, 0 tool turns, 64000 tokens spent",
		"- Yellow thresholds: context 32000 tokens, 12 turns",
		"- Red thresholds: context 64000 tokens, 24 turns",
		"## Fast plan",
		e.store.ArtifactPath(id, workflow.StageResearch),
		e.store.ArtifactPath(id, workflow.StagePlan),
		"## Work already done",
		"Changed retry.go and added the backoff.",
		"Baseline: base123",
		"M\tretry.go",
		"New untracked files since the baseline:\nnew.go",
		"Notes: retry.go compiles, the retry test still fails.",
		"## What the next stage must do",
	} {
		if !strings.Contains(report, want) {
			t.Fatalf("fast-stop.md missing %q:\n%s", want, report)
		}
	}
	if strings.Contains(report, "old.txt") {
		t.Fatalf("fast-stop.md lists a pre-existing untracked file:\n%s", report)
	}
	if got := e.readFile(filepath.Join(e.store.RunDir(id), "overrides.md")); !strings.Contains(got, fastStopPath(e, id)) {
		t.Fatalf("overrides.md = %q, want the report path", got)
	}
}

func TestFastStopReportOnAgentControlJump(t *testing.T) {
	e := newEnv(t)
	id := startFastExecuteWith(t, e, func() { useFastGit(e, &fastGitState{stash: "base123\n"}) })
	brief := "Keep the retry change, then plan the verification."
	res, err := e.execute("workflow_control", fmt.Sprintf(`{"action":"jump","stage":"plan","brief":%q}`, brief))
	must(t, err)
	if !res.Terminate {
		t.Fatalf("jump = %+v, want a terminating reply", res)
	}
	report := e.readFile(fastStopPath(e, id))
	for _, want := range []string{
		"# Fast stop 1",
		"called workflow_control and jumped to Plan",
		"Agent brief: " + brief,
		"- Return target: Plan",
		"no design.md",
		"research.md and this report are the design input",
	} {
		if !strings.Contains(report, want) {
			t.Fatalf("fast-stop.md missing %q:\n%s", want, report)
		}
	}
}

func TestFastStopReportAppendsASecondSection(t *testing.T) {
	e := newEnv(t)
	id := startFastExecuteWith(t, e, func() { useFastGit(e, &fastGitState{stash: "base123\n"}) })
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000})
	_, err := e.execute("workflow_control", `{"action":"jump","stage":"plan","brief":"Verify the retry edit before planning."}`)
	must(t, err)
	report := e.readFile(fastStopPath(e, id))
	if got := strings.Count(report, "# Fast stop "); got != 2 {
		t.Fatalf("fast-stop.md has %d sections, want 2:\n%s", got, report)
	}
	if !strings.Contains(report, "# Fast stop 2") || !strings.Contains(report, "Agent brief: Verify the retry edit before planning.") {
		t.Fatalf("fast-stop.md = %q, want the appended section", report)
	}
}

func TestFastStopReportSurvivesGitFailures(t *testing.T) {
	e := newEnv(t)
	id := startFastExecuteWith(t, e, func() { useFastGit(e, &fastGitState{fail: true}) })
	if _, err := e.store.Stat(filepath.Join(e.store.RunDir(id), "fast-baseline.json")); err == nil {
		t.Fatalf("baseline was written despite failing git calls")
	}
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000})
	report := e.readFile(fastStopPath(e, id))
	if !strings.Contains(report, "unavailable:") {
		t.Fatalf("fast-stop.md = %q, want unavailable git details", report)
	}
	st := e.readState(id)
	if !st.FastTripped || st.Jump == nil || *st.Jump != workflow.StageDesign {
		t.Fatalf("state after a failed git report = %+v, want the trip", st)
	}
}

func TestFastImplementReportsRespectBaselineCapture(t *testing.T) {
	e := newEnv(t)
	id := startFastExecuteWith(t, e, func() { useFastGit(e, &fastGitState{stash: "base123\n"}) })
	output := e.store.StageOutput(id, workflow.StageExecute)
	old := filepath.Join(output, "implement-old.md")
	stale := time.Now().Add(-2 * time.Hour)
	must(t, e.store.FS.WriteTree([]vfs.Entry{{Path: old, Data: []byte("Old report body.\n"), Mode: 0o600, MTime: stale}}))
	fresh := filepath.Join(output, "implement-fresh.md")
	must(t, e.store.WriteFile(fresh, []byte("Fresh report body.\n"), 0o600))
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000})
	report := e.readFile(fastStopPath(e, id))
	if strings.Contains(report, "Old report body.") || strings.Contains(report, "implement-old.md") {
		t.Fatalf("fast-stop.md includes a report older than the baseline:\n%s", report)
	}
	if !strings.Contains(report, "Fresh report body.") {
		t.Fatalf("fast-stop.md is missing the report written after the baseline:\n%s", report)
	}
}

func TestFastImplementReportsWithoutBaselineKeepAll(t *testing.T) {
	e := newEnv(t)
	id := startFastExecuteWith(t, e, func() { useFastGit(e, &fastGitState{fail: true}) })
	output := e.store.StageOutput(id, workflow.StageExecute)
	old := filepath.Join(output, "implement-old.md")
	stale := time.Now().Add(-2 * time.Hour)
	must(t, e.store.FS.WriteTree([]vfs.Entry{{Path: old, Data: []byte("Old report body.\n"), Mode: 0o600, MTime: stale}}))
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000})
	report := e.readFile(fastStopPath(e, id))
	if !strings.Contains(report, "Old report body.") {
		t.Fatalf("fast-stop.md is missing a report written without a baseline:\n%s", report)
	}
}

func TestKickoffNamesTheFastStopReport(t *testing.T) {
	e := newEnv(t)
	id := startFastExecuteWith(t, e, func() { useFastGit(e, &fastGitState{stash: "base123\n"}) })
	path := fastStopPath(e, id)
	must(t, e.store.WriteFile(path, []byte("# Fast stop 1\n"), 0o600))
	kickoff, err := e.store.Kickoff(id, workflow.StagePlan, nil)
	must(t, err)
	if !strings.Contains(kickoff, fmt.Sprintf(workflow.KickoffFastStopFmt, path)) {
		t.Fatalf("kickoff = %q, want the fast-stop report", kickoff)
	}
	if problem := e.store.StageReadProblem(e.fake.Cwd(), e.marker(), path); problem != "" {
		t.Fatalf("StageReadProblem = %q, want the report readable", problem)
	}
}
