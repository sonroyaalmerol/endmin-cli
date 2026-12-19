package app

import (
	"context"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings/agy"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

func (a *App) working() bool {
	return a.startPend || a.activity().Busy
}

// activity asks the run what it is doing. The answer is not kept: whatever the
// UI remembers about the run can be out of date, the run cannot.
// activity is what the run does now: asked of the run every time, but once
// for a whole paint, which reads it in many places.
func (a *App) activity() core.Activity {
	if a.run == nil {
		return core.Activity{}
	}
	if a.painted != nil {
		return *a.painted
	}
	return a.run.Activity()
}

// quietAfter is how long a run may go without a sign of life before the UI
// says it is still working though nothing shows.
const quietAfter = 20 * time.Second

const statusPollEvery = time.Second

type statusPollMsg struct{ gen int }

// pollStatus looks at the run every second, whatever events arrive, so the UI
// follows it even when one that mattered was lost.
func (a *App) pollStatus() Cmd {
	gen := a.gen
	return after(a.ctx, statusPollEvery, statusPollMsg{gen: gen})
}

// statusPolled brings the UI in line with the run. A run that is idle twice in
// a row has nothing left to report, so what still looks unfinished is ended.
func (a *App) statusPolled() Cmd {
	if a.run == nil {
		return nil
	}
	a.syncWork()
	if a.working() {
		a.idlePolls = 0
	} else if a.idlePolls++; a.idlePolls == 2 {
		a.turns = 0
		a.clearTransition()
		a.tr.EndUnfinished(a.currentTime())
	}
	return a.pollStatus()
}

// clearTransition closes the stage handover gap so the loading indicator stops
// once the workflow settles without starting a new turn.
func (a *App) clearTransition() {
	a.transitioning = false
	a.transitionLabel = ""
}

func (a *App) currentTime() time.Time {
	if a.now == nil {
		return time.Now()
	}
	return a.now()
}

func (a *App) syncWork() {
	if !a.working() {
		a.workStart = time.Time{}
		return
	}
	if a.workStart.IsZero() {
		a.workStart = a.currentTime()
	}
}

func (a *App) loadFiles() Cmd {
	filesFn := a.opts.Files
	cwd := a.opts.Cwd
	if filesFn == nil {
		return nil
	}
	ctx := a.ctx
	return func() Msg {
		files, err := filesFn(ctx, cwd)
		return filesMsg{files: files, err: err}
	}
}

func (a *App) rearm() Cmd {
	if a.sub == nil || a.listening {
		return nil
	}
	a.listening = true
	return listen(a.sub, a.ctx.Done())
}

func (a *App) submit(text string, followUp bool, with core.Attached) Cmd {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if name, arg, ok := localCommand(text); ok {
		return a.local(name, arg)
	}
	if name, ok := workflowCommand(text); ok && name == skillsSlash {
		a.invalidateSkills()
	}
	if name, ok := workflowCommand(text); ok && name == switchWorkflowSlash && a.run == nil && !a.startPend {
		return a.pickWorkflow(strings.ToLower(strings.TrimSpace(strings.TrimPrefix(text, name))))
	}
	if name, ok := workflowCommand(text); ok && name == awaySlash && a.run == nil && !a.startPend {
		next := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(text, name)))
		if next == "" && a.awayNext == "" {
			next = "on"
		}
		if next == "off" {
			next = ""
		}
		a.awayNext = next
		if next != "" {
			a.notice("info", "The session you start next has the model answering for you.")
		} else {
			a.notice("info", "Questions come to you in the next session.")
		}
		return nil
	}
	if name, ok := workflowCommand(text); ok && a.run == nil {
		hint := "start a task first"
		if name == undoSlash || name == redoSlash || name == changesSlash {
			hint = "open the session the changes were made in first, with /resume, or start a task"
		}
		a.notice("warning", hint)
		return nil
	}
	if a.run == nil && !a.startPend && a.needsSetup() {
		a.effect(view.Draft, "", text)
		a.notice("info", "endmin needs a model first. What you wrote is kept.")
		return a.openSetup()
	}
	if a.run == nil {
		if a.startPend {
			a.pending = append(a.pending, pendingInput{text: text, kind: pendingFollow, with: with})
			return nil
		}
		a.tr.PushUser(text)
		a.startPend = true
		return a.startRun(text, with)
	}
	if a.working() && !followUp {
		return a.steerCmd(text, with)
	}
	return a.followUpCmd(text, with)
}

func (a *App) startRun(text string, with core.Attached) Cmd {
	return a.startTask(core.Task{
		Text:    text,
		Images:  with.Images,
		Files:   with.Files,
		Cwd:     a.opts.Cwd,
		AddDirs: append([]string(nil), a.opts.AddDirs...),
		Model:   a.draft.model,
		Pin:     a.draft.pin,
		Effort:  a.draft.effort,

		WorkflowType: a.workflowPick,
		Away:         a.awayNext,
	})
}

