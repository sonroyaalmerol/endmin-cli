package engine_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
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
		if len(args) >= 2 && args[0] == "-c" && args[1] == "core.quotePath=false" {
			args = args[2:]
		}
		if len(args) == 0 {
			return e.route(call)
		}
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
	git := &fastGitState{stash: "stash123\n", status: "?? old.txt\x00 M retry.go\x00"}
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
		status:   "?? old.txt\x00 M retry.go\x00",
		diffStat: " retry.go | 2 +-\n 1 file changed, 1 insertion(+), 1 deletion(-)\n",
		diffName: "M\x00retry.go\x00",
	}
	id := startFastExecuteWith(t, e, func() { useFastGit(e, git) })
	git.status = "?? old.txt\x00?? new.go\x00 M retry.go\x00"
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

func countNextAuto(e *env) int {
	count := 0
	for _, message := range e.messages() {
		if message.Text == engine.NextAuto {
			count++
		}
	}
	return count
}

func TestFastBreakerIdleUsageTripSendsNextAutoOnce(t *testing.T) {
	e := newEnv(t)
	startFastExecute(t, e)
	base := countNextAuto(e)
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000})
	if got := countNextAuto(e) - base; got != 1 {
		t.Fatalf("next-auto sends after an idle trip = %d, want 1", got)
	}
	e.settle()
	if got := countNextAuto(e) - base; got != 1 {
		t.Fatalf("next-auto sends after a following settle = %d, want 1", got)
	}
}

func TestFastBreakerBusyUsageTripWaitsForSettle(t *testing.T) {
	e := newEnv(t)
	startFastExecute(t, e)
	base := countNextAuto(e)
	e.fake.SetIdle(false)
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000})
	if got := countNextAuto(e) - base; got != 0 {
		t.Fatalf("next-auto sends while the host is busy = %d, want 0", got)
	}
	if st := e.readState(e.marker().ID); !st.FastTripped {
		t.Fatalf("state after a busy trip = %+v, want tripped", st)
	}
	e.fake.SetIdle(true)
	e.settle()
	if got := countNextAuto(e) - base; got != 1 {
		t.Fatalf("next-auto sends after the settle = %d, want 1", got)
	}
	e.settle()
	if got := countNextAuto(e) - base; got != 1 {
		t.Fatalf("next-auto sends after a duplicate settle = %d, want 1", got)
	}
}

func TestFastStopReportDetectsBaselineUntrackedChanges(t *testing.T) {
	e := newEnv(t)
	const edited = "edited.txt"
	const gone = "gone.txt"
	const same = "same.txt"
	for name, data := range map[string]string{edited: "one\n", gone: "two\n", same: "three\n"} {
		must(t, os.WriteFile(filepath.Join(e.project, name), []byte(data), 0o600))
	}
	git := &fastGitState{stash: "base123\n", status: "?? edited.txt\x00?? gone.txt\x00?? same.txt\x00"}
	id := startFastExecuteWith(t, e, func() { useFastGit(e, git) })
	must(t, os.WriteFile(filepath.Join(e.project, edited), []byte("changed\n"), 0o600))
	must(t, os.Remove(filepath.Join(e.project, gone)))
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000})
	report := e.readFile(fastStopPath(e, id))
	for _, want := range []string{
		"Baseline-untracked files changed since the baseline:",
		"M edited.txt (unattributed: changed while the agent was idle; likely an operator edit)",
		"D gone.txt (unattributed: changed while the agent was idle; likely an operator edit)",
	} {
		if !strings.Contains(report, want) {
			t.Fatalf("fast-stop.md missing %q:\n%s", want, report)
		}
	}
	if strings.Contains(report, "same.txt") {
		t.Fatalf("fast-stop.md lists an unchanged baseline-untracked file:\n%s", report)
	}
}

