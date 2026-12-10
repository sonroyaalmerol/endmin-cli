package pubsub_test

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/pubsub"
)

func TestPublishDeliversToAllSubscribers(t *testing.T) {
	bus := pubsub.New[int](4)
	first := bus.Subscribe()
	second := bus.Subscribe()
	bus.Publish(1)
	bus.Publish(2)
	for name, sub := range map[string]*pubsub.Subscription[int]{"first": first, "second": second} {
		for _, want := range []int{1, 2} {
			select {
			case got := <-sub.Events():
				if got != want {
					t.Fatalf("%s: event = %d, want %d", name, got, want)
				}
			default:
				t.Fatalf("%s: event %d not delivered", name, want)
			}
		}
		if sub.Dropped() != 0 {
			t.Fatalf("%s: dropped = %d, want 0", name, sub.Dropped())
		}
	}
}

func TestNewUsesDefaultBuffer(t *testing.T) {
	for _, buffer := range []int{0, -1} {
		bus := pubsub.New[int](buffer)
		sub := bus.Subscribe()
		for i := 0; i < pubsub.DefaultBuffer; i++ {
			bus.Publish(i)
		}
		if got := len(sub.Events()); got != pubsub.DefaultBuffer {
			t.Fatalf("buffer %d: buffered = %d, want %d", buffer, got, pubsub.DefaultBuffer)
		}
		if sub.Dropped() != 0 {
			t.Fatalf("buffer %d: dropped = %d, want 0", buffer, sub.Dropped())
		}
	}
}

func TestPublishDropsWhenBufferFull(t *testing.T) {
	bus := pubsub.New[int](2)
	sub := bus.Subscribe()
	for i := 0; i < 5; i++ {
		bus.Publish(i)
	}
	if got := len(sub.Events()); got != 2 {
		t.Fatalf("buffered = %d, want 2", got)
	}
	if got := sub.Dropped(); got != 3 {
		t.Fatalf("dropped = %d, want 3", got)
	}
	<-sub.Events()
	<-sub.Events()
	bus.Publish(9)
	select {
	case got := <-sub.Events():
		if got != 9 {
			t.Fatalf("event = %d, want 9", got)
		}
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
	if got := len(other.Events()); got != 1 {
		t.Fatalf("remaining subscriber buffered = %d, want 1", got)
	}
}
