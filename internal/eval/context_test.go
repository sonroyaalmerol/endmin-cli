package eval_test

import (
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/contextbudget"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

const (
	logFiles       = 8
	logLines       = 320
	narrowWindow   = 40_000
	compactionTask = "Read every log, then report. Keep the marker heron-42 in mind."
)

func logs() map[string]string {
	files := map[string]string{}
	for i := range logFiles {
		var body strings.Builder
		for line := range logLines {
			fmt.Fprintf(&body, "log %d line %d: the worker finished its step without a failure\n", i, line)
		}
		files[logName(i)] = body.String()
	}
	return files
}

func logName(i int) string { return fmt.Sprintf("logs/%d.txt", i) }

func readEveryLog(turn int) string {
	if turn < logFiles {
		return readCall(logName(turn))
	}
	return testkit.LLMSubmit(doneReport, "done")
}

func TestForcedCompactionKeepsTheTaskAndFitsTheWindow(t *testing.T) {
	dir, model := scriptedRepository(t, logs())
	recorder := &testkit.MetricsRecorder{}
	in := scriptedImplementation(model.url, dir, compactionTask)
	in.models.ContextWindows = map[string]int{implementerModel: narrowWindow}
	in.metrics = recorder
	model.script(func(turn int, _ chatRequest) string { return readEveryLog(turn) })
	result, err := implementTask(t.Context(), in)
	must.OK(t, err)
	if !result.OK || len(recorder.CompactionRecords()) == 0 {
		t.Fatalf("result = %+v with %d compactions, want an accepted report after at least one", result, len(recorder.CompactionRecords()))
	}
	requests := model.seen()
	last := requests[len(requests)-1]
	if size := last.bytes; size >= narrowWindow*contextbudget.BytesPerToken {
		t.Errorf("last request holds %d bytes, want fewer than the window's %d", size, narrowWindow*contextbudget.BytesPerToken)
	}
	if text := last.text("user"); !strings.Contains(text, "heron-42") {
		t.Errorf("last request lost the task, got %q", text)
	}
}

func TestRepeatedCompactionKeepsTheTask(t *testing.T) {
	const rounds = 3
	dir, model := scriptedRepository(t, logs())
	recorder := &testkit.MetricsRecorder{}
	in := scriptedImplementation(model.url, dir, compactionTask)
	in.models.ContextWindows = map[string]int{implementerModel: narrowWindow}
	in.metrics = recorder
	model.script(func(turn int, _ chatRequest) string {
		if turn < rounds*logFiles {
			return readCall(logName(turn % logFiles))
		}
		return testkit.LLMSubmit(doneReport, "done")
	})
	result, err := implementTask(t.Context(), in)
	must.OK(t, err)
	if compactions := len(recorder.CompactionRecords()); !result.OK || compactions < 2 {
		t.Fatalf("result = %+v with %d compactions, want an accepted report after several", result, compactions)
	}
	requests := model.seen()
	for i, request := range requests {
		if request.bytes >= narrowWindow*contextbudget.BytesPerToken {
			t.Errorf("request %d holds %d bytes, want fewer than the window's %d", i, request.bytes, narrowWindow*contextbudget.BytesPerToken)
		}
		if text := request.text("user"); !strings.Contains(text, "heron-42") {
			t.Errorf("request %d lost the task, got %q", i, text)
		}
	}
}

func TestASmallerFallbackModelFinishesWithinItsOwnWindow(t *testing.T) {
	r := startRun(t, threeStepPlan, func(models *spec.ModelConfig) {
		models.Roles[spec.Implementer] = []string{implementerModel, "custom/small"}
		models.ContextWindows = map[string]int{"custom/small": narrowWindow}
	})
	files := logs()
	maps.Copy(files, limitFiles)
	writeFiles(t, r.project, files)
	testkit.GitCommitAll(t, r.project, "logs")
	turn := 0
	var largest int
	r.staff(workers{review: approve, implement: func(_ int, request chatRequest) string {
		if request.Model != "small" {
			return refusedReply
		}
		largest = max(largest, request.bytes)
		turn++
		return readEveryLog(turn - 1)
	}})
	res := r.execute(t.Context(), "implement_worker", `{"prompt":"Read every log."}`)
	if res.IsError || turn != logFiles+1 {
		t.Fatalf("result = %q after %d turns of the fallback, want it to finish in %d", res.Text, turn, logFiles+1)
	}
	if largest >= narrowWindow*contextbudget.BytesPerToken || len(r.metrics.CompactionRecords()) == 0 {
		t.Errorf("largest fallback request = %d bytes with %d compactions, want compaction below %d", largest, len(r.metrics.CompactionRecords()), narrowWindow*contextbudget.BytesPerToken)
	}
}