func TestFastStopReportNotesTruncatedWindow(t *testing.T) {
	e := newEnv(t)
	var status strings.Builder
	for i := 0; i <= 2000; i++ {
		fmt.Fprintf(&status, "?? dirty-%04d.txt\x00", i)
	}
	git := &fastGitState{stash: "base123\n", status: status.String()}
	id := startFastExecuteWith(t, e, func() { useFastGit(e, git) })
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000})
	report := e.readFile(fastStopPath(e, id))
	want := "Limitation: change-window tracking covered only the first 2000 dirty paths."
	if !strings.Contains(report, want) {
		t.Fatalf("fast-stop.md missing %q:\n%s", want, report)
	}
}

func TestFastStopReportRendersControlCharBaselineUntracked(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows filenames cannot contain tab or newline control characters")
	}
	e := newEnv(t)
	paths := []string{"tab\tname.txt", "line\nname.txt"}
	for _, path := range paths {
		must(t, os.WriteFile(filepath.Join(e.project, filepath.FromSlash(path)), []byte("one\n"), 0o600))
	}
	git := &fastGitState{stash: "base123\n", status: "?? " + paths[0] + "\x00?? " + paths[1] + "\x00"}
	id := startFastExecuteWith(t, e, func() { useFastGit(e, git) })
	for _, path := range paths {
		must(t, os.WriteFile(filepath.Join(e.project, filepath.FromSlash(path)), []byte("two\n"), 0o600))
	}
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000})
	report := e.readFile(fastStopPath(e, id))
	for _, path := range paths {
		want := "M " + strconv.Quote(path) + " (unattributed: changed while the agent was idle; likely an operator edit)"
		if !strings.Contains(report, want) {
			t.Fatalf("fast-stop.md missing %q:\n%s", want, report)
		}
	}
}

func TestFastStopReportHashesNonASCIIBaselineUntracked(t *testing.T) {
	e := newEnv(t)
	const path = "notes/café.md"
	git := &fastGitState{stash: "base123\n", status: "?? " + path + "\x00"}
	id := startFastExecuteWith(t, e, func() {
		must(t, os.MkdirAll(filepath.Join(e.project, "notes"), 0o700))
		must(t, os.WriteFile(filepath.Join(e.project, filepath.FromSlash(path)), []byte("one\n"), 0o600))
		useFastGit(e, git)
	})
	must(t, os.WriteFile(filepath.Join(e.project, filepath.FromSlash(path)), []byte("two\n"), 0o600))
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000})
	report := e.readFile(fastStopPath(e, id))
	want := "M notes/café.md (unattributed: changed while the agent was idle; likely an operator edit)"
	if !strings.Contains(report, want) {
		t.Fatalf("fast-stop.md missing %q:\n%s", want, report)
	}
}

func TestFastStopReportMismatchedHashAlgorithm(t *testing.T) {
	e := newEnv(t)
	git := &fastGitState{stash: "base123\n", status: "?? note.txt\x00"}
	id := startFastExecuteWith(t, e, func() { useFastGit(e, git) })
	path := filepath.Join(e.store.RunDir(id), "fast-baseline.json")
	var baseline map[string]any
	must(t, json.Unmarshal([]byte(e.readFile(path)), &baseline))
	baseline["hashAlgo"] = "md5"
	data, err := json.Marshal(baseline)
	must(t, err)
	must(t, e.store.WriteFile(path, data, 0o600))
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000})
	report := e.readFile(fastStopPath(e, id))
	if !strings.Contains(report, "Limitation: baseline content hashes use an unknown algorithm.") {
		t.Fatalf("fast-stop.md = %q, want the algorithm limitation", report)
	}
}

func fastTool(t *testing.T, e *env, tool string, input map[string]any) {
	t.Helper()
	if block, _ := e.engine.OnToolCall(e.ctx, engine.ToolCallEvent{ToolName: tool, Input: input}); block != nil {
		t.Fatalf("%s call = %+v, want allowed", tool, block)
	}
}

