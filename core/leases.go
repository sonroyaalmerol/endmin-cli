package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/transcript"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/lease"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/ops"
)

// The harness keeps the leases of a conversation: it starts each once the
// user approved its start and stop together, records it in the transcript,
// and runs its stop by itself once one of its conditions holds, the user
// stops it, or the conversation closes. A daemon restart keeps them: the
// transcript has them, and what ended them meanwhile ends them then.

// CmdLeases lists the leases kept; "/leases stop <id>" or "/leases stop
// all" stops them.
const CmdLeases = "leases"

const (
	leaseRunTimeout   = 10 * time.Minute
	leaseCheckTimeout = 30 * time.Second
	leasePoll         = 2 * time.Second
	leaseOutputLimit  = 4000

	leaseStartOption = "Start it, and stop it as described"
	leaseRefuse      = "Don't start it"
	leaseAskFmt      = "Start a lease: %s, on %s\n\nStart: %s%s\nStop: %s%s\n\nThe harness runs the stop by itself once %s, or when you stop it with /leases stop %s."
	leaseAskReadyFmt = "\nReady once this passes: %s"
	leaseAskGoneFmt  = "\nGone once this passes: %s"

	errLeaseNoUI       = "starting a lease needs a person to approve it, and this session has none"
	errLeaseRefused    = "the user did not approve the lease; nothing was started. Ask what they want different"
	errLeaseStartFmt   = "the start failed, and the harness ran the stop: %s"
	errLeaseReadyFmt   = "it was not ready within %s, and the harness ran the stop. The last check: %s"
	errLeaseUnknownFmt = "no lease %q is kept: %s"
	errLeaseLeftFmt    = "the stop failed, and it may still be up: %s"
	leaseNoneKept      = "none"

	whyStopped     = "stopped by the session that holds it"
	whyStoppedUser = "stopped by the user"
	whyClosed      = "the conversation closed"
	whyStartFailed = "its start failed"

	notifyLeaseStarted = "Lease %s started: %s. The harness stops it once %s."
	notifyLeaseStopped = "Lease %s stopped: %s (%s)."
	notifyLeaseLeft    = "Lease %s could not be stopped and may still be up: %s. To stop it: %s"
	notifyLeasesNone   = "No leases are kept."
	notifyLeasesHead   = "Leases kept:"
	notifyLeasesUsage  = "Use /leases, /leases stop <id>, or /leases stop all."
	leaseLeftNoteFmt   = "<harness-note>\nLease %s, %s, could not be stopped and may still be up. Its stop was: %s\nWhat it said: %s\nTell the user, and offer to stop it.\n</harness-note>\n\n"
)

// leaseReadyWait is how long a start may take to be ready, and a stop to
// be gone.
var leaseReadyWait = 5 * time.Minute

// leaseKeeper is what a host keeps of its leases.
type leaseKeeper struct {
	mu           sync.Mutex
	held         []lease.Lease
	timers       map[string]*time.Timer
	closed       bool
	ending       bool
	starting     sync.WaitGroup
	cancelStarts map[string]context.CancelFunc
	nextID       int

	once sync.Once
	exec *remote.Executor
}

// leaseHost is the host as sessions start and stop leases through it.
type leaseHost struct{ h *Host }

func (l leaseHost) Start(ctx context.Context, spec lease.Spec) (lease.Lease, error) {
	return l.h.startLease(ctx, spec)
}

func (l leaseHost) Stop(ctx context.Context, id string) (lease.Lease, error) {
	return l.h.stopLease(ctx, id, whyStopped)
}

func (l leaseHost) Held() []lease.Lease { return l.h.heldLeases() }

func (h *Host) leaseExec() *remote.Executor {
	h.leases.once.Do(func() { h.leases.exec = ops.NewExecutor(h.deps()) })
	return h.leases.exec
}

