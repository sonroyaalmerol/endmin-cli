package app

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/sessions"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/chatlog"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/clock"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/dashboard"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/modelrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/overlay"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/pages"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/setup"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

const closeTimeout = 5 * time.Second

type Log = chatlog.Log

var NewLog = chatlog.New

var effortLevels = []string{"low", "medium", "high"}

// Options are what an App works with, and how a frontend was started.
type Options struct {
	Backend  Backend
	Config   Config
	Sessions *sessions.Store
	Metrics  MetricsSource
	// Daemon is the daemon this app runs in; nil means it cannot be managed.
	Daemon Daemon
	// Setup is what the daemon sets up with the user; nil sets nothing up.
	Setup *setup.Engine
	// Files lists the files of a folder, and Branch its branch; nil asks Git.
	Files  func(ctx context.Context, cwd string) ([]string, error)
	Branch func(ctx context.Context, cwd string) string
	// Shows is told which run is on the screen; empty is none.
	Shows func(runID string)

	AgentDir string
	Home     string
	Version  string

	Cwd     string
	AddDirs []string
	Model   string
	Pin     string
	Effort  string
	Prompt  string
	// Run is a run to show at once.
	Run      string
	Continue bool
	Resume   bool
}

type pendingKind int

const (
	pendingSteer pendingKind = iota
	pendingFollow
)

type pendingInput struct {
	text string
	kind pendingKind
	with core.Attached
}

type runState struct {
	run       Runner
	sub       Stream
	ctx       context.Context
	gen       int
	listening bool
	turns     int
	startPend bool
	// idlePolls counts how often in a row the run was found idle.
	idlePolls int
	// transitioning keeps the loading indicator alive across the gap between
	// two workflow turns, and transitionLabel names the stage it waits for.
	transitioning   bool
	transitionLabel string
	workStart       time.Time
	pending         []pendingInput
}

type modelState struct {
	draft draftModels
	// logModel and logModels are which model wrote what came last, by
	// session, for the log to say; modelStatus is which is on now.
	logModel      string
	logModels     map[string]string
	models        []core.Model
	rows          []modelrow.Row
	modelsGen     int
	modelsLoading bool
	modelsErr     error
	activeSession string
	scopedName    string
	// armedAt is when the user first asked to interrupt; a second ask soon
	// after does it.
	armedAt time.Time
	// scopedReturn is where closing the saved models goes back to.
	scopedReturn func() Cmd
}

type sessionState struct {
	statuses    map[string]string
	widgets     map[string][]string
	pickPrompt  string
	pendingName string
	sessionName string
	setup       setupState
}

// App is the state behind one frontend's screen. Only its loop touches it.
type App struct {
	opts Options

	tr         *Log
	overlay    overlay.Overlay
	pick       pickState
	askSpec    askHooks
	permPrompt *permissionPromptData
	prompts    []promptRequest
	uiActive   *uiRequestData
	// awayNext starts the next session with /afk on, or the risk to accept.
	awayNext string
	parent   context.Context
	cancel   context.CancelFunc
	now      func() time.Time
	files    []string
	// branch is the git branch of the folder as last read, at branchAt;
	// branchReading is set while it is read again.
	branch        string
	branchAt      time.Time
	branchReading bool
	widgetsOf     string
	quota         []core.Quota
	efforts       map[string][]string
	quotaWarned   map[string]int
	quotaKey      string
	// painted is the run's activity while a paint reads it.
	painted *core.Activity
	// tick is the time of the last paint, and when the screen next reads
	// differently by time alone.
	tick           clock.Frame
	commandCache   []command
	commandOptions []view.Option
	skillsKey      string
	skillsAt       time.Time
	skillsRead     func(agentDir, cwd string) []core.SkillCommand

	mouse bool
	// lastEventLocal says whether the frontend of the event being taken
	// reached the daemon from this machine.
	lastEventLocal bool

	metricsPage      *pages.MetricsPage
	usagePage        *pages.UsagePage
	metricsTickGen   int
	metricsTickArmed bool

	screen
	runState
	modelState
	sessionState
}

