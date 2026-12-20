package metrics_test

import (
	"context"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
)

func TestBuildInsightsRatesModelsToolsSkillsAndEnvironments(t *testing.T) {
	c := metrics.NewCollector(metrics.WithMaxEvents(1000))
	goRun := metrics.WithScope(context.Background(), metrics.CallScope{RunID: "run-aaaaaa", SessionID: "s1", Stage: "execute"})
	pyRun := metrics.WithScope(context.Background(), metrics.CallScope{RunID: "run-bbbbbb", SessionID: "s2", Stage: "plan"})
	c.RecordRunInfo(goRun, metrics.RunInfo{OS: "linux", Arch: "amd64", Languages: []string{"Go"}, Project: "/p/go"})
	c.RecordRunInfo(pyRun, metrics.RunInfo{OS: "darwin", Arch: "arm64", Languages: []string{"Python"}, Project: "/p/py"})

	c.RecordCall(goRun, metrics.CallRecord{Provider: "a", RequestModel: "good", CompletionTokens: 100, Duration: time.Second})
	for i := range 10 {
		status := metrics.ToolOK
		if i == 0 {
			status = metrics.ToolError
		}
		c.RecordToolCall(goRun, metrics.ToolRecord{Name: "edit_file", Status: status})
	}
	c.RecordToolCall(goRun, metrics.ToolRecord{Name: "read_skill", Skill: "golang"})
	c.RecordEvent(goRun, metrics.HarnessEvent{Kind: metrics.EventHandoffAccepted, Subject: "advance"})
	c.RecordEvent(goRun, metrics.HarnessEvent{Kind: metrics.EventCheck, Subject: metrics.CheckPassed})

	c.RecordCall(pyRun, metrics.CallRecord{Provider: "b", RequestModel: "weak", Error: "boom", Duration: time.Second})
	for range 4 {
		c.RecordToolCall(pyRun, metrics.ToolRecord{Name: "edit_file", Status: metrics.ToolError})
	}
	c.RecordEvent(pyRun, metrics.HarnessEvent{Kind: metrics.EventScopeDrift, Subject: "steered"})
	c.RecordEvent(pyRun, metrics.HarnessEvent{Kind: metrics.EventHandoffRejected})
	c.RecordEvent(pyRun, metrics.HarnessEvent{Kind: metrics.EventTurnEnd, Subject: metrics.StopMaxTokens})

	in := metrics.BuildInsights(c.Events(metrics.CallScope{}))
	if in.Units != 2 {
		t.Fatalf("Units = %d, want the 2 runs", in.Units)
	}
	models := map[string]metrics.ModelRow{}
	for _, m := range in.Models {
		models[m.Model] = m
	}
	good, weak := models["a/good"], models["b/weak"]
	if good.ToolCalls != 11 || good.ToolErrors != 1 || good.SkillReads != 1 || good.HandoffsAccepted != 1 {
		t.Fatalf("a/good = %+v, want its tool calls filled with the model of its session's call", good.Tally)
	}
	if weak.ScopeDrifts != 1 || weak.HandoffsRejected != 1 || weak.LengthStops != 1 || weak.CallFailRate() != 1 {
		t.Fatalf("b/weak = %+v, want its drift, rejected handoff, cut off turn and failed call", weak.Tally)
	}
	if good.Score() <= weak.Score() {
		t.Fatalf("score a/good %.1f <= b/weak %.1f, want the model that works ahead", good.Score(), weak.Score())
	}
	if len(in.Tools) == 0 || in.Tools[0].Tool != "edit_file" || in.Tools[0].Calls != 14 || len(in.Tools[0].ByModel) != 2 {
		t.Fatalf("top tool = %+v, want edit_file with 14 calls split by 2 models", in.Tools[0])
	}
	if len(in.Skills) != 1 || in.Skills[0].Skill != "golang" || in.Skills[0].ByModel[0].Key != "a/good" {
		t.Fatalf("skills = %+v, want golang read by a/good", in.Skills)
	}
	var drift *metrics.ModelStageRow
	for i, r := range in.ModelStages {
		if r.Model == "b/weak" && r.Stage == "plan" {
			drift = &in.ModelStages[i]
		}
	}
	if drift == nil || drift.DriftPer100Tools() != 25 {
		t.Fatalf("b/weak in plan = %+v, want 1 drift in 4 tool calls", drift)
	}
	envs := map[string]metrics.EnvRow{}
	for _, e := range in.Environments {
		envs[e.Dimension+"="+e.Value] = e
	}
	if envs["language=Go"].ToolErrors != 1 || envs["language=Python"].ToolErrors != 4 || envs["os=darwin/arm64"].Units != 1 || envs["project=/p/go"].Units != 1 {
		t.Fatalf("environments = %+v, want each run's records under its own language, system and project", in.Environments)
	}
}

func TestLiveScopeIsReadAtEachRecordAndFixedScopeWins(t *testing.T) {
	stage := "research"
	ctx := metrics.WithLiveScope(context.Background(), func() metrics.CallScope {
		return metrics.CallScope{RunID: "run-live", Stage: stage}
	})
	ctx = metrics.WithScope(ctx, metrics.CallScope{SessionID: "s"})
	if got := metrics.ScopeFromContext(ctx); got.Stage != "research" || got.SessionID != "s" || got.RunID != "run-live" {
		t.Fatalf("scope = %+v, want the live run and stage with the fixed session", got)
	}
	stage = "execute"
	if got := metrics.ScopeFromContext(ctx).Stage; got != "execute" {
		t.Fatalf("stage after it moved = %q, want execute", got)
	}
	worker := metrics.WithScope(ctx, metrics.CallScope{Stage: "plan"})
	if got := metrics.ScopeFromContext(worker).Stage; got != "plan" {
		t.Fatalf("worker stage = %q, want its own fixed plan over the live stage", got)
	}
}