func (h *Host) startLease(ctx context.Context, spec lease.Spec) (lease.Lease, error) {
	if err := spec.Check(); err != nil {
		return lease.Lease{}, err
	}
	target, err := remote.ParseTarget(spec.Target)
	if err != nil {
		return lease.Lease{}, err
	}
	h.stack.mu.Lock()
	i := len(h.stack.frames) - 1
	starter, caller := h.stack.frames[i], h.stack.byOf(i)
	called := i > 1
	spec = spec.Resolve(starter.runID, caller, called)
	for _, c := range spec.Until {
		if c.Kind == lease.RunEnds && !slices.ContainsFunc(h.stack.frames, func(f frame) bool { return f.runID == c.Run }) {
			h.stack.mu.Unlock()
			return lease.Lease{}, fmt.Errorf("until: run %q is not active in this conversation", c.Run)
		}
	}
	h.stack.mu.Unlock()
	l := lease.Lease{ID: h.nextLeaseID(), Spec: spec, Workflow: starter.workflow, Run: starter.runID, Holder: lease.Holder(starter.runID, caller, called)}
	if !h.HasUI() {
		return lease.Lease{}, errors.New(errLeaseNoUI)
	}
	if choice, ok := h.Select(risk.With(ctx, leaseLevel(spec)), leaseQuestion(l), []string{leaseStartOption, leaseRefuse}); !ok || choice != leaseStartOption {
		return lease.Lease{}, errors.New(errLeaseRefused)
	}
	h.leases.mu.Lock()
	if h.leases.closed || h.leases.ending {
		h.leases.mu.Unlock()
		return lease.Lease{}, errors.New("the conversation is closing")
	}
	l.Started = time.Now()
	var cancel context.CancelFunc
	if at, ok := l.Deadline(); ok {
		ctx, cancel = context.WithDeadline(ctx, at)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	if h.leases.cancelStarts == nil {
		h.leases.cancelStarts = map[string]context.CancelFunc{}
	}
	h.leases.cancelStarts[l.ID] = cancel
	h.leases.starting.Add(1)
	h.leases.mu.Unlock()
	defer func() {
		cancel()
		h.leases.mu.Lock()
		delete(h.leases.cancelStarts, l.ID)
		h.leases.mu.Unlock()
		h.leases.starting.Done()
	}()
	// Kept before it starts, so a daemon that stops while it starts still
	// stops it.
	h.stack.log.Add(transcript.Item{Kind: transcript.LeaseStarted, Workflow: l.Workflow, RunID: l.Run, Lease: &l})
	exec := h.leaseExec()
	if res, err := exec.Run(ctx, target, l.Start, leaseRunTimeout); err != nil || !res.OK() {
		return lease.Lease{}, errors.Join(fmt.Errorf(errLeaseStartFmt, output(res, err)), h.endLease(context.WithoutCancel(ctx), l, whyStartFailed))
	}
	if strings.TrimSpace(l.Ready) != "" {
		if last, ok := h.waitFor(ctx, target, l.Ready, leaseReadyWait); !ok {
			return lease.Lease{}, errors.Join(fmt.Errorf(errLeaseReadyFmt, leaseReadyWait, last), h.endLease(context.WithoutCancel(ctx), l, whyStartFailed))
		}
	}
	h.keepLease(l)
	h.Notify(LevelInfo, fmt.Sprintf(notifyLeaseStarted, l.ID, l.What, l.Ends()))
	return l, nil
}

func (h *Host) nextLeaseID() string {
	h.leases.mu.Lock()
	defer h.leases.mu.Unlock()
	if h.leases.nextID == 0 {
		for _, item := range h.stack.log.Items() {
			if item.Kind == transcript.LeaseStarted && item.Lease != nil {
				var id int
				if _, err := fmt.Sscanf(item.Lease.ID, "lease-%d", &id); err == nil {
					h.leases.nextID = max(id, h.leases.nextID)
				}
			}
		}
	}
	h.leases.nextID++
	return fmt.Sprintf("lease-%d", h.leases.nextID)
}

// leaseLevel is how risky starting and stopping spec is: at least high, as
// both change a live system.
func leaseLevel(spec lease.Spec) risk.Level {
	level := risk.High
	for _, command := range []string{spec.Start, spec.Ready, spec.Stop, spec.Gone} {
		for _, dialect := range []shell.Dialect{shell.Sh, shell.PowerShell} {
			level = max(level, shell.Assess(dialect, command, shell.Where{}).Level)
		}
	}
	return level
}

func leaseQuestion(l lease.Lease) string {
	ready, gone := "", ""
	if strings.TrimSpace(l.Ready) != "" {
		ready = fmt.Sprintf(leaseAskReadyFmt, l.Ready)
	}
	if strings.TrimSpace(l.Gone) != "" {
		gone = fmt.Sprintf(leaseAskGoneFmt, l.Gone)
	}
	return fmt.Sprintf(leaseAskFmt, l.What, l.Target, l.Start, ready, l.Stop, gone, l.Ends(), l.ID)
}

// waitFor runs check until it passes or wait is over, and says what it
// said last.
func (h *Host) waitFor(ctx context.Context, target remote.Target, check string, wait time.Duration) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	for {
		res, err := h.leaseExec().Run(ctx, target, check, leaseCheckTimeout)
		if err == nil && res.OK() {
			return "", true
		}
		if ctx.Err() != nil {
			return output(res, err), false
		}
		select {
		case <-ctx.Done():
			return output(res, err), false
		case <-time.After(leasePoll):
		}
	}
}

