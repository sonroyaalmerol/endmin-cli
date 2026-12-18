package toolloop

import (
	"sync"
	"sync/atomic"
)

const maxParallelCalls = 8

// RunCalls runs the n calls of one turn: neighbours that are parallel
// together, the rest alone and in order. It stops once run returns false.
func RunCalls(n int, parallel, run func(i int) bool) {
	for i := 0; i < n; {
		end := i
		for end < n && parallel(end) {
			end++
		}
		if end-i < 2 {
			if !run(i) {
				return
			}
			i++
			continue
		}
		if !runTogether(i, end, run) {
			return
		}
		i = end
	}
}

func runTogether(from, to int, run func(i int) bool) bool {
	var (
		wg      sync.WaitGroup
		next    atomic.Int64
		stopped atomic.Bool
	)
	next.Store(int64(from))
	work := func() {
		for !stopped.Load() {
			i := int(next.Add(1)) - 1
			if i >= to {
				return
			}
			if !run(i) {
				stopped.Store(true)
			}
		}
	}
	for range min(to-from, maxParallelCalls) - 1 {
		wg.Go(work)
	}
	work()
	wg.Wait()
	return !stopped.Load()
}
