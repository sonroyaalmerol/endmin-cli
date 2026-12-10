package bad

import (
	"context"
	"os"
	"sync"
	"time"
)

func discard() {
	_ = os.Remove("x")
}

func discardTuple() {
	_, _ = os.Stdout.Write([]byte("x"))
}

func unchecked(f *os.File) {
	f.Close()
}

func uncheckedDefer(f *os.File) {
	defer f.Close()
}

func background() context.Context {
	return context.Background()
}

func sleeping() {
	time.Sleep(time.Millisecond)
}

func delayed() <-chan time.Time {
	return time.After(time.Millisecond)
}

func ticking() <-chan time.Time {
	return time.Tick(time.Millisecond)
}

func sending(ch chan int) {
	ch <- 1
}

func receiving(ch chan int) {
	<-ch
}

func receivingAssign(ch chan int) int {
	value := <-ch
	return value
}

func untracked() {
	go func() {
		println("x")
	}()
}

func handled() error {
	if err := os.Remove("x"); err != nil {
		return err
	}
	return nil
}

func selected(ctx context.Context, ch chan int) {
	select {
	case <-ctx.Done():
	case <-time.After(time.Millisecond):
	case ch <- 1:
	}
}

func selectedSingleReceive(ch chan int) {
	select {
	case <-ch:
	}
}

func selectedSingleSend(ch chan int) {
	select {
	case ch <- 1:
	}
}

func bufferedSend() {
	ch := make(chan int, 1)
	ch <- 1
}

func bufferedReceive() {
	ch := make(chan int, 1)
	value := <-ch
	println(value)
}

func bufferedSendLoop() {
	ch := make(chan int, 1)
	for i := 0; i < 3; i++ {
		ch <- i
	}
}

func bufferedSendDynamic(n int) {
	ch := make(chan int, n)
	ch <- 1
}

func tracked(wg *sync.WaitGroup) {
	wg.Add(1)
	go func() {
		defer wg.Done()
		println("x")
	}()
}

func localWaitGroupNeverWaited() {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		println("x")
	}()
}

func localWaitBeforeGo() {
	var wg sync.WaitGroup
	wg.Wait()
	wg.Add(1)
	go func() {
		defer wg.Done()
		println("x")
	}()
}

func localDeferWait() {
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Add(1)
	go func() {
		defer wg.Done()
	}()
}

func localWaitAfterGo() {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
	}()
	wg.Wait()
}

func bufferedSendTwice() {
	ch := make(chan int, 1)
	ch <- 1
	ch <- 2
}

func bufferedSendInitLoop() {
	for ch := make(chan int, 1); ; {
		ch <- 1
		break
	}
}

func bufferedClosureReused() {
	ch := make(chan int, 1)
	f := func() {
		ch <- 1
	}
	f()
}

func bufferedEscapes() {
	ch := make(chan int, 1)
	sending(ch)
	ch <- 1
}

func bufferedReassigned() {
	ch := make(chan int, 1)
	ch = make(chan int)
	ch <- 1
}

func bufferedClosureInLoop() {
	for i := 0; i < 3; i++ {
		func() {
			ch := make(chan int, 1)
			ch <- i
		}()
	}
}

func bufferedGoroutineResult() {
	ch := make(chan int, 1)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ch <- 1
	}()
	wg.Wait()
}

func bufferedLoopBoth() {
	for i := 0; i < 3; i++ {
		ch := make(chan int, 1)
		ch <- i
	}
}

type box struct{ c chan int }

func bufferedSentAway() {
	other := make(chan chan int, 1)
	ch := make(chan int, 1)
	other <- ch
	ch <- 1
}

func bufferedKeyed() {
	ch := make(chan int, 1)
	_ = box{c: ch}
	ch <- 1
}

func bufferedWaitGroupGo() {
	var wg sync.WaitGroup
	ch := make(chan int, 1)
	wg.Go(func() {
		ch <- 1
	})
	wg.Wait()
}

func bufferedWaitGroupGoLoop() {
	var wg sync.WaitGroup
	ch := make(chan int, 1)
	for i := 0; i < 2; i++ {
		wg.Go(func() {
			ch <- 1
		})
	}
	wg.Wait()
}
