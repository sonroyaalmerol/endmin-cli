package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func slowJob(h *Host, id string, release <-chan struct{}) *bridgeJob {
	ctx, cancel := context.WithCancel(context.Background())
	job := &bridgeJob{id: id, tool: "implement_worker", cancel: cancel, done: make(chan struct{})}
	h.jobs.add(job)
	go func() {
		defer close(job.done)
		select {
		case <-release:
			job.out = jobOutcome{text: "implemented"}
		case <-ctx.Done():
			job.out = jobOutcome{err: ctx.Err()}
		}
	}()
	return job
}

func TestBridgeJobWaitLimitCancelsJob(t *testing.T) {
	f := newFixture(t, nil)
	f.host.callBudget = 5 * time.Millisecond
	f.host.maxJobWaits = 2
	handler := &bridgeHandler{host: f.host}
	job := slowJob(f.host, "job-limit", make(chan struct{}))

	first, err := handler.await(context.Background(), job)
	if err != nil {
		t.Fatal(err)
	}
	if first.IsError || !strings.Contains(first.Text, "wait 1 of 2") {
		t.Fatalf("first pending result = %+v", first)
	}
	second, err := handler.Call(context.Background(), WaitToolName, json.RawMessage(`{"job":"job-limit"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !second.IsError || !strings.Contains(second.Text, "exceeded the wait limit") {
		t.Fatalf("abandoned result = %+v", second)
	}
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-job.done:
	case <-timer.C:
		t.Fatal("job kept running after the wait limit")
	}
	if job.out.err == nil {
		t.Fatal("job did not observe context cancellation")
	}
	f.host.jobs.mu.Lock()
	pending := len(f.host.jobs.jobs)
	f.host.jobs.mu.Unlock()
	if pending != 0 || f.host.jobs.pending() != nil {
		t.Fatalf("jobs remain tracked after the wait limit: %d", pending)
	}
}

func TestBridgeJobOutlivesCallBudget(t *testing.T) {
	f := newFixture(t, nil)
	f.host.callBudget = 20 * time.Millisecond
	handler := &bridgeHandler{host: f.host}
	release := make(chan struct{})
	job := slowJob(f.host, "job-1", release)

	res, err := handler.await(context.Background(), job)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError || !strings.Contains(res.Text, "job-1") || !strings.Contains(res.Text, WaitToolName) {
		t.Fatalf("pending result = %+v", res)
	}
	select {
	case <-job.done:
		t.Fatal("job stopped when the call budget expired")
	default:
	}

	busy, err := handler.Call(context.Background(), "read_file", json.RawMessage(`{"path":"x"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !busy.IsError || !strings.Contains(busy.Text, "job-1") {
		t.Fatalf("busy result = %+v", busy)
	}

	close(release)
	f.host.callBudget = time.Second
	done, err := handler.Call(context.Background(), WaitToolName, json.RawMessage(`{"job":"job-1"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if done.IsError || done.Text != "implemented" {
		t.Fatalf("wait result = %+v", done)
	}
	if f.host.jobs.get("job-1") != nil {
		t.Fatal("finished job still tracked")
	}
	again, err := handler.Call(context.Background(), WaitToolName, json.RawMessage(`{"job":"job-1"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !again.IsError {
		t.Fatalf("second wait = %+v, want an error", again)
	}
}

func TestBridgeJobCancelledWithCall(t *testing.T) {
	f := newFixture(t, nil)
	f.host.callBudget = time.Minute
	handler := &bridgeHandler{host: f.host}
	job := slowJob(f.host, "job-2", make(chan struct{}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := handler.await(ctx, job); !errors.Is(err, context.Canceled) {
		t.Fatalf("await err = %v, want canceled", err)
	}
	firstTimer := time.NewTimer(time.Second)
	defer firstTimer.Stop()
	select {
	case <-job.done:
	case <-firstTimer.C:
		t.Fatal("job kept running after its call was cancelled")
	}
	if f.host.jobs.get("job-2") != nil {
		t.Fatal("cancelled job still tracked")
	}
}

func TestBridgeJobsCancelledAtTurnEnd(t *testing.T) {
	f := newFixture(t, nil)
	job := slowJob(f.host, "job-3", make(chan struct{}))
	f.host.endPrompt()
	secondTimer := time.NewTimer(time.Second)
	defer secondTimer.Stop()
	select {
	case <-job.done:
	case <-secondTimer.C:
		t.Fatal("job outlived the turn")
	}
	if f.host.jobs.pending() != nil {
		t.Fatal("jobs remain after the turn ended")
	}
}