func (a *App) startTask(task core.Task) Cmd {
	// The person at this terminal answers the host's questions.
	task.Interactive = true
	backend := a.opts.Backend
	if backend == nil {
		a.startPend = false
		a.notice("error", "no backend configured")
		return nil
	}
	a.startPend = true
	a.syncWork()
	ctx := a.ctx
	gen := a.gen
	start := func() Msg {
		run, err := backend.StartRun(ctx, task)
		if err != nil {
			return runErrMsg{err: err, gen: gen, task: &task}
		}
		return started(run, gen)
	}
	return start
}

func (a *App) flushPending() Cmd {
	cmds := make([]Cmd, 0, len(a.pending))
	for _, item := range a.pending {
		if item.kind != pendingFollow {
			continue
		}
		if cmd := a.followUpCmd(item.text, item.with); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	return Batch(cmds...)
}

func (a *App) steerCmd(text string, with core.Attached) Cmd {
	run := a.run
	if run == nil {
		return nil
	}
	ctx := a.ctx
	return func() Msg {
		// It is said, also when the frontend leaves right after.
		ctx, cancel := detachedContext(ctx, sayTimeout)
		defer cancel()
		if err := run.SteerWith(ctx, text, with); err != nil {
			return actionErrMsg{op: "steer", err: err}
		}
		return nil
	}
}

func (a *App) followUpCmd(text string, with core.Attached) Cmd {
	run := a.run
	if run == nil {
		return nil
	}
	ctx := a.ctx
	return func() Msg {
		// It is said, also when the frontend leaves right after.
		ctx, cancel := detachedContext(ctx, sayTimeout)
		defer cancel()
		if err := run.FollowUpWith(ctx, text, with); err != nil {
			return actionErrMsg{op: "follow-up", err: err}
		}
		return nil
	}
}

func (a *App) abort() Cmd {
	run := a.run
	if run == nil {
		return nil
	}
	ctx := a.ctx
	return func() Msg {
		cancelCtx, cancel := detachedContext(ctx, agent.DefaultCancelGrace+5*time.Second)
		defer cancel()
		if err := run.Abort(cancelCtx); err != nil {
			return actionErrMsg{op: "abort", err: err}
		}
		return nil
	}
}

func (a *App) closeRunCmd() Cmd {
	run := a.run
	if run == nil {
		return nil
	}
	ctx := a.ctx
	return func() Msg {
		closeCtx, cancel := detachedContext(ctx, closeTimeout)
		defer cancel()
		if err := run.Close(closeCtx); err != nil {
			return actionErrMsg{op: "close", err: err}
		}
		return nil
	}
}

func (a *App) staleRunCmd(run Runner, sub Stream) Cmd {
	ctx := a.ctx
	return func() Msg {
		a.releaseStream(sub)
		closeCtx, cancel := detachedContext(ctx, closeTimeout)
		defer cancel()
		if err := run.Close(closeCtx); err != nil {
			return actionErrMsg{op: "close", err: err}
		}
		return nil
	}
}

func (a *App) quit() Cmd {
	a.effect(view.Quit, "", "")
	return nil
}

func (a *App) closeDone() {
	if a.cancel == nil {
		return
	}
	a.cancel()
}

func (a *App) applyModel(id string) Cmd {
	if a.run == nil {
		a.draft.pin = id
		return nil
	}
	return a.onRun("model", func(ctx context.Context, run Runner) error { return run.SetModel(ctx, id) })
}

func (a *App) applyAutoModel() Cmd {
	if a.run == nil {
		a.draft.pin = ""
		return nil
	}
	return a.onRun("unpin", func(ctx context.Context, run Runner) error { return run.Unpin(ctx) })
}

func (a *App) cycleModel(delta int) Cmd {
	ids := a.cycleModels()
	if len(ids) == 0 {
		return nil
	}
	index := 0
	current := a.modelStatus().Current
	for i, id := range ids {
		if id == current {
			index = i
			break
		}
	}
	next := (index + delta) % len(ids)
	if next < 0 {
		next += len(ids)
	}
	return a.applyModel(ids[next])
}

// cycleModels is the Ctrl+P ring: the primary pool first, every available
// model when the pool names fewer than two runnable entries.
func (a *App) cycleModels() []string {
	if len(a.models) == 0 {
		return nil
	}
	all := make([]string, 0, len(a.models))
	known := make(map[string]bool, len(a.models))
	for _, model := range a.models {
		if !writes(model.ID) {
			continue
		}
		all = append(all, model.ID)
		known[model.ID] = true
	}
	seen := make(map[string]bool, len(a.primaryChain()))
	primary := make([]string, 0, len(a.primaryChain()))
	for _, id := range a.primaryChain() {
		if base, _ := listedEffort(a.efforts, id); known[base] && !seen[id] {
			primary = append(primary, id)
			seen[id] = true
		}
	}
	if len(primary) >= 2 {
		return primary
	}
	return all
}

func detachedContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), timeout)
}

// sayTimeout bounds how long a run takes to take a message.
const sayTimeout = 30 * time.Second

type runClosedMsg struct {
	sub Stream
}

