package base

import "testing"

func TestReplayKeepsEverythingInOrder(t *testing.T) {
	live := make(chan int)
	out := Replay([]int{1, 2}, live, nil)
	go func() {
		for i := 3; i <= 1000; i++ {
			live <- i
		}
		close(live)
	}()
	want := 1
	for got := range out {
		if got != want {
			t.Fatalf("got %d, want %d", got, want)
		}
		want++
	}
	if want != 1001 {
		t.Fatalf("got %d values, want 1000", want-1)
	}
}
