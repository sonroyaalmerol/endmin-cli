package app

import (
	"context"
	"time"
)

// Msg is something that happened.
type Msg any

// Cmd is work done beside the loop, whose result comes back to it; nil is
// none. Only the loop touches the App, so nothing in it needs a lock.
type Cmd func() Msg

type batchMsg []Cmd

type sequenceMsg []Cmd

// Batch does several things at once.
func Batch(cmds ...Cmd) Cmd {
	kept := make([]Cmd, 0, len(cmds))
	for _, cmd := range cmds {
		if cmd != nil {
			kept = append(kept, cmd)
		}
	}
	switch len(kept) {
	case 0:
		return nil
	case 1:
		return kept[0]
	}
	return func() Msg { return batchMsg(kept) }
}

// Sequence does one thing after the other.
func Sequence(cmds ...Cmd) Cmd {
	return func() Msg { return sequenceMsg(cmds) }
}

// after brings a message later, unless ctx ends.
func after(ctx context.Context, wait time.Duration, msg Msg) Cmd {
	return func() Msg {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-timer.C:
			return msg
		case <-ctx.Done():
			return nil
		}
	}
}