func TestFastStopReportAttributesShellWindow(t *testing.T) {
	e := newEnv(t)
	git := &fastGitState{stash: "base123\n"}
	id := startFastExecuteWith(t, e, func() { useFastGit(e, git) })
	fastTool(t, e, "bash", map[string]any{"command": "make"})
	must(t, os.WriteFile(filepath.Join(e.project, "shell.go"), []byte("one\n"), 0o600))
	git.status = "?? shell.go\x00"
	git.diffName = "A\x00shell.go\x00"
	fastTool(t, e, "bash", map[string]any{"command": "make"})
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000})
	report := e.readFile(fastStopPath(e, id))
	if !strings.Contains(report, "A\tshell.go (run: shell command)") {
		t.Fatalf("fast-stop.md = %q, want the shell window attribution", report)
	}
}

func TestFastStopReportAttributesEditWindow(t *testing.T) {
	e := newEnv(t)
	git := &fastGitState{stash: "base123\n"}
	id := startFastExecuteWith(t, e, func() { useFastGit(e, git) })
	fastTool(t, e, "apply_patch", map[string]any{"file_path": "edit.go"})
	must(t, os.WriteFile(filepath.Join(e.project, "edit.go"), []byte("one\n"), 0o600))
	git.status = "?? edit.go\x00"
	git.diffName = "A\x00edit.go\x00"
	fastTool(t, e, "read", map[string]any{"path": "edit.go"})
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000})
	report := e.readFile(fastStopPath(e, id))
	if !strings.Contains(report, "A\tedit.go (run: tool call)") {
		t.Fatalf("fast-stop.md = %q, want the edit window attribution", report)
	}
}

func TestFastStopReportAttributesImplementWindow(t *testing.T) {
	e := newEnv(t)
	git := &fastGitState{stash: "base123\n"}
	id := startFastExecuteWith(t, e, func() { useFastGit(e, git) })
	output := e.store.StageOutput(id, workflow.StageExecute)
	must(t, e.store.WriteFile(filepath.Join(output, "implement.md"), []byte("Refined the scheduler.\n"), 0o600))
	fastTool(t, e, "implement_worker", map[string]any{"prompt": "Edit the scheduler"})
	must(t, os.WriteFile(filepath.Join(e.project, "impl.go"), []byte("one\n"), 0o600))
	git.status = "?? impl.go\x00"
	git.diffName = "A\x00impl.go\x00"
	fastTool(t, e, "read", map[string]any{"path": "impl.go"})
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000})
	report := e.readFile(fastStopPath(e, id))
	if !strings.Contains(report, "A\timpl.go (run: implement worker)") {
		t.Fatalf("fast-stop.md = %q, want the implement window attribution", report)
	}
}

func TestFastStopReportIdleChangeWinsOverImplementReport(t *testing.T) {
	e := newEnv(t)
	git := &fastGitState{stash: "base123\n"}
	id := startFastExecuteWith(t, e, func() { useFastGit(e, git) })
	output := e.store.StageOutput(id, workflow.StageExecute)
	must(t, e.store.WriteFile(filepath.Join(output, "implement.md"), []byte("Considered idle.go and did not touch it.\n"), 0o600))
	must(t, os.WriteFile(filepath.Join(e.project, "idle.go"), []byte("one\n"), 0o600))
	git.status = "?? idle.go\x00"
	git.diffName = "A\x00idle.go\x00"
	e.settle()
	windows := e.readFile(filepath.Join(e.store.RunDir(id), "fast-windows.json"))
	if !strings.Contains(windows, `"idle.go":["idle"]`) {
		t.Fatalf("fast-windows.json = %q, want the settle to close the idle window", windows)
	}
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000})
	report := e.readFile(fastStopPath(e, id))
	if !strings.Contains(report, "A\tidle.go (unattributed: changed while the agent was idle; likely an operator edit)") {
		t.Fatalf("fast-stop.md = %q, want the window to win over the report mention", report)
	}
}