func output(res remote.Result, err error) string {
	text := strings.TrimSpace(res.Stdout + "\n" + res.Stderr)
	if err != nil {
		text = strings.TrimSpace(text + "\n" + err.Error())
	}
	if res.TimedOut {
		text = strings.TrimSpace(text + "\n(timed out)")
	}
	if text == "" {
		text = fmt.Sprintf("exit %d", res.Code)
	}
	return spill.Clip(text, leaseOutputLimit)
}

// keepLease holds l until something ends it, with a timer for an after
// condition.
func (h *Host) keepLease(l lease.Lease) {
	h.keep(l)
	h.statusChanged()
}

// keep holds l without telling the frontends, as the host restores it
// before it can.
func (h *Host) keep(l lease.Lease) {
	h.leases.mu.Lock()
	defer h.leases.mu.Unlock()
	if h.leases.closed {
		return
	}
	h.leases.held = append(h.leases.held, l)
	if h.leases.timers != nil {
		h.armLeaseTimer(l)
	}
}

// Restored leases are visible in the first status. Only arm timers once
// the driver and its context are ready to handle an expired lease.
func (h *Host) armLeaseTimers() {
	h.leases.mu.Lock()
	defer h.leases.mu.Unlock()
	h.leases.timers = map[string]*time.Timer{}
	for _, l := range h.leases.held {
		h.armLeaseTimer(l)
	}
}

func (h *Host) armLeaseTimer(l lease.Lease) {
	if at, ok := l.Deadline(); ok {
		h.leases.timers[l.ID] = time.AfterFunc(time.Until(at), func() { h.leaseEvent(h.driverCtx, lease.Event{Kind: lease.After, Now: time.Now()}) })
	}
}

// take removes the leases match picks from those held, so only one stop
// runs for each.
func (h *Host) take(match func(lease.Lease) bool) []lease.Lease {
	defer h.statusChanged()
	h.leases.mu.Lock()
	defer h.leases.mu.Unlock()
	var taken []lease.Lease
	h.leases.held = slices.DeleteFunc(h.leases.held, func(l lease.Lease) bool {
		if !match(l) {
			return false
		}
		taken = append(taken, l)
		if t := h.leases.timers[l.ID]; t != nil {
			t.Stop()
			delete(h.leases.timers, l.ID)
		}
		return true
	})
	return taken
}

func (h *Host) heldLeases() []lease.Lease {
	h.leases.mu.Lock()
	defer h.leases.mu.Unlock()
	return slices.Clone(h.leases.held)
}

// leaseEvent stops, off the queue, every lease ev ends. A stop under way
// goes on when ctx ends.
func (h *Host) leaseEvent(ctx context.Context, ev lease.Event) {
	reasons := map[string]string{}
	ended := h.take(func(l lease.Lease) bool {
		c, ok := l.EndsOn(ev)
		if ok {
			reasons[l.ID] = c.String()
		}
		return ok
	})
	for _, l := range ended {
		if !h.spawn(func() {
			stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), leaseRunTimeout)
			defer cancel()
			if err := h.endLease(stopCtx, l, reasons[l.ID]); err != nil {
				h.log.Warn("lease: stop", "lease", l.ID, "error", err)
			}
		}) {
			h.keepLease(l)
		}
	}
}

// stopLease stops one lease now, for why.
func (h *Host) stopLease(ctx context.Context, id, why string) (lease.Lease, error) {
	taken := h.take(func(l lease.Lease) bool { return l.ID == id })
	if len(taken) == 0 {
		return lease.Lease{}, fmt.Errorf(errLeaseUnknownFmt, id, h.leaseIDs())
	}
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), leaseRunTimeout)
	defer cancel()
	if err := h.endLease(stopCtx, taken[0], why); err != nil {
		return taken[0], err
	}
	return taken[0], nil
}

func (h *Host) leaseIDs() string {
	var ids []string
	for _, l := range h.heldLeases() {
		ids = append(ids, l.ID)
	}
	if len(ids) == 0 {
		return leaseNoneKept
	}
	return strings.Join(ids, ", ")
}

