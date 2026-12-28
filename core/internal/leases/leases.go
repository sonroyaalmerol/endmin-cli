// Package leases keeps the leases of a conversation: it starts each one the user approved, records it, and runs its stop.
package leases

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/transcript"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/lease"
)

// The harness keeps the leases of a conversation: it starts each once the
// user approved its start and stop together, records it in the transcript,
// and runs its stop by itself once one of its conditions holds, the user
// stops it, or the conversation closes. A daemon restart keeps them: the
// transcript has them, and what ended them meanwhile ends them then.
const (
	// Command lists the leases kept; "/leases stop <id>" or "/leases stop
	// all" stops them.
	Command = "leases"
	StopAll = "all"
)

const (
	runTimeout   = 10 * time.Minute
	checkTimeout = 30 * time.Second
	// readyWait is how long a start may take to be ready, and a stop to
	// be gone.
	readyWait   = 5 * time.Minute
	poll        = 2 * time.Second
	outputLimit = 4000

	startOption = "Start it, and stop it as described"
	refuse      = "Don't start it"
	askFmt      = "Start a lease: %s, on %s\n\nStart: %s%s\nStop: %s%s\n\nThe harness runs the stop by itself once %s, or when you stop it with /leases stop %s."
	askReadyFmt = "\nReady once this passes: %s"
	askGoneFmt  = "\nGone once this passes: %s"

	errNoUI       = "starting a lease needs a person to approve it, and this session has none"
	errRefused    = "the user did not approve the lease; nothing was started. Ask what they want different"
	errStartFmt   = "the start failed, and the harness ran the stop: %s"
	errReadyFmt   = "it was not ready within %s, and the harness ran the stop. The last check: %s"
	errUnknownFmt = "no lease %q is kept: %s"
	errLeftFmt    = "the stop failed, and it may still be up: %s"
	noneKept      = "none"

	whyStopped     = "stopped by the session that holds it"
	whyStoppedUser = "stopped by the user"
	whyClosed      = "the conversation closed"
	whyStartFailed = "its start failed"

	notifyStarted = "Lease %s started: %s. The harness stops it once %s."
	notifyStopped = "Lease %s stopped: %s (%s)."
	notifyLeft    = "Lease %s could not be stopped and may still be up: %s. To stop it: %s"
	notifyNone    = "No leases are kept."
	notifyHead    = "Leases kept:"
	notifyUsage   = "Use /leases, /leases stop <id>, or /leases stop all."
	leftNoteFmt   = "<harness-note>\nLease %s, %s, could not be stopped and may still be up. Its stop was: %s\nWhat it said: %s\nTell the user, and offer to stop it.\n</harness-note>\n\n"
)

type Scope struct {
	Workflow string
	Run      string
	Caller   string
	Called   bool
	Active   []string
}

type Host interface {
	HasUI() bool
	Select(ctx context.Context, title string, options []string) (string, bool)
	Notify(level, message string)
	Scope() Scope
	Items() []transcript.Item
	Record(item transcript.Item)
	Note(text string)
	Spawn(fn func()) bool
	Context() context.Context
	StatusChanged()
}

// Keeper is what a host keeps of its leases.
type Keeper struct {
	ReadyWait time.Duration

	host     Host
	log      *slog.Logger
	executor func() *remote.Executor

	mu           sync.Mutex
	held         []lease.Lease
	timers       map[string]*time.Timer
	closed       bool
	ending       bool
	starting     sync.WaitGroup
	cancelStarts map[string]context.CancelFunc
	nextID       int
}

func (k *Keeper) Bind(host Host, log *slog.Logger, executor func() *remote.Executor) {
	k.host, k.log, k.executor = host, log, sync.OnceValue(executor)
	k.ReadyWait = readyWait
}

