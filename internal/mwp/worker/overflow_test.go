package worker_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/snry-agy/internal/mwp/worker"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/worker/workertest"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/workflow"
)

const (
	piFiller  = `{"type":"message_update","delta":"x"}` + "\n"
	agyFiller = `{"event":"step_update","step_update":{"step_type":"agent_response","state":"ACTIVE","text_delta":"x"}}` + "\n"
	piFinal   = `{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"  Done.\n"}]}}`
	agyFinal  = `{"event":"result","result":{"status":"SUCCESS","response":"done after overflow"}}`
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
	if onLine == nil {
		return worker.Result{}, errors.New("the worker call received a nil onLine")
	}
	for _, line := range r.lines {
		onLine(line)
	}
	return r.result, nil
}

func TestScoutOutputOverflowKeepsFinalAnswer(t *testing.T) {
	evidence := `{"type":"tool_execution_end","toolName":"scout_read","result":{"content":[{"type":"text","text":"retry.go:6: new"}]}}`
	final := `{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"See retry.go:4, retry.go:6 and retry.go:40."}]}}`
	filler := strings.Repeat(piFiller, overflowN)
	git := &workertest.Runner{}
	git.Handler = func(workertest.Call) (worker.Result, error) {
		return workertest.OK("/repo\n"), nil
	}
	for _, tc := range []struct {
		name   string
		stream bool
	}{{"streamed", true}, {"stdout tail", false}} {
		t.Run(tc.name, func(t *testing.T) {
			stdout := filler
			var lines []string
			if tc.stream {
				lines = append(linesOf(filler), evidence, final)
			} else {
				stdout = filler + evidence + "\n" + final + "\n"
			}
			runner := &streamRunner{inner: git, match: isWorker("pi"), lines: lines, result: worker.Result{Stdout: stdout, Truncated: true}}
			result, err := worker.RunScout(context.Background(), runner, worker.Config{}, t.TempDir(), "zai/glm-5.3-flash", "task", "/repo", reviewDiff, nil, nil)
			must(t, err)
			if result.Code != 0 || !result.Truncated || result.Stdout != "See retry.go:4, retry.go:6 and retry.go (line unverified)." {
				t.Fatalf("result = %+v", result)
			}
		})
	}
}

func TestAgyReviewOutputOverflowKeepsFinalAnswer(t *testing.T) {
	e := newEnv(t)
	run := e.stagedRun(true)
	store := workflow.New(e.agentDir)
	ctx := context.Background()
	e.set(func() { e.geminiRemaining = 0.5 })
	filler := strings.Repeat(agyFiller, overflowN)
	sr := &streamRunner{
		inner:  e.runner,
		match:  isWorker("agy"),
		lines:  append(linesOf(filler), agyFinal),
		result: worker.Result{Stdout: filler, Truncated: true},
	}
	deps := e.deps(testPrefs(), nil, nil)
	deps.Runner, deps.Store = sr, store
	agy := worker.NewAgyWorker(deps)

	review, err := agy.Execute(ctx, reviewParams("retry.go"), nil)
	must(t, err)
	reviewPath := filepath.Join(run, "04_execute", "output", "review.md")
	content, err := os.ReadFile(reviewPath)
	must(t, err)
	if review.IsError || review.Details["truncated"] != true || review.Text != fmt.Sprintf("MWP review complete. Run ID: %s\nHandoff: %s", runID, reviewPath) || string(content) != "done after overflow\n" {
		t.Fatalf("staged review = %+v, artifact = %q", review, content)
	}
	if !store.HasWorkerReceipt(e.fake, runID, "review") {
		t.Fatalf("expected a review receipt")
	}

	sr.lines = nil
	sr.result = worker.Result{Stdout: filler + agyFinal + "\n", Truncated: true}
	standalone, err := agy.Execute(ctx, standaloneParams(), nil)
	must(t, err)
	if standalone.IsError || standalone.Details["truncated"] != true || !strings.HasPrefix(standalone.Text, "done after overflow\nActivity log: ") {
		t.Fatalf("standalone review = %+v", standalone)
	}
}

func TestImplementerOutputOverflowKeepsFinalAnswer(t *testing.T) {
	agentDir := t.TempDir()
	ctx := context.Background()
	piEdits := []string{
		`{"type":"tool_execution_end","toolName":"edit","result":{"content":[]}}`,
		`{"type":"tool_execution_end","toolName":"edit","isError":true,"result":{"content":[]}}`,
		`{"type":"tool_execution_end","toolName":"write","result":{"content":[]}}`,
		`{"type":"tool_execution_start","toolName":"write","args":{"path":"a.go"}}`,
	}
	agyEdits := []string{
		`{"event":"step_update","step_update":{"step_type":"tool","state":"DONE","tool_name":"write_file"}}`,
		`{"event":"step_update","step_update":{"step_type":"tool","state":"DONE","tool_name":"replace_file_content"}}`,
		`{"event":"step_update","step_update":{"step_type":"tool","state":"ERROR","tool_name":"write_file"}}`,
		`{"event":"step_update","step_update":{"step_type":"tool","state":"DONE","tool_name":"view_file"}}`,
	}
	cases := []struct {
		name   string
		model  string
		filler string
		events []string
		final  string
		edits  int
		text   string
		stream bool
	}{
		{"pi streamed", "zai/glm-5.4", piFiller, piEdits, piFinal, 2, "Done.", true},
		{"pi stdout tail", "zai/glm-5.4", piFiller, piEdits, piFinal, 2, "Done.", false},
		{"agy streamed", "antigravity/gemini-4-carbon-medium", agyFiller, agyEdits, agyFinal, 2, "done after overflow", true},
		{"agy stdout tail", "antigravity/gemini-4-carbon-medium", agyFiller, agyEdits, agyFinal, 2, "done after overflow", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			filler := strings.Repeat(tc.filler, overflowN)
			sr := &streamRunner{match: isWorker("pi", "agy")}
			var feed *worker.Feed
			if tc.stream {
				sr.lines = append(linesOf(filler), slices.Clone(tc.events)...)
				sr.lines = append(sr.lines, tc.final)
				sr.result = worker.Result{Stdout: filler, Truncated: true}
				feed = worker.CreateFeed(nil, worker.NewWidgets(), "Implementer x", filepath.Join(t.TempDir(), "implement.log"), nil)
			} else {
				sr.result = worker.Result{Stdout: filler + strings.Join(tc.events, "\n") + "\n" + tc.final + "\n", Truncated: true}
			}
			result, err := worker.RunImplementer(ctx, sr, worker.Config{}, agentDir, tc.model, "prompt", "/cwd", feed)
			if feed != nil {
				feed.Finish(worker.FeedDone)
			}
			must(t, err)
			if !result.OK || result.Killed || result.Edits != tc.edits || result.Text != tc.text || result.Error != "" {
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
