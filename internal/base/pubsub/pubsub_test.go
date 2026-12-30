package pubsub_test

import (
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/pubsub"
)

func TestPublishDropsWhenBufferFull(t *testing.T) {
	bus := pubsub.New[int](2)
	sub := bus.Subscribe()
	for i := range 5 {
		bus.Publish(i)
	}
	must.Equal(t, len(sub.Events()), 2)
	must.Equal(t, sub.Dropped(), 3)
	<-sub.Events()
	<-sub.Events()
	bus.Publish(9)
	select {
	case got := <-sub.Events():
		must.Equal(t, got, 9)
	default:
		t.Fatal("event not delivered after draining")
	}
}

func TestCloseClosesSubscribers(t *testing.T) {
	bus := pubsub.New[int](1)
	sub := bus.Subscribe()
	bus.Close()
	if _, ok := <-sub.Events(); ok {
		t.Fatal("subscription not closed")
	}
	late := bus.Subscribe()
	if _, ok := <-late.Events(); ok {
		t.Fatal("subscription created after close is not closed")
	}
	bus.Publish(1)
	bus.Close()
}

func TestUnsubscribeIsIdempotent(t *testing.T) {
	bus := pubsub.New[int](2)
	sub := bus.Subscribe()
	sub.Unsubscribe()
	if _, ok := <-sub.Events(); ok {
		t.Fatal("subscription not closed")
	}
	sub.Unsubscribe()
	other := bus.Subscribe()
	bus.Publish(1)
	must.Equal(t, len(other.Events()), 1)
}

func TestStreamDrainsBurstInOrder(t *testing.T) {
	b := pubsub.New[int](1)
	stream := b.SubscribeStream()
	defer stream.Unsubscribe()
	slow := b.SubscribeStream()
	for i := range 5000 {
		b.Publish(i)
	}
	slow.Unsubscribe()
	for i := range 5000 {
		if got, ok := <-stream.Events(); !ok || got != i {
			t.Fatalf("got %d open=%t, want %d", got, ok, i)
		}
	}
	b.Close()
	if _, ok := <-stream.Events(); ok {
		t.Fatal("stream still open")
	}
}

func TestClosingBusEndsBlockedStreamDrain(t *testing.T) {
	b := pubsub.New[int](1)
	stream := b.SubscribeStream()
	for i := range 3 {
		b.Publish(i)
	}
	b.Close()
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	for received := 0; ; received++ {
		select {
		case _, ok := <-stream.Events():
			if !ok {
				return
			}
			if received >= 2 {
				t.Fatal("stream kept delivering queued events after bus.Close")
			}
		case <-timer.C:
			t.Fatal("stream events did not close after bus.Close while the drain was blocked")
		}
	}
}
