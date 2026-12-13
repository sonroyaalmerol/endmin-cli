package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/session"
)

const (
	exitArmTimeout = 2 * time.Second
	closeTimeout   = 5 * time.Second
)

var effortLevels = []string{"low", "medium", "high"}

type Options struct {
	Backend  Backend
	Cwd      string
	AddDirs  []string
	Model    string
	Effort   string
	Driver   string
	Prompt   string
	Version  string
	Files    func(ctx context.Context, cwd string) ([]string, error)
	Branch   func(cwd string) string
	Home     string
	Sessions *session.Store
	Continue bool
	Resume   bool
	AgentDir string
	Config   Config
	Cycle    []string
}

type pendingKind int

const (
	pendingSteer pendingKind = iota
	pendingFollow
)

type pendingInput struct {
	text string
	kind pendingKind
}

type selectorKind int

const (
	selNone selectorKind = iota
	selModel
	selEffort
	selPermission
	selUI
	selResume
	selDialog
)

type Model struct {
	*app
}

type app struct {
	opts   Options
	st     styles
	width  int
	height int
	layout frameLayout

	tr   *transcript
	ed   editor
	comp *completer
	sel  *selector

	selKind       selectorKind
	selPrompt     permissionPromptData
	selUI         uiRequestData
	perms         []permissionPromptData
	uiQueue       []uiRequestData
	uiReq         *uiRequestData
	uiDraft       string
	filesFn       func(ctx context.Context, cwd string) ([]string, error)
	branchFn      func(cwd string) string
	listenHook    func(sub *core.Subscription) tea.Cmd
	run           Runner
	sub           *core.Subscription
	parent        context.Context
	ctx           context.Context
	cancel        context.CancelFunc
	gen           int
	listening     bool
	ticking       bool
	turns         int
	startPend     bool
	activeRun     bool
	workStart     time.Time
	now           func() time.Time
	pending       []pendingInput
	models        []core.Model
	rows          []modelRow
	modelsGen     int
	modelsLoading bool
	modelsErr     error
	files         []string
	branch        string
	stage         string
	usage         *usageData
	model         string
	primary       string
	sessionModels map[string]string
	activeSession string
	driver        string
	effort        string
	expandTools   bool
	hideThink     bool
	committed     []string
	exitArmed     bool
	quitting      bool
	statuses      map[string]string
	widgets       map[string][]string

	journal       *session.Journal
	lastCP        []byte
	journalErr    bool
	blockCount    int
	cycle         []string
	inTurn        bool
	pickPrompt    string
	dlg           *dialog
	pendingName   string
	sessionName   string
	lastAssistant string
}

func New(ctx context.Context, opts Options) Model {
	a := &app{
		opts:          opts,
		st:            newStyles(),
		width:         80,
		height:        24,
		model:         opts.Model,
		primary:       opts.Model,
		effort:        opts.Effort,
		cycle:         append([]string(nil), opts.Cycle...),
		statuses:      map[string]string{},
		widgets:       map[string][]string{},
		sessionModels: map[string]string{},
	}
	a.parent = ctx
	a.ctx, a.cancel = context.WithCancel(ctx)
	a.now = time.Now
	if a.opts.Cwd == "" {
		if cwd, err := os.Getwd(); err == nil {
			a.opts.Cwd = cwd
		}
	}
	if a.opts.Home == "" {
		if home, err := os.UserHomeDir(); err == nil {
			a.opts.Home = home
		}
	}
	a.filesFn = opts.Files
	if a.filesFn == nil {
		a.filesFn = defaultFiles
	}
	a.branchFn = opts.Branch
	if a.branchFn == nil {
		a.branchFn = defaultBranch
	}
	a.branch = a.branchFn(a.opts.Cwd)
	a.driver = a.opts.Driver
	if a.driver == "" {
		a.driver = a.settingValue("driver")
	}
	a.tr = newTranscript(a.st)
	a.tr.setSize(a.width)
	a.tr.setOptions(renderOpts{})
	a.tr.setModelContext(a.model, a.primary, a.driver)
	a.ed = newEditor(a.width, a.st)
	a.comp = newCompleter(commandList())
	a.listenHook = func(sub *core.Subscription) tea.Cmd {
		return listen(sub, a.ctx.Done())
	}
	return Model{app: a}
}

func Run(ctx context.Context, opts Options, in io.Reader, out io.Writer) error {
	model := New(ctx, opts)
	programOpts := []tea.ProgramOption{tea.WithInput(in), tea.WithOutput(out), tea.WithContext(ctx)}
	program := tea.NewProgram(model, programOpts...)
	final, err := program.Run()
	if done, ok := final.(Model); ok {
		done.shutdown()
	}
	if err != nil && (errors.Is(err, tea.ErrProgramKilled) || errors.Is(err, tea.ErrInterrupted)) {
		return nil
	}
	return err
}

