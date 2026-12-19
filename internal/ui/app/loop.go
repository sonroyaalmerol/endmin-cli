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

// tickMsg is the time come for the screen to read differently.
type tickMsg struct{}

// idleTick is how long the loop sleeps when nothing on screen moves.
const idleTick = time.Hour

// untilTick is how long until the screen reads differently by time alone.
func (a *App) untilTick() time.Duration {
	if a.tick.Next.IsZero() {
		return idleTick
	}
	return max(a.tick.Next.Sub(a.currentTime()), 0)
}

// follow brings what the App fetched in line with the models in use and the
// time: quota is asked again when the models changed, and when a limit shown
// reset since it was fetched.
func (a *App) follow() Cmd {
	lapsed := a.tick.Lapsed
	a.tick.Lapsed = false
	cmds := []Cmd{a.askQuota(lapsed, lapsed, false), a.readBranch(false)}
	if lapsed && a.usagePage != nil {
		cmds = append(cmds, a.loadUsage(true))
	}
	return Batch(cmds...)
}

// step takes in what happened, then brings what was fetched in line.
func (a *App) step(msg Msg) Cmd { return Batch(a.update(msg), a.follow()) }

// branchEvery is how often the branch is read again while nothing else says
// it changed: a checkout in another terminal shows within it.
const branchEvery = 15 * time.Second

type branchMsg struct{ cwd, branch string }

// readBranch reads the folder's branch again beside the loop, when it is due
// or now.
func (a *App) readBranch(now bool) Cmd {
	at := a.currentTime()
	if a.branchReading || !now && at.Sub(a.branchAt) < branchEvery {
		return nil
	}
	a.branchReading, a.branchAt = true, at
	ctx, cwd, read := a.parent, a.opts.Cwd, a.opts.Branch
	return func() Msg { return branchMsg{cwd: cwd, branch: read(ctx, cwd)} }
}
