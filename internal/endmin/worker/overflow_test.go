package worker_test

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/endmintest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker/workertest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

const (
	agyFiller = `{"event":"step_update","step_update":{"step_type":"agent_response","state":"ACTIVE","text_delta":"x"}}` + "\n"
	agyReview = "## Verdict\napprove\n\n## Findings\ndone after overflow\n"
	agyImpl   = "## Changes\ndone after overflow\n\n## Checks\nnone\n"
	overflowN = 200
)

func linesOf(stream string) []string {
	return strings.Split(strings.TrimSuffix(stream, "\n"), "\n")
}

type streamRunner struct {
	inner  worker.Runner
	match  func(call workertest.Call) bool
	lines  []string
	result worker.Result
}

func (r *streamRunner) Run(ctx context.Context, name string, args []string, opts worker.RunOpts, onLine func(string)) (worker.Result, error) {
	call := workertest.Call{Name: name, Args: slices.Clone(args), Opts: opts}
	if r.match == nil || !r.match(call) {
		if r.inner == nil {
			return worker.Result{}, nil
		}
		return r.inner.Run(ctx, name, args, opts, onLine)
	}
	if onLine != nil {
		for _, line := range r.lines {
			onLine(line)
		}
	}
	return r.result, nil
}

func TestAgyReviewOutputOverflowKeepsFinalAnswer(t *testing.T) {
	e := newEnv(t)
	run := e.stagedRun(true)
	store := workflow.New(e.agentDir)
	ctx := context.Background()
	e.set(func() { e.geminiRemaining = 0.5 })
	filler := strings.Repeat(agyFiller, overflowN)
	reviewFinal := fmt.Sprintf(`{"event":"result","result":{"status":"SUCCESS","response":%q}}`, agyReview+"\nOUTCOME: approve")
	sr := &streamRunner{
		inner:  e.runner,
		match:  isWorker("agy"),
		lines:  append(linesOf(filler), reviewFinal),
		result: worker.Result{Stdout: filler, Truncated: true},
	}
	deps := e.deps(endmintest.TestPrefs(), nil, nil)
	deps.Runner, deps.Store = sr, store
	discover := worker.NewDiscoverWorker(deps)

	review, err := discover.Execute(ctx, reviewParams("retry.go"), nil)
	must(t, err)
	reviewPath := filepath.Join(run, "04_execute", "output", "review.md")
	content, err := store.ReadFile(reviewPath)
	must(t, err)
	if review.IsError || review.Details["truncated"] != true || review.Text != fmt.Sprintf("Endmin review complete. Run ID: %s\nHandoff: %s", runID, reviewPath) || string(content) != agyReview {
		t.Fatalf("staged review = %+v, artifact = %q", review, content)
	}
	if !store.HasWorkerReceipt(e.fake, runID, "review") {
		t.Fatalf("expected a review receipt")
	}

	sr.lines = nil
	sr.result = worker.Result{Stdout: filler + reviewFinal + "\n", Truncated: true}
	standalone, err := discover.Execute(ctx, standaloneParams(), nil)
	must(t, err)
	if standalone.IsError || standalone.Details["truncated"] != true || !strings.HasPrefix(standalone.Text, agyReview+"Activity log: ") {
		t.Fatalf("standalone review = %+v", standalone)
	}
}

func TestImplementerOutputOverflowKeepsFinalAnswer(t *testing.T) {
	ctx := context.Background()
	agyEdits := []string{
		`{"event":"step_update","step_update":{"step_type":"tool","state":"DONE","tool_name":"write_file"}}`,
		`{"event":"step_update","step_update":{"step_type":"tool","state":"DONE","tool_name":"replace_file_content"}}`,
		`{"event":"step_update","step_update":{"step_type":"tool","state":"ERROR","tool_name":"write_file"}}`,
		`{"event":"step_update","step_update":{"step_type":"tool","state":"DONE","tool_name":"view_file"}}`,
	}
	cases := []struct {
		name   string
		model  string
		events []string
		final  string
		text   string
		stream bool
	}{
		{"agy streamed", "antigravity/gemini-4-carbon-medium", agyEdits, "## Changes\ndone after overflow\n\n## Checks\nnone\n\nOUTCOME: done", agyImpl, true},
		{"agy stdout tail", "antigravity/gemini-4-carbon-medium", agyEdits, "## Changes\ndone after overflow\n\n## Checks\nnone\n\nOUTCOME: done", agyImpl, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			filler := strings.Repeat(agyFiller, overflowN)
			sr := &streamRunner{match: isWorker("agy")}
			var feed *worker.Feed
			final := fmt.Sprintf(`{"event":"result","result":{"status":"SUCCESS","response":%q}}`, tc.final)
			if tc.stream {
				sr.lines = append(linesOf(filler), slices.Clone(tc.events)...)
				sr.lines = append(sr.lines, final)
				sr.result = worker.Result{Stdout: filler, Truncated: true}
				feed = worker.CreateFeed(nil, worker.NewWidgets(), "Implementer x", filepath.Join(t.TempDir(), "implement.log"), nil)
			} else {
				sr.result = worker.Result{Stdout: filler + strings.Join(tc.events, "\n") + "\n" + final + "\n", Truncated: true}
			}
			result, err := worker.RunImplementer(ctx, sr, worker.Config{}, nil, worker.ImplementInput{Key: tc.model, Prompt: "prompt", Cwd: "/cwd", Feed: feed})
			if feed != nil {
				feed.Finish(worker.FeedDone)
			}
			must(t, err)
			if !result.OK || result.Killed || strings.TrimSpace(result.Text) != strings.TrimSpace(tc.text) || result.Error != "" {
				t.Fatalf("result = %+v", result)
			}
		})
	}
}

func isWorker(names ...string) func(call workertest.Call) bool {
	return func(call workertest.Call) bool {
		if !slices.Contains(names, call.Name) {
			return false
		}
		return call.Name != "agy" || (len(call.Args) > 0 && call.Args[0] != "usage")
	}
}