// New is the app of one frontend, which lives until ctx ends.
func New(ctx context.Context, opts Options) *App {
	a := &App{opts: opts, parent: ctx, now: time.Now, lastEventLocal: true}
	a.skillsRead = func(agentDir, cwd string) []core.SkillCommand {
		return core.SkillCommands(agentDir, cwd, nil)
	}
	a.screen.init()
	a.draft = draftModels{pin: opts.Pin, effort: opts.Effort, model: opts.Model}
	a.statuses, a.widgets, a.logModels = map[string]string{}, map[string][]string{}, map[string]string{}
	a.ctx, a.cancel = context.WithCancel(ctx)
	if a.opts.Files == nil {
		a.opts.Files = defaultFiles
	}
	if a.opts.Branch == nil {
		a.opts.Branch = defaultBranch
	}
	if a.opts.Shows == nil {
		a.opts.Shows = func(string) {}
	}
	a.tr = NewLog(a.patch)
	a.enter(a.opts.Cwd, a.opts.AddDirs)
	a.setMouse(a.settingValue("tui.mouse") != "off")
	status := a.modelStatus()
	a.logModel = status.Current
	a.tr.SetModelContext(status.Current, status.Lead)
	return a
}

// enter has the app work in cwd.
func (a *App) enter(cwd string, addDirs []string) {
	if cwd != "" {
		a.opts.Cwd = cwd
	}
	a.opts.AddDirs = addDirs
	a.invalidateSkills()
	a.branch, a.branchAt = a.opts.Branch(a.parent, a.opts.Cwd), a.currentTime()
	a.tr.SetPaths(a.opts.Cwd, a.opts.Home)
}

// begin is what the app does first.
func (a *App) begin() Cmd {
	cmds := []Cmd{a.loadModels(), a.loadFiles(), a.refreshQuota(false, false), a.initialResume(), a.drawSetup()}
	if prompt := strings.TrimSpace(a.opts.Prompt); prompt != "" {
		if a.overlay.Contains(dialogResume) {
			a.pickPrompt = prompt
		} else {
			cmds = append(cmds, a.submit(prompt, false, core.Attached{}))
		}
	}
	return Batch(cmds...)
}

// Moved says that the daemon's setup changed.
type Moved struct{}

// Remark is a message for the user.
type Remark struct{ Level, Text string }

// update takes in what happened.
func (a *App) update(msg Msg) Cmd {
	switch msg := msg.(type) {
	case view.Event:
		a.lastEventLocal = true
		return a.event(msg)
	case frontendEvent:
		a.lastEventLocal = msg.local
		return a.event(msg.event)
	case Moved:
		return a.drawSetup()
	case Remark:
		a.notice(msg.Level, msg.Text)
	case eventsMsg:
		return a.events(msg.evs)
	case runStartedMsg:
		if msg.gen != a.gen {
			return a.staleRunCmd(msg.run, msg.sub)
		}
		a.startPend, a.listening = false, false
		a.turns = 0
		a.clearTransition()
		if a.sub != msg.sub {
			a.releaseStream(a.sub)
		}
		a.run, a.sub = msg.run, msg.sub
		a.opts.Shows(msg.run.ID())
		if a.pendingName != "" {
			msg.run.SetTitle(a.pendingName)
			a.pendingName = ""
		}
		for _, ev := range msg.events {
			a.handleEvent(ev)
		}
		a.syncWork()
		return Batch(a.rearm(), a.flushPending(), a.pollStatus())
	case runClosedMsg:
		if a.sub == msg.sub {
			a.forgetRun()
		}
	case runErrMsg:
		if msg.gen != a.gen {
			return nil
		}
		a.startPend = false
		a.turns = 0
		a.clearTransition()
		a.syncWork()
		if step := a.modelStep(); step != "" && msg.task != nil && noModel(msg.err) {
			a.notice("info", "endmin needs an AI model before it can answer. Connect one below and your message goes out by itself.")
			return a.awaitModel(step, *msg.task)
		}
		a.notice("error", msg.err.Error())
		if a.needsSetup() {
			return a.openSetup()
		}
	case modelReadyMsg:
		return a.modelReady(msg)
	case quotaMsg:
		a.applyQuota(msg)
	case usageLoadedMsg:
		a.usageLoaded(msg)
	case modelsMsg:
		if msg.gen != a.modelsGen {
			return nil
		}
		a.modelsLoading, a.modelsErr = false, nil
		a.rows, a.efforts, a.models = msg.rows, msg.efforts, rowsToModels(msg.rows)
		if len(a.models) == 0 {
			a.modelsErr = msg.err
		}
		a.refreshOpenModelLists()
	case filesMsg:
		if msg.err == nil {
			a.files = msg.files
			if a.suggested != "" {
				a.suggest(a.suggested)
			}
		}
	case queueRestoredMsg:
		a.restoreQueue(msg.queue)
	case actionErrMsg:
		a.notice("error", msg.op+": "+msg.err.Error())
	case redrawMsg, tickMsg:
	case branchMsg:
		a.branchReading = false
		if msg.cwd == a.opts.Cwd {
			a.branch = msg.branch
		}
	case statusPollMsg:
		if msg.gen == a.gen {
			return a.statusPolled()
		}
	case agyUpdateMsg:
		return a.agyUpdated(msg)
	case metricsTickMsg:
		return a.metricsTick(msg)
	case metricsStoredRunsMsg:
		return a.metricsStoredRuns(msg)
	case metricsRunLoadedMsg:
		return a.metricsRunLoaded(msg)
	case metricsInsightsMsg:
		if a.metricsPage != nil {
			a.metricsPage.ApplyInsights(msg.insights, msg.err)
		}
	case signInStartedMsg:
		return a.signInStarted(msg)
	case cameBackMsg:
		return a.cameBack(msg)
	case configResultMsg:
		if msg.text != "" {
			a.notice(msg.level, msg.text)
		}
		if msg.next != nil {
			return msg.next()
		}
	case daemonStatusMsg:
		return a.daemonStatused(msg)
	case daemonLogsMsg:
		a.daemonLogged(msg)
	case daemonStopConfirmMsg:
		return a.daemonStopConfirm(msg)
	}
	return nil
}

