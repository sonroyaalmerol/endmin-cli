package tui

import (
	"context"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/gitx"
	"github.com/sonroyaalmerol/endmin-cli/internal/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

func (a *ui) working() bool {
	return a.startPend || a.activity().Busy
}

// activity asks the run what it is doing. The answer is not kept: whatever the
// UI remembers about the run can be out of date, the run cannot.
func (a *ui) activity() core.Activity {
	if a.run == nil {
		return core.Activity{}
	}
	return a.run.Activity()
}

// quietAfter is how long a run may go without a sign of life before the UI
// stops showing it as working.
const quietAfter = 20 * time.Second

// quiet says the run is not getting anywhere right now: it waits for the user
// or shows no sign of life.
func (a *ui) quiet() bool {
	activity := a.activity()
	return activity.WaitingForUser || activity.Quiet(a.currentTime()) >= quietAfter
}

const statusPollEvery = time.Second

type statusPollMsg struct{ gen int }

// pollStatus looks at the run every second, whatever events arrive, so the UI
// follows it even when one that mattered was lost.
func (a *ui) pollStatus() tea.Cmd {
	gen := a.gen
	return tea.Tick(statusPollEvery, func(time.Time) tea.Msg { return statusPollMsg{gen: gen} })
}

// statusPolled brings the UI in line with the run. A run that is idle twice in
// a row has nothing left to report, so what still looks unfinished is ended.
func (a *ui) statusPolled() tea.Cmd {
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
		a.endTurn()
	}
	return tea.Batch(a.commitCmd(), a.ensureAnim(), a.pollStatus())
}

// clearTransition closes the stage handover gap so the loading indicator stops
// once the workflow settles without starting a new turn.
func (a *ui) clearTransition() {
	a.transitioning = false
	a.transitionLabel = ""
}

func (a *ui) currentTime() time.Time {
	if a.now == nil {
		return time.Now()
	}
	return a.now()
}

func (a *ui) syncWork() {
	if !a.working() {
		a.workStart = time.Time{}
		return
	}
	if a.workStart.IsZero() {
		a.workStart = a.currentTime()
	}
}

func (a *ui) loadFiles() tea.Cmd {
	filesFn := a.filesFn
	cwd := a.opts.Cwd
	if filesFn == nil {
		return nil
	}
	ctx := a.ctx
	return func() tea.Msg {
		files, err := filesFn(ctx, cwd)
		return filesMsg{files: files, err: err}
	}
}

func (a *ui) rearm() tea.Cmd {
	if a.sub == nil || a.listening || a.listenHook == nil {
		return nil
	}
	cmd := a.listenHook(a.sub)
	a.listening = cmd != nil
	return cmd
}

func (a *ui) submit(text string, followUp bool) tea.Cmd {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	a.comp.close()
	a.ed.pushHistory(text)
	a.ed.reset()
	a.exitArmed = false
	a.follow = true
	if name, arg, ok := localCommand(text); ok {
		return a.local(name, arg)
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
		return a.commitCmd()
	}
	if name, ok := workflowCommand(text); ok && a.run == nil {
		hint := "start a task first"
		if name == undoSlash || name == redoSlash || name == changesSlash {
			hint = "open the session the changes were made in first, with /resume, or start a task"
		}
		a.notice("warning", hint)
		return a.commitCmd()
	}
	if a.run == nil && !a.startPend && a.needsSetup() {
		a.ed.setValue(text)
		a.notice("info", "endmin needs a model first. What you wrote is kept.")
		return tea.Batch(a.commitCmd(), a.openSetup())
	}
	if a.journal == nil && a.run == nil {
		a.openJournal(text)
	}
	taken := a.takeAttachments(text)
	with := attached(taken)
	if a.run == nil {
		if a.startPend {
			a.pending = append(a.pending, pendingInput{text: text, kind: pendingFollow, with: with})
			a.keepSent(text, taken)
			return a.commitCmd()
		}
		a.tr.PushUser(text)
		cmds := []tea.Cmd{a.showAttached(taken), a.commitCmd()}
		a.startPend = true
		return tea.Batch(append(cmds, a.startRun(text, with))...)
	}
	a.keepSent(text, taken)
	if a.working() {
		next := a.steerCmd(text, with)
		if followUp {
			next = a.followUpCmd(text, with)
		}
		return tea.Batch(a.commitCmd(), next)
	}
	return tea.Batch(a.commitCmd(), a.followUpCmd(text, with))
}

func (a *ui) startRun(text string, with core.Attached) tea.Cmd {
	return a.startTask(core.Task{
		Text:    text,
		Images:  with.Images,
		Files:   with.Files,
		Cwd:     a.opts.Cwd,
		AddDirs: append([]string(nil), a.opts.AddDirs...),
		Model:   a.primary,
		Pin:     a.pinned,
		Effort:  a.effort,

		WorkflowType: a.workflowPick,
		Away:         a.awayNext,
	})
}

