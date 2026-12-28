package metrics_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func runContext() context.Context {
	return metrics.WithScope(context.Background(), metrics.CallScope{RunID: "run-1", SessionID: "sess-1", Stage: "execute"})
}

func readFile(c *metrics.Collector, path string) {
	c.RecordToolCall(runContext(), metrics.ToolRecord{Name: "read_file", Status: metrics.ToolOK, Input: metrics.InputDigest(path)})
}

func editFile(c *metrics.Collector, status string) {
	c.RecordToolCall(runContext(), metrics.ToolRecord{Name: "edit_file", Status: status})
}

func accept(c *metrics.Collector, outcome spec.Outcome) {
	c.RecordEvent(runContext(), metrics.HarnessEvent{Kind: metrics.EventHandoffAccepted, Subject: string(outcome)})
}

func finish(c *metrics.Collector, outcome spec.Outcome) {
	c.RecordEvent(runContext(), metrics.HarnessEvent{Kind: metrics.EventRunFinished, Subject: string(outcome)})
}

func total(c *metrics.Collector) metrics.Tally {
	return metrics.BuildInsights(c.Events(metrics.CallScope{})).Total
}

func TestARepeatedReadWithNothingChangedIsADuplicate(t *testing.T) {
	c := metrics.NewCollector()
	readFile(c, "a")
	readFile(c, "b")
	readFile(c, "a")
	if got := total(c); got.DuplicateCalls != 1 || got.RecoveryReads != 0 || got.DiscoveryCalls != 3 {
		t.Fatalf("tally = %+v, want 3 discovery calls of which the second read of a is the one duplicate", got)
	}
}

func TestAReadAfterAnEditIsNotADuplicate(t *testing.T) {
	c := metrics.NewCollector()
	readFile(c, "a")
	editFile(c, metrics.ToolOK)
	readFile(c, "a")
	if got := total(c); got.DuplicateCalls != 0 || got.DiscoveryCalls != 1 {
		t.Fatalf("tally = %+v, want no duplicate after the edit and only the read before it as discovery", got)
	}
}

func TestAReadAfterAFailedEditIsStillADuplicate(t *testing.T) {
	c := metrics.NewCollector()
	readFile(c, "a")
	editFile(c, metrics.ToolError)
	readFile(c, "a")
	if got := total(c); got.DuplicateCalls != 1 || got.FirstEdits != 0 {
		t.Fatalf("tally = %+v, want 1 duplicate and no first edit because nothing was written", got)
	}
}

func TestARereadAfterACompactionCountsAsRecovery(t *testing.T) {
	c := metrics.NewCollector()
	readFile(c, "a")
	c.RecordCompaction(runContext(), metrics.CompactionRecord{Trigger: "overflow", TokensBefore: 2, TokensAfter: 1})
	readFile(c, "a")
	if got := total(c); got.RecoveryReads != 1 || got.DuplicateCalls != 0 {
		t.Fatalf("tally = %+v, want the reread counted as recovery because compaction dropped the first answer", got)
	}
}

func TestTimeToFirstEditRunsFromTheFirstRecordToTheFirstEditOnly(t *testing.T) {
	now := time.Unix(1000, 0)
	c := metrics.NewCollector(metrics.WithClock(func() time.Time { return now }))
	readFile(c, "a")
	now = now.Add(30 * time.Second)
	editFile(c, metrics.ToolOK)
	now = now.Add(time.Hour)
	editFile(c, metrics.ToolOK)
	if got := total(c); got.FirstEdits != 1 || got.AvgFirstEdit() != 30*time.Second {
		t.Fatalf("tally = %+v, want one first edit 30s after the first record", got)
	}
}

func TestAHandoffAfterAPassedCheckIsFresh(t *testing.T) {
	c := metrics.NewCollector()
	editFile(c, metrics.ToolOK)
	c.RecordToolCall(runContext(), metrics.ToolRecord{Name: "project_check", Status: metrics.ToolOK, Verifies: true})
	accept(c, spec.OutcomeDone)
	if got := total(c); got.FreshHandoffs != 1 || got.UnfreshHandoffs != 0 {
		t.Fatalf("tally = %+v, want a fresh handoff because the check followed the edit", got)
	}
}

func TestACheckCallThatRanNothingLeavesTheHandoffUnverified(t *testing.T) {
	c := metrics.NewCollector()
	editFile(c, metrics.ToolOK)
	c.RecordToolCall(runContext(), metrics.ToolRecord{Name: "project_check", Status: metrics.ToolOK})
	accept(c, spec.OutcomeDone)
	if got := total(c); got.FreshHandoffs != 0 || got.UnfreshHandoffs != 1 {
		t.Fatalf("tally = %+v, want an unverified handoff because listing checks verifies nothing", got)
	}
}

