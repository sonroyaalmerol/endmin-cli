package ops

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/targets"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

type observedContext struct {
	context.Context
	once   sync.Once
	waited chan struct{}
}

func (c *observedContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waited) })
	return c.Context.Done()
}

func technicianDeps(onModel func(context.Context, *toolloop.Loop) (spec.StageOutput, error)) adapter.Deps {
	return adapter.Deps{
		Models: spec.ModelConfig{Roles: map[spec.Role][]string{spec.LinuxTechnician: {"antigravity/x"}}}.Now,
		AgentLoop: func(ctx context.Context, _ string, loop *toolloop.Loop) (spec.StageOutput, error) {
			return onModel(ctx, loop)
		},
	}
}

func testParts() parts {
	return newParts(targets.Executor(&targets.Host{}, targets.NewVault(nil)), adapter.Deps{}, nil)
}

var technicianTask = json.RawMessage(`{"task":"look","targets":["web-1"]}`)

func TestATechnicianWaitsForTheRunningWorker(t *testing.T) {
	release := make(chan struct{})
	firstStarted := make(chan struct{})
	firstFinished := make(chan struct{})
	secondModel := make(chan struct{})
	secondTools := make(chan struct{})
	var models, toolSets atomic.Int32
	p := testParts()
	tool := workerTool(technicianDeps(func(_ context.Context, _ *toolloop.Loop) (spec.StageOutput, error) {
		switch models.Add(1) {
		case 1:
			close(firstStarted)
			<-release
			close(firstFinished)
		case 2:
			select {
			case <-firstFinished:
			default:
				t.Error("the second worker started its model before the first finished")
			}
			close(secondModel)
		}
		return spec.StageOutput{Outcome: spec.OutcomeDone, Markdown: "ok"}, nil
	}), nil, p.kit, func(kit opstools.Kit) []toolkit.Tool {
		if toolSets.Add(1) == 2 {
			select {
			case <-firstFinished:
			default:
				t.Error("the second worker prepared its tools before the first finished")
			}
			close(secondTools)
		}
		return p.technician(kit)
	})
	first := make(chan error, 1)
	go func() {
		_, err := tool.Run(t.Context(), technicianTask, nil)
		first <- err
	}()
	<-firstStarted
	waiting := &observedContext{Context: t.Context(), waited: make(chan struct{})}
	second := make(chan error, 1)
	go func() {
		_, err := tool.Run(waiting, technicianTask, nil)
		second <- err
	}()
	select {
	case <-waiting.waited:
	case <-secondModel:
		t.Fatal("the second worker started while the first still ran")
	case <-secondTools:
		t.Fatal("the second worker prepared its tools while the first still ran")
	}
	select {
	case <-secondModel:
		t.Fatal("the second worker started while the first still ran")
	default:
	}
	select {
	case <-secondTools:
		t.Fatal("the second worker prepared its tools while the first still ran")
	default:
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	select {
	case <-secondModel:
	default:
		t.Fatal("the second worker never started its model")
	}
}

func TestAQueuedWorkerReportsItsWaitUntilItRuns(t *testing.T) {
	release := make(chan struct{})
	firstStarted := make(chan struct{})
	var models atomic.Int32
	p := testParts()
	tool := workerTool(technicianDeps(func(_ context.Context, _ *toolloop.Loop) (spec.StageOutput, error) {
		if models.Add(1) == 1 {
			close(firstStarted)
			<-release
		}
		return spec.StageOutput{Outcome: spec.OutcomeDone, Markdown: "ok"}, nil
	}), nil, p.kit, p.technician)
	gateWaitEvery = time.Millisecond
	defer func() { gateWaitEvery = defaultGateWait }()
	first := make(chan error, 1)
	go func() {
		_, err := tool.Run(t.Context(), technicianTask, nil)
		first <- err
	}()
	<-firstStarted
	statuses := make(chan string, 2)
	second := make(chan error, 1)
	go func() {
		_, err := tool.Run(t.Context(), technicianTask, func(text string) {
			select {
			case statuses <- text:
			default:
			}
		})
		second <- err
	}()
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	for range 2 {
		select {
		case notice := <-statuses:
			if notice != gateWaitingNotice {
				t.Fatalf("status while waiting = %q, want %q", notice, gateWaitingNotice)
			}
		case <-timer.C:
			t.Fatal("the queued worker did not report its wait again while the other technician ran")
		}
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
}

func TestAWaitingWorkerStopsWhenItsContextIsCanceled(t *testing.T) {
	release := make(chan struct{})
	firstStarted := make(chan struct{})
	secondModel := make(chan struct{})
	var models atomic.Int32
	p := testParts()
	tool := workerTool(technicianDeps(func(_ context.Context, _ *toolloop.Loop) (spec.StageOutput, error) {
		if models.Add(1) == 1 {
			close(firstStarted)
			<-release
		} else {
			close(secondModel)
		}
		return spec.StageOutput{Outcome: spec.OutcomeDone, Markdown: "ok"}, nil
	}), nil, p.kit, p.technician)
	first := make(chan error, 1)
	go func() {
		_, err := tool.Run(t.Context(), technicianTask, nil)
		first <- err
	}()
	<-firstStarted
	cancelable, cancel := context.WithCancel(t.Context())
	defer cancel()
	waiting := &observedContext{Context: cancelable, waited: make(chan struct{})}
	second := make(chan error, 1)
	go func() {
		_, err := tool.Run(waiting, technicianTask, nil)
		second <- err
	}()
	select {
	case <-waiting.waited:
	case <-secondModel:
		t.Fatal("the second worker started without waiting for the lock")
	}
	cancel()
	if err := <-second; !errors.Is(err, context.Canceled) {
		t.Fatalf("waiting worker returned %v, want context.Canceled", err)
	}
	select {
	case <-secondModel:
		t.Fatal("the canceled worker started its model")
	default:
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
}
