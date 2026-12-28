package coding_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

// slowScope is a checker that only has agent processes to ask.
type slowScope struct{ asked, ended atomic.Int64 }

func (s *slowScope) Slow() bool { return true }
func (s *slowScope) Turn(ctx context.Context, _, _, _ string) (bool, string, error) {
	s.asked.Add(1)
	<-ctx.Done()
	s.ended.Add(1)
	return false, "", ctx.Err()
}

// A check by a slow model neither holds up a tool call nor outlives the
// session, and only one runs at a time.
func TestASlowScopeCheckRunsBesideTheWork(t *testing.T) {
	e := newEnv(t)
	scope := &slowScope{}
	e.scopeTurnEnv(scope, spec.ScopeEnforce, 1)
	e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	started := time.Now()
	for n := range 16 {
		if block := e.scopeCheck(n); block != nil {
			t.Fatalf("blocked: %+v", block)
		}
	}
	testkit.WaitFor(t, 5*time.Second, func() bool { return scope.asked.Load() == 1 }, "the check to start")
	if took := time.Since(started); took > 30*time.Second {
		t.Fatalf("the calls took %s", took)
	}
	if err := e.engine.Close(); err != nil {
		t.Fatal(err)
	}
	if scope.asked.Load() != 1 || scope.ended.Load() != 1 {
		t.Fatalf("asked %d times, %d ended", scope.asked.Load(), scope.ended.Load())
	}
}

// lateScope is a slow checker that judges drift once it is let go.
type lateScope struct {
	release chan struct{}
	done    atomic.Bool
}

func (s *lateScope) Slow() bool { return true }
func (s *lateScope) Turn(ctx context.Context, _, _, _ string) (bool, string, error) {
	defer s.done.Store(true)
	select {
	case <-s.release:
		return false, "plans instead of executing", nil
	case <-ctx.Done():
		return false, "", ctx.Err()
	}
}

// A slow check that ends after the stage handed off says nothing: a steer then
// would start a turn and keep the saved outcome from applying.
func TestALateScopeCheckLeavesAHandedOffStageAlone(t *testing.T) {
	e := newEnv(t)
	scope := &lateScope{release: make(chan struct{})}
	e.scopeTurnEnv(scope, spec.ScopeWarn, 1)
	e.startResearch(startPrompt)
	e.advanceTo(workflow.StageExecute)
	for n := range 16 {
		e.scopeCheck(n)
	}
	e.advanceWithReceipt("blocked")
	before := len(e.messages())
	close(scope.release)
	testkit.WaitFor(t, 5*time.Second, scope.done.Load, "the check to end")
	if err := e.engine.Close(); err != nil {
		t.Fatal(err)
	}
	if got := len(e.messages()); got != before {
		t.Fatalf("messages = %d, want %d", got, before)
	}
}
