package base

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestWaitingForAPersonUsesNoTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		outer, stopOuter := WithPatience(t.Context(), 2*time.Minute)
		defer stopOuter()
		inner, stopInner := WithPatience(outer, time.Minute)
		defer stopInner()
		child, stopChild := context.WithCancel(inner)
		defer stopChild()

		time.Sleep(50 * time.Second)
		first, second := Waiting(child), Waiting(child)
		time.Sleep(time.Hour)
		first()
		first()
		time.Sleep(time.Hour)
		if left, ok := TimeLeft(child); !ok || left != 10*time.Second || child.Err() != nil {
			t.Fatalf("after waiting: %v left, %v", left, child.Err())
		}
		second()
		time.Sleep(9 * time.Second)
		if child.Err() != nil {
			t.Fatalf("ended early: %v", child.Err())
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if !errors.Is(child.Err(), context.DeadlineExceeded) || !errors.Is(context.Cause(child), context.DeadlineExceeded) || !errors.Is(inner.Err(), context.DeadlineExceeded) {
			t.Fatalf("out of time: child %v, inner %v", child.Err(), inner.Err())
		}
		if outer.Err() != nil {
			t.Fatalf("the outer time ended with the inner: %v", outer.Err())
		}
		time.Sleep(time.Minute)
		if !errors.Is(outer.Err(), context.DeadlineExceeded) {
			t.Fatalf("outer = %v", outer.Err())
		}
	})
}

func TestPatienceEndsWithItsParent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		parent, stop := context.WithCancel(t.Context())
		ctx, cancel := WithPatience(parent, time.Minute)
		defer cancel()
		resume := Waiting(ctx)
		stop()
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Fatalf("Err = %v", ctx.Err())
		}
		<-ctx.Done()
		resume()
		if _, ok := TimeLeft(parent); ok {
			t.Fatal("a plain context has time")
		}
		Waiting(parent)()
	})
}
