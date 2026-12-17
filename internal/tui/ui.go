package tui

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/core"
)

const (
	exitArmTimeout = 2 * time.Second
	closeTimeout   = 5 * time.Second
)

var effortLevels = []string{"low", "medium", "high"}

type Options struct {
	Backend Backend
	Cwd     string
	AddDirs []string
	Model   string
	Pin     string
	Effort  string
	Prompt  string
	Version string
	Files   func(ctx context.Context, cwd string) ([]string, error)
	Branch  func(ctx context.Context, cwd string) string
	// IsDir says whether a folder exists where the runs are.
	IsDir func(path string) bool
	// Skills lists the skills that become slash commands in cwd.
	Skills func(cwd string) []core.SkillCommand
	Home   string
	// LocalDir is where files the terminal writes go, such as an export;
	// empty is Cwd, which may be on another machine.
	LocalDir string
	// Setup is what the backend sets up with the user; nil sets nothing up.
	Setup Setup
	// Notices are messages from the backend to show as they come.
	Notices  <-chan Notice
	Sessions Sessions
	Continue bool
	Resume   bool
	AgentDir string
	Config   Config
	// OpenURL shows a web page in the user's browser; nil opens none.
	OpenURL func(ctx context.Context, link string) error
	// Copy writes to the system's clipboard, beside the terminal's own way;
	// nil leaves it at that.
	Copy func(ctx context.Context, text string) error
	// Metrics feeds the metrics page; nil shows a placeholder there.
	Metrics MetricsSource
}

// Notice is a message the backend has for the user outside a run's events,
// such as a setting it refused after the terminal showed it as changed.
type Notice struct{ Level, Text string }