func TestFastStopReportAttributesMixedWindow(t *testing.T) {
	e := newEnv(t)
	git := &fastGitState{stash: "base123\n"}
	id := startFastExecuteWith(t, e, func() { useFastGit(e, git) })
	fastTool(t, e, "bash", map[string]any{"command": "make"})
	must(t, os.WriteFile(filepath.Join(e.project, "mixed.go"), []byte("one\n"), 0o600))
	git.status = "?? mixed.go\x00"
	git.diffName = "A\x00mixed.go\x00"
	fastTool(t, e, "read", map[string]any{"path": "mixed.go"})
	must(t, os.WriteFile(filepath.Join(e.project, "mixed.go"), []byte("two\n"), 0o600))
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000})
	report := e.readFile(fastStopPath(e, id))
	want := "A\tmixed.go (mixed: changed by the run and while only read-only tools ran; confirm before reverting)"
	if !strings.Contains(report, want) {
		t.Fatalf("fast-stop.md = %q, want the mixed attribution", report)
	}
}

func TestFastStopReportFallsBackWithoutWindows(t *testing.T) {
	e := newEnv(t)
	git := &fastGitState{stash: "base123\n", diffName: "M\x00touched.go\x00M\x00reported.go\x00M\x00other.go\x00"}
	id := startFastExecuteWith(t, e, func() { useFastGit(e, git) })
	must(t, e.store.Remove(filepath.Join(e.store.RunDir(id), "fast-windows.json")))
	output := e.store.StageOutput(id, workflow.StageExecute)
	must(t, e.store.WriteFile(filepath.Join(output, "implement.md"), []byte("Touched reported.go with a new helper.\n"), 0o600))
	fastTool(t, e, "apply_patch", map[string]any{"file_path": "touched.go"})
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000})
	report := e.readFile(fastStopPath(e, id))
	for _, want := range []string{
		"M\ttouched.go (run: tool call)",
		"M\treported.go (run: implement report)",
		"M\tother.go (unattributed: possibly an operator edit or a shell command)",
	} {
		if !strings.Contains(report, want) {
			t.Fatalf("fast-stop.md missing %q:\n%s", want, report)
		}
	}
}

func TestFastStopReportAttributesChangedPaths(t *testing.T) {
	e := newEnv(t)
	git := &fastGitState{stash: "base123\n", diffName: "M\x00auto.go\x00M\x00report.go\x00M\x00other.go\x00"}
	id := startFastExecuteWith(t, e, func() { useFastGit(e, git) })
	output := e.store.StageOutput(id, workflow.StageExecute)
	must(t, e.store.WriteFile(filepath.Join(output, "implement.md"), []byte("Touched report.go with a new helper.\n"), 0o600))
	fastTool(t, e, "apply_patch", map[string]any{"file_path": "auto.go"})
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000})
	report := e.readFile(fastStopPath(e, id))
	for _, want := range []string{
		"M\tauto.go (run: tool call)",
		"M\treport.go (run: implement report)",
		"M\tother.go (unattributed: possibly an operator edit or a shell command)",
		"Confirm every file marked mixed or unattributed before reverting it",
	} {
		if !strings.Contains(report, want) {
			t.Fatalf("fast-stop.md missing %q:\n%s", want, report)
		}
	}
}

func TestFastBreakerRecordsTouchedPaths(t *testing.T) {
	e := newEnv(t)
	id := startFastExecute(t, e)
	inputs := []map[string]any{
		{"path": "retry.go"},
		{"path": "@retry.go"},
		{"file_path": "./sched/clock.go"},
		{"filePath": "plan.md"},
		{"file": "@notes.md"},
		{"paths": []any{"a.go", "b.go"}},
		{"paths": []string{"c.go"}},
		{"path": "../escape.go"},
	}
	for _, input := range inputs {
		e.engine.OnToolCall(e.ctx, engine.ToolCallEvent{ToolName: "apply_patch", Input: input})
	}
	e.engine.OnToolCall(e.ctx, engine.ToolCallEvent{ToolName: "read", Input: map[string]any{"path": "readme.md"}})
	want := []string{"retry.go", "sched/clock.go", "plan.md", "notes.md", "a.go", "b.go", "c.go"}
	if got := e.readState(id).FastTouched; !slices.Equal(got, want) {
		t.Fatalf("FastTouched = %v, want %v", got, want)
	}
}