func (k *Keeper) Start(ctx context.Context, wanted lease.Spec) (lease.Lease, error) {
	if err := wanted.Check(); err != nil {
		return lease.Lease{}, err
	}
	target, err := remote.ParseTarget(wanted.Target)
	if err != nil {
		return lease.Lease{}, err
	}
	scope := k.host.Scope()
	wanted = wanted.Resolve(scope.Run, scope.Caller, scope.Called)
	for _, c := range wanted.Until {
		if c.Kind == lease.RunEnds && !slices.Contains(scope.Active, c.Run) {
			return lease.Lease{}, fmt.Errorf("until: run %q is not active in this conversation", c.Run)
		}
	}
	l := lease.Lease{ID: k.NextID(), Spec: wanted, Workflow: scope.Workflow, Run: scope.Run, Holder: lease.Holder(scope.Run, scope.Caller, scope.Called)}
	if !k.host.HasUI() {
		return lease.Lease{}, errors.New(errNoUI)
	}
	if choice, ok := k.host.Select(risk.With(ctx, level(wanted)), question(l), []string{startOption, refuse}); !ok || choice != startOption {
		return lease.Lease{}, errors.New(errRefused)
	}
	k.mu.Lock()
	if k.closed || k.ending {
		k.mu.Unlock()
		return lease.Lease{}, errors.New("the conversation is closing")
	}
	l.Started = time.Now()
	var cancel context.CancelFunc
	if at, ok := l.Deadline(); ok {
		ctx, cancel = context.WithDeadline(ctx, at)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	if k.cancelStarts == nil {
		k.cancelStarts = map[string]context.CancelFunc{}
	}
	k.cancelStarts[l.ID] = cancel
	k.starting.Add(1)
	k.mu.Unlock()
	defer func() {
		cancel()
		k.mu.Lock()
		delete(k.cancelStarts, l.ID)
		k.mu.Unlock()
		k.starting.Done()
	}()
	// Kept before it starts, so a daemon that stops while it starts still
	// stops it.
	k.host.Record(transcript.Item{Kind: transcript.LeaseStarted, Workflow: l.Workflow, RunID: l.Run, Lease: &l})
	if res, err := k.executor().Run(ctx, target, l.Start, runTimeout); err != nil || !res.OK() {
		return lease.Lease{}, errors.Join(fmt.Errorf(errStartFmt, said(res, err)), k.end(context.WithoutCancel(ctx), l, whyStartFailed))
	}
	if strings.TrimSpace(l.Ready) != "" {
		if last, ok := k.waitFor(ctx, target, l.Ready); !ok {
			return lease.Lease{}, errors.Join(fmt.Errorf(errReadyFmt, k.ReadyWait, last), k.end(context.WithoutCancel(ctx), l, whyStartFailed))
		}
	}
	k.hold(l)
	k.host.Notify(spec.LevelInfo, fmt.Sprintf(notifyStarted, l.ID, l.What, l.Ends()))
	return l, nil
}

func (k *Keeper) NextID() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.nextID == 0 {
		for _, item := range k.host.Items() {
			if item.Kind == transcript.LeaseStarted && item.Lease != nil {
				var id int
				if _, err := fmt.Sscanf(item.Lease.ID, "lease-%d", &id); err == nil {
					k.nextID = max(id, k.nextID)
				}
			}
		}
	}
	k.nextID++
	return fmt.Sprintf("lease-%d", k.nextID)
}

// level is how risky starting and stopping wanted is: at least high, as
// both change a live system.
func level(wanted lease.Spec) risk.Level {
	highest := risk.High
	for _, command := range []string{wanted.Start, wanted.Ready, wanted.Stop, wanted.Gone} {
		for _, dialect := range []shell.Dialect{shell.Sh, shell.PowerShell} {
			highest = max(highest, shell.Assess(dialect, command, shell.Where{}).Level)
		}
	}
	return highest
}

func question(l lease.Lease) string {
	ready, gone := "", ""
	if strings.TrimSpace(l.Ready) != "" {
		ready = fmt.Sprintf(askReadyFmt, l.Ready)
	}
	if strings.TrimSpace(l.Gone) != "" {
		gone = fmt.Sprintf(askGoneFmt, l.Gone)
	}
	return fmt.Sprintf(askFmt, l.What, l.Target, l.Start, ready, l.Stop, gone, l.Ends(), l.ID)
}

// waitFor runs check until it passes or the ready wait is over, and says
// what it said last.
func (k *Keeper) waitFor(ctx context.Context, target remote.Target, check string) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, k.ReadyWait)
	defer cancel()
	for {
		res, err := k.executor().Run(ctx, target, check, checkTimeout)
		if err == nil && res.OK() {
			return "", true
		}
		if ctx.Err() != nil {
			return said(res, err), false
		}
		select {
		case <-ctx.Done():
			return said(res, err), false
		case <-time.After(poll):
		}
	}
}

