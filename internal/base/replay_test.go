package base

import (
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

func TestReplayKeepsEverythingInOrder(t *testing.T) {
	live := make(chan int, 1000)
	for i := 3; i <= 1000; i++ {
		live <- i
	}
	close(live)
	var wg sync.WaitGroup
	defer wg.Wait()
	out := Replay(&wg, []int{1, 2}, live, nil)
	want := 1
	for got := range out {
		must.Equal(t, got, want)
		want++
	}
	if want != 1001 {
		t.Fatalf("got %d values, want 1000", want-1)
	}
}