func (a *App) forgetRun() {
	a.letGo()
	a.listening = false
	a.releaseStream(a.sub)
	a.sub, a.run = nil, nil
	a.turns = 0
	a.startPend = false
	a.clearTransition()
	a.pending = nil
	a.syncWork()
	a.opts.Shows("")
}

func (a *App) releaseStream(sub Stream) {
	if sub != nil {
		sub.Unsubscribe()
	}
}

// Actions of the screen itself, beside the slash commands, which are actions
// by their names.
const (
	doInterrupt  = "interrupt"
	doUnqueue    = "unqueue"
	doNextModel  = "model:next"
	doPrevModel  = "model:prev"
	doNextEffort = "effort:next"
	doMetrics    = pages.DoMetrics
)

// event does what the user asked for.
func (a *App) event(ev view.Event) Cmd {
	if cmd, ok := a.dialogEvent(ev); ok {
		return cmd
	}
	if do, ok := strings.CutPrefix(ev.Do, doMetrics); ok {
		return a.metricsEvent(do)
	}
	if do, ok := strings.CutPrefix(ev.Do, doUsage); ok {
		return a.usageEvent(do)
	}
	switch ev.Do {
	case view.Send, view.Later:
		with, err := filesOf(ev.Files)
		if err != nil {
			a.notice("error", err.Error())
			a.effect(view.Draft, "", ev.Value)
			return nil
		}
		return a.submit(ev.Value, ev.Do == view.Later, with)
	case view.Suggest:
		a.suggest(ev.Value)
		return nil
	case doInterrupt:
		if !a.working() {
			return nil
		}
		if !a.interruptArmed() {
			a.armedAt = a.currentTime()
			return nil
		}
		a.armedAt = time.Time{}
		return Sequence(a.clearQueueCmd(), a.abort())
	case doUnqueue:
		return a.clearQueueCmd()
	case doNextModel:
		return a.cycleModel(1)
	case doPrevModel:
		return a.cycleModel(-1)
	case doNextEffort:
		return a.cycleEffort()
	}
	if strings.HasPrefix(ev.Do, "/") {
		return a.submit(strings.TrimSpace(ev.Do+" "+ev.Value), false, core.Attached{})
	}
	return nil
}