func said(res remote.Result, err error) string {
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
	return spill.Clip(text, outputLimit)
}

// hold holds l until something ends it, with a timer for an after
// condition.
func (k *Keeper) hold(l lease.Lease) {
	k.keep(l)
	k.host.StatusChanged()
}

// keep holds l without telling the frontends, as the host restores it
// before it can.
func (k *Keeper) keep(l lease.Lease) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed {
		return
	}
	k.held = append(k.held, l)
	if k.timers != nil {
		k.arm(l)
	}
}

// Restored leases are visible in the first status. Only arm timers once
// the driver and its context are ready to handle an expired lease.
func (k *Keeper) Arm() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.timers = map[string]*time.Timer{}
	for _, l := range k.held {
		k.arm(l)
	}
}

func (k *Keeper) arm(l lease.Lease) {
	if at, ok := l.Deadline(); ok {
		k.timers[l.ID] = time.AfterFunc(time.Until(at), func() { k.Event(k.host.Context(), lease.Event{Kind: lease.After, Now: time.Now()}) })
	}
}

// take removes the leases match picks from those held, so only one stop
// runs for each.
func (k *Keeper) take(match func(lease.Lease) bool) []lease.Lease {
	defer k.host.StatusChanged()
	k.mu.Lock()
	defer k.mu.Unlock()
	var taken []lease.Lease
	k.held = slices.DeleteFunc(k.held, func(l lease.Lease) bool {
		if !match(l) {
			return false
		}
		taken = append(taken, l)
		if t := k.timers[l.ID]; t != nil {
			t.Stop()
			delete(k.timers, l.ID)
		}
		return true
	})
	return taken
}

func (k *Keeper) Held() []lease.Lease {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.held)
}

// HeldBy is what run holds.
func (k *Keeper) HeldBy(run string) []lease.Lease {
	if run == "" {
		return nil
	}
	return slices.DeleteFunc(k.Held(), func(l lease.Lease) bool { return l.Holder != run })
}

// Event stops, off the queue, every lease ev ends. A stop under way
// goes on when ctx ends.
func (k *Keeper) Event(ctx context.Context, ev lease.Event) {
	reasons := map[string]string{}
	ended := k.take(func(l lease.Lease) bool {
		c, ok := l.EndsOn(ev)
		if ok {
			reasons[l.ID] = c.String()
		}
		return ok
	})
	for _, l := range ended {
		k.endAside(ctx, l, reasons[l.ID], "lease: stop")
	}
}

func (k *Keeper) endAside(ctx context.Context, l lease.Lease, why, failure string) {
	if !k.host.Spawn(func() {
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), runTimeout)
		defer cancel()
		if err := k.end(stopCtx, l, why); err != nil {
			k.log.Warn(failure, "lease", l.ID, "error", err)
		}
	}) {
		k.hold(l)
	}
}

// Stop stops one lease now, for the session that holds it.
func (k *Keeper) Stop(ctx context.Context, id string) (lease.Lease, error) {
	taken := k.take(func(l lease.Lease) bool { return l.ID == id })
	if len(taken) == 0 {
		return lease.Lease{}, fmt.Errorf(errUnknownFmt, id, k.ids())
	}
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), runTimeout)
	defer cancel()
	if err := k.end(stopCtx, taken[0], whyStopped); err != nil {
		return taken[0], err
	}
	return taken[0], nil
}

func (k *Keeper) ids() string {
	var ids []string
	for _, l := range k.Held() {
		ids = append(ids, l.ID)
	}
	if len(ids) == 0 {
		return noneKept
	}
	return strings.Join(ids, ", ")
}

