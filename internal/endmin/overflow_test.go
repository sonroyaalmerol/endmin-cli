package endmin_test

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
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
	inner  endmin.Runner
	match  func(call Call) bool
	lines  []string
	result endmin.Result
}

func (r *streamRunner) Run(ctx context.Context, name string, args []string, opts endmin.RunOpts, onLine func(string)) (endmin.Result, error) {
	call := Call{Name: name, Args: slices.Clone(args), Opts: opts}
	if r.match == nil || !r.match(call) {
		if r.inner == nil {
			return endmin.Result{}, nil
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
	e := workerNewEnv(t)
	run := e.stagedRun(true)
	store := workflow.New(e.agentDir)
	ctx := context.Background()
	filler := strings.Repeat(agyFiller, overflowN)
	reviewFinal := fmt.Sprintf(`{"event":"result","result":{"status":"SUCCESS","response":%q}}`, agyReview+"\nOUTCOME: approve")
	sr := &streamRunner{
		inner:  e.runner,
		match:  isWorker("agy"),
		lines:  append(linesOf(filler), reviewFinal),
		result: endmin.Result{Stdout: filler, Truncated: true},
	}
	deps := e.deps(testkit.TestPrefs())
	deps.Runner, deps.Store = sr, store
	discover := endmin.NewDiscoverWorker(deps)

	review, err := discover.Execute(ctx, reviewParams("retry.go"), nil)
	workerMust(t, err)
	reviewPath := filepath.Join(run, "04_execute", "output", "review.md")
	content, err := store.ReadFile(reviewPath)
	workerMust(t, err)
	if review.IsError || review.Details["truncated"] != true || review.Text != fmt.Sprintf("Endmin review complete. Run ID: %s\nHandoff: %s", runID, reviewPath) || string(content) != agyReview {
		t.Fatalf("staged review = %+v, artifact = %q", review, content)
	}
	if !store.HasWorkerReceipt(e.fake, runID, "review") {
		t.Fatalf("expected a review receipt")
	}

	sr.lines = nil
	sr.result = endmin.Result{Stdout: filler + reviewFinal + "\n", Truncated: true}
	standalone, err := discover.Execute(ctx, standaloneParams(), nil)
	workerMust(t, err)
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
			var feed *endmin.Feed
			final := fmt.Sprintf(`{"event":"result","result":{"status":"SUCCESS","response":%q}}`, tc.final)
			if tc.stream {
				sr.lines = append(linesOf(filler), slices.Clone(tc.events)...)
				sr.lines = append(sr.lines, final)
				sr.result = endmin.Result{Stdout: filler, Truncated: true}
				feed = endmin.CreateFeed(nil, endmin.NewWidgets(), "Implementer x", filepath.Join(t.TempDir(), "implement.log"), nil)
			} else {
				sr.result = endmin.Result{Stdout: filler + strings.Join(tc.events, "\n") + "\n" + final + "\n", Truncated: true}
			}
			result, err := endmin.RunImplementer(ctx, sr, endmin.WorkerConfig{}, nil, endmin.ImplementInput{Key: tc.model, Prompt: "prompt", Cwd: "/cwd", Feed: feed})
			if feed != nil {
				feed.Finish(endmin.FeedDone)
			}
			workerMust(t, err)
			if !result.OK || result.Killed || strings.TrimSpace(result.Text) != strings.TrimSpace(tc.text) || result.Error != "" {
				t.Fatalf("result = %+v", result)
			}
		})
	}
}

func isWorker(names ...string) func(call Call) bool {
	return func(call Call) bool {
		if !slices.Contains(names, call.Name) {
			return false
		}
		return call.Name != "agy" || (len(call.Args) > 0 && call.Args[0] != "usage")
	}
}