func (a *App) local(name, arg string) Cmd {
	switch name {
	case "/model":
		if strings.TrimSpace(arg) == scopedResetAll {
			return a.scopedModelsCommand(arg, nil)
		}
		a.openModelSelector()
	case "/thinking", "/effort":
		a.openEffortSelector()
	case "/new":
		return a.newSession()
	case "/resume":
		a.openResumeSelector(false)
	case "/session":
		a.notice("info", a.sessionInfo())
	case "/settings":
		a.invalidateSkills()
		return a.settingsCommand()
	case "/providers":
		return a.providersCommand()
	case "/account":
		return a.accountCommand(arg)
	case "/login":
		return a.loginCommand(arg)
	case "/logout":
		return a.logoutCommand(arg)
	case "/update-agy":
		return a.updateAgyCommand(false)
	case "/reload":
		return a.reloadCommand()
	case "/daemon":
		return a.daemonCommand(arg)
	case "/hindsight":
		return a.hindsightCommand(arg)
	case "/name":
		a.nameCommand(arg)
	case "/export":
		name := strings.TrimSpace(arg)
		if name == "" {
			name = "endmin-session-" + a.currentTime().Format("20060102-150405") + ".md"
		}
		a.effect(view.Save, name, chatlog.Export(a.scr.Slots[view.Log]))
	case "/copy":
		text := a.tr.LastAnswer()
		if strings.TrimSpace(text) == "" {
			a.notice("warning", "there is no answer to copy")
			return nil
		}
		a.effect(view.Copy, "", text)
		a.notice("info", "copied the last answer")
	case "/hotkeys":
		a.tr.PushTable("Keys and commands", a.hotkeys())
	case "/context", "/trace":
		cmd := a.openMetricsPage()
		tab := dashboard.Context
		if name == "/trace" {
			tab = dashboard.Trace
		}
		a.metricsPage.Focus(tab, a.activeSession, a.currentRunID())
		return cmd
	case "/metrics":
		return a.toggleMetricsPage()
	case "/usage":
		return a.toggleUsagePage()
	case "/setup":
		return a.openSetup()
	case "/mouse":
		a.setMouse(!a.mouse)
		a.notice("info", "mouse "+onOff(a.mouse))
	case "/quit", "/exit":
		return a.quit()
	}
	return nil
}

// setMouse says whether a terminal takes the mouse for itself.
func (a *App) setMouse(on bool) {
	a.mouse = on
	a.effect(view.Mouse, "", onOff(on))
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

const nameUsage = "usage: /name <title>"

func (a *App) nameCommand(arg string) {
	title := strings.TrimSpace(arg)
	if title == "" {
		a.notice("warning", nameUsage)
		return
	}
	a.sessionName = title
	if a.run != nil {
		a.run.SetTitle(title)
	} else {
		a.pendingName = title
	}
	a.notice("info", "named the session: "+title)
}

func (a *App) newSession() Cmd {
	closeCmd := a.closeRunCmd()
	a.resetSession()
	a.tr.Clear()
	a.notice("info", "new session")
	return closeCmd
}

func (a *App) sessionInfo() string {
	lines := []string{"workflow: " + a.workflowTitleOf(a.workflowName())}
	add := func(name, value string) {
		if value != "" {
			lines = append(lines, name+": "+value)
		}
	}
	add("name", a.sessionName)
	if a.opts.AgentDir != "" {
		add("settings", filepath.Join(a.opts.AgentDir, "settings.db"))
	}
	add("folder", a.opts.Cwd)
	if a.run == nil {
		return strings.Join(append(lines, "not started yet"), "\n")
	}
	checkpoint := a.run.Checkpoint()
	add("session", a.run.ID())
	if checkpoint.WorkflowRunID != "" {
		add("run", checkpoint.WorkflowRunID+" stage "+itoa(checkpoint.Stage))
	}
	add("agent session", checkpoint.SessionID)
	status := a.modelStatus()
	add("model", strings.Trim(status.Current+" • "+status.Effort, " •"))
	return strings.Join(lines, "\n")
}

func itoa(n int) string { return strconv.Itoa(n) }

type Msg any

type Cmd func() Msg

type batchMsg []Cmd

type sequenceMsg []Cmd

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

func Sequence(cmds ...Cmd) Cmd {
	return func() Msg { return sequenceMsg(cmds) }
}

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

type tickMsg struct{}

const idleTick = time.Hour

func (a *App) untilTick() time.Duration {
	if a.tick.Next.IsZero() {
		return idleTick
	}
	return max(a.tick.Next.Sub(a.currentTime()), 0)
}

func (a *App) follow() Cmd {
	lapsed := a.tick.Lapsed
	a.tick.Lapsed = false
	cmds := []Cmd{a.askQuota(lapsed, lapsed, false), a.readBranch(false)}
	if lapsed && a.usagePage != nil {
		cmds = append(cmds, a.loadUsage(true))
	}
	return Batch(cmds...)
}

func (a *App) step(msg Msg) Cmd { return Batch(a.update(msg), a.follow()) }

const branchEvery = 15 * time.Second

type branchMsg struct{ cwd, branch string }

func (a *App) readBranch(now bool) Cmd {
	at := a.currentTime()
	if a.branchReading || !now && at.Sub(a.branchAt) < branchEvery {
		return nil
	}
	a.branchReading, a.branchAt = true, at
	ctx, cwd, read := a.parent, a.opts.Cwd, a.opts.Branch
	return func() Msg { return branchMsg{cwd: cwd, branch: read(ctx, cwd)} }
}
