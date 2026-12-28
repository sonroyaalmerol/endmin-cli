package app

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings/agy"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/sessions"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/modelrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/overlay"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/pages"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/toolview"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

func (a *App) working() bool {
	switch {
	case a.startPend:
		return true
	case a.run == nil:
		return false
	case a.painted != nil:
		return a.painted.Busy
	}
	return a.run.Busy()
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
	if t, ok := a.startsWorkflow(text); ok && a.run == nil && !a.startPend {
		task := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "/"+t.Name))
		if task == "" {
			a.notice("warning", fmt.Sprintf("/%s needs the task, such as /%s fix the flaky retry test.", t.Name, t.Name))
			return nil
		}
		a.tr.PushUser(text)
		a.startPend = true
		return a.startRunIn(t.Name, task, with)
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
	return a.startRunIn("", text, with)
}

// startRunIn starts a run with text, in the workflow named, or home when
// none is.
func (a *App) startRunIn(workflow, text string, with core.Attached) Cmd {
	return a.startTask(core.Task{
		Text:    text,
		Images:  with.Images,
		Files:   with.Files,
		Cwd:     a.opts.Cwd,
		AddDirs: append([]string(nil), a.opts.AddDirs...),
		Model:   a.draft.model,
		Pin:     a.draft.pin,
		Effort:  a.draft.effort,

		WorkflowType: workflow,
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

// cycleModels is the Ctrl+P ring: the pool in front first, every available
// model when the pool names fewer than two runnable entries.
func (a *App) cycleModels() []string {
	if len(a.models) == 0 {
		return nil
	}
	all := make([]string, 0, len(a.models))
	known := make(map[string]bool, len(a.models))
	for _, model := range a.models {
		if !modelrow.Writes(model.ID) {
			continue
		}
		all = append(all, model.ID)
		known[model.ID] = true
	}
	pool := a.leadChain(a.leadRole())
	seen := make(map[string]bool, len(pool))
	cycle := make([]string, 0, len(pool))
	for _, id := range pool {
		if base, _ := modelrow.ListedEffort(a.efforts, id); known[base] && !seen[id] {
			cycle = append(cycle, id)
			seen[id] = true
		}
	}
	if len(cycle) >= 2 {
		return cycle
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
type MetricsSource = pages.MetricsSource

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

const (
	savedBlockLimit = 300
	inUseSuffix     = " (open)"
)

type savedBlock struct {
	Kind  string               `json:"kind"`
	Text  string               `json:"text,omitempty"`
	Level string               `json:"level,omitempty"`
	Model string               `json:"model,omitempty"`
	Tool  *toolview.ToolCall   `json:"tool,omitempty"`
	Plan  []toolview.PlanEntry `json:"plan,omitempty"`
}

type savedCheckpoint struct {
	Checkpoint core.Checkpoint `json:"checkpoint"`
	Model      string          `json:"model,omitempty"`
	Effort     string          `json:"effort,omitempty"`
	Pinned     string          `json:"pinned,omitempty"`
}

func (a *App) takePickPrompt() string {
	prompt := a.pickPrompt
	a.pickPrompt = ""
	return prompt
}

func (a *App) initialResume() Cmd {
	if a.opts.Run != "" {
		return a.restoreRunID(a.opts.Run)
	}
	if a.opts.Resume {
		a.openResumeSelector(false)
		return nil
	}
	if !a.opts.Continue {
		return nil
	}
	if live := a.liveRuns(a.opts.Cwd, false); len(live) > 0 {
		return a.attachRun(live[0].RunID)
	}
	if stored := a.storedRuns(a.opts.Cwd, false); len(stored) > 0 {
		return a.restoreRun(stored[0])
	}
	if a.opts.Sessions != nil {
		latest, err := a.opts.Sessions.Latest(a.opts.Cwd)
		if err != nil {
			a.notice("error", "resume: "+err.Error())
			return nil
		}
		if latest != nil {
			return a.resumeFrom(latest.Path)
		}
	}
	a.notice("info", "no previous session; starting new")
	return nil
}

func readSession(path string) (sessions.Log, error) {
	journal, log, err := sessions.Open(path)
	if err != nil {
		return log, err
	}
	return log, journal.Close(log.Clean)
}

func (a *App) resumeFrom(path string) Cmd {
	if a.opts.Sessions == nil {
		return nil
	}
	log, err := readSession(path)
	if err != nil {
		if errors.Is(err, sessions.ErrInUse) {
			err = errors.New("the session is open in another endmin")
		}
		a.notice("error", "resume: "+err.Error())
		return nil
	}
	if cwd := log.Header.Cwd; cwd != "" {
		if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
			a.notice("error", "the session's folder is gone: "+cwd)
			return nil
		}
	}
	var saved savedCheckpoint
	if len(log.Checkpoint) > 0 {
		if err := json.Unmarshal(log.Checkpoint, &saved); err != nil {
			a.notice("warning", "session checkpoint ignored: "+err.Error())
			saved = savedCheckpoint{}
		}
	}
	closeCmd := a.closeRunCmd()
	a.resetSession()
	a.tr.Clear()
	a.enter(log.Header.Cwd, log.Header.AddDirs)
	a.sessionName, a.pendingName = log.Header.Title, log.Header.Title
	a.draft = draftModels{pin: cmp.Or(a.opts.Pin, saved.Pinned), effort: cmp.Or(saved.Effort, a.draft.effort), model: saved.Model}
	a.opts.Pin = ""
	a.restoreBlocks(log.Blocks, path)
	return Batch(closeCmd, a.startTask(core.Task{
		Cwd: a.opts.Cwd, AddDirs: a.opts.AddDirs, Model: a.draft.model, Pin: a.draft.pin, Effort: a.draft.effort,
		Resume: &core.Resume{
			SessionID: saved.Checkpoint.SessionID, Entries: saved.Checkpoint.Entries,
			Interrupted: log.Interrupted, WorkflowType: saved.Checkpoint.WorkflowType,
		},
	}), a.loadFiles())
}

func (a *App) restoreBlocks(raws []json.RawMessage, path string) {
	if skipped := len(raws) - savedBlockLimit; skipped > 0 {
		a.tr.PushNotice("", fmt.Sprintf("… %d earlier blocks of session %s", skipped, filepath.Base(path)))
		raws = raws[skipped:]
	}
	primary := a.modelStatus().Lead
	for _, raw := range raws {
		var saved savedBlock
		if err := json.Unmarshal(raw, &saved); err != nil {
			continue
		}
		a.tr.SetModelContext(saved.Model, primary)
		switch saved.Kind {
		case "user":
			a.tr.PushUser(saved.Text)
		case "assistant":
			a.tr.PushAssistant(saved.Text)
		case "thinking":
			a.tr.AppendThinking(saved.Text)
		case "tool":
			if saved.Tool != nil {
				a.tr.ApplyTool(*saved.Tool, time.Time{})
			}
		case "plan":
			a.tr.ApplyPlan(saved.Plan, time.Time{})
		default:
			if name, ok := strings.CutPrefix(saved.Text, "── Stage: "); ok {
				a.tr.PushBanner(name)
			} else {
				a.tr.PushNotice(saved.Level, saved.Text)
			}
		}
		a.tr.FinishTurn()
	}
	a.tr.EndUnfinished(a.currentTime())
	status := a.modelStatus()
	a.logModel = status.Current
	a.tr.SetModelContext(status.Current, status.Lead)
}

func (a *App) resetSession() {
	a.closeDone()
	a.ctx, a.cancel = context.WithCancel(a.parent)
	a.gen++
	a.forgetRun()
	a.pick, a.askSpec = pickState{}, askHooks{}
	a.overlay.Clear()
	a.permPrompt, a.prompts, a.uiActive = nil, nil, nil
	a.statuses, a.widgets = map[string]string{}, map[string][]string{}
	a.sessionName, a.pendingName = "", ""
	a.resetAccounts()
	a.invalidateSkills()
}

func (a *App) resetAccounts() {
	var errs []error
	if a.opts.Backend == nil {
		return
	}
	for _, provider := range slices.Sorted(maps.Keys(a.opts.Backend.Accounts())) {
		if err := a.useBackendAccount(provider, ""); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		a.notice(levelError, accountsPrefix+err.Error())
	}
}

func (a *App) openResumeSelector(all bool) {
	var infos []sessions.Info
	if a.opts.Sessions != nil {
		var err error
		if infos, err = a.opts.Sessions.List(a.opts.Cwd, all); err != nil {
			a.notice("error", "resume: "+err.Error())
			return
		}
	}
	live, stored := a.liveRuns(a.opts.Cwd, all), a.storedRuns(a.opts.Cwd, all)
	items := make([]overlay.DialogItem, 0, len(live)+len(stored)+len(infos))
	for _, state := range live {
		items = append(items, overlay.DialogItem{ID: liveRunPrefix + state.RunID, Label: liveRunLabel(state)})
	}
	for _, run := range stored {
		items = append(items, overlay.DialogItem{ID: storedRunPrefix + run.ID, Label: storedRunLabel(run)})
	}
	for _, info := range infos {
		label := sessionLabel(info)
		if info.InUse {
			label += inUseSuffix
		}
		items = append(items, overlay.DialogItem{ID: info.Path, Label: label})
	}
	if len(items) == 0 {
		if !all {
			a.openResumeSelector(true)
			return
		}
		a.notice("info", "no sessions")
		return
	}
	title := "Resume session"
	if all {
		title += " " + everywhere
	}
	a.overlay.Clear()
	a.overlay.Push(overlay.NewSelector(dialogResume, title, items, true))
}

const everywhere = "(all folders)"

func (a *App) toggleResumeScope() {
	if sel := a.topSelector(); sel != nil {
		a.openResumeSelector(!strings.HasSuffix(sel.Title(), everywhere))
	}
}

func sessionLabel(info sessions.Info) string {
	title := strings.TrimSpace(info.Title)
	if title == "" {
		title = "untitled"
	}
	return strings.Join([]string{title, relativeTime(info.Modified), info.Cwd}, " · ")
}

func relativeTime(at time.Time) string {
	if at.IsZero() {
		return "unknown"
	}
	elapsed := time.Since(at)
	switch {
	case elapsed < time.Minute:
		return "just now"
	case elapsed < time.Hour:
		return fmt.Sprintf("%dm ago", int(elapsed.Minutes()))
	case elapsed < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(elapsed.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(elapsed.Hours()/24))
	}
}

type queueRestoredMsg struct{ queue core.Queue }

func (a *App) applyQueue(q core.Queue) {
	a.pending = nil
	for _, text := range q.Steering {
		a.pending = append(a.pending, pendingInput{text: text, kind: pendingSteer})
	}
	for _, text := range q.FollowUp {
		a.pending = append(a.pending, pendingInput{text: text, kind: pendingFollow})
	}
}

func (a *App) restoreQueue(q core.Queue) {
	a.pending = nil
	if text := q.Text(); text != "" {
		a.effect(view.Draft, "before", text)
	}
}

func (a *App) clearQueueCmd() Cmd {
	run, ctx := a.run, a.ctx
	if run == nil {
		var q core.Queue
		for _, item := range a.pending {
			q.FollowUp = append(q.FollowUp, item.text)
		}
		return func() Msg { return queueRestoredMsg{queue: q} }
	}
	return func() Msg {
		q, err := run.ClearQueue(ctx)
		if err != nil {
			return actionErrMsg{op: "restore queue", err: err}
		}
		return queueRestoredMsg{queue: q}
	}
}

const liveRunPrefix = "run:"

const runLabelRunes = 60

func (a *App) liveRuns(cwd string, all bool) []core.State {
	attacher := a.opts.Backend
	var current string
	if a.run != nil {
		current = a.run.State().RunID
	}
	var out []core.State
	for _, state := range attacher.Live() {
		if state.Status == core.StatusClosed || state.RunID == current {
			continue
		}
		if !all && !sessions.SameFolder(state.Info.Cwd, cwd) {
			continue
		}
		out = append(out, state)
	}
	slices.SortFunc(out, func(x, y core.State) int { return y.Info.Started.Compare(x.Info.Started) })
	return out
}

func liveRunLabel(state core.State) string {
	status := "running"
	switch {
	case state.Activity.WaitingForUser:
		status = "waiting for you"
	case !state.Activity.Busy:
		status = "idle"
	}
	title := strings.TrimSpace(base.FirstLine(state.Info.Text))
	if title == "" {
		title = "untitled"
	}
	return strings.Join([]string{"● " + status, base.ClipRunes(title, runLabelRunes), relativeTime(state.Info.Started), state.Info.Cwd}, " · ")
}

const storedRunPrefix = "saved:"

func (a *App) storedRuns(cwd string, all bool) []core.StoredRun {
	attacher := a.opts.Backend
	return attacher.Stored(cwd, all)
}

func storedRunLabel(run core.StoredRun) string {
	title := strings.TrimSpace(run.Title)
	if title == "" {
		title = strings.TrimSpace(base.FirstLine(run.Info.Text))
	}
	if title == "" {
		title = "untitled"
	}
	return strings.Join([]string{base.ClipRunes(title, runLabelRunes), relativeTime(run.Updated), run.Info.Cwd}, " · ")
}

func (a *App) restoreRunID(runID string) Cmd {
	for _, run := range a.storedRuns(a.opts.Cwd, true) {
		if run.ID == runID {
			return a.restoreRun(run)
		}
	}
	return a.restoreRun(core.StoredRun{ID: runID})
}

func (a *App) restoreRun(run core.StoredRun) Cmd {
	attacher := a.opts.Backend
	return a.followRun(run.Info, run.Title, func(ctx context.Context) (Runner, error) {
		return attacher.Restore(ctx, run.ID)
	})
}

func (a *App) attachRun(runID string) Cmd {
	attacher := a.opts.Backend
	var runInfo core.RunInfo
	for _, state := range attacher.Live() {
		if state.RunID == runID {
			runInfo = state.Info
		}
	}
	return a.followRun(runInfo, "", func(ctx context.Context) (Runner, error) {
		return attacher.Attach(ctx, runID)
	})
}

func (a *App) followRun(info core.RunInfo, title string, open func(context.Context) (Runner, error)) Cmd {
	a.resetSession()
	a.tr.Clear()
	a.enter(info.Cwd, info.AddDirs)
	a.sessionName = title
	if text := strings.TrimSpace(info.Text); text != "" {
		a.tr.PushUser(text)
	}
	a.startPend = true
	ctx, gen := a.ctx, a.gen
	attach := func() Msg {
		run, err := open(ctx)
		if err != nil {
			return runErrMsg{err: err, gen: gen}
		}
		return started(run, gen)
	}
	return attach
}