func TestSkillReadsExcludeFailuresAndDenials(t *testing.T) {
	c := metrics.NewCollector(metrics.WithMaxEvents(100))
	ctx := metrics.WithScope(t.Context(), metrics.CallScope{RunID: "run-skill"})
	for _, status := range []string{metrics.ToolOK, metrics.ToolError, metrics.ToolDenied} {
		c.RecordToolCall(ctx, metrics.ToolRecord{Name: "read_skill", Skill: "go", Status: status})
	}
	if got := c.Snapshot().Totals.SkillReads; got != 1 {
		t.Fatalf("live reads = %d", got)
	}
	in := metrics.BuildInsights(c.Events(metrics.CallScope{}))
	if in.Total.SkillReads != 1 || in.Total.ToolCalls != 3 || len(in.Skills) != 1 || in.Skills[0].Reads != 1 {
		t.Fatalf("totals %+v, skills %+v", in.Total, in.Skills)
	}
}

func TestSkillCoverageSeparatesUserInvocationsAndRepeatedReads(t *testing.T) {
	c := metrics.NewCollector(metrics.WithMaxEvents(100))
	run := metrics.WithScope(t.Context(), metrics.CallScope{RunID: "run-1"})
	for range 3 {
		c.RecordToolCall(run, metrics.ToolRecord{Name: "read_skill", Skill: "go", Model: "worker"})
	}
	other := metrics.WithScope(t.Context(), metrics.CallScope{SessionID: "session-2"})
	c.RecordEvent(other, metrics.HarnessEvent{Kind: metrics.EventSkillInvoked, Subject: "review"})
	c.RecordToolCall(other, metrics.ToolRecord{Name: "read_skill", Skill: "review", Status: metrics.ToolDenied})
	in := metrics.BuildInsights(c.Events(metrics.CallScope{}))
	if in.Units != 2 || in.Total.SkillUnits != 1 || in.Total.SkillReads != 3 || len(in.Skills) != 2 {
		t.Fatalf("coverage %+v, skills %+v", in.Total, in.Skills)
	}
	if r := in.Skills[1]; r.Skill != "review" || r.Invocations != 1 || r.Failed != 1 || r.Reads != 0 || len(r.ByModel) != 0 {
		t.Fatalf("user invocation incorrectly credited: %+v", r)
	}
}

func TestReplayCountsUnnamedSkillReadsLikeInsights(t *testing.T) {
	history := []metrics.Envelope{
		{Kind: "tool", Data: []byte(`{"name":"read_skill","status":"ok"}`)},
		{Kind: "tool", Data: []byte(`{"name":"read_skill","status":"error"}`)},
	}
	in := metrics.BuildInsights(history)
	if replay := metrics.Replay(history); replay.Totals.SkillReads != 1 || in.Total.SkillReads != 1 || len(in.Skills) != 1 || in.Skills[0].Skill != metrics.UnknownLabel || in.Skills[0].Failed != 1 {
		t.Fatalf("replay reads %d, skills %+v", replay.Totals.SkillReads, in.Skills)
	}
}

func TestACompactionCountsForTheModelThatCompacted(t *testing.T) {
	c := metrics.NewCollector(metrics.WithMaxEvents(100))
	run := metrics.WithScope(context.Background(), metrics.CallScope{RunID: "run-cccccc", SessionID: "s1", Stage: "implement"})
	c.RecordCall(run, metrics.CallRecord{Provider: "a", RequestModel: "one", Duration: time.Second})
	c.RecordCompaction(run, metrics.CompactionRecord{Trigger: "budget"})
	c.RecordCompaction(run, metrics.CompactionRecord{Trigger: "budget", Provider: "b", Model: "two"})
	in := metrics.BuildInsights(c.Events(metrics.CallScope{}))
	compactions := map[string]int64{}
	for _, m := range in.Models {
		compactions[m.Model] = m.Compactions
	}
	if compactions["a/one"] != 1 || compactions["b/two"] != 1 || compactions[metrics.UnknownLabel] != 0 {
		t.Fatalf("compactions = %v, want one each for a/one and b/two", compactions)
	}
}

func TestBaselineFailuresStayVisibleOutsideModelCheckScores(t *testing.T) {
	c := metrics.NewCollector()
	ctx := metrics.WithScope(t.Context(), metrics.CallScope{RunID: "example"})
	c.RecordEvent(ctx, metrics.HarnessEvent{Kind: metrics.EventBaselineCheck, Subject: metrics.CheckFailed})
	c.RecordEvent(ctx, metrics.HarnessEvent{Kind: metrics.EventCheck, Subject: metrics.CheckPassed})
	in := metrics.BuildInsights(c.Events(metrics.CallScope{}))
	if in.Total.ChecksFailed != 0 || in.Total.ChecksPassed != 1 || len(in.Events) != 2 {
		t.Fatalf("%+v", in)
	}
}