// endLease runs l's stop and records how it went. A stop that fails is
// told to the user and to home, who can stop it by hand.
func (h *Host) endLease(ctx context.Context, l lease.Lease, why string) error {
	target, err := remote.ParseTarget(l.Target)
	var res remote.Result
	if err == nil {
		res, err = h.leaseExec().Run(ctx, target, l.Stop, leaseRunTimeout)
	}
	if err == nil && !res.OK() {
		err = errors.New(output(res, nil))
	}
	if err == nil && strings.TrimSpace(l.Gone) != "" {
		if last, ok := h.waitFor(ctx, target, l.Gone, leaseReadyWait); !ok {
			err = errors.New(last)
		}
	}
	if err != nil {
		said := output(res, err)
		h.stack.log.Add(transcript.Item{Kind: transcript.LeaseEnded, Workflow: l.Workflow, RunID: l.Run, Lease: &l, Outcome: transcript.LeaseLeft, Text: why + ": " + said})
		h.Notify(LevelWarning, fmt.Sprintf(notifyLeaseLeft, l.ID, l.What, l.Stop))
		h.addNote(fmt.Sprintf(leaseLeftNoteFmt, l.ID, l.What, l.Stop, said))
		return fmt.Errorf(errLeaseLeftFmt, said)
	}
	h.stack.log.Add(transcript.Item{Kind: transcript.LeaseEnded, Workflow: l.Workflow, RunID: l.Run, Lease: &l, Outcome: "stopped", Text: why})
	h.Notify(LevelInfo, fmt.Sprintf(notifyLeaseStopped, l.ID, l.What, why))
	return nil
}

// EndLeases stops every lease, as the conversation closes for good.
func (h *Host) EndLeases(ctx context.Context) {
	h.leases.mu.Lock()
	h.leases.ending = true
	for _, cancel := range h.leases.cancelStarts {
		cancel()
	}
	h.leases.mu.Unlock()
	h.leases.starting.Wait()
	var wg sync.WaitGroup
	for _, l := range h.take(func(lease.Lease) bool { return true }) {
		wg.Go(func() {
			stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), leaseRunTimeout)
			defer cancel()
			if err := h.endLease(stopCtx, l, whyClosed); err != nil {
				h.log.Warn("lease: stop as the conversation closes", "lease", l.ID, "error", err)
			}
		})
	}
	wg.Wait()
}

// closeLeases stops the timers, and keeps the leases for the next daemon.
func (h *Host) closeLeases() {
	h.leases.mu.Lock()
	defer h.leases.mu.Unlock()
	h.leases.closed = true
	for _, t := range h.leases.timers {
		t.Stop()
	}
}

// restoreLeases holds again what the transcript says is kept.
func (h *Host) restoreLeases(items []transcript.Item) {
	ended := map[string]bool{}
	for _, item := range items {
		if item.Kind == transcript.LeaseEnded && item.Lease != nil {
			ended[item.Lease.ID] = true
		}
	}
	for _, item := range items {
		if item.Kind == transcript.LeaseStarted && item.Lease != nil && item.Lease.ID != "" && !ended[item.Lease.ID] {
			ended[item.Lease.ID] = true
			h.keep(*item.Lease)
		}
	}
}

// settleLeases ends, once the host runs, what ended them while the daemon
// was down: runs that ended, home in front, and time passed.
func (h *Host) settleLeases(ctx context.Context) {
	for _, item := range h.stack.log.Items() {
		if item.Kind == transcript.Ended && item.RunID != "" {
			h.leaseEvent(ctx, lease.Event{Kind: lease.RunEnds, Run: item.RunID})
		}
	}
	if h.homeInFront() {
		h.leaseEvent(ctx, lease.Event{Kind: lease.Home})
	}
	h.leaseEvent(ctx, lease.Event{Kind: lease.After, Now: time.Now()})
}

// leaseHeldBy is what run holds.
func (h *Host) leaseHeldBy(run string) []lease.Lease {
	if run == "" {
		return nil
	}
	return slices.DeleteFunc(h.heldLeases(), func(l lease.Lease) bool { return l.Holder != run })
}

// requestLeases answers /leases.
func (h *Host) requestLeases(ctx context.Context, args string) {
	fields := strings.Fields(args)
	switch {
	case len(fields) == 0:
		held := h.heldLeases()
		if len(held) == 0 {
			h.Notify(LevelInfo, notifyLeasesNone)
			return
		}
		lines := []string{notifyLeasesHead}
		for _, l := range held {
			lines = append(lines, "- "+l.Told())
		}
		h.Notify(LevelInfo, strings.Join(lines, "\n"))
	case len(fields) == 2 && fields[0] == "stop":
		id := fields[1]
		match := func(l lease.Lease) bool { return l.ID == id }
		if id == StopAll {
			match = func(lease.Lease) bool { return true }
		}
		taken := h.take(match)
		if len(taken) == 0 {
			h.Notify(LevelWarning, fmt.Sprintf(errLeaseUnknownFmt, id, h.leaseIDs()))
			return
		}
		for _, l := range taken {
			if !h.spawn(func() {
				stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), leaseRunTimeout)
				defer cancel()
				if err := h.endLease(stopCtx, l, whyStoppedUser); err != nil {
					h.log.Warn("lease: stop for the user", "lease", l.ID, "error", err)
				}
			}) {
				h.keepLease(l)
			}
		}
	default:
		h.Notify(LevelWarning, notifyLeasesUsage)
	}
}
