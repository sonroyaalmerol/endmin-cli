package engine_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/availability"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/endmintest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

type fakeClassifier struct {
	mu      sync.Mutex
	verdict pipeline.Verdict
	reason  string
	calls   int
	tasks   []string
	outputs []pipeline.Output
}

func (f *fakeClassifier) Judge(_ context.Context, task string, o pipeline.Output) (pipeline.Verdict, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.tasks = append(f.tasks, task)
	f.outputs = append(f.outputs, o)
	return f.verdict, f.reason, nil
}

func (f *fakeClassifier) set(verdict pipeline.Verdict, reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.verdict = verdict
	f.reason = reason
}

func (f *fakeClassifier) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

type eventSink struct {
	mu     sync.Mutex
	events []engine.VerdictData
	kinds  []string
}

func (s *eventSink) record(kind string, data any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kinds = append(s.kinds, kind)
	if verdict, ok := data.(engine.VerdictData); ok {
		s.events = append(s.events, verdict)
	}
}

func (s *eventSink) verdicts() []engine.VerdictData {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]engine.VerdictData(nil), s.events...)
}

func (e *env) classifyWith(classifier engine.Classifier, sink *eventSink) {
	e.t.Helper()
	cfg := engine.Config{AgentDir: e.agentDir, Endpoints: e.endpoints, Models: e.withLLM(endmintest.TestPrefs()), Classifier: classifier}
	if sink != nil {
		cfg.Events = sink.record
	}
	e.engine = engine.New(e.fake, e.runner, availability.DefaultDoer(), cfg)
}

func TestVerdictReviseReopensTheStageWithTheReason(t *testing.T) {
	e := newEnv(t)
	classifier := &fakeClassifier{verdict: pipeline.VerdictRevise, reason: "cite the failing tests"}
	sink := &eventSink{}
	e.classifyWith(classifier, sink)
	id := e.startResearch(startPrompt)
	for round := 1; round <= pipeline.ReviseCap; round++ {
		e.advanceWithReceipt("advance")
		e.nextAuto()
		st := e.readState(id)
		if st.Stage != workflow.StageResearch || st.Outcome != "" || st.Revises != round {
			t.Fatalf("round %d: state = %+v, want the stage re-opened with %d revisions", round, st, round)
		}
		want := fmt.Sprintf(workflow.ReviseHeadFmt, workflow.Stages[workflow.StageResearch].Label, classifier.reason)
		if last := e.lastMessage(); !strings.HasPrefix(last.Text, want) || !strings.Contains(last.Text, e.repairMessage()) {
			t.Fatalf("round %d: revision message = %q, want %q plus the repair text", round, last.Text, want)
		}
		if got := e.readFile(e.store.RunDir(id) + "/overrides.md"); !strings.Contains(got, fmt.Sprintf(workflow.ReviseNoteFmt, "Research", classifier.reason)) {
			t.Fatalf("round %d: overrides.md = %q", round, got)
		}
	}
	e.advanceWithReceipt("advance")
	e.nextAuto()
	if st := e.readState(id); st.Stage != workflow.StageDesign {
		t.Fatalf("after %d revisions the outcome route must advance: %+v", pipeline.ReviseCap, st)
	}
	if classifier.count() != pipeline.ReviseCap+1 {
		t.Fatalf("judge calls = %d, want %d", classifier.count(), pipeline.ReviseCap+1)
	}
	verdicts := sink.verdicts()
	if len(verdicts) != pipeline.ReviseCap+1 {
		t.Fatalf("verdict events = %+v", verdicts)
	}
	for i, verdict := range verdicts {
		if verdict.Stage != "research" || verdict.Verdict != string(pipeline.VerdictRevise) || verdict.Reason != classifier.reason {
			t.Fatalf("verdict event %d = %+v", i, verdict)
		}
	}
	if out := classifier.outputs[0]; out.Stage != pipeline.StageResearch || out.Outcome != pipeline.OutcomeAdvance || !strings.Contains(out.Markdown, "# Handoff research") {
		t.Fatalf("judge saw %+v, want the accepted research output", out)
	}
	if !strings.Contains(classifier.tasks[0], startPrompt) {
		t.Fatalf("judge task = %q, want the run task", classifier.tasks[0])
	}
}

func TestVerdictRecoverReturnsToResearch(t *testing.T) {
	e := newEnv(t)
	classifier := &fakeClassifier{verdict: pipeline.VerdictAccept, reason: "fits"}
	e.classifyWith(classifier, nil)
	id := e.startResearch(startPrompt)
	e.advanceTo(workflow.StageDesign)
	classifier.set(pipeline.VerdictRecover, "the audit premise is wrong")
	e.advanceWithReceipt("advance")
	e.nextAuto()
	e.expectNotify("info", "Design was blocked. Starting recovery pass 1 in Research.")
	st := e.readState(id)
	if st.Stage != workflow.StageResearch || st.Recoveries != 1 || st.Outcome != "" {
		t.Fatalf("state after recovery = %+v", st)
	}
}

func TestVerdictHaltStopsTheWorkflow(t *testing.T) {
	e := newEnv(t)
	classifier := &fakeClassifier{verdict: pipeline.VerdictHalt, reason: "the task contradicts itself"}
	sink := &eventSink{}
	e.classifyWith(classifier, sink)
	id := e.startResearch(startPrompt)
	e.advanceWithReceipt("advance")
	e.nextAuto()
	e.expectNotify("warning", fmt.Sprintf(workflow.NotifyVerdictHaltFmt, classifier.reason))
	e.expectStatus("Endmin " + id + ": complete")
	st := e.readState(id)
	if !st.Completed || st.Escalated {
		t.Fatalf("state after halt = %+v", st)
	}
	verdicts := sink.verdicts()
	if len(verdicts) != 1 || verdicts[0].Verdict != string(pipeline.VerdictHalt) || verdicts[0].Reason != classifier.reason {
		t.Fatalf("verdict events = %+v", verdicts)
	}
}

func TestOperatorJumpSkipsTheJudge(t *testing.T) {
	e := newEnv(t)
	classifier := &fakeClassifier{verdict: pipeline.VerdictHalt, reason: "must not be consulted"}
	e.classifyWith(classifier, nil)
	id := e.startResearch(startPrompt)
	res, err := e.execute("workflow_control", `{"action":"jump","stage":"plan","brief":"Findings: use approach B"}`)
	must(t, err)
	if !res.Terminate {
		t.Fatalf("jump = %+v", res)
	}
	e.nextAuto()
	e.expectNotify("info", "Switching to Plan as requested.")
	if st := e.readState(id); st.Stage != workflow.StagePlan {
		t.Fatalf("state after the jump = %+v", st)
	}
	if classifier.count() != 0 {
		t.Fatalf("an operator jump must skip the judge: %d calls", classifier.count())
	}
}

func TestBlockedOutcomeSkipsTheJudge(t *testing.T) {
	e := newEnv(t)
	classifier := &fakeClassifier{verdict: pipeline.VerdictHalt, reason: "must not be consulted"}
	e.classifyWith(classifier, nil)
	id := e.startResearch(startPrompt)
	e.receipt(id, "discover", e.store.ArtifactPath(id, 0))
	e.handoff("# Blocked evidence", "blocked")
	e.nextAuto()
	if st := e.readState(id); st.Recoveries != 1 {
		t.Fatalf("state after the blocked outcome = %+v", st)
	}
	if classifier.count() != 0 {
		t.Fatalf("a blocked outcome routes itself: %d calls", classifier.count())
	}
}