// end runs l's stop and records how it went. A stop that fails is
// told to the user and to home, who can stop it by hand.
func (k *Keeper) end(ctx context.Context, l lease.Lease, why string) error {
	target, err := remote.ParseTarget(l.Target)
	var res remote.Result
	if err == nil {
		res, err = k.executor().Run(ctx, target, l.Stop, runTimeout)
	}
	if err == nil && !res.OK() {
		err = errors.New(said(res, nil))
	}
	if err == nil && strings.TrimSpace(l.Gone) != "" {
		if last, ok := k.waitFor(ctx, target, l.Gone); !ok {
			err = errors.New(last)
		}
	}
	if err != nil {
		output := said(res, err)
		k.host.Record(transcript.Item{Kind: transcript.LeaseEnded, Workflow: l.Workflow, RunID: l.Run, Lease: &l, Outcome: transcript.LeaseLeft, Text: why + ": " + output})
		k.host.Notify(spec.LevelWarning, fmt.Sprintf(notifyLeft, l.ID, l.What, l.Stop))
		k.host.Note(fmt.Sprintf(leftNoteFmt, l.ID, l.What, l.Stop, output))
		return fmt.Errorf(errLeftFmt, output)
	}
	k.host.Record(transcript.Item{Kind: transcript.LeaseEnded, Workflow: l.Workflow, RunID: l.Run, Lease: &l, Outcome: "stopped", Text: why})
	k.host.Notify(spec.LevelInfo, fmt.Sprintf(notifyStopped, l.ID, l.What, why))
	return nil
}

// EndAll stops every lease, as the conversation closes for good.
func (k *Keeper) EndAll(ctx context.Context) {
	k.mu.Lock()
	k.ending = true
	for _, cancel := range k.cancelStarts {
		cancel()
	}
	k.mu.Unlock()
	k.starting.Wait()
	var wg sync.WaitGroup
	for _, l := range k.take(func(lease.Lease) bool { return true }) {
		wg.Go(func() {
			stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), runTimeout)
			defer cancel()
			if err := k.end(stopCtx, l, whyClosed); err != nil {
				k.log.Warn("lease: stop as the conversation closes", "lease", l.ID, "error", err)
			}
		})
	}
	wg.Wait()
}

// Close stops the timers, and keeps the leases for the next daemon.
func (k *Keeper) Close() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.closed = true
	for _, t := range k.timers {
		t.Stop()
	}
}

// Restore holds again what the transcript says is kept.
func (k *Keeper) Restore(items []transcript.Item) {
	ended := map[string]bool{}
	for _, item := range items {
		if item.Kind == transcript.LeaseEnded && item.Lease != nil {
			ended[item.Lease.ID] = true
		}
	}
	for _, item := range items {
		if item.Kind == transcript.LeaseStarted && item.Lease != nil && item.Lease.ID != "" && !ended[item.Lease.ID] {
			ended[item.Lease.ID] = true
			k.keep(*item.Lease)
		}
	}
}

// Settle ends, once the host runs, what ended them while the daemon
// was down: runs that ended, home in front, and time passed.
func (k *Keeper) Settle(ctx context.Context, homeInFront bool) {
	for _, item := range k.host.Items() {
		if item.Kind == transcript.Ended && item.RunID != "" {
			k.Event(ctx, lease.Event{Kind: lease.RunEnds, Run: item.RunID})
		}
	}
	if homeInFront {
		k.Event(ctx, lease.Event{Kind: lease.Home})
	}
	k.Event(ctx, lease.Event{Kind: lease.After, Now: time.Now()})
}

// Request answers /leases.
func (k *Keeper) Request(ctx context.Context, args string) {
	fields := strings.Fields(args)
	switch {
	case len(fields) == 0:
		held := k.Held()
		if len(held) == 0 {
			k.host.Notify(spec.LevelInfo, notifyNone)
			return
		}
		lines := []string{notifyHead}
		for _, l := range held {
			lines = append(lines, "- "+l.Told())
		}
		k.host.Notify(spec.LevelInfo, strings.Join(lines, "\n"))
	case len(fields) == 2 && fields[0] == "stop":
		id := fields[1]
		match := func(l lease.Lease) bool { return l.ID == id }
		if id == StopAll {
			match = func(lease.Lease) bool { return true }
		}
		taken := k.take(match)
		if len(taken) == 0 {
			k.host.Notify(spec.LevelWarning, fmt.Sprintf(errUnknownFmt, id, k.ids()))
			return
		}
		for _, l := range taken {
			k.endAside(ctx, l, whyStoppedUser, "lease: stop for the user")
		}
	default:
		k.host.Notify(spec.LevelWarning, notifyUsage)
	}
}
