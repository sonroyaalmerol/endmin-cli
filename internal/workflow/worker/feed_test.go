package worker_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

type sinkUI struct {
	*testkit.FakePorts
	got []worker.Activity
}

func (u *sinkUI) WorkerActivity(activity worker.Activity) { u.got = append(u.got, activity) }

func (u *sinkUI) WorkerAlive() {}

func TestAFeedStreamsTaggedStepsAndHowItEnded(t *testing.T) {
	dir := t.TempDir()
	ui := &sinkUI{FakePorts: testkit.NewFakePorts(dir, dir)}
	feed := worker.NewMonitor(ui, dir).Start(spec.Scout, "zai/glm-5.4", nil, "zai/old: no API key")
	huge := strings.Repeat("line of output\n", 4000)
	feed.Event(toolloop.LoopEvent{Kind: toolloop.LoopToolResult, ID: "1", Text: huge})
	feed.Finish(worker.Failure("out of turns"))
	if len(ui.got) != 3 {
		t.Fatalf("activity = %+v", ui.got)
	}
	start, step, done := ui.got[0], ui.got[1], ui.got[2]
	if start.Kind != worker.Started || start.Worker == "" || start.Worker != step.Worker || step.Worker != done.Worker || step.Label != "Scout glm-5.4" || step.Model != "zai/glm-5.4" {
		t.Fatalf("steps of one run must share its id, label and model: %+v / %+v / %+v", start, step, done)
	}
	if len(step.Text) >= len(huge) || !strings.HasSuffix(step.Text, "line of output\n…") {
		t.Fatalf("oversized text must be cut on a line boundary, got %d bytes", len(step.Text))
	}
	if !done.Done || !done.Failed || done.Summary != "failed: out of turns" {
		t.Fatalf("done = %+v", done)
	}
	log, err := os.ReadFile(feed.Path())
	if err != nil || !strings.Contains(string(log), "# Scout glm-5.4") || !strings.Contains(string(log), "zai/old: no API key") || !strings.Contains(string(log), "failed: out of turns") {
		t.Fatalf("log = %s, %v", log, err)
	}
}

func TestWorkersAtTheSameMomentKeepTheirOwnLogs(t *testing.T) {
	monitor := worker.NewMonitor(nil, t.TempDir())
	paths := map[string]bool{}
	for range 5 {
		feed := monitor.Start(spec.Scout, "zai/glm-5.4", nil)
		paths[feed.Path()] = true
		feed.Finish(worker.Done)
	}
	if len(paths) != 5 {
		t.Fatalf("5 workers wrote %d logs", len(paths))
	}
}

func TestRunShowsEveryWorkerItStarts(t *testing.T) {
	dir := t.TempDir()
	ui := &sinkUI{FakePorts: testkit.NewFakePorts(dir, dir)}
	cfg := worker.Config{
		Role: spec.LinuxTechnician, Models: []string{"antigravity/busy", "antigravity/free"}, Client: &llm.Client{}, Stage: spec.StageOperate,
		Monitor: worker.NewMonitor(ui, dir),
		Tools:   []toolkit.Tool{{Spec: adapter.ToolSpec{Name: "uptime"}}},
		AgentLoop: func(_ context.Context, model string, loop *toolloop.Loop) (spec.StageOutput, error) {
			if model == "antigravity/busy" {
				return spec.StageOutput{}, failover.With(failover.RateLimit, errors.New("over quota"))
			}
			loop.OnEvent(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, Name: "uptime"})
			return spec.StageOutput{Outcome: spec.OutcomeDone}, nil
		},
	}
	if _, _, err := worker.Run(t.Context(), cfg, "task", nil); err != nil {
		t.Fatal(err)
	}
	var steps []string
	for _, a := range ui.got {
		steps = append(steps, a.Label+" "+a.Kind+a.Summary)
	}
	want := []string{
		"Linux technician busy start", "Linux technician busy failed: over quota",
		"Linux technician free start", "Linux technician free tool", "Linux technician free done",
	}
	must.EqualSlices(t, steps, want)
}

func TestAWorkersReportEndsItsChat(t *testing.T) {
	dir := t.TempDir()
	ui := &sinkUI{FakePorts: testkit.NewFakePorts(dir, dir)}
	feed := worker.NewMonitor(ui, dir).Start(spec.Reviewer, "antigravity/neon", nil)
	agents := func(context.Context, string, *toolloop.Loop) (spec.StageOutput, error) {
		return spec.StageOutput{Stage: spec.StageReview, Outcome: spec.OutcomeApprove, Markdown: "## Verdict\napprove\n", Value: []byte(`{"findings":[{"path":"a.go","line":3,"problem":"drops the error"}]}`)}, nil
	}
	if _, err := worker.RunLoop(t.Context(), agents, feed, &toolloop.Loop{Stage: spec.StageReview}); err != nil {
		t.Fatal(err)
	}
	last := ui.got[len(ui.got)-1]
	if last.Kind != toolloop.LoopText || last.Text != "## Verdict\napprove\n\n## Cited findings\n- a.go:3 drops the error" {
		t.Fatalf("the chat ends with %+v, not the report", last)
	}
}

func TestLongSingleLineWorkerEventKeepsItsPrefix(t *testing.T) {
	dir := t.TempDir()
	ui := &sinkUI{FakePorts: testkit.NewFakePorts(dir, dir)}
	feed := worker.NewMonitor(ui, dir).Start(spec.Scout, "zai/glm-5.4", nil)
	feed.Event(toolloop.LoopEvent{Kind: toolloop.LoopToolStart, Text: "input " + strings.Repeat("文", 20000)})
	feed.Finish(worker.Done)
	if text := ui.got[1].Text; !strings.HasPrefix(text, "input 文") || !strings.HasSuffix(text, "…") || strings.Contains(text, "�") {
		t.Fatalf("missing or broken input prefix (%d bytes)", len(text))
	}
}