func TestAHandoffAfterAnEditThatFollowedTheCheckIsStale(t *testing.T) {
	c := metrics.NewCollector()
	c.RecordEvent(runContext(), metrics.HarnessEvent{Kind: metrics.EventCheck, Subject: metrics.CheckPassed})
	editFile(c, metrics.ToolOK)
	accept(c, spec.OutcomeDone)
	events := c.Events(metrics.CallScope{})
	var got metrics.HarnessEvent
	if err := json.Unmarshal(events[len(events)-1].Data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Verification != metrics.VerificationStale {
		t.Fatalf("verification = %q, want stale because the edit came after the check", got.Verification)
	}
}

func TestARecoveredRunReportsItsOutcomeAndCost(t *testing.T) {
	c := metrics.NewCollector(metrics.WithPricing(stubPricing{info: map[string]spec.ModelInfo{"p/m": {CostIn: 1}}}))
	c.RecordCall(runContext(), metrics.CallRecord{Provider: "p", RequestModel: "m", PromptTokens: 1_000_000})
	accept(c, spec.OutcomeBlocked)
	finish(c, spec.OutcomeDone)
	got := total(c)
	if got.Recoveries != 1 || got.RecoveriesDone != 1 || got.TasksDone != 1 || got.CostPerTask() != 1 {
		t.Fatalf("tally = %+v, want one recovered run that finished done at $1", got)
	}
	for _, series := range c.Snapshot().Histograms {
		if series.Name == metrics.NameTaskCost && series.Summary.Sum == 1 {
			return
		}
	}
	t.Fatalf("histograms lack a $1 task cost")
}

func TestARunThatFinishesBlockedIsNeitherDoneNorRecoveredSuccessfully(t *testing.T) {
	c := metrics.NewCollector()
	c.RecordEvent(runContext(), metrics.HarnessEvent{Kind: metrics.EventVerdict, Subject: string(spec.VerdictRecover)})
	finish(c, spec.OutcomeBlocked)
	if got := total(c); got.Recoveries != 1 || got.RecoveriesDone != 0 || got.TasksDone != 0 || got.Rework != 1 {
		t.Fatalf("tally = %+v, want one failed recovery counted as rework and no task done", got)
	}
}

func TestProgressRecordsKeepNoFreeTextAndReplayToTheLiveSnapshot(t *testing.T) {
	c := metrics.NewCollector(metrics.WithPricing(stubPricing{info: map[string]spec.ModelInfo{"p/m": {CostIn: 1}}}))
	c.RecordCall(runContext(), metrics.CallRecord{Provider: "p", RequestModel: "m", Error: "failed", WastedTokens: 1_000_000})
	readFile(c, "secret/path.go")
	readFile(c, "secret/path.go")
	editFile(c, metrics.ToolOK)
	c.RecordCall(runContext(), metrics.CallRecord{Context: metrics.ContextBytes{System: 1, Schemas: 2, Dialogue: 3, ToolResults: 4}})
	c.RecordEvent(runContext(), metrics.HarnessEvent{Kind: metrics.EventPolicyBlock, Detail: "secret/path.go"})
	accept(c, spec.OutcomeBlocked)
	finish(c, spec.OutcomeDone)

	events := c.Events(metrics.CallScope{})
	for _, env := range events {
		if strings.Contains(string(env.Data), "secret") {
			t.Fatalf("%s record %s holds a path or free text, which must not be persisted", env.Kind, env.Data)
		}
	}
	live, replayed := c.Snapshot(), metrics.Replay(events)
	if !reflect.DeepEqual(replayed, live) {
		t.Fatalf("replayed = %+v, want the live snapshot %+v", replayed, live)
	}
}

func TestReplayOfRecordsFromBeforeRunReportsAddsNoReportSeries(t *testing.T) {
	replayed := metrics.Replay([]metrics.Envelope{
		{Kind: "tool", Data: json.RawMessage(`{"name":"read_file","duration":1}`)},
		{Kind: "event", Data: json.RawMessage(`{"kind":"handoff_accepted","detail":"old"}`)},
		{Kind: "call", Data: json.RawMessage(`{"duration":1}`)},
	})
	for _, series := range replayed.Counters {
		switch series.Name {
		case metrics.NameDiscoveryCalls, metrics.NameRepeatedCalls, metrics.NameVerification, metrics.NameRecoveries, metrics.NameContextBytes:
			t.Errorf("series %s replayed from records that never measured it", series.Name)
		}
	}
}

func TestFailedCheckLeavesEditsUnverified(t *testing.T) {
	c := metrics.NewCollector()
	editFile(c, metrics.ToolOK)
	c.RecordEvent(runContext(), metrics.HarnessEvent{Kind: metrics.EventCheck, Subject: metrics.CheckFailed})
	accept(c, spec.OutcomeDone)
	if got := total(c); got.FreshHandoffs != 0 || got.UnfreshHandoffs != 1 {
		t.Fatal("failed check marked edits verified")
	}
}

func TestReadOverlapSeparatesWorkersAndRecoveryWithoutStoringLines(t *testing.T) {
	c := metrics.NewCollector()
	a, b := metrics.WorkerContext(runContext()), metrics.WorkerContext(runContext())
	read := func(ctx context.Context, text string) {
		c.RecordToolCall(ctx, metrics.ToolRecord{Name: "read_file", Status: metrics.ToolOK, Input: metrics.InputDigest("file"), ReadLines: metrics.ReadLines("read_file", `{"path":"file"}`, text)})
	}
	read(a, "1 old\n2 shared")
	read(b, "2 shared\n3 other")
	c.RecordCompaction(b, metrics.CompactionRecord{TokensSaved: 5})
	read(b, "3 other\n4 changed")
	var shared, recovered int64
	for _, e := range c.Events(metrics.CallScope{}) {
		if e.Kind != "tool" {
			continue
		}
		if strings.Contains(string(e.Data), "other") || strings.Contains(string(e.Data), "2 shared") {
			t.Fatal("read content persisted")
		}
		var r metrics.ToolRecord
		if err := json.Unmarshal(e.Data, &r); err != nil {
			t.Fatal(err)
		}
		shared += r.SharedBytes
		recovered += r.RecoveredBytes
	}
	if shared != 8 || recovered != 7 || total(c).DuplicateCalls != 0 || total(c).RecoveryReads != 1 {
		t.Fatalf("shared %d recovered %d tally %+v", shared, recovered, total(c))
	}
}