func (a *ui) startTask(task core.Task) tea.Cmd {
	// The person at this terminal answers the host's questions.
	task.Interactive = true
	backend := a.opts.Backend
	if backend == nil {
		a.startPend = false
		a.notice("error", "no backend configured")
		return a.commitCmd()
	}
	a.startPend = true
	a.syncWork()
	ctx := a.ctx
	gen := a.gen
	start := func() tea.Msg {
		run, err := backend.StartRun(ctx, task)
		if err != nil {
			return runErrMsg{err: err, gen: gen}
		}
		return runStartedMsg{run: run, sub: run.Subscribe(), gen: gen}
	}
	cmds := make([]tea.Cmd, 0, 2)
	if tick := a.ensureAnim(); tick != nil {
		cmds = append(cmds, tick)
	}
	cmds = append(cmds, start)
	return tea.Batch(cmds...)
}

func (a *ui) flushPending() tea.Cmd {
	cmds := make([]tea.Cmd, 0, len(a.pending))
	for _, item := range a.pending {
		if item.kind != pendingFollow {
			continue
		}
		if cmd := a.followUpCmd(item.text, item.with); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	return tea.Batch(cmds...)
}

func (a *ui) steerCmd(text string, with core.Attached) tea.Cmd {
	run := a.run
	if run == nil {
		return nil
	}
	ctx := a.ctx
	return func() tea.Msg {
		if err := run.SteerWith(ctx, text, with); err != nil {
			return actionErrMsg{op: "steer", err: err}
		}
		return nil
	}
}

func (a *ui) followUpCmd(text string, with core.Attached) tea.Cmd {
	run := a.run
	if run == nil {
		return nil
	}
	ctx := a.ctx
	return func() tea.Msg {
		if err := run.FollowUpWith(ctx, text, with); err != nil {
			return actionErrMsg{op: "follow-up", err: err}
		}
		return nil
	}
}

func (a *ui) abort() tea.Cmd {
	run := a.run
	if run == nil {
		return nil
	}
	ctx := a.ctx
	return func() tea.Msg {
		cancelCtx, cancel := detachedContext(ctx, agent.DefaultCancelGrace+5*time.Second)
		defer cancel()
		if err := run.Abort(cancelCtx); err != nil {
			return actionErrMsg{op: "abort", err: err}
		}
		return nil
	}
}

func (a *ui) closeRunCmd() tea.Cmd {
	run := a.run
	if run == nil {
		return nil
	}
	ctx := a.ctx
	return func() tea.Msg {
		closeCtx, cancel := detachedContext(ctx, closeTimeout)
		defer cancel()
		if err := run.Close(closeCtx); err != nil {
			return actionErrMsg{op: "close", err: err}
		}
		return nil
	}
}

func (a *ui) staleRunCmd(run Runner) tea.Cmd {
	ctx := a.ctx
	return func() tea.Msg {
		closeCtx, cancel := detachedContext(ctx, closeTimeout)
		defer cancel()
		if err := run.Close(closeCtx); err != nil {
			return actionErrMsg{op: "close", err: err}
		}
		return nil
	}
}

func (a *ui) quit() tea.Cmd {
	a.quitting = true
	return tea.Batch(a.leaveRunCmd(), tea.Quit)
}

// leaveRunCmd leaves the run going on when it can go on without the
// terminal, and closes it otherwise.
func (a *ui) leaveRunCmd() tea.Cmd {
	if detacher, ok := a.run.(Detacher); ok {
		return func() tea.Msg {
			detacher.Detach()
			return nil
		}
	}
	return a.closeRunCmd()
}

func (a *ui) shutdown() {
	a.settleTranscript()
	a.closeJournal(true)
	run := a.run
	if run == nil {
		a.closeDone()
		return
	}
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(a.ctx), closeTimeout)
	defer cancel()
	a.closeDone()
	if detacher, ok := run.(Detacher); ok {
		detacher.Detach()
		return
	}
	if err := run.Close(closeCtx); err != nil {
		return
	}
}

func (a *ui) closeDone() {
	if a.cancel == nil {
		return
	}
	a.cancel()
}

func (a *ui) applyModel(id string) tea.Cmd {
	a.pinned = id
	a.setPrimary(id)
	a.saveCheckpoint()
	a.showJournalErr()
	run := a.run
	if run == nil {
		return nil
	}
	ctx := a.ctx
	return func() tea.Msg {
		if err := run.SetModel(ctx, id); err != nil {
			return actionErrMsg{op: "model", err: err}
		}
		return nil
	}
}

func (a *ui) applyAutoModel() tea.Cmd {
	a.pinned = ""
	a.saveCheckpoint()
	a.showJournalErr()
	run := a.run
	if run == nil {
		return nil
	}
	ctx := a.ctx
	return func() tea.Msg {
		if err := run.Unpin(ctx); err != nil {
			return actionErrMsg{op: "unpin", err: err}
		}
		return nil
	}
}