// runStartedMsg is a run the app follows from here, with what it published
// before.
type runStartedMsg struct {
	run    Runner
	events []core.Event
	sub    Stream
	gen    int
}

func started(run Runner, gen int) runStartedMsg {
	events, sub := run.Attach()
	return runStartedMsg{run: run, events: events, sub: sub, gen: gen}
}

type runErrMsg struct {
	err error
	gen int
	// task is what could not start; nil when a run was being attached to.
	task *core.Task
}

type actionErrMsg struct {
	op  string
	err error
}

// MetricsSource is the read side of the metrics collector the metrics page
// renders, plus the stored runs it can replay from disk.
type MetricsSource interface {
	Snapshot() metrics.MetricsSnapshot
	RunSnapshot(runID string) (metrics.ScopeSnapshot, bool)
	SessionSnapshot(sessionID string) (metrics.ScopeSnapshot, bool)
	RunIDs() []string
	SessionIDs() []string
	Events(scope metrics.CallScope) []metrics.Envelope
	StoredRuns() ([]string, error)
	ReadRunMetrics(runID string) ([]metrics.Envelope, error)
	// MetricHistory is every project's metrics since since, for insights.
	MetricHistory(since time.Time) ([]metrics.Envelope, error)
}

type coreMetrics struct {
	core *core.Core
}

// CoreMetrics adapts a Core's collector and run store to the TUI's
// MetricsSource; a nil Core or collector yields nil reads.
func CoreMetrics(c *core.Core) MetricsSource {
	return coreMetrics{core: c}
}

func (m coreMetrics) collector() *metrics.Collector {
	if m.core == nil {
		return nil
	}
	return m.core.Metrics()
}

func (m coreMetrics) Snapshot() metrics.MetricsSnapshot {
	return m.collector().Snapshot()
}

func (m coreMetrics) RunSnapshot(runID string) (metrics.ScopeSnapshot, bool) {
	return m.collector().RunSnapshot(runID)
}

func (m coreMetrics) SessionSnapshot(sessionID string) (metrics.ScopeSnapshot, bool) {
	return m.collector().SessionSnapshot(sessionID)
}

func (m coreMetrics) RunIDs() []string {
	return m.collector().RunIDs()
}

func (m coreMetrics) SessionIDs() []string {
	return m.collector().SessionIDs()
}

func (m coreMetrics) Events(scope metrics.CallScope) []metrics.Envelope {
	return m.collector().Events(scope)
}

func (m coreMetrics) StoredRuns() ([]string, error) {
	if m.core == nil {
		return nil, nil
	}
	return m.core.ListMetricRuns()
}

func (m coreMetrics) MetricHistory(since time.Time) ([]metrics.Envelope, error) {
	if m.core == nil {
		return nil, nil
	}
	return m.core.MetricHistory(since)
}

func (m coreMetrics) ReadRunMetrics(runID string) ([]metrics.Envelope, error) {
	if m.collector() == nil {
		return nil, nil
	}
	return m.core.ReadRunMetrics(runID)
}

type Config interface {
	Settings() ([]settings.Entry, error)
	Set(key, value string) error
	Unset(key string) error
	Chains() ([]settings.ConfigSlot, error)
	SetChain(name string, list []string) error
	ResetChain(name string) error
	ResetAllChains() error
	Providers() ([]settings.ProviderStatus, error)
	Catalog(ctx context.Context) ([]settings.ConfigModel, error)
	StoredProviders() ([]string, error)
	Login(provider, key string) error
	LoginAccount(provider, slug, key string) error
	Accounts(provider string) ([]settings.AccountStatus, error)
	SetDefaultAccount(provider, slug string) error
	RenameAccount(provider, oldSlug, newSlug string) error
	ForgetAccount(provider, slug string) error
	Logout(provider string) error
	SignIns() []settings.SignIn
	AgySaveToken(raw, account string) error
	AgyConnected(account string) bool
	AgyIdentity(account string) string
	AgyUpdateNow(ctx context.Context) (agy.Update, error)
}

const maxFiles = 20000

func defaultFiles(ctx context.Context, cwd string) ([]string, error) {
	return git.ListFiles(ctx, cwd, maxFiles)
}

func defaultBranch(ctx context.Context, cwd string) string {
	return git.BranchName(ctx, cwd)
}

type filesMsg struct {
	files []string
	err   error
}

// letGo keeps the choices of the run the App lets go of for the next one.
func (a *App) letGo() {
	if a.run == nil {
		return
	}
	status := a.run.Activity().Models
	a.draft = draftModels{pin: status.Pinned, model: status.Current}
	if status.EffortSet {
		a.draft.effort = status.Effort
	}
}

// redrawMsg asks for the screen again, after the run took a change that it
// may announce later or not at all.
type redrawMsg struct{}

// onRun has the run take a change beside the loop, then the screen shows it.
func (a *App) onRun(op string, do func(ctx context.Context, run Runner) error) Cmd {
	run, ctx := a.run, a.ctx
	return func() Msg {
		if err := do(ctx, run); err != nil {
			return actionErrMsg{op: op, err: err}
		}
		return redrawMsg{}
	}
}