func (m Model) Init() tea.Cmd {
	cmds := []tea.Cmd{m.app.ed.focus(), m.app.loadModels(), m.app.loadFiles()}
	if resume := m.app.initialResume(); resume != nil {
		cmds = append(cmds, resume)
	}
	if prompt := strings.TrimSpace(m.opts.Prompt); prompt != "" {
		m.app.opts.Prompt = ""
		if m.app.selKind == selResume {
			m.app.pickPrompt = prompt
		} else {
			cmds = append(cmds, m.app.submit(prompt, false))
		}
	}
	return tea.Batch(cmds...)
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		first := m.app.layout.height == 0
		m.app.resize(msg.Width)
		m.app.height = msg.Height
		m.app.layout.resize(msg.Height)
		if first {
			if msg.Height > 0 {
				return m, m.app.printed(m.app.header())
			}
			return m, nil
		}
		return m, nil
	case tea.KeyPressMsg:
		return m, m.app.handleKey(msg)
	case eventMsg:
		return m, m.app.events([]core.Event{msg.ev})
	case eventsMsg:
		return m, m.app.events(msg.evs)
	case runStartedMsg:
		if msg.gen != m.app.gen {
			return m, m.app.staleRunCmd(msg.run)
		}
		m.app.startPend = false
		m.app.turns = 0
		m.app.run = msg.run
		m.app.sub = msg.sub
		m.app.listening = false
		m.app.syncWork()
		m.app.saveCheckpoint()
		m.app.showJournalErr()
		return m, tea.Batch(m.app.rearm(), m.app.flushPending())
	case runClosedMsg:
		if m.app.sub == msg.sub {
			m.app.listening = false
			m.app.sub = nil
			m.app.run = nil
			m.app.turns = 0
			m.app.startPend = false
			m.app.activeRun = false
			m.app.syncWork()
		}
		return m, nil
	case runErrMsg:
		if msg.gen != m.app.gen {
			return m, nil
		}
		m.app.startPend = false
		m.app.turns = 0
		m.app.activeRun = false
		m.app.syncWork()
		m.app.notice("error", msg.err.Error())
		return m, m.app.commitCmd()
	case modelsMsg:
		if msg.gen != m.app.modelsGen {
			return m, nil
		}
		m.app.modelsLoading = false
		m.app.rows = msg.rows
		m.app.models = rowsToModels(msg.rows)
		m.app.modelsErr = nil
		if len(m.app.models) == 0 {
			m.app.modelsErr = msg.err
		}
		m.app.refreshOpenModelLists()
		return m, nil
	case filesMsg:
		if msg.err != nil {
			return m, nil
		}
		m.app.files = msg.files
		m.app.comp.setFiles(msg.files)
		return m, nil
	case actionErrMsg:
		m.app.notice("error", msg.op+": "+msg.err.Error())
		return m, m.app.commitCmd()
	case externalEditMsg:
		if msg.err != nil {
			m.app.notice("error", "editor: "+msg.err.Error())
			return m, m.app.commitCmd()
		}
		m.app.ed.setValue(msg.text)
		m.app.refreshCompletion()
		return m, nil
	case exitArmExpiredMsg:
		m.app.exitArmed = false
		return m, nil
	case renderTickMsg:
		m.app.ticking = false
		m.app.tr.tick()
		cmds := make([]tea.Cmd, 0, 2)
		if cmd := m.app.commitCmd(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		if cmd := m.app.armTick(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		return m, tea.Batch(cmds...)
	case configResultMsg:
		if msg.text != "" {
			m.app.notice(msg.level, msg.text)
		}
		var next tea.Cmd
		if msg.next != nil {
			next = msg.next()
		}
		return m, tea.Batch(m.app.commitCmd(), next)
	default:
		return m, m.app.forward(msg)
	}
}

func (m Model) View() tea.View {
	view := tea.NewView(m.app.view())
	view.KeyboardEnhancements = tea.KeyboardEnhancements{ReportEventTypes: true}
	return view
}

func (a *app) resize(width int) {
	if width <= 0 {
		return
	}
	a.width = width
	a.layout.width = width
	a.tr.setSize(width)
	a.ed.setSize(width)
}

func (a *app) working() bool {
	return a.startPend || a.turns > 0 || a.activeRun
}

func (a *app) currentTime() time.Time {
	if a.now == nil {
		return time.Now()
	}
	return a.now()
}

func (a *app) syncWork() {
	if !a.working() {
		a.workStart = time.Time{}
		return
	}
	if a.workStart.IsZero() {
		a.workStart = a.currentTime()
	}
}

func (a *app) notice(level, text string) {
	a.tr.pushNotice(level, text)
}

func (a *app) commitCmd() tea.Cmd {
	text, blocks, ok := a.tr.commit()
	if !ok {
		return nil
	}
	if last := lastAssistantText(blocks); last != "" {
		a.lastAssistant = last
	}
	a.persistBlocks(blocks)
	if text == "" {
		return nil
	}
	a.committed = append(a.committed, text)
	return a.printed(text)
}

func (a *app) events(evs []core.Event) tea.Cmd {
	a.listening = false
	checkpoint := false
	for _, ev := range evs {
		a.handleEvent(ev)
		if checkpointEvent(ev.Type) {
			checkpoint = true
		}
	}
	cmds := make([]tea.Cmd, 0, 3)
	if cmd := a.commitCmd(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	if checkpoint {
		a.saveCheckpoint()
	}
	a.showJournalErr()
	if listen := a.rearm(); listen != nil {
		cmds = append(cmds, listen)
	}
	if tick := a.armTick(); tick != nil {
		cmds = append(cmds, tick)
	}
	return tea.Batch(cmds...)
}

func (a *app) live() bool {
	return a.tr.backlog() || a.working()
}

func (a *app) armTick() tea.Cmd {
	if a.ticking || !a.live() {
		return nil
	}
	a.ticking = true
	return tickCmd()
}

func (a *app) forward(msg tea.Msg) tea.Cmd {
	var cmd tea.Cmd
	a.ed.ta, cmd = a.ed.ta.Update(msg)
	return cmd
}

func (a *app) refreshCompletion() {
	value := a.ed.value()
	if value != a.comp.lastValue {
		a.comp.suppressed = false
	}
	a.comp.lastValue = value
	a.comp.close()
	if a.comp.suppressed {
		return
	}
	a.comp.update(value, a.ed.cursorOffset())
	if item, ok := a.comp.selected(); ok && len(a.comp.items) == 1 && value == item.name {
		a.comp.close()
	}
}

func (a *app) loadFiles() tea.Cmd {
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

func (a *app) rearm() tea.Cmd {
	if a.sub == nil || a.listening || a.listenHook == nil {
		return nil
	}
	cmd := a.listenHook(a.sub)
	a.listening = cmd != nil
	return cmd
}

func (a *app) handleEvent(ev core.Event) {
	data := decode(ev)
	a.tr.setModelContext(a.modelFor(ev.SessionID), a.primary, a.driver)
	if a.tr.apply(ev) {
		a.exitArmed = false
	}
	switch ev.Type {
	case eventMessageChunk, eventThoughtChunk, eventToolCall, eventToolCallUpdate, eventPlan:
		if a.run != nil {
			a.activeRun = true
		}
	}
	switch ev.Type {
	case eventTurnStart:
		if value, ok := data.(turnStartData); ok && value.Model != "" {
			a.applyActiveModel(ev.SessionID, value.Model)
		}
		a.startPend = false
		a.turns++
		if a.turns == 1 {
			a.beginTurn()
		}
		a.movePending()
	case eventTurnEnd:
		if a.turns > 0 {
			a.turns--
		}
		a.startPend = false
		if a.turns == 0 {
			a.activeRun = false
			a.endTurn()
		}
	case eventError:
		a.activeRun = false
	case eventModelUpdate:
		if value, ok := data.(modelUpdateData); ok && value.Model != "" {
			a.applyActiveModel(ev.SessionID, value.Model)
		}
	case eventEffortUpdate:
		if value, ok := data.(effortUpdateData); ok && value.Effort != "" {
			a.effort = value.Effort
		}
	case eventUsage:
		if value, ok := data.(usageData); ok {
			usage := value
			a.usage = &usage
		}
	case eventStageUpdate:
		if value, ok := data.(stageUpdateData); ok && value.Name != "" {
			a.stage = value.Name
		}
	case eventSessionStart:
		if value, ok := data.(sessionStartData); ok && value.Name != "" {
			a.stage = value.Name
		}
	case eventPermissionRequest:
		if value, ok := data.(permissionPromptData); ok {
			a.queuePermission(value)
		}
	case eventPermissionResolved:
		if value, ok := data.(permissionResolvedData); ok {
			a.resolvePermission(value.RequestID)
		}
	case eventUIRequest:
		if value, ok := data.(uiRequestData); ok {
			a.queueUI(value)
		}
		a.activeRun = false
	case eventUIStatus:
		if value, ok := data.(statusData); ok {
			if value.Key == "" {
				return
			}
			if value.Text == "" {
				delete(a.statuses, value.Key)
				return
			}
			a.statuses[value.Key] = value.Text
		}
	case eventUIWidget:
		if value, ok := data.(widgetData); ok {
			if value.Key == "" {
				return
			}
			if len(value.Lines) == 0 {
				delete(a.widgets, value.Key)
				return
			}
			a.widgets[value.Key] = append([]string(nil), value.Lines...)
		}
	}
	a.syncWork()
}

func (a *app) modelFor(sessionID string) string {
	if sessionID != "" {
		if model := a.sessionModels[sessionID]; model != "" {
			return model
		}
	}
	return a.model
}

func (a *app) applyActiveModel(sessionID, model string) {
	a.model = model
	if sessionID != "" {
		a.sessionModels[sessionID] = model
		a.activeSession = sessionID
	}
	if a.primary == "" && !a.working() {
		a.primary = model
	}
	a.tr.setModelContext(a.modelFor(sessionID), a.primary, a.driver)
}

func (a *app) setPrimary(model string) {
	a.model = model
	a.primary = model
	if a.activeSession != "" {
		a.sessionModels[a.activeSession] = model
	}
	a.tr.setModelContext(model, a.primary, a.driver)
}

func (a *app) movePending() {
	for _, item := range a.pending {
		a.tr.pushUser(item.text)
	}
	a.pending = nil
}

func (a *app) submit(text string, followUp bool) tea.Cmd {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	a.comp.close()
	a.ed.pushHistory(text)
	a.ed.reset()
	a.exitArmed = false
	if name, arg, ok := localCommand(text); ok {
		return a.local(name, arg)
	}
	if _, ok := workflowCommand(text); ok && a.run == nil {
		a.notice("warning", "start a task first")
		return a.commitCmd()
	}
	if a.journal == nil && a.run == nil {
		a.openJournal(text)
	}
	a.tr.pushUser(text)
	cmds := []tea.Cmd{a.commitCmd()}
	if a.run == nil {
		if a.startPend {
			a.pending = append(a.pending, pendingInput{text: text, kind: pendingFollow})
			return tea.Batch(cmds...)
		}
		a.startPend = true
		return tea.Batch(append(cmds, a.startRun(text))...)
	}
	if a.working() {
		kind := pendingSteer
		next := a.steerCmd(text)
		if followUp {
			kind = pendingFollow
			next = a.followUpCmd(text)
		}
		a.pending = append(a.pending, pendingInput{text: text, kind: kind})
		return tea.Batch(append(cmds, next)...)
	}
	return tea.Batch(append(cmds, a.followUpCmd(text))...)
}

func (a *app) startRun(text string) tea.Cmd {
	return a.startTask(core.Task{
		Text:    text,
		Cwd:     a.opts.Cwd,
		AddDirs: append([]string(nil), a.opts.AddDirs...),
		Model:   a.model,
		Effort:  a.effort,
	})
}

func (a *app) startTask(task core.Task) tea.Cmd {
	backend := a.opts.Backend
	if backend == nil {
		a.startPend = false
		a.notice("error", "no backend configured")
		return a.commitCmd()
	}
	a.startPend = true
	a.activeRun = true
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
	if tick := a.armTick(); tick != nil {
		cmds = append(cmds, tick)
	}
	cmds = append(cmds, start)
	return tea.Batch(cmds...)
}

func (a *app) flushPending() tea.Cmd {
	cmds := make([]tea.Cmd, 0, len(a.pending))
	for _, item := range a.pending {
		if item.kind != pendingFollow {
			continue
		}
		if cmd := a.followUpCmd(item.text); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	return tea.Batch(cmds...)
}

func (a *app) steerCmd(text string) tea.Cmd {
	run := a.run
	if run == nil {
		return nil
	}
	ctx := a.ctx
	return func() tea.Msg {
		if err := run.Steer(ctx, text); err != nil {
			return actionErrMsg{op: "steer", err: err}
		}
		return nil
	}
}

func (a *app) followUpCmd(text string) tea.Cmd {
	run := a.run
	if run == nil {
		return nil
	}
	ctx := a.ctx
	return func() tea.Msg {
		if err := run.FollowUp(ctx, text); err != nil {
			return actionErrMsg{op: "follow-up", err: err}
		}
		return nil
	}
}

func (a *app) abort() tea.Cmd {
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

func (a *app) closeRunCmd() tea.Cmd {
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

func (a *app) staleRunCmd(run Runner) tea.Cmd {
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

func (a *app) quit() tea.Cmd {
	a.quitting = true
	return tea.Batch(a.closeRunCmd(), tea.Quit)
}

func (a *app) shutdown() {
	a.flushTranscript()
	a.closeJournal(true)
	run := a.run
	if run == nil {
		a.closeDone()
		return
	}
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(a.ctx), closeTimeout)
	defer cancel()
	a.closeDone()
	if err := run.Close(closeCtx); err != nil {
		return
	}
}

func (a *app) closeDone() {
	if a.cancel == nil {
		return
	}
	a.cancel()
}

func (a *app) local(name, arg string) tea.Cmd {
	switch name {
	case "/model":
		a.openModelSelector()
	case "/thinking", "/effort":
		a.openEffortSelector()
	case "/scoped-models":
		return a.scopedModelsCommand()
	case "/stage-models":
		return a.stageModelsCommand(arg)
	case "/new":
		return a.newSession()
	case "/resume":
		a.openResumeSelector(false)
		return a.commitCmd()
	case "/session":
		a.notice("info", a.sessionInfo())
		return a.commitCmd()
	case "/settings":
		return a.settingsCommand()
	case "/driver":
		return a.driverCommand(arg)
	case "/providers":
		return a.providersCommand()
	case "/login":
		return a.loginCommand(arg)
	case "/logout":
		return a.logoutCommand(arg)
	case "/reload":
		return a.reloadCommand()
	case "/name":
		return a.nameCommand(arg)
	case "/export":
		return a.exportCommand(arg)
	case "/copy":
		return a.copyCommand()
	case "/hotkeys":
		return a.hotkeysCommand()
	case "/quit", "/exit":
		return a.quit()
	}
	return nil
}

func (a *app) newSession() tea.Cmd {
	closeCmd := a.closeRunCmd()
	flushed := a.flushTranscript()
	a.closeJournal(true)
	a.resetSession()
	a.notice("info", "new session")
	cmds := make([]tea.Cmd, 0, 3)
	if closeCmd != nil {
		cmds = append(cmds, closeCmd)
	}
	if flushed != "" {
		cmds = append(cmds, a.printed(flushed))
	}
	cmds = append(cmds, a.commitCmd())
	return tea.Batch(cmds...)
}

func (a *app) handleKey(msg tea.KeyPressMsg) tea.Cmd {
	key := msg.String()
	if a.exitArmed && key != "ctrl+c" {
		a.exitArmed = false
	}
	if a.uiReq != nil {
		switch key {
		case "enter":
			return a.respondUI(*a.uiReq, a.ed.value(), true)
		case "esc":
			return a.respondUI(*a.uiReq, "", false)
		}
		cmd := a.ed.update(msg)
		a.refreshCompletion()
		return cmd
	}
	if a.dlg != nil && a.dlg.ask != nil {
		ask := a.dlg.ask
		switch key {
		case "enter":
			return a.submitAsk(ask)
		case "esc":
			return a.cancelAsk()
		}
		cmd := a.ed.update(msg)
		a.comp.close()
		return cmd
	}
	if a.sel != nil {
		if key == "ctrl+s" && (a.selKind == selModel || a.selKind == selEffort) {
			return a.saveSelectorDefault()
		}
		if a.selKind == selDialog && a.dlg != nil && a.dlg.keys != nil {
			if cmd, handled := a.dlg.keys(key); handled {
				return cmd
			}
		}
		if key == "ctrl+c" {
			if a.selKind == selPermission {
				if _, ok := rejectOption(a.selPrompt); !ok {
					return a.ctrlC()
				}
			}
			return a.cancelSelector()
		}
		if key == "tab" && a.selKind == selResume {
			a.toggleResumeScope()
			return nil
		}
		item, closed, handled := a.sel.update(msg)
		if handled {
			if closed {
				return a.cancelSelector()
			}
			if item != nil {
				return a.chooseSelector(*item)
			}
			return nil
		}
		return nil
	}
	if a.comp.active() {
		kind := a.comp.kind
		start := a.comp.start
		if key == "esc" {
			a.comp.suppress(a.ed.value())
			return nil
		}
		if key == "enter" && kind == completionSlash && start == 0 {
			if name, ok := exactCommand(a.ed.value()); ok {
				a.comp.suppress(a.ed.value())
				return a.submit(name, false)
			}
		}
		acceptedName := ""
		if item, ok := a.comp.selected(); ok {
			acceptedName = item.name
		}
		accepted, closed := a.comp.handle(msg)
		if accepted {
			value, position, ok := a.comp.accept(a.ed.value())
			if ok {
				a.ed.setValueAt(value, position)
			}
			if kind == completionSlash && key == "enter" && start == 0 && acceptedName != "" && !commandNeedsArg(acceptedName) {
				return a.submit(value, false)
			}
			a.refreshCompletion()
			return nil
		}
		if closed {
			return nil
		}
		switch key {
		case "up", "down", "ctrl+p", "ctrl+n", "pgup", "pgdown":
			return nil
		}
	}
	switch key {
	case "enter":
		if a.ed.empty() {
			return nil
		}
		return a.submit(a.ed.value(), false)
	case "alt+enter":
		if a.ed.empty() {
			return nil
		}
		return a.submit(a.ed.value(), true)
	case "esc":
		return a.escape()
	case "ctrl+c":
		return a.ctrlC()
	case "ctrl+d":
		if !a.ed.empty() {
			break
		}
		return a.quit()
	case "ctrl+z":
		return func() tea.Msg { return tea.Suspend() }
	case "ctrl+l":
		a.openModelSelector()
		return nil
	case "ctrl+p":
		return a.cycleModel(1)
	case "ctrl+shift+p", "alt+p":
		return a.cycleModel(-1)
	case "shift+tab":
		return a.cycleEffort()
	case "tab":
		return nil
	case "ctrl+o":
		a.expandTools = !a.expandTools
		a.tr.setOptions(renderOpts{expandTools: a.expandTools, hideThinking: a.hideThink})
		return nil
	case "ctrl+t":
		a.hideThink = !a.hideThink
		a.tr.setOptions(renderOpts{expandTools: a.expandTools, hideThinking: a.hideThink})
		return nil
	case "ctrl+g":
		return a.ed.externalEditor()
	case "up":
		if a.ed.atFirstLine() && a.ed.prevHistory() {
			return nil
		}
	case "down":
		if a.ed.atLastLine() && a.ed.nextHistory() {
			return nil
		}
	}
	cmd := a.ed.update(msg)
	a.refreshCompletion()
	return cmd
}

func (a *app) escape() tea.Cmd {
	if !a.working() {
		return nil
	}
	return a.abort()
}

func (a *app) ctrlC() tea.Cmd {
	if !a.ed.empty() {
		a.ed.reset()
		a.comp.close()
		return nil
	}
	if a.exitArmed {
		return a.quit()
	}
	a.exitArmed = true
	a.notice("info", "press ctrl+c again to exit")
	return tea.Batch(a.commitCmd(), tea.Tick(exitArmTimeout, func(time.Time) tea.Msg {
		return exitArmExpiredMsg{}
	}))
}

func (a *app) applyModel(id string) tea.Cmd {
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

func (a *app) cycleModel(delta int) tea.Cmd {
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

func (a *app) cycleModels() []string {
	if len(a.models) == 0 {
		return nil
	}
	all := make([]string, 0, len(a.models))
	known := make(map[string]bool, len(a.models))
	for _, model := range a.models {
		all = append(all, model.ID)
		known[model.ID] = true
	}
	if len(a.cycle) > 0 {
		seen := make(map[string]bool, len(a.cycle))
		cycled := make([]string, 0, len(a.cycle))
		for _, id := range a.cycle {
			if known[id] && !seen[id] {
				cycled = append(cycled, id)
				seen[id] = true
			}
		}
		if len(cycled) > 0 {
			return cycled
		}
	}
	return all
}

func (a *app) saveSelectorDefault() tea.Cmd {
	item, ok := a.sel.selected()
	if !ok {
		return nil
	}
	kind := a.selKind
	a.closeSelector()
	key := "default.model"
	var apply tea.Cmd
	if kind == selEffort {
		key = "default.effort"
		apply = a.applyEffort(item.id)
	} else {
		apply = a.applyModel(item.id)
	}
	svc := a.opts.Config
	if svc == nil {
		return tea.Batch(apply, a.configUnavailable())
	}
	if _, err := svc.Set(key, item.id); err != nil {
		a.notice("error", "settings: "+err.Error())
		return tea.Batch(apply, a.commitCmd())
	}
	a.notice("success", "saved as default")
	return tea.Batch(apply, a.commitCmd())
}

func (a *app) openModelSelector() {
	sel := newSelector(modelSelectorTitle, a.modelSelectorItems(), true)
	sel.hint = modelSelectorHint
	sel.empty = a.modelSelectorEmpty()
	sel.setCursorID(a.model)
	a.sel = sel
	a.selKind = selModel
}

func (a *app) effortChoices() []string {
	choices := append([]string(nil), effortLevels...)
	if a.effort == "" {
		return choices
	}
	for _, level := range choices {
		if level == a.effort {
			return choices
		}
	}
	return append(choices, a.effort)
}

func (a *app) openEffortSelector() {
	items := selectorItemsFromStrings(a.effortChoices())
	sel := newSelector("Thinking", items, false)
	for i, item := range sel.visible {
		if item.id == a.effort {
			sel.cursor = i
			break
		}
	}
	a.sel = sel
	a.selKind = selEffort
}

func (a *app) applyEffort(level string) tea.Cmd {
	a.effort = level
	a.saveCheckpoint()
	a.showJournalErr()
	run := a.run
	if run == nil {
		return nil
	}
	ctx := a.ctx
	return func() tea.Msg {
		if err := run.SetEffort(ctx, level); err != nil {
			return actionErrMsg{op: "effort", err: err}
		}
		return nil
	}
}

func (a *app) cycleEffort() tea.Cmd {
	choices := a.effortChoices()
	index := -1
	for i, level := range choices {
		if level == a.effort {
			index = i
			break
		}
	}
	next := choices[(index+1)%len(choices)]
	return a.applyEffort(next)
}

func (a *app) chooseSelector(item selectorItem) tea.Cmd {
	switch a.selKind {
	case selModel:
		a.closeSelector()
		return a.applyModel(item.id)
	case selEffort:
		a.closeSelector()
		return a.applyEffort(item.id)
	case selPermission:
		prompt := a.selPrompt
		a.nextPermission()
		return a.respondPermission(prompt.RequestID, item.id)
	case selUI:
		request := a.selUI
		a.clearUI()
		return a.respondUI(request, item.id, true)
	case selDialog:
		dlg := a.dlg
		if dlg == nil || dlg.onPick == nil {
			a.cancelDialog()
			return nil
		}
		onPick := dlg.onPick
		if dlg.keep {
			return onPick(item)
		}
		a.dlg = nil
		a.closeSelector()
		return onPick(item)
	case selResume:
		a.closeSelector()
		if strings.HasSuffix(item.label, inUseSuffix) && item.id != a.journalPath() {
			a.notice("error", "session is open in another endmin-cli")
			return a.commitCmd()
		}
		cmd := a.resumeFrom(item.id)
		if prompt := a.takePickPrompt(); prompt != "" {
			return tea.Batch(cmd, a.submit(prompt, false))
		}
		return cmd
	}
	return nil
}

func (a *app) cancelSelector() tea.Cmd {
	switch a.selKind {
	case selPermission:
		prompt := a.selPrompt
		if option, ok := rejectOption(prompt); ok {
			a.nextPermission()
			return a.respondPermission(prompt.RequestID, option.OptionID)
		}
	case selUI:
		request := a.selUI
		a.clearUI()
		return a.respondUI(request, "", false)
	case selDialog:
		a.cancelDialog()
	default:
		kind := a.selKind
		a.closeSelector()
		if kind == selResume {
			if prompt := a.takePickPrompt(); prompt != "" {
				return a.submit(prompt, false)
			}
		}
	}
	return nil
}

func (a *app) closeSelector() {
	a.sel = nil
	a.selKind = selNone
	if len(a.perms) > 0 {
		a.showPermission()
		return
	}
	a.showUI()
}

func (a *app) queuePermission(prompt permissionPromptData) {
	a.perms = append(a.perms, prompt)
	if a.sel == nil {
		a.showPermission()
	}
}

func (a *app) showPermission() {
	if len(a.perms) == 0 {
		a.sel = nil
		a.selKind = selNone
		return
	}
	prompt := a.perms[0]
	items := make([]selectorItem, 0, len(prompt.Options))
	for _, option := range prompt.Options {
		items = append(items, selectorItem{id: option.OptionID, label: option.Name, detail: option.Kind})
	}
	a.sel = newSelector(toolTitle(prompt.ToolCall), items, false)
	a.selKind = selPermission
	a.selPrompt = prompt
}

func (a *app) nextPermission() {
	if len(a.perms) > 0 {
		a.perms = a.perms[1:]
	}
	a.sel = nil
	a.selKind = selNone
	if len(a.perms) > 0 {
		a.showPermission()
		return
	}
	a.showUI()
}

func (a *app) resolvePermission(requestID string) {
	kept := a.perms[:0]
	for _, prompt := range a.perms {
		if prompt.RequestID != requestID {
			kept = append(kept, prompt)
		}
	}
	a.perms = kept
	if a.selKind == selPermission && a.selPrompt.RequestID == requestID {
		a.sel = nil
		a.selKind = selNone
		if len(a.perms) > 0 {
			a.showPermission()
		} else {
			a.showUI()
		}
	}
}

func (a *app) respondPermission(requestID, optionID string) tea.Cmd {
	run := a.run
	if run == nil {
		return nil
	}
	return func() tea.Msg {
		if err := run.RespondPermission(requestID, optionID); err != nil {
			return actionErrMsg{op: "permission", err: err}
		}
		return nil
	}
}

func rejectOption(prompt permissionPromptData) (permissionOptionData, bool) {
	for _, option := range prompt.Options {
		if option.Kind == "reject_once" {
			return option, true
		}
	}
	for _, option := range prompt.Options {
		if option.Kind == "reject_always" {
			return option, true
		}
	}
	return permissionOptionData{}, false
}

func (a *app) queueUI(request uiRequestData) {
	if a.sel != nil || a.uiReq != nil {
		a.uiQueue = append(a.uiQueue, request)
		return
	}
	a.showUIRequest(request)
}

func (a *app) showUI() {
	if len(a.uiQueue) == 0 || a.sel != nil || a.uiReq != nil {
		return
	}
	request := a.uiQueue[0]
	a.uiQueue = a.uiQueue[1:]
	a.showUIRequest(request)
}

func (a *app) showUIRequest(request uiRequestData) {
	switch request.Kind {
	case "editor":
		a.uiReq = &request
		a.uiDraft = a.ed.value()
		a.ed.setValue(request.Content)
		a.refreshCompletion()
	case "select":
		a.sel = newSelector(request.Title, selectorItemsFromStrings(request.Options), false)
		a.selKind = selUI
		a.selUI = request
	default:
		a.sel = newSelector(request.Title, selectorItemsFromStrings(request.Options), false)
		a.selKind = selUI
		a.selUI = request
	}
}

func (a *app) clearUI() {
	if a.uiReq != nil {
		a.ed.setValue(a.uiDraft)
		a.uiDraft = ""
		a.uiReq = nil
		a.refreshCompletion()
	}
	a.sel = nil
	a.selKind = selNone
}

func (a *app) respondUI(request uiRequestData, value string, ok bool) tea.Cmd {
	run := a.run
	a.clearUI()
	a.showUI()
	if run == nil {
		return nil
	}
	return func() tea.Msg {
		if err := run.RespondUI(request.RequestID, value, ok); err != nil {
			return actionErrMsg{op: "ui", err: err}
		}
		return nil
	}
}

func (a *app) view() string {
	content := a.content()
	a.layout.fit(visualRows(content, a.width))
	return a.layout.pad(content)
}

func (a *app) content() string {
	parts := make([]string, 0, 10)
	if widget := a.widgetView(); widget != "" {
		parts = append(parts, widget)
	}
	if queued := a.queuedView(); queued != "" {
		parts = append(parts, queued)
	}
	if a.sel != nil {
		parts = append(parts, a.sel.view(a.width, a.st))
	} else {
		if a.dlg != nil && a.dlg.ask != nil {
			parts = append(parts, a.askView(a.dlg.ask))
		}
		if a.uiReq != nil && a.uiReq.Title != "" {
			parts = append(parts, a.st.accent.Render(a.uiReq.Title))
		}
		if list := a.comp.view(a.width, a.st); list != "" {
			parts = append(parts, list)
		}
		parts = append(parts, a.rule())
		parts = append(parts, a.ed.view(a.st, a.effort))
		parts = append(parts, a.plainRule())
	}
	parts = append(parts, a.footerState().render(a.width, a.st))
	if live := a.liveView(a.height - rowsOf(parts, a.width)); live != "" {
		parts = append([]string{live}, parts...)
	}
	return strings.Join(parts, "\n")
}

func (a *app) liveView(budget int) string {
	live := a.tr.render()
	if live == "" {
		return ""
	}
	lines := wrapRows(live, a.width)
	if budget < 3 {
		budget = 3
	}
	if len(lines) > budget {
		lines = lines[len(lines)-budget:]
	}
	return strings.Join(lines, "\n")
}

func wrapRows(text string, width int) []string {
	if width < 1 {
		width = 1
	}
	lines := make([]string, 0, 16)
	for _, line := range strings.Split(text, "\n") {
		if line == "" {
			lines = append(lines, "")
			continue
		}
		lines = append(lines, strings.Split(ansi.Wrap(line, width, ""), "\n")...)
	}
	return lines
}

func rowsOf(parts []string, width int) int {
	rows := 0
	for _, part := range parts {
		if part == "" {
			continue
		}
		rows += visualRows(part, width)
	}
	return rows
}

func (a *app) plainRule() string {
	return a.st.dim.Render(strings.Repeat("─", max(a.width, 1)))
}

func (a *app) rule() string {
	if !a.working() {
		return a.plainRule()
	}
	now := a.currentTime()
	frame := spinnerFrame(now)
	elapsed := int(now.Sub(a.workStart) / time.Second)
	if elapsed < 0 {
		elapsed = 0
	}
	label := fmt.Sprintf("Working… %ds", elapsed)
	if a.run != nil {
		label += " · esc to interrupt"
	}
	head := "── " + frame + " " + label + " "
	pad := max(a.width-ansi.StringWidth(head), 0)
	return a.st.dim.Render("── ") + a.st.accent.Render(frame) + a.st.dim.Render(" "+label+" ") + a.st.dim.Render(strings.Repeat("─", pad))
}

func (a *app) askView(ask *askState) string {
	lines := []string{a.st.accent.Bold(true).Render(ask.prompt)}
	if ask.doc != "" {
		lines = append(lines, a.st.dim.Width(a.width).Render(ask.doc))
	}
	if ask.hint != "" {
		lines = append(lines, a.st.dim.Render(ask.hint))
	}
	if ask.err != "" {
		lines = append(lines, a.st.errorStyle.Render(ask.err))
	}
	return strings.Join(lines, "\n")
}

func (a *app) queuedView() string {
	if len(a.pending) == 0 {
		return ""
	}
	lines := make([]string, 0, len(a.pending))
	for _, item := range a.pending {
		label := "queued"
		if item.kind == pendingFollow {
			label = "queued follow-up"
		}
		lines = append(lines, a.st.dim.Render("↳ "+label+": "+item.text))
	}
	return strings.Join(lines, "\n")
}

func (a *app) widgetView() string {
	if len(a.widgets) == 0 {
		return ""
	}
	keys := make([]string, 0, len(a.widgets))
	for key := range a.widgets {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	for _, key := range keys {
		for _, line := range a.widgets[key] {
			lines = append(lines, a.st.dim.Render(line))
		}
	}
	return strings.Join(lines, "\n")
}

func (a *app) footerState() footerState {
	usage := a.usage
	return footerState{
		cwd:      a.opts.Cwd,
		home:     a.opts.Home,
		branch:   a.branch,
		stage:    a.stage,
		model:    a.model,
		primary:  a.primary,
		effort:   a.effort,
		driver:   a.driver,
		usage:    usage,
		statuses: a.statuses,
	}
}

func (a *app) driverName() string {
	if a.opts.Driver != "" {
		return a.opts.Driver
	}
	return a.settingValue("driver")
}

func detachedContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), timeout)
}
