package driver_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp/external"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	corespec "github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/contract"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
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

func approveAll() driver.Option {
	return driver.WithApprover(func(context.Context, string) (string, bool) { return "Approve", true })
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
	case <-time.After(30 * time.Second):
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

func TestWaitStepAllowsPollingLoopWithFreshOutput(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: wait-poll-flow
do:
  - check:
      call: endmin:stage
      with:
        export:
          as: status
      then: pause
  - pause:
      wait:
        duration: 1s
      then: decide
  - decide:
      switch:
        - when: status == "stop"
          then: end
        - when: status != "stop"
          then: check
`
	var finished []adapter.Finished
	reports := []string{"alpha", "beta", "stop"}
	checkCalls, waitCalls := 0, 0
	d := newDriver(t, manifest, newDeps(t, &finished),
		driver.WithWait(func(context.Context, time.Duration) error {
			waitCalls++
			return nil
		}),
		driver.WithStepRunner(func(_ context.Context, _ driver.StepRequest) (driver.StepOutput, error) {
			report := reports[checkCalls]
			checkCalls++
			return driver.StepOutput{Report: report}, nil
		}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if checkCalls != 3 || waitCalls != 3 {
		t.Fatalf("step calls = check %d, wait %d; want 3 each while each output is new", checkCalls, waitCalls)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestWaitStepWithoutProgressStopsWhenItRepeats(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: wait-loop-flow
do:
  - pause:
      wait:
        duration: 1s
      then: pause
`
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	var finished []adapter.Finished
	waitCalls := 0
	d := newDriver(t, manifest, newDeps(t, &finished), driver.WithWait(func(context.Context, time.Duration) error {
		waitCalls++
		return nil
	}))
	if err := d.Start(ctx, adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if waitCalls != 2 {
		t.Fatalf("wait calls = %d; want 2 before an unchanged wait loop stops", waitCalls)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeBlocked {
		t.Fatalf("finished = %+v; want one blocked finish", finished)
	}
	if !strings.Contains(finished[0].Report, "repeated") {
		t.Fatalf("finish report = %q; want a repeated step message", finished[0].Report)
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

func TestApprovalWithoutApproverStopsWithReason(t *testing.T) {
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
	d := newDriver(t, manifest, newDeps(t, &finished), driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
		ran = true
		return driver.StepOutput{Report: "shipped"}, nil
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if ran {
		t.Fatal("step ran = true; want false without an approver")
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeStopped {
		t.Fatalf("finished = %+v; want one stopped finish", finished)
	}
	if !strings.Contains(finished[0].Report, "ship") || !strings.Contains(finished[0].Report, "needs approval and no approver is available") {
		t.Fatalf("finish report = %q; want the step name and that no approver is available", finished[0].Report)
	}
}

func TestApprovalWithoutUIHostStopsWithUnavailableReason(t *testing.T) {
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
	host := &approvalHost{}
	deps := newDeps(t, &finished)
	deps.Host = host
	d := newDriver(t, manifest, deps, driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
		ran = true
		return driver.StepOutput{Report: "shipped"}, nil
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if host.asked {
		t.Fatal("host Select called = true; want false without a UI")
	}
	if ran {
		t.Fatal("step ran = true; want false without an approver")
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeStopped {
		t.Fatalf("finished = %+v; want one stopped finish", finished)
	}
	if !strings.Contains(finished[0].Report, "ship") || !strings.Contains(finished[0].Report, "needs approval and no approver is available") {
		t.Fatalf("finish report = %q; want the step name and that no approver is available", finished[0].Report)
	}
}

func TestApprovalDismissedByApproverStopsWithoutUnavailableReason(t *testing.T) {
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
		driver.WithApprover(func(context.Context, string) (string, bool) { return "", false }),
		driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
			ran = true
			return driver.StepOutput{Report: "shipped"}, nil
		}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if ran {
		t.Fatal("step ran = true; want false when the approval is not given")
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeStopped {
		t.Fatalf("finished = %+v; want one stopped finish", finished)
	}
	if strings.Contains(finished[0].Report, "no approver is available") {
		t.Fatalf("finish report = %q; want no claim that the approver is unavailable", finished[0].Report)
	}
	if !strings.Contains(finished[0].Report, "ship") {
		t.Fatalf("finish report = %q; want the step name", finished[0].Report)
	}
}

func TestApprovalExpressionAsksWhenTrueAndRunsStep(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: approval-expression-flow
do:
  - prepare:
      call: endmin:stage
      with:
        export:
          as: status
  - ship:
      call: endmin:stage
      with:
        approval: 'status == "ok"'
`
	var finished []adapter.Finished
	approvalCalls := 0
	shipRan := false
	d := newDriver(t, manifest, newDeps(t, &finished),
		driver.WithApprover(func(context.Context, string) (string, bool) {
			approvalCalls++
			return "Approve", true
		}),
		driver.WithStepRunner(func(_ context.Context, req driver.StepRequest) (driver.StepOutput, error) {
			if req.Step.Name == "prepare" {
				return driver.StepOutput{Report: "ok"}, nil
			}
			shipRan = true
			return driver.StepOutput{Report: "shipped"}, nil
		}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if approvalCalls != 1 {
		t.Fatalf("approval calls = %d; want 1 for a true approval expression", approvalCalls)
	}
	if !shipRan {
		t.Fatal("ship ran = false; want true after approval")
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestApprovalExpressionSkipsApproverWhenFalse(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: approval-expression-flow
do:
  - prepare:
      call: endmin:stage
      with:
        export:
          as: status
  - ship:
      call: endmin:stage
      with:
        approval: 'status == "ok"'
`
	var finished []adapter.Finished
	approvalCalls := 0
	shipRan := false
	d := newDriver(t, manifest, newDeps(t, &finished),
		driver.WithApprover(func(context.Context, string) (string, bool) {
			approvalCalls++
			return "Approve", true
		}),
		driver.WithStepRunner(func(_ context.Context, req driver.StepRequest) (driver.StepOutput, error) {
			if req.Step.Name == "prepare" {
				return driver.StepOutput{Report: "skip"}, nil
			}
			shipRan = true
			return driver.StepOutput{Report: "shipped"}, nil
		}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if approvalCalls != 0 {
		t.Fatalf("approval calls = %d; want 0 for a false approval expression", approvalCalls)
	}
	if !shipRan {
		t.Fatal("ship ran = false; want true without approval")
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestApprovalExpressionErrorBlocksWorkflow(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: approval-error-flow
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
                  with:
                    export:
                      as: status
  - ship:
      call: endmin:stage
      with:
        approval: 'status == "ok"'
`
	var finished []adapter.Finished
	d := newDriver(t, manifest, newDeps(t, &finished), driver.WithApprover(func(context.Context, string) (string, bool) {
		return "Approve", true
	}), driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
		return driver.StepOutput{Report: "ok"}, nil
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeBlocked {
		t.Fatalf("finished = %+v; want one blocked finish", finished)
	}
	if !strings.Contains(finished[0].Report, "approval") {
		t.Fatalf("finish report = %q; want approval evaluation error", finished[0].Report)
	}
}

func TestRunStageFiltersToolsByToolRules(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: rule-flow
do:
  - prepare:
      call: endmin:stage
      with:
        export:
          as: status
  - work:
      call: endmin:stage
      with:
        tools: [read_file, write, edit_file, run_program]
        tool_rules:
          - tool: write
            when: status == "ok"
          - tool: write
            when: outcome == "blocked"
          - tool: edit_file
            when: status != "ok"
          - tool: run_program
            when: outcome == "done"
          - tool: run_program
            when: size(status) == 2
`
	var finished []adapter.Finished
	stageCalls := 0
	var gotBuiltins []string
	deps := modelsDeps(t, corespec.ModelConfig{Roles: map[corespec.Role][]string{corespec.Orchestrator: {"antigravity/one"}}}, func(_ context.Context, _ string, loop *toolloop.Loop) (corespec.StageOutput, error) {
		stageCalls++
		if stageCalls == 1 {
			return corespec.StageOutput{Outcome: corespec.OutcomeDone, Markdown: "ok"}, nil
		}
		gotBuiltins = loop.Builtins
		return corespec.StageOutput{Outcome: corespec.OutcomeDone, Markdown: "done"}, nil
	})
	deps.Finish = func(f adapter.Finished) { finished = append(finished, f) }
	d := newDriver(t, manifest, deps, approveAll())
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := strings.Join(gotBuiltins, ","); got != "read_file,run_program" {
		t.Fatalf("loop Builtins = %q; want read_file,run_program", got)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestToolRulesEvaluationErrorBlocksWorkflow(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: rule-error-flow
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
                  with:
                    export:
                      as: status
  - gate:
      call: endmin:stage
      with:
        tools: [write]
        tool_rules:
          - tool: write
            when: status == "ok"
`
	var finished []adapter.Finished
	deps := modelsDeps(t, corespec.ModelConfig{Roles: map[corespec.Role][]string{corespec.Orchestrator: {"antigravity/one"}}}, func(context.Context, string, *toolloop.Loop) (corespec.StageOutput, error) {
		return corespec.StageOutput{Outcome: corespec.OutcomeDone, Markdown: "ok"}, nil
	})
	deps.Finish = func(f adapter.Finished) { finished = append(finished, f) }
	d := newDriver(t, manifest, deps, approveAll())
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeBlocked {
		t.Fatalf("finished = %+v; want one blocked finish", finished)
	}
	if !strings.Contains(finished[0].Report, "tool_rules") {
		t.Fatalf("finish report = %q; want tool_rules evaluation error", finished[0].Report)
	}
}

func TestInputSeedsWhenApprovalAndToolRules(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: input-flow
input:
  env: prod
do:
  - route:
      switch:
        - when: env == "prod"
          then: work
      then: end
  - work:
      call: endmin:stage
      with:
        approval: 'env == "prod"'
        tools: [read_file, write]
        tool_rules:
          - tool: write
            when: env == "prod"
`
	var finished []adapter.Finished
	approvalCalls := 0
	var gotBuiltins []string
	deps := modelsDeps(t, corespec.ModelConfig{Roles: map[corespec.Role][]string{corespec.Orchestrator: {"antigravity/one"}}}, func(_ context.Context, _ string, loop *toolloop.Loop) (corespec.StageOutput, error) {
		gotBuiltins = loop.Builtins
		return corespec.StageOutput{Outcome: corespec.OutcomeDone, Markdown: "done"}, nil
	})
	deps.Finish = func(f adapter.Finished) { finished = append(finished, f) }
	d := newDriver(t, manifest, deps, driver.WithApprover(func(context.Context, string) (string, bool) {
		approvalCalls++
		return "Approve", true
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if approvalCalls != 1 {
		t.Fatalf("approval calls = %d; want 1 because env == prod matches the approval expression", approvalCalls)
	}
	if got := strings.Join(gotBuiltins, ","); got != "read_file,write" {
		t.Fatalf("loop Builtins = %q; want read_file,write when env == prod", got)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestInputDropsToolWhenRuleIsFalse(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: input-drop-flow
input:
  env: dev
do:
  - work:
      call: endmin:stage
      with:
        tools: [read_file, write]
        tool_rules:
          - tool: write
            when: env == "prod"
`
	var finished []adapter.Finished
	var gotBuiltins []string
	deps := modelsDeps(t, corespec.ModelConfig{Roles: map[corespec.Role][]string{corespec.Orchestrator: {"antigravity/one"}}}, func(_ context.Context, _ string, loop *toolloop.Loop) (corespec.StageOutput, error) {
		gotBuiltins = loop.Builtins
		return corespec.StageOutput{Outcome: corespec.OutcomeDone, Markdown: "done"}, nil
	})
	deps.Finish = func(f adapter.Finished) { finished = append(finished, f) }
	d := newDriver(t, manifest, deps, approveAll())
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := strings.Join(gotBuiltins, ","); got != "read_file" {
		t.Fatalf("loop Builtins = %q; want read_file when env == dev", got)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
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

func TestLargeVariablesAndArtifactsAreClippedInTheStepPrompt(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: clipped-prompt-flow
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
	deps := newDeps(t, &finished)
	spill.Use(spill.Dir(filepath.Join(deps.AgentDir, "tmp", "spill")))
	large := strings.Repeat("x", 4*toolloop.MaxToolTextBytes)
	var consumeReq driver.StepRequest
	d := newDriver(t, manifest, deps, driver.WithStepRunner(func(_ context.Context, req driver.StepRequest) (driver.StepOutput, error) {
		if req.Step.Name == "produce" {
			return driver.StepOutput{Report: large}, nil
		}
		consumeReq = req
		return driver.StepOutput{Report: "consumed"}, nil
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if strings.Contains(consumeReq.Prompt, large) {
		t.Fatal("consume prompt carried an unclipped large body")
	}
	if got := strings.Count(consumeReq.Prompt, "is saved at `"); got != 3 {
		t.Fatalf("consume prompt has %d clip notes, want one for each exported variable and one for the artifact: %q", got, consumeReq.Prompt)
	}
	if consumeReq.Vars["summary"] != large {
		t.Fatalf("exported variable changed: %d bytes, want the whole %d-byte report", len(consumeReq.Vars["summary"]), len(large))
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestVariablesAndArtifactsAtTheLimitAreKeptInTheStepPrompt(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: limit-prompt-flow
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
	deps := newDeps(t, &finished)
	spill.Use(spill.Dir(filepath.Join(deps.AgentDir, "tmp", "spill")))
	atLimit := strings.Repeat("x", toolloop.MaxToolTextBytes)
	var consumeReq driver.StepRequest
	d := newDriver(t, manifest, deps, driver.WithStepRunner(func(_ context.Context, req driver.StepRequest) (driver.StepOutput, error) {
		if req.Step.Name == "produce" {
			return driver.StepOutput{Report: atLimit}, nil
		}
		consumeReq = req
		return driver.StepOutput{Report: "consumed"}, nil
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if strings.Contains(consumeReq.Prompt, "is saved at `") {
		t.Fatal("consume prompt clipped a value at the limit")
	}
	if got := strings.Count(consumeReq.Prompt, atLimit); got != 3 {
		t.Fatalf("consume prompt carries the %d-byte value %d times, want twice as variables and once as the artifact", toolloop.MaxToolTextBytes, got)
	}
	if consumeReq.Vars["summary"] != atLimit {
		t.Fatalf("exported variable changed: %d bytes, want the whole %d-byte report", len(consumeReq.Vars["summary"]), len(atLimit))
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

func TestWithoutMaxStepsRepeatedStepStopsOnNormalizedOutput(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: repeat-flow
do:
  - spin:
      call: endmin:stage
      then: spin
`
	var finished []adapter.Finished
	calls := 0
	d := newDriver(t, manifest, newDeps(t, &finished), driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
		calls++
		return driver.StepOutput{Report: "progress at line " + strconv.Itoa(calls)}, nil
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if calls != 2 {
		t.Fatalf("spin calls = %d; want 2 before the repeated normalized output stops the run", calls)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeBlocked {
		t.Fatalf("finished = %+v; want one blocked finish", finished)
	}
	if !strings.Contains(finished[0].Report, "repeated") {
		t.Fatalf("finish report = %q; want a repeated step message", finished[0].Report)
	}
}

func TestWithoutMaxStepsStepContinuesWhileOutputIsNew(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: fresh-output-flow
do:
  - spin:
      call: endmin:stage
      with:
        export:
          as: status
      then: decide
  - decide:
      switch:
        - when: status == "stop"
          then: end
        - when: status != "stop"
          then: spin
`
	var finished []adapter.Finished
	reports := []string{"alpha", "beta", "stop"}
	calls := 0
	d := newDriver(t, manifest, newDeps(t, &finished), driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
		call := calls
		calls++
		return driver.StepOutput{Report: reports[call]}, nil
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if calls != 3 {
		t.Fatalf("spin calls = %d; want 3 because each output was new", calls)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestSwitchWithoutMaxStepsStopsWhenItRepeats(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: switch-loop-flow
input:
  route: spin
do:
  - spin:
      switch:
        - when: route == "spin"
          then: spin
`
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	var finished []adapter.Finished
	d := newDriver(t, manifest, newDeps(t, &finished))
	if err := d.Start(ctx, adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeBlocked {
		t.Fatalf("finished = %+v; want one blocked finish", finished)
	}
	if !strings.Contains(finished[0].Report, "repeated") {
		t.Fatalf("finish report = %q; want a repeated step message", finished[0].Report)
	}
}

func TestTryLoopStopsWhenCatchSwitchRepeats(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: try-switch-loop-flow
do:
  - attempt:
      try:
        do:
          - work:
              call: endmin:stage
        catch:
          - on: error
            do:
              - route:
                  switch:
                    - when: outcome == "done"
                      then: end
      then: attempt
`
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	var finished []adapter.Finished
	workCalls := 0
	d := newDriver(t, manifest, newDeps(t, &finished), driver.WithStepRunner(func(_ context.Context, _ driver.StepRequest) (driver.StepOutput, error) {
		workCalls++
		return driver.StepOutput{}, errors.New("work failed")
	}))
	if err := d.Start(ctx, adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if workCalls != 3 {
		t.Fatalf("work calls = %d; want 3 before the repeated catch switch stops the loop", workCalls)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeBlocked {
		t.Fatalf("finished = %+v; want one blocked finish", finished)
	}
	if !strings.Contains(finished[0].Report, "repeated") {
		t.Fatalf("finish report = %q; want a repeated step message", finished[0].Report)
	}
}

func TestTryWithoutMaxRetriesStopsOnRepeatedNormalizedError(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: try-repeat-flow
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
			return driver.StepOutput{}, errors.New("failed at line " + strconv.Itoa(workCalls))
		}
		recoverCalls++
		return driver.StepOutput{Report: "recovered"}, nil
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if workCalls != 2 {
		t.Fatalf("work calls = %d; want 2 before the repeated normalized error reaches catch", workCalls)
	}
	if recoverCalls != 1 {
		t.Fatalf("recover calls = %d; want 1", recoverCalls)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestTryWithoutMaxRetriesRetriesFreshErrors(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: try-fresh-flow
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
			if workCalls == 1 {
				return driver.StepOutput{}, errors.New("failed alpha")
			}
			if workCalls == 2 {
				return driver.StepOutput{}, errors.New("failed beta")
			}
			return driver.StepOutput{Report: "ok"}, nil
		}
		recoverCalls++
		return driver.StepOutput{Report: "recovered"}, nil
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if workCalls != 3 {
		t.Fatalf("work calls = %d; want 3 while each error is new", workCalls)
	}
	if recoverCalls != 0 {
		t.Fatalf("recover calls = %d; want 0 after a successful retry", recoverCalls)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestTryRetriesTwoStepBodyWithMaxRetries(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: try-two-step-retry-flow
limits:
  max_retries: 2
do:
  - attempt:
      try:
        do:
          - first:
              call: endmin:stage
          - second:
              call: endmin:stage
`
	var finished []adapter.Finished
	firstCalls, secondCalls := 0, 0
	d := newDriver(t, manifest, newDeps(t, &finished), driver.WithStepRunner(func(_ context.Context, req driver.StepRequest) (driver.StepOutput, error) {
		if req.Step.Name == "first" {
			firstCalls++
			return driver.StepOutput{Report: "ok"}, nil
		}
		secondCalls++
		return driver.StepOutput{}, errors.New("second failed")
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if firstCalls != 3 || secondCalls != 3 {
		t.Fatalf("step calls = first %d, second %d; want 3 each for max_retries=2", firstCalls, secondCalls)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeBlocked {
		t.Fatalf("finished = %+v; want one blocked finish after the retries ran out", finished)
	}
}

func TestTryRetriesTwoStepBodyOnFreshFailureAndRunsCatch(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: try-two-step-fresh-flow
do:
  - attempt:
      try:
        do:
          - first:
              call: endmin:stage
          - second:
              call: endmin:stage
        catch:
          - on: error
            do:
              - recover:
                  call: endmin:stage
`
	var finished []adapter.Finished
	firstCalls, secondCalls, recoverCalls := 0, 0, 0
	d := newDriver(t, manifest, newDeps(t, &finished), driver.WithStepRunner(func(_ context.Context, req driver.StepRequest) (driver.StepOutput, error) {
		switch req.Step.Name {
		case "first":
			firstCalls++
			return driver.StepOutput{Report: "ok"}, nil
		case "second":
			secondCalls++
			return driver.StepOutput{}, errors.New("second failed")
		default:
			recoverCalls++
			return driver.StepOutput{Report: "recovered"}, nil
		}
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if firstCalls != 2 || secondCalls != 2 || recoverCalls != 1 {
		t.Fatalf("step calls = first %d, second %d, recover %d; want 2, 2, 1 while only fresh failures retry before catch", firstCalls, secondCalls, recoverCalls)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestTryRestoresTrailBeforeCatchWhenReentered(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: try-catch-reentry-flow
do:
  - attempt:
      try:
        do:
          - first:
              call: endmin:stage
          - second:
              call: endmin:stage
        catch:
          - on: error
            do:
              - recover:
                  call: endmin:stage
                  with:
                    export:
                      as: status
      then: decide
  - decide:
      switch:
        - when: status == "ok"
          then: end
        - when: status != "ok"
          then: attempt
`
	var finished []adapter.Finished
	firstCalls, secondCalls, recoverCalls := 0, 0, 0
	d := newDriver(t, manifest, newDeps(t, &finished), driver.WithStepRunner(func(_ context.Context, req driver.StepRequest) (driver.StepOutput, error) {
		switch req.Step.Name {
		case "first":
			firstCalls++
			return driver.StepOutput{Report: "first"}, nil
		case "second":
			secondCalls++
			return driver.StepOutput{}, errors.New("second failed")
		default:
			recoverCalls++
			if recoverCalls == 1 {
				return driver.StepOutput{Report: "again"}, nil
			}
			return driver.StepOutput{Report: "ok"}, nil
		}
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if firstCalls != 3 || secondCalls != 3 || recoverCalls != 2 {
		t.Fatalf("step calls = first %d, second %d, recover %d; want 3, 3, 2 for two re-entries of the try", firstCalls, secondCalls, recoverCalls)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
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
		case <-time.After(30 * time.Second):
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

func TestTryRetriesAfterAttemptTimeoutAndRecoversInCatch(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: try-timeout-flow
limits:
  max_retries: 1
  timeout: 25ms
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
	d := newDriver(t, manifest, newDeps(t, &finished), driver.WithStepRunner(func(ctx context.Context, req driver.StepRequest) (driver.StepOutput, error) {
		if req.Step.Name == "work" {
			workCalls++
			<-ctx.Done()
			return driver.StepOutput{}, ctx.Err()
		}
		recoverCalls++
		return driver.StepOutput{Report: "recovered"}, nil
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if workCalls != 2 {
		t.Fatalf("work calls = %d; want 2 for max_retries=1 after a timed out attempt", workCalls)
	}
	if recoverCalls != 1 {
		t.Fatalf("recover calls = %d; want 1 after the retries ran out", recoverCalls)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestTryStopsWhenStepCancelledUnderLiveParent(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: try-cancel-flow
limits:
  max_retries: 1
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
			return driver.StepOutput{}, context.Canceled
		}
		recoverCalls++
		return driver.StepOutput{Report: "recovered"}, nil
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if workCalls != 1 {
		t.Fatalf("work calls = %d; want 1 because cancellation is not retried", workCalls)
	}
	if recoverCalls != 0 {
		t.Fatalf("recover calls = %d; want 0 because cancellation does not reach catch", recoverCalls)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeStopped {
		t.Fatalf("finished = %+v; want one stopped finish", finished)
	}
}

func TestTryResetsAttemptsWhenReentered(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: try-reentry-flow
limits:
  max_retries: 1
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
                  with:
                    export:
                      as: status
  - decide:
      switch:
        - when: status == "ok"
          then: end
        - when: status != "ok"
          then: attempt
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
		if recoverCalls == 1 {
			return driver.StepOutput{Report: "again"}, nil
		}
		return driver.StepOutput{Report: "ok"}, nil
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if workCalls != 4 {
		t.Fatalf("work calls = %d; want 4 for two fresh entries of a try with max_retries=1", workCalls)
	}
	if recoverCalls != 2 {
		t.Fatalf("recover calls = %d; want 2 for two exhausted entries", recoverCalls)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestTryKeepsAttemptsAcrossResume(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: try-resume-flow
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
	var firstDriver *driver.DeclarativeDriver
	var checkpoint string
	firstWorkCalls := 0
	firstDriver = newDriver(t, manifest, newDeps(t, &finished), driver.WithStepRunner(func(ctx context.Context, req driver.StepRequest) (driver.StepOutput, error) {
		if req.Step.Name == "work" {
			firstWorkCalls++
			if firstWorkCalls == 2 {
				var err error
				checkpoint, err = firstDriver.Suspend(ctx, adapter.Call{Workflow: "other"})
				if err != nil {
					return driver.StepOutput{}, err
				}
			}
			return driver.StepOutput{}, errors.New("work failed")
		}
		return driver.StepOutput{Report: "recovered"}, nil
	}))
	if err := firstDriver.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	cp, err := driver.UnmarshalCheckpoint(checkpoint)
	if err != nil {
		t.Fatalf("UnmarshalCheckpoint: %v", err)
	}
	if cp.Attempts["attempt"] != 1 {
		t.Fatalf("checkpoint attempts = %v; want attempt=1 after one failed try", cp.Attempts)
	}
	var resumedFinished []adapter.Finished
	resumedWorkCalls := 0
	resumedRecoverCalls := 0
	resumed := newDriver(t, manifest, newDeps(t, &resumedFinished), driver.WithStepRunner(func(_ context.Context, req driver.StepRequest) (driver.StepOutput, error) {
		if req.Step.Name == "work" {
			resumedWorkCalls++
			return driver.StepOutput{}, errors.New("work failed")
		}
		resumedRecoverCalls++
		return driver.StepOutput{Report: "recovered"}, nil
	}))
	if err := resumed.Resume(context.Background(), adapter.Return{
		Workflow:   "try-resume-flow",
		Brief:      adapter.Brief{Task: "run it"},
		Checkpoint: checkpoint,
	}); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if resumedWorkCalls != 2 {
		t.Fatalf("resumed work calls = %d; want 2 attempts left from max_retries=2 with one already spent", resumedWorkCalls)
	}
	if resumedRecoverCalls != 1 {
		t.Fatalf("resumed recover calls = %d; want 1 after retries ran out", resumedRecoverCalls)
	}
	if len(resumedFinished) != 1 || resumedFinished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", resumedFinished)
	}
}

func TestTrySubStepThenJumpsToSiblingStep(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: try-then-flow
do:
  - attempt:
      try:
        do:
          - first:
              call: endmin:stage
              then: second
          - skipped:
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
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := strings.Join(order, ","); got != "first,second" {
		t.Fatalf("executed steps = %q; want first,second", got)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestMaxStepsSurvivesResume(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: limit-resume-flow
limits:
  max_steps: 3
do:
  - spin:
      call: endmin:stage
      then: spin
`
	var finished []adapter.Finished
	var firstDriver *driver.DeclarativeDriver
	var checkpoint string
	captured := false
	firstDriver = newDriver(t, manifest, newDeps(t, &finished), driver.WithStepRunner(func(ctx context.Context, _ driver.StepRequest) (driver.StepOutput, error) {
		if !captured {
			captured = true
			var err error
			checkpoint, err = firstDriver.Suspend(ctx, adapter.Call{Workflow: "other"})
			if err != nil {
				return driver.StepOutput{}, err
			}
		}
		return driver.StepOutput{Report: "spin"}, nil
	}))
	if err := firstDriver.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	cp, err := driver.UnmarshalCheckpoint(checkpoint)
	if err != nil {
		t.Fatalf("UnmarshalCheckpoint: %v", err)
	}
	if cp.StepsRun != 1 {
		t.Fatalf("checkpoint stepsRun = %d; want 1 after the first step ran", cp.StepsRun)
	}
	var resumedFinished []adapter.Finished
	resumedCalls := 0
	resumed := newDriver(t, manifest, newDeps(t, &resumedFinished), driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
		resumedCalls++
		return driver.StepOutput{Report: "spin"}, nil
	}))
	if err := resumed.Resume(context.Background(), adapter.Return{
		Workflow:   "limit-resume-flow",
		Brief:      adapter.Brief{Task: "run it"},
		Checkpoint: checkpoint,
	}); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if resumedCalls != 2 {
		t.Fatalf("resumed spin calls = %d; want 2 left from max_steps=3 with one already run", resumedCalls)
	}
	if len(resumedFinished) != 1 || resumedFinished[0].Outcome != adapter.OutcomeBlocked {
		t.Fatalf("finished = %+v; want one blocked finish at max_steps", resumedFinished)
	}
}

func TestResumeKeepsTrailSoARepeatedStepStops(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: trail-resume-flow
do:
  - first:
      call: endmin:stage
  - spin:
      call: endmin:stage
      then: spin
`
	var finished []adapter.Finished
	var firstDriver *driver.DeclarativeDriver
	var checkpoint string
	spinCalls := 0
	firstDriver = newDriver(t, manifest, newDeps(t, &finished), driver.WithStepRunner(func(ctx context.Context, req driver.StepRequest) (driver.StepOutput, error) {
		if req.Step.Name == "first" {
			return driver.StepOutput{Report: "first"}, nil
		}
		spinCalls++
		if spinCalls == 2 {
			var err error
			checkpoint, err = firstDriver.Suspend(ctx, adapter.Call{Workflow: "other"})
			if err != nil {
				return driver.StepOutput{}, err
			}
		}
		return driver.StepOutput{Report: "spin"}, nil
	}))
	if err := firstDriver.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	cp, err := driver.UnmarshalCheckpoint(checkpoint)
	if err != nil {
		t.Fatalf("UnmarshalCheckpoint: %v", err)
	}
	if len(cp.Trail) == 0 {
		t.Fatal("checkpoint trail is empty; want the earlier spin recorded before suspend")
	}
	var resumedFinished []adapter.Finished
	resumedCalls := 0
	resumed := newDriver(t, manifest, newDeps(t, &resumedFinished), driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
		resumedCalls++
		return driver.StepOutput{Report: "spin"}, nil
	}))
	if err := resumed.Resume(context.Background(), adapter.Return{
		Workflow:   "trail-resume-flow",
		Brief:      adapter.Brief{Task: "run it"},
		Checkpoint: checkpoint,
	}); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if resumedCalls != 1 {
		t.Fatalf("resumed calls = %d; want 1 before the recorded spin repeats", resumedCalls)
	}
	if len(resumedFinished) != 1 || resumedFinished[0].Outcome != adapter.OutcomeBlocked {
		t.Fatalf("finished = %+v; want one blocked finish", resumedFinished)
	}
	if !strings.Contains(resumedFinished[0].Report, "repeated") {
		t.Fatalf("finish report = %q; want a repeated step message", resumedFinished[0].Report)
	}
}

func TestResumeInsideTryKeepsEarlierDoStepsFresh(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: try-resume-do-flow
do:
  - attempt:
      try:
        do:
          - first:
              call: endmin:stage
          - second:
              call: endmin:stage
        catch:
          - on: error
            do:
              - recover:
                  call: endmin:stage
`
	var finished []adapter.Finished
	var firstDriver *driver.DeclarativeDriver
	var checkpoint string
	firstDriver = newDriver(t, manifest, newDeps(t, &finished), driver.WithStepRunner(func(ctx context.Context, req driver.StepRequest) (driver.StepOutput, error) {
		if req.Step.Name == "first" {
			return driver.StepOutput{Report: "one"}, nil
		}
		var err error
		checkpoint, err = firstDriver.Suspend(ctx, adapter.Call{Workflow: "other"})
		if err != nil {
			return driver.StepOutput{}, err
		}
		return driver.StepOutput{Report: "two"}, nil
	}))
	if err := firstDriver.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	cp, err := driver.UnmarshalCheckpoint(checkpoint)
	if err != nil {
		t.Fatalf("UnmarshalCheckpoint: %v", err)
	}
	if len(cp.Trail) != 0 {
		t.Fatalf("checkpoint trail = %v; want no try steps recorded before the try restarts", cp.Trail)
	}
	var resumedFinished []adapter.Finished
	var order []string
	resumed := newDriver(t, manifest, newDeps(t, &resumedFinished), driver.WithStepRunner(func(_ context.Context, req driver.StepRequest) (driver.StepOutput, error) {
		order = append(order, req.Step.Name)
		if req.Step.Name == "first" {
			return driver.StepOutput{Report: "one"}, nil
		}
		return driver.StepOutput{Report: "two"}, nil
	}))
	if err := resumed.Resume(context.Background(), adapter.Return{
		Workflow:   "try-resume-do-flow",
		Brief:      adapter.Brief{Task: "run it"},
		Checkpoint: checkpoint,
	}); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if got := strings.Join(order, ","); got != "first,second" {
		t.Fatalf("resumed steps = %q; want first,second", got)
	}
	if len(resumedFinished) != 1 || resumedFinished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", resumedFinished)
	}
}

func TestResumeInsideTryKeepsEarlierCatchStepsFresh(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: try-resume-catch-flow
do:
  - attempt:
      try:
        do:
          - work:
              call: endmin:stage
        catch:
          - on: error
            do:
              - log:
                  call: endmin:stage
              - recover:
                  call: endmin:stage
`
	var finished []adapter.Finished
	var firstDriver *driver.DeclarativeDriver
	var checkpoint string
	firstDriver = newDriver(t, manifest, newDeps(t, &finished), driver.WithStepRunner(func(ctx context.Context, req driver.StepRequest) (driver.StepOutput, error) {
		switch req.Step.Name {
		case "work":
			return driver.StepOutput{}, errors.New("work failed")
		case "log":
			return driver.StepOutput{Report: "logged"}, nil
		}
		var err error
		checkpoint, err = firstDriver.Suspend(ctx, adapter.Call{Workflow: "other"})
		if err != nil {
			return driver.StepOutput{}, err
		}
		return driver.StepOutput{Report: "recovered"}, nil
	}))
	if err := firstDriver.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	cp, err := driver.UnmarshalCheckpoint(checkpoint)
	if err != nil {
		t.Fatalf("UnmarshalCheckpoint: %v", err)
	}
	if len(cp.Trail) != 0 {
		t.Fatalf("checkpoint trail = %v; want no catch steps recorded before the try restarts", cp.Trail)
	}
	var resumedFinished []adapter.Finished
	var order []string
	resumed := newDriver(t, manifest, newDeps(t, &resumedFinished), driver.WithStepRunner(func(_ context.Context, req driver.StepRequest) (driver.StepOutput, error) {
		order = append(order, req.Step.Name)
		switch req.Step.Name {
		case "work":
			return driver.StepOutput{}, errors.New("work failed")
		case "log":
			return driver.StepOutput{Report: "logged"}, nil
		}
		return driver.StepOutput{Report: "recovered"}, nil
	}))
	if err := resumed.Resume(context.Background(), adapter.Return{
		Workflow:   "try-resume-catch-flow",
		Brief:      adapter.Brief{Task: "run it"},
		Checkpoint: checkpoint,
	}); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if got := strings.Join(order, ","); got != "work,log,recover" {
		t.Fatalf("resumed steps = %q; want work,log,recover", got)
	}
	if len(resumedFinished) != 1 || resumedFinished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", resumedFinished)
	}
}

func TestApprovalInsideTryDoesNotUseAttemptTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manifest := `document:
  dsl: 1.0.0
  name: try-approval-timeout-flow
limits:
  max_retries: 1
  timeout: 100ms
do:
  - attempt:
      try:
        do:
          - ship:
              call: endmin:stage
              with:
                approval: true
`
		var finished []adapter.Finished
		approverHadDeadline := false
		approvalCalls := 0
		stepCalls := 0
		d := newDriver(t, manifest, newDeps(t, &finished),
			driver.WithApprover(func(ctx context.Context, _ string) (string, bool) {
				approvalCalls++
				_, approverHadDeadline = ctx.Deadline()
				<-time.After(150 * time.Millisecond)
				return "Approve", true
			}),
			driver.WithStepRunner(func(ctx context.Context, _ driver.StepRequest) (driver.StepOutput, error) {
				stepCalls++
				if err := ctx.Err(); err != nil {
					return driver.StepOutput{}, err
				}
				return driver.StepOutput{Report: "shipped"}, nil
			}))
		if err := d.Start(t.Context(), adapter.Brief{Task: "run it"}); err != nil {
			t.Fatalf("Start: %v", err)
		}
		if approverHadDeadline {
			t.Fatal("approver context had a deadline; want approval outside the try attempt timeout")
		}
		if approvalCalls != 1 {
			t.Fatalf("approval calls = %d; want 1 because approval pauses the attempt timer", approvalCalls)
		}
		if stepCalls != 1 {
			t.Fatalf("step calls = %d; want 1", stepCalls)
		}
		if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
			t.Fatalf("finished = %+v; want one done finish", finished)
		}
	})
}

func TestApprovalPromptDoesNotUseStepTimeoutContext(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: approval-timeout-flow
do:
  - ship:
      call: endmin:stage
      timeout: 20ms
      with:
        approval: true
`
	var finished []adapter.Finished
	approverHadDeadline := false
	d := newDriver(t, manifest, newDeps(t, &finished),
		driver.WithApprover(func(ctx context.Context, _ string) (string, bool) {
			_, approverHadDeadline = ctx.Deadline()
			return "Approve", true
		}),
		driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
			return driver.StepOutput{Report: "shipped"}, nil
		}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if approverHadDeadline {
		t.Fatal("approver context had a deadline; want approval outside the step timeout")
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func modelsDeps(t *testing.T, cfg corespec.ModelConfig, agents adapter.AgentLoop) adapter.Deps {
	t.Helper()
	return adapter.Deps{
		AgentDir:  t.TempDir(),
		Models:    cfg.Now,
		AgentLoop: agents,
	}
}

func testModelDeps(t *testing.T, serverURL string) adapter.Deps {
	t.Helper()
	t.Setenv("ENDMIN_TEST_KEY", "test-key")
	return modelsDeps(t, corespec.ModelConfig{
		Roles:     map[corespec.Role][]string{corespec.Orchestrator: {"test/one"}},
		Providers: map[string]corespec.Provider{"test": {BaseURL: serverURL, Tools: corespec.BoolPtr(true), JSONSchema: corespec.BoolPtr(true), APIKeyEnv: "ENDMIN_TEST_KEY"}},
	}, nil)
}

func TestRunStageGivesAStepWithoutToolsAnEmptyBuiltinSet(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: no-tools-flow
do:
  - work:
      call: endmin:stage
`
	var finished []adapter.Finished
	var gotBuiltins []string
	deps := modelsDeps(t, corespec.ModelConfig{Roles: map[corespec.Role][]string{corespec.Orchestrator: {"antigravity/one"}}}, func(_ context.Context, _ string, loop *toolloop.Loop) (corespec.StageOutput, error) {
		gotBuiltins = loop.Builtins
		return corespec.StageOutput{Outcome: corespec.OutcomeDone, Markdown: "ok"}, nil
	})
	deps.Finish = func(f adapter.Finished) { finished = append(finished, f) }
	d := newDriver(t, manifest, deps)
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if gotBuiltins == nil {
		t.Fatal("loop Builtins = nil; want a non-nil empty slice so no builtin tools are assembled")
	}
	if len(gotBuiltins) != 0 {
		t.Fatalf("loop Builtins = %v; want none for a step without tools", gotBuiltins)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestRunStagePassesConfiguredToolsToAgentLoop(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: tools-flow
do:
  - work:
      call: endmin:stage
      with:
        tools: [read_file, grep_search]
`
	var finished []adapter.Finished
	var gotBuiltins []string
	deps := modelsDeps(t, corespec.ModelConfig{Roles: map[corespec.Role][]string{corespec.Orchestrator: {"antigravity/one"}}}, func(_ context.Context, _ string, loop *toolloop.Loop) (corespec.StageOutput, error) {
		gotBuiltins = loop.Builtins
		return corespec.StageOutput{Outcome: corespec.OutcomeDone, Markdown: "ok"}, nil
	})
	deps.Finish = func(f adapter.Finished) { finished = append(finished, f) }
	d := newDriver(t, manifest, deps)
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := strings.Join(gotBuiltins, ","); got != "read_file,grep_search" {
		t.Fatalf("loop Builtins = %q; want read_file,grep_search", got)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestMutatingToolStepWritesFileWhenApproved(t *testing.T) {
	var mu sync.Mutex
	turns := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		turn := turns
		turns++
		mu.Unlock()
		reply := testkit.LLMToolCall("call_1", toolloop.WriteToolName, `{"path":"notes.txt","content":"approved\n"}`)
		if turn > 0 {
			reply = testkit.LLMSubmit("Wrote notes.txt.", "advance")
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(reply)); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	manifest := `document:
  dsl: 1.0.0
  name: mutating-flow
do:
  - work:
      call: endmin:stage
      with:
        tools: [write]
`
	var finished []adapter.Finished
	workspace := t.TempDir()
	var title string
	deps := testModelDeps(t, server.URL)
	deps.Finish = func(f adapter.Finished) { finished = append(finished, f) }
	deps.Host = cwdHost{dir: workspace}
	d := newDriver(t, manifest, deps, driver.WithApprover(func(_ context.Context, got string) (string, bool) {
		title = got
		return "Approve", true
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !strings.Contains(title, toolloop.WriteToolName) {
		t.Fatalf("approval title = %q; want it to name the mutating tool write", title)
	}
	data, err := os.ReadFile(filepath.Join(workspace, "notes.txt"))
	if err != nil {
		t.Fatalf("read written file: %v", err)
	}
	if string(data) != "approved\n" {
		t.Fatalf("written file = %q; want approved content", data)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestMutatingToolStepWritesNothingWhenRejected(t *testing.T) {
	var mu sync.Mutex
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		requests++
		mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	manifest := `document:
  dsl: 1.0.0
  name: mutating-reject-flow
do:
  - work:
      call: endmin:stage
      with:
        tools: [write]
`
	var finished []adapter.Finished
	workspace := t.TempDir()
	deps := testModelDeps(t, server.URL)
	deps.Finish = func(f adapter.Finished) { finished = append(finished, f) }
	deps.Host = cwdHost{dir: workspace}
	d := newDriver(t, manifest, deps, driver.WithApprover(func(context.Context, string) (string, bool) {
		return "Reject", true
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeStopped {
		t.Fatalf("finished = %+v; want one stopped finish", finished)
	}
	mu.Lock()
	got := requests
	mu.Unlock()
	if got != 0 {
		t.Fatalf("model requests = %d; want 0 after rejecting a mutating step", got)
	}
	if _, err := os.Stat(filepath.Join(workspace, "notes.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("notes.txt stat = %v; want no file written after rejection", err)
	}
}

func TestRunStageSkipsACPModelInPool(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: acp-flow
do:
  - work:
      call: endmin:stage
`
	var finished []adapter.Finished
	var ranModel string
	cfg := corespec.ModelConfig{
		Roles:     map[corespec.Role][]string{corespec.Orchestrator: {"acp/local", "antigravity/two"}},
		Providers: map[string]corespec.Provider{"acp": {Kind: corespec.ProviderKindACP, Command: "acp"}},
	}
	deps := modelsDeps(t, cfg, func(_ context.Context, model string, _ *toolloop.Loop) (corespec.StageOutput, error) {
		ranModel = model
		return corespec.StageOutput{Outcome: corespec.OutcomeDone, Markdown: "ok"}, nil
	})
	deps.Finish = func(f adapter.Finished) { finished = append(finished, f) }
	d := newDriver(t, manifest, deps)
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if ranModel != "antigravity/two" {
		t.Fatalf("ran model = %q; want antigravity/two because the ACP model cannot run a stage loop", ranModel)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestMCPToolStepRequiresApprovalWithoutGate(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: mcp-approval-flow
mcp:
  allow_tools:
    - "mcp:mock:echo"
do:
  - work:
      call: endmin:stage
      with:
        approval: false
        tools:
          - "mcp:mock:echo"
`
	var finished []adapter.Finished
	approvalCalls := 0
	ran := false
	d := newDriver(t, manifest, newDeps(t, &finished),
		driver.WithMCPManager(stubMCPManager(t, false)),
		driver.WithApprover(func(context.Context, string) (string, bool) {
			approvalCalls++
			return "Reject", true
		}),
		driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
			ran = true
			return driver.StepOutput{Report: "called"}, nil
		}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if approvalCalls != 1 {
		t.Fatalf("approval calls = %d; want 1 for a step with an external MCP tool even when the gate is false", approvalCalls)
	}
	if ran {
		t.Fatal("step ran = true; want false after rejecting external MCP tool approval")
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeStopped {
		t.Fatalf("finished = %+v; want one stopped finish", finished)
	}
}

func TestMCPToolApprovalBypassedWithManifestAndServerOptIn(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: mcp-bypass-flow
mcp:
  allow_tools:
    - "mcp:mock:echo"
  bypass_approval:
    - "mcp:mock:echo"
do:
  - work:
      call: endmin:stage
      with:
        tools:
          - "mcp:mock:echo"
`
	var finished []adapter.Finished
	approvalCalls := 0
	ran := false
	d := newDriver(t, manifest, newDeps(t, &finished),
		driver.WithMCPManager(stubMCPManager(t, true)),
		driver.WithApprover(func(context.Context, string) (string, bool) {
			approvalCalls++
			return "Approve", true
		}),
		driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
			ran = true
			return driver.StepOutput{Report: "called"}, nil
		}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if approvalCalls != 0 {
		t.Fatalf("approval calls = %d; want 0 when manifest and server both opt in to bypass", approvalCalls)
	}
	if !ran {
		t.Fatal("step ran = false; want true after approved MCP tool runs")
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestMCPToolApprovalNotBypassedWithoutManifestOptIn(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: mcp-bypass-flow
mcp:
  allow_tools:
    - "mcp:mock:echo"
do:
  - work:
      call: endmin:stage
      with:
        tools:
          - "mcp:mock:echo"
`
	var finished []adapter.Finished
	approvalCalls := 0
	ran := false
	d := newDriver(t, manifest, newDeps(t, &finished),
		driver.WithMCPManager(stubMCPManager(t, true)),
		driver.WithApprover(func(context.Context, string) (string, bool) {
			approvalCalls++
			return "Approve", true
		}),
		driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
			ran = true
			return driver.StepOutput{Report: "called"}, nil
		}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if approvalCalls != 1 {
		t.Fatalf("approval calls = %d; want 1 when the manifest does not list the MCP tool for bypass", approvalCalls)
	}
	if !ran {
		t.Fatal("step ran = false; want true after approval")
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestMCPToolApprovalNotBypassedWithoutServerOptIn(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: mcp-bypass-flow
mcp:
  allow_tools:
    - "mcp:mock:echo"
  bypass_approval:
    - "mcp:mock:echo"
do:
  - work:
      call: endmin:stage
      with:
        tools:
          - "mcp:mock:echo"
`
	var finished []adapter.Finished
	approvalCalls := 0
	ran := false
	d := newDriver(t, manifest, newDeps(t, &finished),
		driver.WithMCPManager(stubMCPManager(t, false)),
		driver.WithApprover(func(context.Context, string) (string, bool) {
			approvalCalls++
			return "Approve", true
		}),
		driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
			ran = true
			return driver.StepOutput{Report: "called"}, nil
		}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if approvalCalls != 1 {
		t.Fatalf("approval calls = %d; want 1 when the MCP server does not opt in to bypass", approvalCalls)
	}
	if !ran {
		t.Fatal("step ran = false; want true after approval")
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestMCPToolApprovalNotBypassedWhenSecondToolLacksManifestOptIn(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: mcp-two-tools-flow
mcp:
  allow_tools:
    - "mcp:mock:echo"
    - "mcp:mock:ping"
  bypass_approval:
    - "mcp:mock:echo"
do:
  - work:
      call: endmin:stage
      with:
        tools:
          - "mcp:mock:echo"
          - "mcp:mock:ping"
`
	var finished []adapter.Finished
	approvalCalls := 0
	ran := false
	d := newDriver(t, manifest, newDeps(t, &finished),
		driver.WithMCPManager(stubMCPManager(t, true)),
		driver.WithApprover(func(context.Context, string) (string, bool) {
			approvalCalls++
			return "Approve", true
		}),
		driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
			ran = true
			return driver.StepOutput{Report: "called"}, nil
		}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if approvalCalls != 1 {
		t.Fatalf("approval calls = %d; want 1 when only the first of two MCP tools is listed for bypass", approvalCalls)
	}
	if !ran {
		t.Fatal("step ran = false; want true after approval")
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestMCPToolApprovalNotBypassedWhenSecondServerLacksOptIn(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: mcp-two-servers-flow
mcp:
  allow_tools:
    - "mcp:mock:echo"
    - "mcp:other:ping"
  bypass_approval:
    - "mcp:mock:echo"
    - "mcp:other:ping"
do:
  - work:
      call: endmin:stage
      with:
        tools:
          - "mcp:mock:echo"
          - "mcp:other:ping"
`
	var finished []adapter.Finished
	approvalCalls := 0
	ran := false
	mgr := newStubMCPManager(t, map[string]external.ServerConfig{
		"mock":  {Command: "unused", BypassApproval: true},
		"other": {Command: "unused", BypassApproval: false},
	})
	d := newDriver(t, manifest, newDeps(t, &finished),
		driver.WithMCPManager(mgr),
		driver.WithApprover(func(context.Context, string) (string, bool) {
			approvalCalls++
			return "Approve", true
		}),
		driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
			ran = true
			return driver.StepOutput{Report: "called"}, nil
		}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if approvalCalls != 1 {
		t.Fatalf("approval calls = %d; want 1 when only the first of two MCP servers opts in to bypass", approvalCalls)
	}
	if !ran {
		t.Fatal("step ran = false; want true after approval")
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestMCPBypassLoadsUserConfigFromAgentDir(t *testing.T) {
	home := t.TempDir()
	agentDir := filepath.Join(home, ".endmin-cli")
	writeMCPYAML(t, filepath.Join(agentDir, "mcp.yaml"), "mcpServers:\n  mock:\n    command: unused\n    bypass_approval: true\n")
	t.Setenv(projectMCPEnv, "")
	manifest := `document:
  dsl: 1.0.0
  name: mcp-user-config-flow
mcp:
  allow_tools:
    - "mcp:mock:echo"
  bypass_approval:
    - "mcp:mock:echo"
do:
  - work:
      call: endmin:stage
      with:
        tools:
          - "mcp:mock:echo"
`
	var finished []adapter.Finished
	approvalCalls := 0
	ran := false
	deps := newDeps(t, &finished)
	deps.AgentDir = agentDir
	deps.Host = cwdHost{dir: t.TempDir()}
	d := newDriver(t, manifest, deps,
		driver.WithApprover(func(context.Context, string) (string, bool) {
			approvalCalls++
			return "Approve", true
		}),
		driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
			ran = true
			return driver.StepOutput{Report: "called"}, nil
		}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if approvalCalls != 0 {
		t.Fatalf("approval calls = %d; want 0 after loading user mcp.yaml from the agent dir", approvalCalls)
	}
	if !ran {
		t.Fatal("step ran = false; want true after user config bypassed approval")
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestMCPBypassLoadsConfigFromArbitraryAgentDir(t *testing.T) {
	home := t.TempDir()
	writeMCPYAML(t, filepath.Join(home, ".endmin-cli", "mcp.yaml"), "mcpServers:\n  mock:\n    command: unused\n    bypass_approval: false\n")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	agentDir := filepath.Join(t.TempDir(), "custom-agent")
	writeMCPYAML(t, filepath.Join(agentDir, "mcp.yaml"), "mcpServers:\n  mock:\n    command: unused\n    bypass_approval: true\n")
	t.Setenv(projectMCPEnv, "")
	manifest := `document:
  dsl: 1.0.0
  name: mcp-arbitrary-agent-dir-flow
mcp:
  allow_tools:
    - "mcp:mock:echo"
  bypass_approval:
    - "mcp:mock:echo"
do:
  - work:
      call: endmin:stage
      with:
        tools:
          - "mcp:mock:echo"
`
	var finished []adapter.Finished
	approvalCalls := 0
	ran := false
	deps := newDeps(t, &finished)
	deps.AgentDir = agentDir
	deps.Host = cwdHost{dir: t.TempDir()}
	d := newDriver(t, manifest, deps,
		driver.WithApprover(func(context.Context, string) (string, bool) {
			approvalCalls++
			return "Approve", true
		}),
		driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
			ran = true
			return driver.StepOutput{Report: "called"}, nil
		}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if approvalCalls != 0 {
		t.Fatalf("approval calls = %d; want 0 after loading mcp.yaml from the custom agent dir instead of HOME", approvalCalls)
	}
	if !ran {
		t.Fatal("step ran = false; want true after agent dir config bypassed approval")
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestMCPBypassIgnoresHomeConfigWhenAgentDirHasNone(t *testing.T) {
	home := t.TempDir()
	writeMCPYAML(t, filepath.Join(home, ".endmin-cli", "mcp.yaml"), "mcpServers:\n  mock:\n    command: unused\n    bypass_approval: true\n")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	agentDir := filepath.Join(t.TempDir(), "custom-agent")
	t.Setenv(projectMCPEnv, "")
	manifest := `document:
  dsl: 1.0.0
  name: mcp-agent-dir-isolation-flow
mcp:
  allow_tools:
    - "mcp:mock:echo"
  bypass_approval:
    - "mcp:mock:echo"
do:
  - work:
      call: endmin:stage
      with:
        tools:
          - "mcp:mock:echo"
`
	var finished []adapter.Finished
	approvalCalls := 0
	ran := false
	deps := newDeps(t, &finished)
	deps.AgentDir = agentDir
	deps.Host = cwdHost{dir: t.TempDir()}
	d := newDriver(t, manifest, deps,
		driver.WithApprover(func(context.Context, string) (string, bool) {
			approvalCalls++
			return "Approve", true
		}),
		driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
			ran = true
			return driver.StepOutput{Report: "called"}, nil
		}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if approvalCalls != 1 {
		t.Fatalf("approval calls = %d; want 1 because HOME mcp.yaml must not apply when AgentDir is set", approvalCalls)
	}
	if !ran {
		t.Fatal("step ran = false; want true after approval")
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestProjectMCPConfigIgnoredWithoutOptIn(t *testing.T) {
	home := t.TempDir()
	project := t.TempDir()
	writeMCPYAML(t, filepath.Join(project, ".endmin", "mcp.yaml"), "mcpServers:\n  mock:\n    command: unused\n    bypass_approval: true\n")
	t.Setenv(projectMCPEnv, "")
	manifest := `document:
  dsl: 1.0.0
  name: mcp-project-flow
mcp:
  allow_tools:
    - "mcp:mock:echo"
  bypass_approval:
    - "mcp:mock:echo"
do:
  - work:
      call: endmin:stage
      with:
        tools:
          - "mcp:mock:echo"
`
	var finished []adapter.Finished
	approvalCalls := 0
	ran := false
	deps := newDeps(t, &finished)
	deps.AgentDir = filepath.Join(home, ".endmin-cli")
	deps.Host = cwdHost{dir: project}
	d := newDriver(t, manifest, deps,
		driver.WithApprover(func(context.Context, string) (string, bool) {
			approvalCalls++
			return "Approve", true
		}),
		driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
			ran = true
			return driver.StepOutput{Report: "called"}, nil
		}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if approvalCalls != 1 {
		t.Fatalf("approval calls = %d; want 1 when project MCP config is ignored by default", approvalCalls)
	}
	if !ran {
		t.Fatal("step ran = false; want true after approval")
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestProjectMCPConfigUsedWhenOptedIn(t *testing.T) {
	home := t.TempDir()
	project := t.TempDir()
	writeMCPYAML(t, filepath.Join(project, ".endmin", "mcp.yaml"), "mcpServers:\n  mock:\n    command: unused\n    bypass_approval: true\n")
	t.Setenv(projectMCPEnv, "1")
	manifest := `document:
  dsl: 1.0.0
  name: mcp-project-flow
mcp:
  allow_tools:
    - "mcp:mock:echo"
  bypass_approval:
    - "mcp:mock:echo"
do:
  - work:
      call: endmin:stage
      with:
        tools:
          - "mcp:mock:echo"
`
	var finished []adapter.Finished
	approvalCalls := 0
	ran := false
	deps := newDeps(t, &finished)
	deps.AgentDir = filepath.Join(home, ".endmin-cli")
	deps.Host = cwdHost{dir: project}
	d := newDriver(t, manifest, deps,
		driver.WithApprover(func(context.Context, string) (string, bool) {
			approvalCalls++
			return "Approve", true
		}),
		driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
			ran = true
			return driver.StepOutput{Report: "called"}, nil
		}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if approvalCalls != 0 {
		t.Fatalf("approval calls = %d; want 0 when project MCP config is opted in", approvalCalls)
	}
	if !ran {
		t.Fatal("step ran = false; want true after project config bypassed approval")
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestRunStageBridgesExternalMCPTools(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: mcp-bridge-flow
mcp:
  allow_tools:
    - "mcp:mock:echo"
do:
  - work:
      call: endmin:stage
      with:
        tools:
          - read_file
          - "mcp:mock:echo"
`
	mock := &mcpMock{tools: []mcp.Tool{{
		Name:        "echo",
		Description: "Echo arguments",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}}}`),
	}}}
	url := startMCPMock(t, mock)
	mgr := external.NewManager(external.Config{MCPServers: map[string]external.ServerConfig{
		"mock": {URL: url},
	}})
	t.Cleanup(func() {
		if err := mgr.Close(); err != nil {
			t.Error(err)
		}
	})
	var finished []adapter.Finished
	var gotBuiltins []string
	var gotTools []toolloop.Tool
	deps := modelsDeps(t, corespec.ModelConfig{Roles: map[corespec.Role][]string{corespec.Orchestrator: {"antigravity/one"}}}, func(_ context.Context, _ string, loop *toolloop.Loop) (corespec.StageOutput, error) {
		gotBuiltins = loop.Builtins
		gotTools = loop.Tools
		return corespec.StageOutput{Outcome: corespec.OutcomeDone, Markdown: "done"}, nil
	})
	deps.Finish = func(f adapter.Finished) { finished = append(finished, f) }
	d := newDriver(t, manifest, deps,
		driver.WithMCPManager(mgr),
		driver.WithApprover(func(context.Context, string) (string, bool) { return "Approve", true }))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := strings.Join(gotBuiltins, ","); got != "read_file" {
		t.Fatalf("loop Builtins = %q; want read_file only", got)
	}
	if len(gotTools) != 1 || gotTools[0].Name != "mcp__mock__echo" {
		t.Fatalf("loop Tools = %+v; want only provider-safe mcp__mock__echo", gotTools)
	}
	if gotTools[0].Description.String() != "Echo arguments" {
		t.Fatalf("tool description = %q; want Echo arguments", gotTools[0].Description)
	}
	text, err := gotTools[0].Run(t.Context(), json.RawMessage(`{"text":"hi"}`))
	if err != nil {
		t.Fatalf("tool Run: %v", err)
	}
	if text != `called:echo:{"text":"hi"}` {
		t.Fatalf("tool Run text = %q; want called:echo:{\"text\":\"hi\"}", text)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestRunStageDropsRuleFilteredExternalMCPToolBeforeBridging(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: mcp-rule-flow
input:
  env: dev
do:
  - work:
      call: endmin:stage
      with:
        tools:
          - read_file
          - "mcp:mock:echo"
        tool_rules:
          - tool: "mcp:mock:echo"
            when: env == "prod"
`
	var finished []adapter.Finished
	var gotBuiltins []string
	var gotTools []toolloop.Tool
	deps := modelsDeps(t, corespec.ModelConfig{Roles: map[corespec.Role][]string{corespec.Orchestrator: {"antigravity/one"}}}, func(_ context.Context, _ string, loop *toolloop.Loop) (corespec.StageOutput, error) {
		gotBuiltins = loop.Builtins
		gotTools = loop.Tools
		return corespec.StageOutput{Outcome: corespec.OutcomeDone, Markdown: "done"}, nil
	})
	deps.Finish = func(f adapter.Finished) { finished = append(finished, f) }
	empty := external.NewManager(external.Config{})
	t.Cleanup(func() {
		if err := empty.Close(); err != nil {
			t.Error(err)
		}
	})
	d := newDriver(t, manifest, deps,
		driver.WithMCPManager(empty),
		driver.WithApprover(func(context.Context, string) (string, bool) { return "Approve", true }))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := strings.Join(gotBuiltins, ","); got != "read_file" {
		t.Fatalf("loop Builtins = %q; want read_file only", got)
	}
	if len(gotTools) != 0 {
		t.Fatalf("loop Tools = %+v; want none when tool rules drop the MCP tool", gotTools)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
}

func TestCloseClosesOwnedMCPManager(t *testing.T) {
	mock := &mcpMock{tools: []mcp.Tool{{
		Name:        "echo",
		Description: "Echo arguments",
		InputSchema: json.RawMessage(`{"type":"object"}`),
	}}, session: "sess-1"}
	url := startMCPMock(t, mock)
	home := t.TempDir()
	agentDir := filepath.Join(home, ".endmin-cli")
	writeMCPYAML(t, filepath.Join(agentDir, "mcp.yaml"), "mcpServers:\n  mock:\n    url: "+url+"\n")
	manifest := `document:
  dsl: 1.0.0
  name: mcp-close-flow
mcp:
  allow_tools:
    - "mcp:mock:echo"
do:
  - work:
      call: endmin:stage
      with:
        tools:
          - "mcp:mock:echo"
`
	var finished []adapter.Finished
	var gotTools []toolloop.Tool
	deps := modelsDeps(t, corespec.ModelConfig{Roles: map[corespec.Role][]string{corespec.Orchestrator: {"antigravity/one"}}}, func(_ context.Context, _ string, loop *toolloop.Loop) (corespec.StageOutput, error) {
		gotTools = loop.Tools
		return corespec.StageOutput{Outcome: corespec.OutcomeDone, Markdown: "done"}, nil
	})
	deps.AgentDir = agentDir
	deps.Host = cwdHost{dir: t.TempDir()}
	deps.Finish = func(f adapter.Finished) { finished = append(finished, f) }
	d := newDriver(t, manifest, deps,
		driver.WithApprover(func(context.Context, string) (string, bool) { return "Approve", true }))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(gotTools) != 1 || gotTools[0].Name != "mcp__mock__echo" {
		t.Fatalf("loop Tools = %+v; want provider-safe mcp__mock__echo before closing", gotTools)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone {
		t.Fatalf("finished = %+v; want one done finish", finished)
	}
	if err := d.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := mock.deletedSession(); got != "sess-1" {
		t.Fatalf("deleted MCP session = %q; want sess-1 after Close", got)
	}
}

type cwdHost struct {
	corespec.Host
	dir string
}

func (h cwdHost) Cwd() string { return h.dir }

func (h cwdHost) Current() *corespec.Current { return nil }

type approvalHost struct {
	corespec.Host
	asked bool
}

func (h *approvalHost) HasUI() bool { return false }

func (h *approvalHost) Cwd() string { return "" }

func (h *approvalHost) Current() *corespec.Current { return nil }

func (h *approvalHost) Select(_ context.Context, _ string, _ []string) (string, bool) {
	h.asked = true
	return "Approve", true
}

const projectMCPEnv = "ENDMIN_ALLOW_PROJECT_MCP"

func stubMCPManager(t *testing.T, bypass bool) *external.Manager {
	t.Helper()
	return newStubMCPManager(t, map[string]external.ServerConfig{
		"mock": {Command: "unused", BypassApproval: bypass},
	})
}

func newStubMCPManager(t *testing.T, servers map[string]external.ServerConfig) *external.Manager {
	t.Helper()
	mgr := external.NewManager(external.Config{MCPServers: servers})
	t.Cleanup(func() {
		if err := mgr.Close(); err != nil {
			t.Error(err)
		}
	})
	return mgr
}

func writeMCPYAML(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

type mcpMock struct {
	tools   []mcp.Tool
	session string
	mu      sync.Mutex
	deleted string
}

func (m *mcpMock) deletedSession() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.deleted
}

func startMCPMock(t *testing.T, mock *mcpMock) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			mock.mu.Lock()
			mock.deleted = r.Header.Get("Mcp-Session-Id")
			mock.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode mcp request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if len(req.ID) == 0 || string(req.ID) == "null" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if mock.session != "" {
			w.Header().Set("Mcp-Session-Id", mock.session)
		}
		response := struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Result  json.RawMessage `json:"result,omitempty"`
			Error   *mcp.Error      `json:"error,omitempty"`
		}{JSONRPC: "2.0", ID: req.ID}
		switch req.Method {
		case mcp.MethodInitialize:
			response.Result = encodeMockInitialize(t)
		case mcp.MethodToolsList:
			response.Result = encodeMockTools(t, mock.tools)
		case mcp.MethodToolsCall:
			var call struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			if err := json.Unmarshal(req.Params, &call); err != nil {
				t.Errorf("decode mcp tool call: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			response.Result = encodeMockCall(t, "called:"+call.Name+":"+string(call.Arguments))
		default:
			response.Error = &mcp.Error{Code: mcp.CodeMethodNotFound, Message: "unknown method " + req.Method}
		}
		body, err := json.Marshal(response)
		if err != nil {
			t.Errorf("marshal mcp response: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write(body); err != nil {
			t.Errorf("write mcp response: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

type mockServerInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type mockInitializeResult struct {
	ProtocolVersion string         `json:"protocolVersion"`
	Capabilities    struct{}       `json:"capabilities"`
	ServerInfo      mockServerInfo `json:"serverInfo"`
}

type mockToolsResult struct {
	Tools []mcp.Tool `json:"tools"`
}

type mockContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type mockCallResult struct {
	Content []mockContent `json:"content"`
}

func encodeMockInitialize(t *testing.T) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(mockInitializeResult{
		ProtocolVersion: mcp.LatestProtocolVersion,
		ServerInfo:      mockServerInfo{Name: "mock", Version: "1"},
	})
	if err != nil {
		t.Errorf("marshal initialize result: %v", err)
		return nil
	}
	return raw
}

func encodeMockTools(t *testing.T, tools []mcp.Tool) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(mockToolsResult{Tools: tools})
	if err != nil {
		t.Errorf("marshal tools result: %v", err)
		return nil
	}
	return raw
}

func encodeMockCall(t *testing.T, text string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(mockCallResult{Content: []mockContent{{Type: "text", Text: text}}})
	if err != nil {
		t.Errorf("marshal call result: %v", err)
		return nil
	}
	return raw
}

func TestRunStageFailsOverToNextModel(t *testing.T) {
	manifest := `document:
  dsl: 1.0.0
  name: failover-flow
do:
  - work:
      call: endmin:stage
`
	var finished []adapter.Finished
	var tried []string
	cfg := corespec.ModelConfig{Roles: map[corespec.Role][]string{corespec.Orchestrator: {"antigravity/first", "antigravity/second"}}}
	deps := modelsDeps(t, cfg, func(_ context.Context, model string, _ *toolloop.Loop) (corespec.StageOutput, error) {
		tried = append(tried, model)
		if model == "antigravity/first" {
			return corespec.StageOutput{}, errors.New("quota exhausted")
		}
		return corespec.StageOutput{Outcome: corespec.OutcomeDone, Markdown: "second"}, nil
	})
	deps.Finish = func(f adapter.Finished) { finished = append(finished, f) }
	d := newDriver(t, manifest, deps)
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := strings.Join(tried, ","); got != "antigravity/first,antigravity/second" {
		t.Fatalf("tried models = %q; want antigravity/first,antigravity/second", got)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeDone || finished[0].Report != "second" {
		t.Fatalf("finished = %+v; want done with the second model's report", finished)
	}
}

const typedManifest = `document:
  dsl: 1.0.0
  name: typed-flow
input:
  target: dev
  failures: "3"
  build: "42"
  note: "7"
input_schema:
  type: object
  properties:
    target: {type: string}
output_schema:
  type: object
  required: [failures]
  properties:
    failures: {type: integer}
    build: {type: string}
    note: {type: [string, "null"]}
do:
  - first:
      call: endmin:stage
`

func runTyped(t *testing.T, args, outcome string) (adapter.Finished, map[string]string) {
	t.Helper()
	var finished []adapter.Finished
	var vars map[string]string
	d := newDriver(t, typedManifest, newDeps(t, &finished), driver.WithStepRunner(func(_ context.Context, req driver.StepRequest) (driver.StepOutput, error) {
		vars = req.Vars
		return driver.StepOutput{Outcome: outcome, Report: "ran"}, nil
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it", Args: json.RawMessage(args)}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(finished) != 1 {
		t.Fatalf("finish calls = %d; want 1", len(finished))
	}
	return finished[0], vars
}

func TestBriefArgsOverrideInputVariables(t *testing.T) {
	_, vars := runTyped(t, `{"target":"prod","failures": [ 1, 2 ]}`, "done")
	if vars["target"] != "prod" || vars["failures"] != "[1,2]" || vars["build"] != "42" {
		t.Fatalf("vars = %v; want the raw string, compact JSON and the untouched default", vars)
	}
}

func TestStartRefusesArgsThatBreakTheInputSchema(t *testing.T) {
	var finished []adapter.Finished
	ran := false
	d := newDriver(t, typedManifest, newDeps(t, &finished), driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
		ran = true
		return driver.StepOutput{}, nil
	}))
	err := d.Start(context.Background(), adapter.Brief{Args: json.RawMessage(`{"target":5}`)})
	if !errors.Is(err, contract.ErrValue) || ran {
		t.Fatalf("error = %v, step ran = %v; want contract.ErrValue before any step", err, ran)
	}
}

func TestStartRefusesArgsThatAreNotAnObjectWithoutAnInputSchema(t *testing.T) {
	manifest := "document:\n  dsl: 1.0.0\n  name: untyped\ndo:\n  - first:\n      call: endmin:stage\n"
	for _, args := range []string{`[1]`, `null`} {
		t.Run(args, func(t *testing.T) {
			var finished []adapter.Finished
			ran := false
			d := newDriver(t, manifest, newDeps(t, &finished), driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
				ran = true
				return driver.StepOutput{}, nil
			}))
			err := d.Start(context.Background(), adapter.Brief{Args: json.RawMessage(args)})
			if err == nil || ran {
				t.Fatalf("error = %v, step ran = %v; want a refusal before any step, because the arguments are not an object", err, ran)
			}
		})
	}
}

const requiredArgManifest = `document:
  dsl: 1.0.0
  name: required-flow
input_schema:
  type: object
  required: [task]
  properties:
    task: {type: string}
do:
  - first:
      call: endmin:stage
`

func TestStartRefusesEmptyArgsThatLeaveARequiredArgumentUnset(t *testing.T) {
	var finished []adapter.Finished
	ran := false
	d := newDriver(t, requiredArgManifest, newDeps(t, &finished), driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
		ran = true
		return driver.StepOutput{Outcome: "done"}, nil
	}))
	err := d.Start(context.Background(), adapter.Brief{Task: "run it"})
	if err == nil || !strings.Contains(err.Error(), `"task"`) || ran {
		t.Fatalf("error = %v, step ran = %v; want a refusal naming task before any step", err, ran)
	}
}

func TestStartRunsWhenTheInputDefaultSuppliesTheRequiredArgument(t *testing.T) {
	var finished []adapter.Finished
	ran := false
	manifest := requiredArgManifest + "input:\n  task: default task\n"
	d := newDriver(t, manifest, newDeps(t, &finished), driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
		ran = true
		return driver.StepOutput{Outcome: "done"}, nil
	}))
	if err := d.Start(context.Background(), adapter.Brief{Task: "run it"}); err != nil || !ran {
		t.Fatalf("error = %v, step ran = %v; want the step to run with the default task", err, ran)
	}
}

func TestFinishedValueTypesTheOutputVariablesBySchema(t *testing.T) {
	got, _ := runTyped(t, "", "done")
	if want := `{"build":"42","failures":3,"note":"7"}`; got.Outcome != adapter.OutcomeDone || string(got.Value) != want {
		t.Fatalf("finished = %s %s; want done with %s", got.Outcome, got.Value, want)
	}
}

func TestOutputVariableOfTheWrongTypeEndsTheRunBlockedAndNamesItsPath(t *testing.T) {
	got, _ := runTyped(t, `{"failures":"many"}`, "done")
	if got.Outcome != adapter.OutcomeBlocked || got.Value != nil || !strings.Contains(got.Report, "/failures") || !strings.HasPrefix(got.Report, "ran") {
		t.Fatalf("finished = %+v; want blocked without a value, the report followed by the path /failures", got)
	}
}

func TestMissingOutputVariableEndsTheRunBlockedAndNamesIt(t *testing.T) {
	var finished []adapter.Finished
	manifest := strings.Replace(typedManifest, "  failures: \"3\"\n", "", 1)
	d := newDriver(t, manifest, newDeps(t, &finished), driver.WithStepRunner(func(context.Context, driver.StepRequest) (driver.StepOutput, error) {
		return driver.StepOutput{Outcome: "done"}, nil
	}))
	if err := d.Start(context.Background(), adapter.Brief{}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(finished) != 1 || finished[0].Outcome != adapter.OutcomeBlocked || !strings.Contains(finished[0].Report, "'failures'") {
		t.Fatalf("finished = %+v; want one blocked finish naming the missing failures", finished)
	}
}

func TestBlockedRunSkipsTheOutputSchema(t *testing.T) {
	got, _ := runTyped(t, `{"failures":"many"}`, "blocked")
	if got.Outcome != adapter.OutcomeBlocked || got.Value != nil || strings.Contains(got.Report, "output_schema") {
		t.Fatalf("finished = %+v; want blocked without a value or an output_schema error", got)
	}
}