func (a *ui) awaitNotice() tea.Cmd {
	notices, ctx := a.opts.Notices, a.parent
	if notices == nil {
		return nil
	}
	return func() tea.Msg {
		select {
		case notice, ok := <-notices:
			if ok {
				return notice
			}
		case <-ctx.Done():
		}
		return nil
	}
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

type Model struct {
	*ui
}

type runState struct {
	run       Runner
	sub       Stream
	ctx       context.Context
	gen       int
	listening bool
	// turns counts turns by their events, for the journal and labels only;
	// whether the run is working is for the run to say, see working.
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
	// sel is the text being selected with the mouse.
	sel selection
	// dialogRows is the most rows a dialog may take; noLimit for any.
	dialogRows int
	// ruleText is plainRule drawn for ruleWidth.
	ruleText  string
	ruleWidth int
	// attachments wait for the next message; attachSeq numbers them, sent
	// keeps those of sent messages until the message shows, attached the last
	// ones that were sent, and imageCmds are what drawing them sends the
	// terminal.
	attachments []attachment
	attachSeq   int
	attached    []attachment
	sent        map[string][]attachment
	imageCmds   []tea.Cmd
}

type modelState struct {
	model         string
	primary       string
	pinned        string
	models        []core.Model
	rows          []modelRow
	modelsGen     int
	modelsLoading bool
	modelsErr     error
	sessionModels map[string]string
	activeSession string
	effort        string
	scopedName    string
}

type sessionState struct {
	committed     []string
	journal       Journal
	lastCP        []byte
	journalErr    bool
	blockCount    int
	inTurn        bool
	statuses      map[string]string
	widgets       map[string][]string
	lastAssistant string
	pickPrompt    string
	pendingName   string
	setup         setupState
	// setupAsks says the question in the editor is the setup's.
	setupAsks   bool
	sessionName string
}

type ui struct {
	opts   Options
	st     Styles
	keys   KeyMap
	width  int
	height int
	lay    Layout
	level  int
	viewH  int
	top    int
	total  int
	follow bool

	tr         *Chat
	common     *Common
	md         *Markdown
	ed         editor
	comp       *completer
	overlay    Overlay
	pick       pickState
	askSpec    askHooks
	permPrompt *permissionPromptData
	prompts    []promptRequest
	uiActive   *uiRequestData
	uiDraft    string
	// awayNext starts the next session with /afk on, or the risk to accept.
	awayNext   string
	filesFn    func(ctx context.Context, cwd string) ([]string, error)
	branchFn   func(ctx context.Context, cwd string) string
	isDir      func(path string) bool
	listenHook func(sub Stream) tea.Cmd
	parent     context.Context
	cancel     context.CancelFunc
	animArmed  bool
	animGen    int
	now        func() time.Time
	files      []string
	branch     string
	stage      string
	// workflow is the type the session runs, or will start in; workflowPick
	// is set when the user chose it for the session not started yet.
	workflow     string
	workflowPick string
	quota        []core.Quota
	efforts      map[string][]string
	quotaWarned  map[string]int
	quotaKey     string
	workerModel  string
	expandTools  bool
	hideThink    bool
	exitArmed    bool
	quitting     bool
	mouse        bool
	startupPin   bool

	metricsPage      *metricsPage
	metricsTickGen   int
	metricsTickArmed bool

	runState
	modelState
	sessionState
}

func New(ctx context.Context, opts Options) Model {
	a := &ui{
		opts:          opts,
		st:            NewStyles(),
		keys:          DefaultKeyMap(),
		width:         DefaultWidth,
		height:        DefaultHeight,
		follow:        true,
		lay:           NewLayout(DefaultWidth, DefaultHeight),
		model:         opts.Model,
		primary:       opts.Model,
		effort:        opts.Effort,
		statuses:      map[string]string{},
		widgets:       map[string][]string{},
		sessionModels: map[string]string{},
	}
	a.parent = ctx
	a.ctx, a.cancel = context.WithCancel(ctx)
	a.now = time.Now
	a.pinned = opts.Pin
	if a.pinned != "" {
		a.model = a.pinned
		a.primary = a.pinned
	}
	a.startupPin = a.pinned != "" && (opts.Continue || opts.Resume)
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
	a.isDir = opts.IsDir
	if a.isDir == nil {
		a.isDir = localIsDir
	}
	if a.opts.Skills == nil {
		agentDir := a.opts.AgentDir
		a.opts.Skills = func(cwd string) []core.SkillCommand { return core.SkillCommands(agentDir, cwd, nil) }
	}
	a.branch = a.branchFn(a.parent, a.opts.Cwd)
	a.mouse = a.settingValue("tui.mouse") != "off"
	a.resetWorkflow()
	a.common = &Common{Styles: &a.st, Cwd: a.opts.Cwd, Home: a.opts.Home}
	a.md = NewMarkdown(a.st)
	a.tr = NewChat(a.common)
	a.tr.SetOptions(a.expandTools, a.hideThink)
	a.tr.SetModelContext(a.model, a.primary)
	a.ed = newEditor(a.width, a.st)
	a.comp = newCompleter(withSkills(commandList(), a.opts.Skills(a.opts.Cwd)))
	a.listenHook = func(sub Stream) tea.Cmd {
		return listen(sub, a.ctx.Done())
	}
	a.relayout()
	return Model{ui: a}
}

func Run(ctx context.Context, opts Options, in io.Reader, out io.Writer) error {
	model := New(ctx, opts)
	programOpts := []tea.ProgramOption{tea.WithInput(in), tea.WithOutput(out), tea.WithContext(ctx)}
	program := tea.NewProgram(model, programOpts...)
	final, err := program.Run()
	if done, ok := final.(Model); ok {
		done.shutdown()
		width := WidthOr(done.width)
		if text := FitBlock(done.tr.RenderAll(width), width); text != "" {
			if _, writeErr := io.WriteString(out, text+"\n"); writeErr != nil {
				err = writeErr
			}
		}
	}
	if err != nil && (errors.Is(err, tea.ErrProgramKilled) || errors.Is(err, tea.ErrInterrupted)) {
		return nil
	}
	return err
}

func (m Model) Init() tea.Cmd {
	cmds := []tea.Cmd{m.ui.ed.focus(), m.ui.loadModels(), m.ui.loadFiles(), m.ui.refreshQuota(false, false)}
	if resume := m.ui.initialResume(); resume != nil {
		cmds = append(cmds, resume)
	}
	cmds = append(cmds, m.ui.awaitNotice(), m.ui.awaitSetup(), m.ui.drawSetup())
	if prompt := strings.TrimSpace(m.opts.Prompt); prompt != "" {
		m.ui.opts.Prompt = ""
		if m.ui.overlay.Contains(dialogResume) {
			m.ui.pickPrompt = prompt
		} else {
			cmds = append(cmds, m.ui.submit(prompt, false))
		}
	}
	return tea.Batch(cmds...)
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := m.update(msg)
	if done, ok := next.(Model); ok {
		done.ui.relayout()
	}
	return next, cmd
}

func (m Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.ui.resize(msg.Width)
		m.ui.height = msg.Height
		m.ui.lay = NewLayout(msg.Width, msg.Height)
		m.ui.clearSelection()
		return m, nil
	case tea.KeyPressMsg:
		return m, m.ui.handleKey(msg)
	case tea.MouseClickMsg:
		return m, m.ui.mousePress(msg.Mouse())
	case tea.MouseMotionMsg:
		return m, m.ui.mouseMotion(msg.Mouse())
	case tea.MouseReleaseMsg:
		return m, m.ui.mouseRelease(msg.Mouse())
	case tea.MouseWheelMsg:
		return m, m.ui.wheel(msg.Mouse())
	case eventMsg:
		return m, m.ui.events([]core.Event{msg.ev})
	case eventsMsg:
		return m, m.ui.events(msg.evs)
	case runStartedMsg:
		if msg.gen != m.ui.gen {
			return m, m.ui.staleRunCmd(msg.run)
		}
		m.ui.startPend = false
		m.ui.turns = 0
		m.ui.clearTransition()
		m.ui.run = msg.run
		m.ui.sub = msg.sub
		if renamer, ok := msg.run.(Renamer); ok && m.ui.pendingName != "" {
			renamer.Rename(m.ui.pendingName)
			m.ui.pendingName = ""
		}
		m.ui.listening = false
		m.ui.syncWork()
		m.ui.saveCheckpoint()
		m.ui.showJournalErr()
		return m, tea.Batch(m.ui.rearm(), m.ui.flushPending(), m.ui.pollStatus(), m.ui.ensureAnim())
	case setupMovedMsg:
		return m, tea.Batch(m.ui.drawSetup(), m.ui.awaitSetup())
	case Notice:
		m.ui.notice(msg.Level, msg.Text)
		return m, tea.Batch(m.ui.commitCmd(), m.ui.awaitNotice())
	case runClosedMsg:
		if m.ui.sub == msg.sub {
			m.ui.listening = false
			m.ui.sub = nil
			m.ui.run = nil
			m.ui.turns = 0
			m.ui.startPend = false
			m.ui.clearTransition()
			m.ui.pending = nil
			m.ui.syncWork()
		}
		return m, nil
	case runErrMsg:
		if msg.gen != m.ui.gen {
			return m, nil
		}
		m.ui.startPend = false
		m.ui.turns = 0
		m.ui.clearTransition()
		m.ui.syncWork()
		m.ui.notice("error", msg.err.Error())
		return m, m.ui.commitCmd()
	case quotaMsg:
		m.ui.applyQuota(msg)
		return m, m.ui.commitCmd()
	case modelsMsg:
		if msg.gen != m.ui.modelsGen {
			return m, nil
		}
		m.ui.modelsLoading = false
		m.ui.rows = msg.rows
		m.ui.efforts = msg.efforts
		m.ui.models = rowsToModels(msg.rows)
		m.ui.modelsErr = nil
		if len(m.ui.models) == 0 {
			m.ui.modelsErr = msg.err
		}
		m.ui.refreshOpenModelLists()
		return m, nil
	case filesMsg:
		if msg.err != nil {
			return m, nil
		}
		m.ui.files = msg.files
		m.ui.comp.setFiles(msg.files)
		return m, nil
	case queueRestoredMsg:
		m.ui.restoreQueue(msg.queue)
		return m, nil
	case actionErrMsg:
		m.ui.notice("error", msg.op+": "+msg.err.Error())
		return m, m.ui.commitCmd()
	case externalEditMsg:
		if msg.err != nil {
			m.ui.notice("error", "editor: "+msg.err.Error())
			return m, m.ui.commitCmd()
		}
		m.ui.ed.setValue(msg.text)
		m.ui.refreshCompletion()
		return m, nil
	case exitArmExpiredMsg:
		m.ui.exitArmed = false
		return m, nil
	case statusPollMsg:
		if msg.gen != m.ui.gen {
			return m, nil
		}
		return m, m.ui.statusPolled()
	case agyUpdateMsg:
		return m, m.ui.agyUpdated(msg)
	case agyPackageMsg:
		return m, m.ui.updateAgyCommand(true)
	case clipboardToolMsg:
		if msg.err != nil {
			m.ui.notice("error", "install: "+msg.err.Error())
			return m, m.ui.commitCmd()
		}
		return m, readClipboard(m.ui.ctx)
	case clipboardMsg:
		switch {
		case errors.Is(msg.err, errNoClipboard):
			return m, m.ui.offerClipboardTool()
		case msg.err != nil:
			m.ui.notice("info", "paste: "+msg.err.Error())
			return m, m.ui.commitCmd()
		case m.ui.overlay.Len() > 0:
			return m, m.ui.forward(tea.PasteMsg{Content: msg.text})
		case len(msg.img.Data) > 0:
			m.ui.attachImage(msg.img, "clipboard", "")
			m.ui.refreshCompletion()
		default:
			m.ui.paste(msg.text)
		}
		return m, nil
	case tea.PasteMsg:
		if m.ui.overlay.Len() == 0 {
			m.ui.paste(msg.Content)
			return m, nil
		}
		return m, m.ui.forward(msg)
	case metricsTickMsg:
		return m, m.ui.metricsTick(msg)
	case metricsStoredRunsMsg:
		return m, m.ui.metricsStoredRuns(msg)
	case metricsRunLoadedMsg:
		return m, m.ui.metricsRunLoaded(msg)
	case animTickMsg:
		if !m.ui.animArmed || msg.gen != m.ui.animGen {
			return m, nil
		}
		m.ui.animArmed = false
		m.ui.tr.SetQuiet(m.ui.quiet())
		m.ui.tr.Tick()
		m.ui.tr.Advance(m.ui.currentTime())
		cmds := make([]tea.Cmd, 0, 2)
		if cmd := m.ui.commitCmd(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		if cmd := m.ui.ensureAnim(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		return m, tea.Batch(cmds...)
	case browserMsg:
		m.ui.browserFailed(msg)
		return m, nil
	case signInStartedMsg:
		return m, m.ui.signInStarted(msg)
	case cameBackMsg:
		return m, m.ui.cameBack(msg)
	case configResultMsg:
		if msg.text != "" {
			m.ui.notice(msg.level, msg.text)
		}
		var next tea.Cmd
		if msg.next != nil {
			next = msg.next()
		}
		return m, tea.Batch(m.ui.commitCmd(), next)
	default:
		return m, m.ui.forward(msg)
	}
}

func (m Model) View() tea.View {
	view := tea.NewView(m.ui.view())
	view.AltScreen = true
	if m.ui.mouse {
		view.MouseMode = tea.MouseModeCellMotion
	}
	view.KeyboardEnhancements = tea.KeyboardEnhancements{ReportEventTypes: true}
	return view
}

func (a *ui) forward(msg tea.Msg) tea.Cmd {
	var cmd tea.Cmd
	a.ed.ta, cmd = a.ed.ta.Update(msg)
	return cmd
}

func (a *ui) refreshCompletion() {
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

func (a *ui) local(name, arg string) tea.Cmd {
	switch name {
	case "/model":
		a.openModelSelector()
	case "/thinking", "/effort":
		a.openEffortSelector()
	case "/scoped-models":
		return a.scopedModelsCommand(arg)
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
	case "/providers":
		return a.providersCommand()
	case "/login":
		return a.loginCommand(arg)
	case "/logout":
		return a.logoutCommand(arg)
	case "/update-agy":
		return a.updateAgyCommand(false)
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
	case "/metrics":
		return a.openMetricsPage()
	case "/usage":
		return a.refreshQuota(true, true)
	case "/mouse":
		a.mouse = !a.mouse
		state := "off"
		if a.mouse {
			state = "on"
		}
		a.notice("info", "mouse "+state)
		return a.commitCmd()
	case "/setup":
		return a.openSetup()
	case "/quit", "/exit":
		return a.quit()
	}
	return nil
}

func (a *ui) newSession() tea.Cmd {
	closeCmd := a.closeRunCmd()
	a.settleTranscript()
	a.closeJournal(true)
	a.resetSession()
	a.startupPin = false
	a.tr.Clear()
	a.tr.SetHeader(a.header())
	a.follow = true
	a.notice("info", "new session")
	cmds := make([]tea.Cmd, 0, 3)
	if closeCmd != nil {
		cmds = append(cmds, closeCmd)
	}
	cmds = append(cmds, a.commitCmd())
	return tea.Batch(cmds...)
}

func (a *ui) handleKey(msg tea.KeyPressMsg) tea.Cmd {
	km := a.keys
	if a.exitArmed && !key.Matches(msg, km.Global.Quit) {
		a.exitArmed = false
	}
	if top := a.overlay.Top(); top != nil {
		return a.dialogKey(top, msg)
	}
	if a.metricsPage != nil {
		cmd, closed := a.metricsPage.handleKey(msg)
		if closed {
			a.closeMetricsPage()
			return nil
		}
		return cmd
	}
	if a.comp.active() {
		kind := a.comp.kind
		start := a.comp.start
		if key.Matches(msg, km.Completer.Dismiss) {
			a.comp.suppress(a.ed.value())
			return nil
		}
		if key.Matches(msg, km.Editor.Submit) && kind == completionSlash && start == 0 {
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
			if kind == completionSlash && key.Matches(msg, km.Editor.Submit) && start == 0 && acceptedName != "" && !commandNeedsArg(acceptedName) {
				return a.submit(value, false)
			}
			a.refreshCompletion()
			return nil
		}
		if closed {
			return nil
		}
		if key.Matches(msg, km.Completer.Prev, km.Completer.Next, km.Completer.PageUp, km.Completer.PageDown) {
			return nil
		}
	}
	switch {
	case key.Matches(msg, km.Global.ScrollUp):
		a.scrollBy(-a.pageStep())
		return nil
	case key.Matches(msg, km.Global.ScrollDown):
		a.scrollBy(a.pageStep())
		return nil
	case key.Matches(msg, km.Editor.Submit):
		if a.ed.empty() {
			return nil
		}
		return a.submit(a.ed.value(), false)
	case key.Matches(msg, km.Global.FollowUp):
		if a.ed.empty() {
			return nil
		}
		return a.submit(a.ed.value(), true)
	case key.Matches(msg, km.Global.Dequeue):
		return a.dequeue()
	case key.Matches(msg, km.Global.Interrupt):
		return a.escape()
	case key.Matches(msg, km.Global.Quit):
		return a.ctrlC()
	case key.Matches(msg, km.Global.QuitEmpty):
		if a.ed.empty() {
			return a.quit()
		}
	case key.Matches(msg, km.Global.Suspend):
		return func() tea.Msg { return tea.Suspend() }
	case key.Matches(msg, km.Global.SelectModel):
		a.openModelSelector()
		return nil
	case key.Matches(msg, km.Global.NextModel):
		return a.cycleModel(1)
	case key.Matches(msg, km.Global.PrevModel):
		return a.cycleModel(-1)
	case key.Matches(msg, km.Global.CycleEffort):
		return a.cycleEffort()
	case key.Matches(msg, km.Editor.Tab):
		return nil
	case key.Matches(msg, km.Editor.PasteImage):
		return readClipboard(a.ctx)
	case key.Matches(msg, km.Global.ExpandTools):
		a.expandTools = !a.expandTools
		a.tr.SetOptions(a.expandTools, a.hideThink)
		return a.ensureAnim()
	case key.Matches(msg, km.Global.ToggleThinking):
		a.hideThink = !a.hideThink
		a.tr.SetOptions(a.expandTools, a.hideThink)
		return a.ensureAnim()
	case key.Matches(msg, km.Global.ExternalEditor):
		return a.ed.externalEditor()
	case key.Matches(msg, km.Global.Metrics):
		return a.toggleMetricsPage()
	case key.Matches(msg, km.Editor.HistoryPrev):
		if a.ed.atFirstLine() && a.ed.prevHistory() {
			return nil
		}
	case key.Matches(msg, km.Editor.HistoryNext):
		if a.ed.atLastLine() && a.ed.nextHistory() {
			return nil
		}
	}
	if key.Matches(msg, DefaultDialogKeyMap().Backspace) && a.deleteMarker() {
		a.refreshCompletion()
		return nil
	}
	cmd := a.ed.update(msg)
	a.refreshCompletion()
	return cmd
}

func (a *ui) escape() tea.Cmd {
	if a.sel.active() {
		a.clearSelection()
		return nil
	}
	if !a.working() {
		return nil
	}
	return tea.Sequence(a.clearQueueCmd(), a.abort())
}

func (a *ui) ctrlC() tea.Cmd {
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
