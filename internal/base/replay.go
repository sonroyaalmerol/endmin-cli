package base

import "sync"

// Replay is history and then what live carries, on one channel that closes
// after live does. live is read as fast as it fills, however slowly the
// channel is read, so nothing it carries waits there to be dropped.
func Replay[T any](history []T, live <-chan T, stop <-chan struct{}) <-chan T {
	out := make(chan T)
	var (
		mu     sync.Mutex
		queue  = append([]T(nil), history...)
		closed bool
		wake   = make(chan struct{}, 1)
	)
	signal := func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	go func() {
		defer func() {
			mu.Lock()
			closed = true
			mu.Unlock()
			signal()
		}()
		for {
			select {
			case value, ok := <-live:
				if !ok {
					return
				}
				mu.Lock()
				queue = append(queue, value)
				mu.Unlock()
				signal()
			case <-stop:
				return
			}
		}
	}()
	go func() {
		defer close(out)
		for {
			mu.Lock()
			if len(queue) == 0 {
				done := closed
				queue = nil
				mu.Unlock()
				if done {
					return
				}
				select {
				case <-wake:
				case <-stop:
					return
				}
				continue
			}
			value := queue[0]
			queue = queue[1:]
			mu.Unlock()
			select {
			case out <- value:
			case <-stop:
				return
			}
		}
	}()
	return out
}