func TestFastBreakerCompleteEventOnFastExecuteHandoff(t *testing.T) {
	e := newEnv(t)
	id := startFastExecute(t, e)
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 1000})
	e.receipt(id, "implement", e.store.ArtifactPath(id, workflow.StageExecute))
	res := e.handoff("# Executed", "done")
	if res.IsError {
		t.Fatalf("fast Execute handoff = %+v, want accepted", res)
	}
	for _, event := range e.events {
		if event.Kind != engine.EventFastBreaker {
			continue
		}
		data, ok := event.Data.(engine.FastBreakerData)
		if !ok || data.Level != "complete" {
			continue
		}
		if data.Stage != "execute" || data.Reason != "handoff accepted (done)" || data.Tokens != 1000 || data.Context != 1000 || data.Peak != 1000 || data.Turns != 0 {
			t.Fatalf("complete event = %+v", data)
		}
		if data.YellowTokens != 32000 || data.RedTokens != 64000 || data.YellowTurns != 12 || data.RedTurns != 24 {
			t.Fatalf("complete event thresholds = %+v", data)
		}
		return
	}
	t.Fatalf("events = %v, want a complete %s", e.eventKinds(), engine.EventFastBreaker)
}

func fastHistoryFile(e *env) string {
	return filepath.Join(e.store.RunsDir(), "fast-breaker-history.jsonl")
}

func fastHistoryEntries(t *testing.T, e *env) []workflow.FastHistoryEntry {
	t.Helper()
	data, err := e.store.ReadFile(fastHistoryFile(e))
	if err != nil {
		t.Fatalf("read fast-breaker history: %v", err)
	}
	var out []workflow.FastHistoryEntry
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var entry workflow.FastHistoryEntry
		must(t, json.Unmarshal([]byte(line), &entry))
		out = append(out, entry)
	}
	return out
}

func writeFastHistory(t *testing.T, e *env, entries []workflow.FastHistoryEntry) {
	t.Helper()
	var b strings.Builder
	for _, entry := range entries {
		data, err := json.Marshal(entry)
		must(t, err)
		b.Write(data)
		b.WriteByte('\n')
	}
	must(t, e.store.WriteFile(fastHistoryFile(e), []byte(b.String()), 0o600))
}

func fastHistorySamples(count int, peak int64, turns int) []workflow.FastHistoryEntry {
	entries := make([]workflow.FastHistoryEntry, 0, count)
	for i := range count {
		entries = append(entries, workflow.FastHistoryEntry{
			Run:         fmt.Sprintf("run-hist%02d", i),
			Outcome:     workflow.FastOutcomeComplete,
			PeakContext: peak,
			Turns:       turns,
		})
	}
	return entries
}

func TestFastBreakerHistoryRecordsCompletedRuns(t *testing.T) {
	e := newEnv(t)
	id := startFastExecute(t, e)
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 1000})
	e.receipt(id, "implement", e.store.ArtifactPath(id, workflow.StageExecute))
	if res := e.handoff("# Executed", "done"); res.IsError {
		t.Fatalf("fast Execute handoff = %+v, want accepted", res)
	}
	entries := fastHistoryEntries(t, e)
	if len(entries) != 1 {
		t.Fatalf("history = %+v, want one entry", entries)
	}
	entry := entries[0]
	if entry.Run != id || entry.Outcome != workflow.FastOutcomeComplete || entry.PeakContext != 1000 || entry.Tokens != 1000 || entry.Turns != 0 || entry.At == "" {
		t.Fatalf("history entry = %+v", entry)
	}
}

