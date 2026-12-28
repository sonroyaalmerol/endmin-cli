package undo

import "sync"

type askState int

const (
	askIdle askState = iota
	askWorking
	askOpen
)

// asking lets one command at a time ask the user something. A command that
// comes while another works waits for it, so none is lost between an answer and
// the end of its command. One that comes while a question is open is dropped.
type asking struct {
	mu      sync.Mutex
	changed sync.Cond
	state   askState
}

func (a *asking) set(state askState) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state = state
	a.changed.Broadcast()
}

func (a *asking) begin() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for a.state == askWorking {
		a.changed.Wait()
	}
	if a.state == askOpen {
		return false
	}
	a.state = askWorking
	return true
}

func (a *asking) idle() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state == askIdle
}