func (a *ui) cycleModel(delta int) tea.Cmd {
	ids := a.cycleModels()
	if len(ids) == 0 {
		return nil
	}
	index := 0
	for i, id := range ids {
		if id == a.model {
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
func (a *ui) cycleModels() []string {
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
		if known[id] && !seen[id] {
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

type runClosedMsg struct {
	sub Stream
}

type runStartedMsg struct {
	run Runner
	sub Stream
	gen int
}

type runErrMsg struct {
	err error
	gen int
}

type actionErrMsg struct {
	op  string
	err error
}

type exitArmExpiredMsg struct{}

// Attacher is a backend whose runs go on without the terminal: it lists the
// runs going on and attaches the terminal to one.
type Attacher interface {
	Live() []core.State
	Attach(ctx context.Context, runID string) (Runner, error)
	// Stored are the saved runs not going on, of cwd or of every folder,
	// the latest first; Restore starts one again and attaches to it.
	Stored(cwd string, all bool) []core.StoredRun
	Restore(ctx context.Context, runID string) (Runner, error)
}

// Detacher is a run that goes on after the terminal leaves it.
type Detacher interface {
	Detach()
}

// Renamer is a run whose name its backend keeps, for every frontend.
type Renamer interface {
	Rename(title string)
}

type Backend interface {
	StartRun(ctx context.Context, task core.Task) (Runner, error)
	Models(ctx context.Context) ([]core.Model, error)
	Quota(ctx context.Context, models []string, fresh bool) ([]core.Quota, error)
}

// Stream is a run's events, in order, until the run ends or Unsubscribe.
type Stream interface {
	Events() <-chan core.Event
	Unsubscribe()
}

type Runner interface {
	Subscribe() Stream
	Steer(ctx context.Context, text string) error
	FollowUp(ctx context.Context, text string) error
	SteerWith(ctx context.Context, text string, with core.Attached) error
	FollowUpWith(ctx context.Context, text string, with core.Attached) error
	ClearQueue(ctx context.Context) (core.Queue, error)
	Abort(ctx context.Context) error
	RespondPermission(requestID, optionID string) error
	RespondUI(id, value string, ok bool) error
	SetModel(ctx context.Context, model string) error
	Unpin(ctx context.Context) error
	SetEffort(ctx context.Context, effort string) error
	State() core.State
	Activity() core.Activity
	Checkpoint() core.Checkpoint
	Close(ctx context.Context) error
}

type coreBackend struct {
	core *core.Core
}

func CoreBackend(c *core.Core) Backend {
	return coreBackend{core: c}
}

func (b coreBackend) StartRun(ctx context.Context, task core.Task) (Runner, error) {
	run, err := b.core.StartRun(ctx, task)
	if err != nil {
		return nil, err
	}
	return CoreRunner(run), nil
}

func (b coreBackend) Models(ctx context.Context) ([]core.Model, error) {
	return b.core.Models(ctx)
}

func (b coreBackend) Quota(ctx context.Context, models []string, fresh bool) ([]core.Quota, error) {
	return b.core.Quota(ctx, models, fresh)
}

// CoreRunner is run, in this process, as a Runner.
func CoreRunner(run *core.Run) Runner {
	return coreRun{run}
}

type coreRun struct{ *core.Run }

func (r coreRun) Subscribe() Stream { return r.Run.Subscribe() }

var _ Backend = coreBackend{}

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

func (m coreMetrics) ReadRunMetrics(runID string) ([]metrics.Envelope, error) {
	if m.collector() == nil {
		return nil, nil
	}
	return m.core.ReadRunMetrics(runID)
}

type Config interface {
	Settings() ([]settings.Entry, error)
	Set(key, value string) (bool, error)
	Unset(key string) (bool, error)
	Chains() ([]settings.ConfigSlot, error)
	SetChain(name string, list []string) error
	ResetChain(name string) error
	ResetAllChains() error
	Providers() ([]settings.ProviderStatus, error)
	Catalog(ctx context.Context) ([]settings.ConfigModel, error)
	StoredProviders() ([]string, error)
	Login(provider, key string) error
	Logout(provider string) error
	OAuthLogins() []settings.OAuthLogin
	AgySaveToken(raw string) error
	AgyConnected() bool
	AgyIdentity() string
	AgyLogout() error
	AgyUpdateNow(ctx context.Context) (settings.AgyUpdate, error)
}

const maxFiles = 20000

func defaultFiles(ctx context.Context, cwd string) ([]string, error) {
	return gitx.ListFiles(ctx, cwd, maxFiles)
}

func defaultBranch(ctx context.Context, cwd string) string {
	return gitx.BranchName(ctx, cwd)
}

type filesMsg struct {
	files []string
	err   error
}