func TestFastBreakerHistoryRecordsBlockedHandoffs(t *testing.T) {
	e := newEnv(t)
	id := startFastExecute(t, e)
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 1000})
	if res := e.handoff("# Executed", "blocked"); res.IsError {
		t.Fatalf("fast Execute handoff = %+v, want accepted", res)
	}
	entries := fastHistoryEntries(t, e)
	if len(entries) != 1 {
		t.Fatalf("history = %+v, want one entry", entries)
	}
	entry := entries[0]
	if entry.Run != id || entry.Outcome != workflow.FastOutcomeBlocked || entry.PeakContext != 1000 || entry.Tokens != 1000 {
		t.Fatalf("history entry = %+v", entry)
	}
}

func TestFastBreakerHistoryRecordsTrips(t *testing.T) {
	e := newEnv(t)
	id := startFastExecute(t, e)
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 64000})
	if st := e.readState(id); !st.FastTripped {
		t.Fatalf("state after the red usage = %+v, want tripped", st)
	}
	entries := fastHistoryEntries(t, e)
	if len(entries) != 1 {
		t.Fatalf("history = %+v, want one entry", entries)
	}
	entry := entries[0]
	if entry.Run != id || entry.Outcome != workflow.FastOutcomeTripped || entry.PeakContext != 64000 || entry.Tokens != 64000 {
		t.Fatalf("history entry = %+v", entry)
	}
}

func TestFastBreakerAutoTuneFixesThresholdsAtRunStart(t *testing.T) {
	e := newFastBreakerEnv(t, modelconfig.FastBreaker{AutoTune: true})
	id := startFastExecuteWith(t, e, func() {
		writeFastHistory(t, e, fastHistorySamples(10, 40000, 20))
	})
	st := e.readState(id)
	want := workflow.State{FastYellowTokens: 44000, FastRedTokens: 88000, FastYellowTurns: 22, FastRedTurns: 44, FastTuneSamples: 10}
	if st.FastYellowTokens != want.FastYellowTokens || st.FastRedTokens != want.FastRedTokens || st.FastYellowTurns != want.FastYellowTurns || st.FastRedTurns != want.FastRedTurns || st.FastTuneSamples != want.FastTuneSamples {
		t.Fatalf("state thresholds = %+v, want %+v", st, want)
	}
	writeFastHistory(t, e, fastHistorySamples(10, 100000, 100))
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 45000})
	st = e.readState(id)
	if !st.FastYellow || st.FastTripped || st.FastYellowTokens != 44000 {
		t.Fatalf("state after the first usage = %+v, want yellow under the persisted 44000-token limit", st)
	}
	e.engine.OnUsage(e.ctx, engine.UsageEvent{PromptTokens: 90000})
	st = e.readState(id)
	if !st.FastTripped || st.FastReason != "context reached 90000 tokens, the 88000-token red limit" {
		t.Fatalf("state after the second usage = %+v, want a trip on the persisted red limit", st)
	}
	report := e.readFile(fastStopPath(e, id))
	if !strings.Contains(report, "Thresholds auto-tuned from 10 completed fast runs.") {
		t.Fatalf("fast-stop.md = %q, want the auto-tune note", report)
	}
	for _, event := range e.events {
		if event.Kind != engine.EventFastBreaker {
			continue
		}
		data, ok := event.Data.(engine.FastBreakerData)
		if ok && data.Level == "red" {
			if !data.AutoTuned || data.TuneSamples != 10 || data.YellowTokens != 44000 || data.RedTokens != 88000 {
				t.Fatalf("trip event = %+v, want the auto-tuned thresholds", data)
			}
			return
		}
	}
	t.Fatalf("events = %v, want a red %s", e.eventKinds(), engine.EventFastBreaker)
}

func TestFastBreakerAutoTuneOffLeavesDefaults(t *testing.T) {
	e := newFastBreakerEnv(t, modelconfig.FastBreaker{})
	id := startFastExecuteWith(t, e, func() {
		writeFastHistory(t, e, fastHistorySamples(10, 40000, 20))
	})
	if st := e.readState(id); st.FastYellowTokens != 0 || st.FastTuneSamples != 0 {
		t.Fatalf("state thresholds = %+v, want no persisted tuning", st)
	}
}
