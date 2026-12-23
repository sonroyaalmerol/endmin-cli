package driver_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/declarative/driver"
	declspec "github.com/sonroyaalmerol/endmin-cli/internal/workflow/declarative/spec"
)

func loadManifest(t *testing.T, data string) *declspec.Manifest {
	t.Helper()
	dir := t.TempDir()
	m, err := declspec.Parse([]byte(data), dir)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if err := declspec.Validate(m, dir); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	return m
}

func newDeps(t *testing.T, finished *[]adapter.Finished) adapter.Deps {
	t.Helper()
	return adapter.Deps{
		AgentDir: t.TempDir(),
		Finish: func(f adapter.Finished) {
			*finished = append(*finished, f)
		},
	}
}

func newDriver(t *testing.T, data string, deps adapter.Deps, opts ...driver.Option) *driver.DeclarativeDriver {
	t.Helper()
	d, err := driver.New(loadManifest(t, data), deps, opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return d
}

func TestSequentialCallStepsRunInOrderAndFinish(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: sequential-flow
do:
  - first:
      call: endmin:stage
  - second:
      call: endmin:stage
`
	var finished []adapter.Finished
	var order []string
	deps := newDeps(t, &finished)
	d := newDriver(t, manifest, deps, driver.WithStepRunner(func(_ context.Context, req driver.StepRequest) (driver.StepOutput, error) {
		order = append(order, req.Step.Name)
		return driver.StepOutput{Report: req.Step.Name + " report"}, nil
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := strings.Join(order, ","); got != "first,second" {
		t.Fatalf("executed steps = %q; want first,second", got)
	}
	if len(finished) != 1 {
		t.Fatalf("finish calls = %d; want 1", len(finished))
	}
	if finished[0].Outcome != adapter.OutcomeDone || finished[0].Workflow != "sequential-flow" || finished[0].Report != "second report" {
		t.Fatalf("finished = %+v; want done with final report", finished[0])
	}
}

func TestStartHonorsBriefEntry(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: entry-flow
do:
  - first:
      call: endmin:stage
  - second:
      call: endmin:stage
`
	var finished []adapter.Finished
	var order []string
	d := newDriver(t, manifest, newDeps(t, &finished), driver.WithStepRunner(func(_ context.Context, req driver.StepRequest) (driver.StepOutput, error) {
		order = append(order, req.Step.Name)
		return driver.StepOutput{Report: "ok"}, nil
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it", Entry: "second"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := strings.Join(order, ","); got != "second" {
		t.Fatalf("executed steps = %q; want second only", got)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestStartRejectsUnknownBriefEntry(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: entry-flow
do:
  - first:
      call: endmin:stage
`
	var finished []adapter.Finished
	d := newDriver(t, manifest, newDeps(t, &finished))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it", Entry: "missing"}); err == nil {
		t.Fatal("Start error = nil; want an error for an unknown entry")
	}
	if len(finished) != 0 {
		t.Fatalf("finish calls = %d; want 0", len(finished))
	}
}

func TestSwitchSelectsBranchFromExportedVariable(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: switch-flow
do:
  - prepare:
      call: endmin:stage
      with:
        export:
          as: status
  - decide:
      switch:
        - when: status == "ok"
          then: good
        - when: status in ["warn", "retry"]
          then: retry
        - when: status != "skip"
          then: other
  - good:
      call: endmin:stage
      then: end
  - retry:
      call: endmin:stage
      then: end
  - other:
      call: endmin:stage
      then: end
`
	tests := []struct {
		status   string
		executed string
	}{
		{status: "ok", executed: "prepare,good"},
		{status: "retry", executed: "prepare,retry"},
		{status: "other-value", executed: "prepare,other"},
		{status: "skip", executed: "prepare,good"},
	}
	for _, tt := range tests {
		t.Run(tt.status, func(t *testing.T) {
			var finished []adapter.Finished
			var order []string
			d := newDriver(t, manifest, newDeps(t, &finished), driver.WithStepRunner(func(_ context.Context, req driver.StepRequest) (driver.StepOutput, error) {
				order = append(order, req.Step.Name)
				if req.Step.Name == "prepare" {
					return driver.StepOutput{Report: tt.status}, nil
				}
				return driver.StepOutput{Report: "branch"}, nil
			}))
			if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
				t.Fatalf("Start: %v", err)
			}
			if got := strings.Join(order, ","); got != tt.executed {
				t.Fatalf("executed steps = %q; want %q", got, tt.executed)
			}
			if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
				t.Fatalf("finished = %+v; want one done finish", finished)
			}
		})
	}
}

func TestSwitchThenEndFinishesWithoutLaterSteps(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: switch-end-flow
do:
  - first:
      call: endmin:stage
  - decide:
      switch:
        - when: outcome == "done"
          then: end
  - after:
      call: endmin:stage
`
	var finished []adapter.Finished
	var order []string
	d := newDriver(t, manifest, newDeps(t, &finished), driver.WithStepRunner(func(_ context.Context, req driver.StepRequest) (driver.StepOutput, error) {
		order = append(order, req.Step.Name)
		return driver.StepOutput{Report: "ok"}, nil
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := strings.Join(order, ","); got != "first" {
		t.Fatalf("executed steps = %q; want first only", got)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestTryRetriesThenRecoversInCatch(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: try-retry-flow
limits:
  max_retries: 2
do:
  - attempt:
      try:
        do:
          - work:
              call: endmin:stage
        catch:
          - on: error
            do:
              - recover:
                  call: endmin:stage
`
	var finished []adapter.Finished
	workCalls := 0
	recoverCalls := 0
	d := newDriver(t, manifest, newDeps(t, &finished), driver.WithStepRunner(func(_ context.Context, req driver.StepRequest) (driver.StepOutput, error) {
		if req.Step.Name == "work" {
			workCalls++
			return driver.StepOutput{}, errors.New("work failed")
		}
		recoverCalls++
		return driver.StepOutput{Report: "recovered"}, nil
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if workCalls != 3 {
		t.Fatalf("work calls = %d; want 3 for max_retries=2", workCalls)
	}
	if recoverCalls != 1 {
		t.Fatalf("recover calls = %d; want 1", recoverCalls)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestTryExhaustsRetriesAndBlocksWithoutCatch(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: try-fail-flow
limits:
  max_retries: 1
do:
  - attempt:
      try:
        do:
          - work:
              call: endmin:stage
`
	var finished []adapter.Finished
	workCalls := 0
	d := newDriver(t, manifest, newDeps(t, &finished), driver.WithStepRunner(func(_ context.Context, _ driver.StepRequest) (driver.StepOutput, error) {
		workCalls++
		return driver.StepOutput{}, errors.New("work failed")
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if workCalls != 2 {
		t.Fatalf("work calls = %d; want 2 for max_retries=1", workCalls)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeBlocked {
		t.Fatalf("finished = %+v; want one blocked finish", finished)
	}
	if !strings.Contains(finished[0].Report, "work failed") {
		t.Fatalf("finish report = %q; want failure message", finished[0].Report)
	}
}

func TestWaitStepCallsDelayWithConfiguredDuration(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: wait-flow
do:
  - pause:
      wait:
        duration: 30s
`
	var finished []adapter.Finished
	var gotDelay time.Duration
	d := newDriver(t, manifest, newDeps(t, &finished), driver.WithWait(func(_ context.Context, delay time.Duration) error {
		gotDelay = delay
		return nil
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if gotDelay != 30*time.Second {
		t.Fatalf("wait delay = %s; want 30s", gotDelay)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestWaitStepStopsWhenContextCancelled(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: wait-cancel-flow
do:
  - pause:
      wait:
        duration: 30s
`
	ctx, cancel := context.WithCancel(context.Background())
	var finished []adapter.Finished
	waitCalls := 0
	d := newDriver(t, manifest, newDeps(t, &finished), driver.WithWait(func(waitCtx context.Context, _ time.Duration) error {
		waitCalls++
		cancel()
		<-waitCtx.Done()
		return waitCtx.Err()
	}))
	if err := d.Start(ctx, adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if waitCalls != 1 {
		t.Fatalf("wait calls = %d; want 1", waitCalls)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeStopped {
		t.Fatalf("finished = %+v; want one stopped finish", finished)
	}
}

func TestWaitStepProbesHTTPReadiness(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	manifest := "document:\n  dsl: 1.0.0\n  name: wait-http-flow\ndo:\n  - ready:\n      wait:\n        url: " + server.URL + "\n"
	var finished []adapter.Finished
	d := newDriver(t, manifest, newDeps(t, &finished))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestWaitStepProbesTCPReadiness(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	accepted := make(chan struct{}, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		conn.Close()
		accepted <- struct{}{}
	}()
	manifest := "document:\n  dsl: 1.0.0\n  name: wait-tcp-flow\ndo:\n  - ready:\n      wait:\n        tcp: " + listener.Addr().String() + "\n"
	var finished []adapter.Finished
	d := newDriver(t, manifest, newDeps(t, &finished))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
	select {
	case <-accepted:
	case <-time.After(time.Second):
		t.Fatal("TCP listener got no connection; want the wait step to probe it")
	}
}

func TestWaitStepBlocksWhenReadinessTimesOut(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: wait-timeout-flow
do:
  - ready:
      timeout: 50ms
      wait:
        tcp: 127.0.0.1:1
`
	var finished []adapter.Finished
	d := newDriver(t, manifest, newDeps(t, &finished))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeBlocked {
		t.Fatalf("finished = %+v; want one blocked finish", finished)
	}
}

func TestApprovalGateRunsStepWhenApproved(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: approval-flow
do:
  - ship:
      call: endmin:stage
      with:
        approval: true
`
	var finished []adapter.Finished
	var title string
	ran := false
	d := newDriver(t, manifest, newDeps(t, &finished),
		driver.WithApprover(func(_ context.Context, got string) (string, bool) {
			title = got
			return "Approve", true
		}),
		driver.WithStepRunner(func(_ context.Context, _ driver.StepRequest) (driver.StepOutput, error) {
			ran = true
			return driver.StepOutput{Report: "shipped"}, nil
		}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !ran {
		t.Fatal("step ran = false; want true after approval")
	}
	if !strings.Contains(title, "ship") || !strings.Contains(title, "approval-flow") {
		t.Fatalf("approval title = %q; want step and workflow names", title)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestApprovalGateStopsWorkflowWhenRejected(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: approval-flow
do:
  - ship:
      call: endmin:stage
      with:
        approval: true
`
	var finished []adapter.Finished
	ran := false
	d := newDriver(t, manifest, newDeps(t, &finished),
		driver.WithApprover(func(context.Context, string) (string, bool) { return "Reject", true }),
		driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
			ran = true
			return driver.StepOutput{Report: "shipped"}, nil
		}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if ran {
		t.Fatal("step ran = true; want false after rejection")
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeStopped {
		t.Fatalf("finished = %+v; want one stopped finish", finished)
	}
	if !strings.Contains(finished[0].Report, "rejected") {
		t.Fatalf("finish report = %q; want rejection reason", finished[0].Report)
	}
}

func TestOutputArtifactPersistsAndPropagatesToNextStep(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: artifact-flow
do:
  - produce:
      call: endmin:stage
      with:
        output_artifact: report.md
        export:
          as: summary
  - consume:
      call: endmin:stage
`
	var finished []adapter.Finished
	var artifactPath string
	var consumeReq driver.StepRequest
	d := newDriver(t, manifest, newDeps(t, &finished), driver.WithStepRunner(func(_ context.Context, req driver.StepRequest) (driver.StepOutput, error) {
		if req.Step.Name == "produce" {
			return driver.StepOutput{Report: "# findings\nok"}, nil
		}
		consumeReq = req
		return driver.StepOutput{Report: "consumed"}, nil
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	artifactPath = consumeReq.Artifacts["report.md"]
	if artifactPath == "" {
		t.Fatalf("artifacts = %v; want report.md path", consumeReq.Artifacts)
	}
	data, err := os.ReadFile(artifactPath)
	if err != nil {
		t.Fatalf("read artifact: %v", err)
	}
	if string(data) != "# findings\nok" {
		t.Fatalf("artifact content = %q; want produced report", data)
	}
	if consumeReq.Vars["summary"] != "# findings\nok" {
		t.Fatalf("vars summary = %q; want produced report", consumeReq.Vars["summary"])
	}
	if !strings.Contains(consumeReq.Prompt, "# findings\nok") || !strings.Contains(consumeReq.Prompt, "report.md") {
		t.Fatalf("consume prompt = %q; want artifact content and name", consumeReq.Prompt)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestMaxStepsBoundsRepeatedThenTarget(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: limit-flow
limits:
  max_steps: 3
do:
  - spin:
      call: endmin:stage
      then: spin
`
	var finished []adapter.Finished
	calls := 0
	d := newDriver(t, manifest, newDeps(t, &finished), driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
		calls++
		return driver.StepOutput{Report: "spin"}, nil
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if calls != 3 {
		t.Fatalf("spin calls = %d; want 3 for max_steps=3", calls)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeBlocked {
		t.Fatalf("finished = %+v; want one blocked finish", finished)
	}
	if !strings.Contains(finished[0].Report, "max_steps") {
		t.Fatalf("finish report = %q; want max_steps message", finished[0].Report)
	}
}

func TestStepTimeoutBlocksWorkflow(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: timeout-flow
do:
  - slow:
      call: endmin:stage
      timeout: 20ms
`
	var finished []adapter.Finished
	d := newDriver(t, manifest, newDeps(t, &finished), driver.WithStepRunner(func(ctx context.Context, _ driver.StepRequest) (driver.StepOutput, error) {
		select {
		case <-ctx.Done():
			return driver.StepOutput{}, ctx.Err()
		case <-time.After(time.Second):
			return driver.StepOutput{Report: "fallback"}, nil
		}
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeBlocked {
		t.Fatalf("finished = %+v; want one blocked finish", finished)
	}
	if !strings.Contains(strings.ToLower(finished[0].Report), "deadline") {
		t.Fatalf("finish report = %q; want deadline message", finished[0].Report)
	}
}

func TestSuspendAndResumeContinueFromCheckpoint(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: suspend-flow
do:
  - first:
      call: endmin:stage
      with:
        export:
          as: answer
  - second:
      call: endmin:stage
`
	var finished []adapter.Finished
	var firstDriver *driver.DeclarativeDriver
	var checkpoint string
	firstDriver = newDriver(t, manifest, newDeps(t, &finished), driver.WithStepRunner(func(ctx context.Context, req driver.StepRequest) (driver.StepOutput, error) {
		if req.Step.Name == "first" {
			return driver.StepOutput{Report: "42"}, nil
		}
		var err error
		checkpoint, err = firstDriver.Suspend(ctx, adapter.Call{Workflow: "other"})
		return driver.StepOutput{Report: "second"}, err
	}))
	if err := firstDriver.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	cp, err := driver.UnmarshalCheckpoint(checkpoint)
	if err != nil {
		t.Fatalf("UnmarshalCheckpoint: %v", err)
	}
	if cp.StepIndex != 1 || cp.StepName != "second" {
		t.Fatalf("checkpoint position = (%d, %q); want (1, second)", cp.StepIndex, cp.StepName)
	}
	if cp.Vars["answer"] != "42" {
		t.Fatalf("checkpoint vars = %v; want answer=42", cp.Vars)
	}
	var resumedFinished []adapter.Finished
	var resumedOrder []string
	var resumedReq driver.StepRequest
	resumed := newDriver(t, manifest, newDeps(t, &resumedFinished), driver.WithStepRunner(func(_ context.Context, req driver.StepRequest) (driver.StepOutput, error) {
		resumedOrder = append(resumedOrder, req.Step.Name)
		resumedReq = req
		return driver.StepOutput{Report: "carried on"}, nil
	}))
	ret := adapter.Return{
		Workflow:   "suspend-flow",
		Brief:      adapter.Brief{Task: "run it"},
		Checkpoint: checkpoint,
		Result:     &adapter.Finished{Workflow: "other", Outcome: adapter.OutcomeDone, Report: "called report"},
	}
	if err := resumed.Resume(context.Background(), ret); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if got := strings.Join(resumedOrder, ","); got != "second" {
		t.Fatalf("resumed steps = %q; want second only", got)
	}
	if resumedReq.Vars["answer"] != "42" || resumedReq.Vars["result"] != "called report" {
		t.Fatalf("resumed vars = %v; want answer and result", resumedReq.Vars)
	}
	if !strings.Contains(resumedReq.Prompt, "called report") {
		t.Fatalf("resumed prompt = %q; want called workflow report", resumedReq.Prompt)
	}
	if len(resumedFinished) != 1 || resumedFinished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", resumedFinished)
	}
}
