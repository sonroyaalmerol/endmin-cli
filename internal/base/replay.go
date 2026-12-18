package base

import "sync"

// Replay is history and then what live carries, on one channel that closes
// after live does or stop ends it. live is read as fast as it fills, however
// slowly the channel is read, so nothing waits in live to be dropped. wg
// tracks the goroutine that does it.
func Replay[T any](wg *sync.WaitGroup, history []T, live <-chan T, stop <-chan struct{}) <-chan T {
	out := make(chan T)
	queue := append([]T(nil), history...)
	wg.Go(func() {
		defer close(out)
		in := live
		for {
			var send chan<- T
			var next T
			if len(queue) > 0 {
				send, next = out, queue[0]
			} else if in == nil {
				return
			}
			select {
			case value, ok := <-in:
				if !ok {
					in = nil
					continue
				}
				queue = append(queue, value)
			case send <- next:
				queue = queue[1:]
				if len(queue) == 0 {
					queue = nil
				}
			case <-stop:
				return
			}
		}
	})
	return out
}
