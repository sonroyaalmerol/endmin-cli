package tui

import (
	"fmt"
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const (
	dialogModel    = "model"
	dialogEffort   = "effort"
	dialogSettings = "settings"
	dialogResume   = "resume"
	dialogChoose   = "choose"
	dialogAsk      = "ask"
	dialogUI       = "ui"
	permissionID   = "permission:"
)

type pickState struct {
	onPick func(DialogItem) tea.Cmd
	keep   bool
	keys   func(tea.KeyPressMsg) (tea.Cmd, bool)
}

type askState struct {
	prompt   string
	secret   bool
	doc      string
	hint     string
	onSubmit func(string) tea.Cmd
	onCancel func() tea.Cmd
	validate func(string) error
}

type promptRequest struct {
	permission *permissionPromptData
	ui         *uiRequestData
}

type askHooks struct {
	draft    string
	onSubmit func(string) tea.Cmd
	onCancel func() tea.Cmd
}

type configResultMsg struct {
	level string
	text  string
	next  func() tea.Cmd
}

func (a *ui) topSelector() *Selector {
	sel, _ := a.overlay.Top().(*Selector)
	return sel
}

func (a *ui) selectorByID(id string) *Selector {
	sel, _ := a.overlay.Get(id).(*Selector)
	return sel
}

func (a *ui) promptPending() bool {
	if a.uiActive != nil {
		return true
	}
	for i := 0; i < a.overlay.Len(); i++ {
		id := a.overlay.At(i).ID()
		if strings.HasPrefix(id, permissionID) || strings.HasPrefix(id, dialogUI+":") {
			return true
		}
	}
	return false
}

func (a *ui) choose(title string, items []DialogItem, filter bool, onPick func(DialogItem) tea.Cmd) {
	a.chooseDialog(dialogChoose, title, items, filter, false, onPick)
}

func (a *ui) chooseKeep(title string, items []DialogItem, filter bool, onPick func(DialogItem) tea.Cmd) {
	a.chooseDialog(dialogChoose, title, items, filter, true, onPick)
}

func (a *ui) chooseKeepID(id, title string, items []DialogItem, filter bool, onPick func(DialogItem) tea.Cmd) {
	a.chooseDialog(id, title, items, filter, true, onPick)
}

func (a *ui) chooseDialog(id, title string, items []DialogItem, filter, keep bool, onPick func(DialogItem) tea.Cmd) {
	if a.promptPending() {
		a.notice("warning", "finish the pending prompt first")
		return
	}
	a.overlay.Clear()
	a.pick = pickState{onPick: onPick, keep: keep}
	a.overlay.Push(NewSelector(&a.st, id, title, items, filter))
}

func (a *ui) ask(prompt string, secret bool, initial string, onSubmit func(string) tea.Cmd) {
	a.openAsk(askState{prompt: prompt, secret: secret, onSubmit: onSubmit}, initial)
}

func (a *ui) openAsk(state askState, initial string) tea.Cmd {
	if a.promptPending() {
		a.notice("warning", "finish the pending prompt first")
		return nil
	}
	a.overlay.Clear()
	a.pick = pickState{}
	a.askSpec = askHooks{draft: a.ed.value(), onSubmit: state.onSubmit, onCancel: state.onCancel}
	d := NewAsk(&a.st, dialogAsk, state.prompt, state.secret)
	d.Doc = state.doc
	d.Hint = state.hint
	d.Validate = state.validate
	d.Value = a.ed.value
	a.overlay.Push(d)
	a.comp.close()
	a.ed.mask = state.secret
	a.ed.setPlaceholder("")
	a.ed.setValue(initial)
	return nil
}

func (a *ui) cancelAsk(id string) tea.Cmd {
	hooks := a.askSpec
	a.askSpec = askHooks{}
	a.restoreAfterAsk(hooks.draft)
	a.removeDialog(id)
	if hooks.onCancel != nil {
		return hooks.onCancel()
	}
	return nil
}

func (a *ui) submitAsk(id, value string) tea.Cmd {
	hooks := a.askSpec
	a.askSpec = askHooks{}
	a.restoreAfterAsk(hooks.draft)
	a.removeDialog(id)
	if hooks.onSubmit != nil {
		return hooks.onSubmit(value)
	}
	return nil
}

func (a *ui) restoreAfterAsk(draft string) {
	a.ed.mask = false
	a.ed.kill = ""
	a.ed.setPlaceholder(editorPlaceholder)
	a.ed.setValue(draft)
	a.comp.close()
}

func (a *ui) dialogKey(top Dialog, msg tea.KeyPressMsg) tea.Cmd {
	km := a.keys
	if sel, ok := top.(*Selector); ok {
		if key.Matches(msg, km.Dialog.Save) && (sel.ID() == dialogModel || sel.ID() == dialogEffort) {
			return a.saveSelectorDefault()
		}
		if key.Matches(msg, km.Dialog.Tab) && sel.ID() == dialogResume {
			a.toggleResumeScope()
			return nil
		}
		if key.Matches(msg, km.Dialog.Cancel) && strings.HasPrefix(sel.ID(), permissionID) {
			if prompt, ok := a.currentPermission(); ok {
				if _, rejected := rejectOption(prompt); !rejected {
					return nil
				}
			}
		}
		if key.Matches(msg, km.Global.Quit) {
			if strings.HasPrefix(sel.ID(), permissionID) {
				prompt, ok := a.currentPermission()
				if !ok {
					return a.ctrlC()
				}
				if _, ok := rejectOption(prompt); !ok {
					return a.ctrlC()
				}
			}
			return a.closedDialog(top)
		}
		if a.pick.keys != nil {
			if cmd, handled := a.pick.keys(msg); handled {
				return cmd
			}
		}
		return a.applyDialogAction(top, a.overlay.HandleMsg(msg))
	}
	action := top.HandleMsg(msg)
	if _, ok := action.(ActionNone); ok {
		if key.Matches(msg, km.Dialog.Select, km.Dialog.Cancel) {
			return nil
		}
		cmd := a.ed.update(msg)
		a.refreshCompletion()
		return cmd
	}
	return a.applyDialogAction(top, action)
}

func (a *ui) applyDialogAction(closed Dialog, action DialogAction) tea.Cmd {
	switch value := action.(type) {
	case ActionClose:
		return a.closedDialog(closed)
	case ActionSelect:
		return a.selectedDialog(closed, value)
	case ActionAnswer:
		return a.answeredDialog(value)
	case ActionCmd:
		return value.Cmd
	}
	return nil
}

func (a *ui) closedDialog(closed Dialog) tea.Cmd {
	id := closed.ID()
	switch {
	case strings.HasPrefix(id, permissionID):
		return a.rejectPermission(id)
	case id == dialogAsk:
		return a.cancelAsk(id)
	case strings.HasPrefix(id, dialogUI+":"):
		request, ok := a.currentUI(id)
		a.releaseUI()
		a.removeDialog(id)
		if !ok {
			return nil
		}
		return a.respondUI(request, "", false)
	case id == dialogResume:
		a.pick = pickState{}
		a.startupPin = false
		a.removeDialog(id)
		if prompt := a.takePickPrompt(); prompt != "" {
			return a.submit(prompt, false)
		}
		return nil
	default:
		a.pick = pickState{}
		a.removeDialog(id)
		return nil
	}
}

func (a *ui) selectedDialog(closed Dialog, action ActionSelect) tea.Cmd {
	id := closed.ID()
	switch {
	case strings.HasPrefix(id, permissionID):
		prompt, ok := a.currentPermission()
		if !ok || permissionID+prompt.RequestID != id {
			ok = false
		} else {
			a.permPrompt = nil
		}
		a.removeDialog(id)
		if !ok {
			return nil
		}
		return a.respondPermission(prompt.RequestID, action.Value)
	case strings.HasPrefix(id, dialogUI+":"):
		request, ok := a.currentUI(id)
		a.releaseUI()
		a.removeDialog(id)
		if !ok {
			return nil
		}
		if action.Value == otherAnswerID {
			// The same request, now answered in the editor.
			request.Kind = "editor"
			request.Content = ""
			a.showUIRequest(request)
			return nil
		}
		return a.respondUI(request, action.Value, true)
	case id == dialogModel:
		a.removeDialog(id)
		if action.Value == autoModelID {
			return a.applyAutoModel()
		}
		return a.applyModel(action.Value)
	case id == dialogEffort:
		a.removeDialog(id)
		return a.applyEffort(action.Value)
	case id == dialogWorkflow:
		a.removeDialog(id)
		return a.pickWorkflow(action.Value)
	case id == dialogResume:
		a.removeDialog(id)
		a.pick = pickState{}
		sel, _ := closed.(*Selector)
		item, ok := sel.Selected()
		if !ok {
			return nil
		}
		if strings.HasSuffix(item.Label, inUseSuffix) && item.ID != a.journalPath() {
			a.notice("error", "session is open in another endmin-cli")
			return a.commitCmd()
		}
		cmd := a.resumeFrom(item.ID)
		if prompt := a.takePickPrompt(); prompt != "" {
			return tea.Batch(cmd, a.submit(prompt, false))
		}
		return cmd
	}
	sel, ok := closed.(*Selector)
	if !ok {
		return nil
	}
	item, has := sel.Selected()
	if !has {
		item = DialogItem{ID: action.Value}
	}
	onPick := a.pick.onPick
	keep := a.pick.keep
	if onPick == nil {
		return nil
	}
	if !keep {
		a.pick = pickState{}
		a.removeDialog(id)
	}
	return onPick(item)
}

func (a *ui) answeredDialog(action ActionAnswer) tea.Cmd {
	switch action.ID {
	case dialogAsk:
		if action.Cancel {
			return a.cancelAsk(action.ID)
		}
		return a.submitAsk(action.ID, action.Value)
	}
	if strings.HasPrefix(action.ID, dialogUI+":") {
		request, ok := a.currentUI(action.ID)
		a.releaseUI()
		a.removeDialog(action.ID)
		if !ok {
			return nil
		}
		if action.Cancel {
			return a.respondUI(request, "", false)
		}
		return a.respondUI(request, action.Value, true)
	}
	return nil
}

func (a *ui) removeDialog(id string) {
	a.overlay.Remove(id)
	a.dialogRemoved()
}

func (a *ui) dialogRemoved() {
	a.showNextPrompt()
}

func (a *ui) showNextPrompt() {
	if a.overlay.Len() > 0 || a.uiActive != nil || len(a.prompts) == 0 {
		return
	}
	index := -1
	for i, request := range a.prompts {
		if request.permission != nil {
			index = i
			break
		}
	}
	if index < 0 {
		index = 0
	}
	next := a.prompts[index]
	a.prompts = append(a.prompts[:index], a.prompts[index+1:]...)
	if next.permission != nil {
		a.showPermission(*next.permission)
		return
	}
	if next.ui != nil {
		a.showUIRequest(*next.ui)
	}
}

func (a *ui) saveSelectorDefault() tea.Cmd {
	sel := a.topSelector()
	if sel == nil {
		return nil
	}
	item, ok := sel.Selected()
	if !ok {
		return nil
	}
	kind := sel.ID()
	a.removeDialog(kind)
	if kind == dialogModel {
		return a.saveDefaultModel(item.ID)
	}
	key := "default.effort"
	apply := a.applyEffort(item.ID)
	svc := a.opts.Config
	if svc == nil {
		return tea.Batch(apply, a.configUnavailable())
	}
	if _, err := svc.Set(key, item.ID); err != nil {
		a.notice("error", "settings: "+err.Error())
		return tea.Batch(apply, a.commitCmd())
	}
	a.notice("success", "saved as default")
	return tea.Batch(apply, a.commitCmd())
}

// saveDefaultModel makes the selected model the head of the primary pool and
// keeps the rest of the pool as fallbacks.
func (a *ui) saveDefaultModel(id string) tea.Cmd {
	if id == autoModelID {
		return a.applyAutoModel()
	}
	apply := a.applyModel(id)
	svc := a.opts.Config
	if svc == nil {
		return tea.Batch(apply, a.configUnavailable())
	}
	next := promoteModel(a.primaryChain(), id)
	if err := svc.SetChain(spec.Primary.String(), next); err != nil {
		a.notice("error", "models: "+err.Error())
		return tea.Batch(apply, a.commitCmd())
	}
	a.notice("success", "saved as primary model")
	return tea.Batch(apply, a.commitCmd())
}

// promoteModel moves id to the head of list, keeping every other entry as a
// trailing fallback and dropping duplicates.
func promoteModel(list []string, id string) []string {
	next := make([]string, 0, len(list)+1)
	next = append(next, id)
	for _, entry := range list {
		if entry == id {
			continue
		}
		next = append(next, entry)
	}
	return next
}

func (a *ui) openModelSelector() {
	sel := NewSelector(&a.st, dialogModel, modelSelectorTitle, a.modelSelectorItems(), true)
	a.overlay.Push(sel)
	sel.SetHint(modelSelectorHint)
	sel.SetEmpty(a.modelSelectorEmpty())
	switch {
	case a.pinned != "":
		sel.SetCursorID(a.pinned)
	case a.model != "":
		sel.SetCursorID(a.model)
	default:
		if len(sel.Visible()) > 1 {
			sel.SetCursor(1)
		}
	}
}

// effortChoices are the current model's effort levels when its provider
// lists them, the usual ones otherwise, plus the active level if neither has
// it.
func (a *ui) effortChoices() []string {
	choices := append([]string(nil), effortLevels...)
	if listed := a.efforts[spec.NormalizeModelKey(a.model)]; len(listed) > 0 {
		choices = slices.Clone(listed)
	}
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

func (a *ui) openEffortSelector() {
	items := DialogItemsFromStrings(a.effortChoices())
	sel := NewSelector(&a.st, dialogEffort, "Thinking", items, false)
	a.overlay.Push(sel)
	sel.SetCursorID(a.effort)
}

func (a *ui) applyEffort(level string) tea.Cmd {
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

func (a *ui) cycleEffort() tea.Cmd {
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

func (a *ui) currentPermission() (permissionPromptData, bool) {
	if a.permPrompt == nil {
		return permissionPromptData{}, false
	}
	return *a.permPrompt, true
}

func (a *ui) queuePermission(prompt permissionPromptData) {
	value := prompt
	a.prompts = append(a.prompts, promptRequest{permission: &value})
	a.showNextPrompt()
}

func (a *ui) showPermission(prompt permissionPromptData) {
	items := make([]DialogItem, 0, len(prompt.Options))
	for _, option := range prompt.Options {
		items = append(items, DialogItem{ID: option.OptionID, Label: option.Name, Detail: option.Kind})
	}
	a.permPrompt = &prompt
	a.overlay.Push(NewSelector(&a.st, permissionID+prompt.RequestID, ToolTitle(prompt.ToolCall), items, false))
}

func (a *ui) rejectPermission(id string) tea.Cmd {
	prompt, ok := a.currentPermission()
	if !ok || permissionID+prompt.RequestID != id {
		a.removeDialog(id)
		return nil
	}
	a.permPrompt = nil
	a.removeDialog(id)
	option, rejected := rejectOption(prompt)
	if !rejected {
		return nil
	}
	return a.respondPermission(prompt.RequestID, option.OptionID)
}

func (a *ui) resolvePermission(requestID string) {
	kept := a.prompts[:0]
	for _, request := range a.prompts {
		if request.permission == nil || request.permission.RequestID != requestID {
			kept = append(kept, request)
		}
	}
	a.prompts = kept
	if a.permPrompt != nil && a.permPrompt.RequestID == requestID {
		a.permPrompt = nil
	}
	a.removeDialog(permissionID + requestID)
}

func (a *ui) respondPermission(requestID, optionID string) tea.Cmd {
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

func (a *ui) queueUI(request uiRequestData) {
	value := request
	a.prompts = append(a.prompts, promptRequest{ui: &value})
	a.showNextPrompt()
}

func (a *ui) showUIRequest(request uiRequestData) {
	id := dialogUI + ":" + request.RequestID
	a.uiActive = &request
	switch request.Kind {
	case "secret":
		// Masked like /login: the value is typed into the editor with
		// masking on, answered straight to the host, and the draft comes
		// back afterwards, so it never reaches history or the transcript.
		a.uiDraft = a.ed.value()
		d := NewAsk(&a.st, id, request.Title, true)
		d.Doc = secretDoc
		d.Hint = secretHint
		d.Value = a.ed.value
		a.overlay.Push(d)
		a.comp.close()
		a.ed.mask = true
		a.ed.setPlaceholder("")
		a.ed.setValue("")
	case "editor":
		a.uiDraft = a.ed.value()
		a.ed.setValue(request.Content)
		a.refreshCompletion()
		p := NewPrompt(&a.st, id, request.Title)
		p.Value = a.ed.value
		a.overlay.Push(p)
	default:
		a.overlay.Push(newQuestion(&a.st, id, request))
	}
}

// newQuestion shows a select request the way a question reads: the question
// above numbered answers, and a last entry to type an answer when the asker
// accepts one.
func newQuestion(st *Styles, id string, request uiRequestData) *Selector {
	items := DialogItemsFromStrings(request.Options)
	if request.Other {
		items = append(items, DialogItem{ID: otherAnswerID, Label: otherAnswerLabel})
	}
	s := NewSelector(st, id, questionTitle, items, false)
	s.SetBody(request.Title)
	s.SetNumbered(true)
	s.SetHint(QuestionHint)
	return s
}

func (a *ui) currentUI(id string) (uiRequestData, bool) {
	if a.uiActive == nil || id != dialogUI+":"+a.uiActive.RequestID {
		return uiRequestData{}, false
	}
	return *a.uiActive, true
}

func (a *ui) releaseUI() {
	if a.uiActive == nil {
		return
	}
	switch a.uiActive.Kind {
	case "editor":
		a.ed.setValue(a.uiDraft)
		a.uiDraft = ""
		a.refreshCompletion()
	case "secret":
		a.restoreAfterAsk(a.uiDraft)
		a.uiDraft = ""
	}
	a.uiActive = nil
}

func (a *ui) respondUI(request uiRequestData, value string, ok bool) tea.Cmd {
	run := a.run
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

type DialogAction interface {
	action()
}

type ActionNone struct{}

type ActionClose struct{}

type ActionCmd struct {
	Cmd tea.Cmd
}

type ActionSelect struct {
	Kind  string
	Value string
	Index int
}

type ActionAnswer struct {
	ID     string
	Value  string
	Cancel bool
}

func (ActionNone) action()   {}
func (ActionClose) action()  {}
func (ActionCmd) action()    {}
func (ActionSelect) action() {}
func (ActionAnswer) action() {}

type Dialog interface {
	ID() string
	HandleMsg(tea.Msg) DialogAction
	Render(width int) string
}

type Overlay struct {
	stack []Dialog
}

func (o *Overlay) Push(d Dialog) {
	if d == nil {
		return
	}
	o.stack = append(o.stack, d)
}

func (o *Overlay) Pop() Dialog {
	if len(o.stack) == 0 {
		return nil
	}
	last := len(o.stack) - 1
	d := o.stack[last]
	o.stack[last] = nil
	o.stack = o.stack[:last]
	return d
}

func (o *Overlay) Remove(id string) Dialog {
	for i := len(o.stack) - 1; i >= 0; i-- {
		if o.stack[i].ID() != id {
			continue
		}
		d := o.stack[i]
		copy(o.stack[i:], o.stack[i+1:])
		last := len(o.stack) - 1
		o.stack[last] = nil
		o.stack = o.stack[:last]
		return d
	}
	return nil
}

func (o *Overlay) Top() Dialog {
	if len(o.stack) == 0 {
		return nil
	}
	return o.stack[len(o.stack)-1]
}

func (o *Overlay) Get(id string) Dialog {
	for i := len(o.stack) - 1; i >= 0; i-- {
		if o.stack[i].ID() == id {
			return o.stack[i]
		}
	}
	return nil
}

func (o *Overlay) Contains(id string) bool {
	return o.Get(id) != nil
}

func (o *Overlay) Len() int {
	return len(o.stack)
}

func (o *Overlay) Clear() {
	o.stack = nil
}

func (o *Overlay) HandleMsg(msg tea.Msg) DialogAction {
	top := o.Top()
	if top == nil {
		return ActionNone{}
	}
	action := top.HandleMsg(msg)
	if _, ok := action.(ActionClose); ok {
		o.Pop()
	}
	return action
}

func (o *Overlay) Render(width int) string {
	top := o.Top()
	if top == nil {
		return ""
	}
	return FitBlock(top.Render(width), WidthOr(width))
}

func (o *Overlay) At(index int) Dialog {
	if index < 0 || index >= len(o.stack) {
		return nil
	}
	return o.stack[index]
}

type DialogItem struct {
	ID      string
	Label   string
	Detail  string
	Value   string
	Tag     string
	Current bool
	Doc     string
	Search  string
}

type DialogKeyMap struct {
	Up        key.Binding
	Down      key.Binding
	PageUp    key.Binding
	PageDown  key.Binding
	Select    key.Binding
	Cancel    key.Binding
	Backspace key.Binding
}

var dialogDefaultKeys = DialogKeyMap{
	Up:        key.NewBinding(key.WithKeys("up", "ctrl+p"), key.WithHelp("up", "up")),
	Down:      key.NewBinding(key.WithKeys("down", "ctrl+n"), key.WithHelp("down", "down")),
	PageUp:    key.NewBinding(key.WithKeys("pgup")),
	PageDown:  key.NewBinding(key.WithKeys("pgdown")),
	Select:    key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "select")),
	Cancel:    key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "cancel")),
	Backspace: key.NewBinding(key.WithKeys("backspace")),
}

func DefaultDialogKeyMap() DialogKeyMap {
	return dialogDefaultKeys
}

type DialogChrome struct {
	Title     string
	Help      string
	WrapTitle bool
}

func DialogFrame(st *Styles, width int, c DialogChrome, body func(inner int) string) string {
	total := min(WidthOr(width), DialogMaxWidth)
	inner := InnerWidth(total, st.Dialog.View)
	lines := make([]string, 0, 4)
	for _, line := range strings.Split(c.Title, "\n") {
		if line == "" {
			continue
		}
		if c.WrapTitle {
			for _, row := range WrapRows(line, inner) {
				lines = append(lines, st.Dialog.Title.Bold(true).Render(row))
			}
			continue
		}
		lines = append(lines, Fit(st.Dialog.Title.Bold(true).Render(line), inner))
	}
	if text := body(inner); text != "" {
		lines = append(lines, text)
	}
	if help := collapseHints(inner, c.Help); help != "" {
		lines = append(lines, Fit(st.Dialog.Dim.Render(help), inner))
	}
	out := st.Dialog.View.Render(strings.Join(lines, "\n"))
	return FitBlock(out, width)
}

func collapseHints(width int, text string) string {
	if text == "" {
		return ""
	}
	return Hints(width, " · ", strings.Split(text, " · ")...)
}

type Ask struct {
	st       *Styles
	id       string
	Prompt   string
	Doc      string
	Hint     string
	Secret   bool
	Validate func(string) error
	Value    func() string
	err      string
}

func NewAsk(st *Styles, id, prompt string, secret bool) *Ask {
	return &Ask{st: st, id: id, Prompt: prompt, Secret: secret}
}

func (a *Ask) ID() string {
	return a.id
}

func (a *Ask) Err() string {
	return a.err
}

func (a *Ask) SetErr(message string) {
	a.err = message
}

func (a *Ask) HandleMsg(msg tea.Msg) DialogAction {
	press, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return ActionNone{}
	}
	km := DefaultDialogKeyMap()
	switch {
	case key.Matches(press, km.Select):
		value := ""
		if a.Value != nil {
			value = a.Value()
		}
		if a.Validate != nil {
			if err := a.Validate(value); err != nil {
				a.err = err.Error()
				return ActionNone{}
			}
		}
		a.err = ""
		return ActionAnswer{ID: a.id, Value: value}
	case key.Matches(press, km.Cancel):
		return ActionAnswer{ID: a.id, Cancel: true}
	}
	return ActionNone{}
}

func (a *Ask) Render(width int) string {
	return DialogFrame(a.st, width, DialogChrome{Title: a.Prompt, Help: a.Hint}, func(inner int) string {
		lines := make([]string, 0, 2)
		if a.Doc != "" {
			lines = append(lines, FitBlock(a.st.Base.Dim.Width(inner).Render(a.Doc), inner))
		}
		if a.err != "" {
			lines = append(lines, Fit(a.st.Base.Error.Render(a.err), inner))
		}
		return strings.Join(lines, "\n")
	})
}

type Prompt struct {
	st    *Styles
	id    string
	Title string
	Value func() string
}

func NewPrompt(st *Styles, id, title string) *Prompt {
	return &Prompt{st: st, id: id, Title: title}
}

func (p *Prompt) ID() string {
	return p.id
}

func (p *Prompt) HandleMsg(msg tea.Msg) DialogAction {
	press, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return ActionNone{}
	}
	km := DefaultDialogKeyMap()
	switch {
	case key.Matches(press, km.Select):
		value := ""
		if p.Value != nil {
			value = p.Value()
		}
		return ActionAnswer{ID: p.id, Value: value}
	case key.Matches(press, km.Cancel):
		return ActionAnswer{ID: p.id, Cancel: true}
	}
	return ActionNone{}
}

func (p *Prompt) Render(width int) string {
	return DialogFrame(p.st, width, DialogChrome{Title: p.Title, WrapTitle: true}, func(int) string {
		return ""
	})
}

const (
	SelectorHint = "↑↓ navigate · enter select · esc cancel"
	// QuestionHint is the footer of a question the agent or the host asks.
	QuestionHint = "↑↓ navigate · 1-9 or enter select · esc dismiss"
	// otherAnswerID is the option that lets the user type an answer instead.
	otherAnswerID    = "\x00other"
	otherAnswerLabel = "Type your own answer…"
	questionTitle    = "Question"
	secretDoc        = "The agent never sees this value: it gets a placeholder, and the value is kept in memory only for this session."
	secretHint       = "enter save · esc cancel"
	selectorMaxRows  = 10
)

type Selector struct {
	st       *Styles
	id       string
	title    string
	subtitle string
	items    []DialogItem
	visible  []DialogItem
	query    string
	filter   bool
	cursor   int
	hint     string
	empty    string
	status   string
	maxRows  int
	// body is text shown wrapped above the options, such as a question.
	body string
	// numbered shows options as 1., 2., … and lets the digit keys pick them.
	numbered bool
}

func NewSelector(st *Styles, id, title string, items []DialogItem, filter bool) *Selector {
	s := &Selector{st: st, id: id, title: title, items: items, filter: filter, hint: SelectorHint, maxRows: selectorMaxRows}
	s.Refilter()
	return s
}

// SetBody shows text wrapped above the options.
func (s *Selector) SetBody(body string) {
	s.body = body
}

// SetNumbered numbers the options and lets keys 1 to 9 pick one directly.
func (s *Selector) SetNumbered(numbered bool) {
	s.numbered = numbered
}

func (s *Selector) ID() string {
	return s.id
}

func (s *Selector) Title() string {
	return s.title
}

func (s *Selector) SetTitle(title string) {
	s.title = title
}

func (s *Selector) SetSubtitle(subtitle string) {
	s.subtitle = subtitle
}

func (s *Selector) SetHint(hint string) {
	s.hint = hint
}

func (s *Selector) SetEmpty(empty string) {
	s.empty = empty
}

func (s *Selector) SetStatus(status string) {
	s.status = status
}

func (s *Selector) Filter() bool {
	return s.filter
}

func (s *Selector) Query() string {
	return s.query
}

func (s *Selector) SetQuery(query string) {
	s.query = query
}

func (s *Selector) Refilter() {
	s.refilter()
}

func (s *Selector) Items() []DialogItem {
	return append([]DialogItem(nil), s.items...)
}

func (s *Selector) Visible() []DialogItem {
	return append([]DialogItem(nil), s.visible...)
}

func (s *Selector) Cursor() int {
	return s.cursor
}

func (s *Selector) SetCursor(cursor int) {
	s.cursor = cursor
}

func (s *Selector) SetItems(items []DialogItem) {
	s.items = items
	s.cursor = 0
	s.Refilter()
}

func (s *Selector) SetItemsKeep(items []DialogItem) {
	id := ""
	if item, ok := s.Selected(); ok {
		id = item.ID
	}
	s.items = items
	s.Refilter()
	if id != "" {
		for i, item := range s.visible {
			if item.ID == id {
				s.cursor = i
				return
			}
		}
	}
	if s.cursor >= len(s.visible) {
		s.cursor = max(len(s.visible)-1, 0)
	}
}

func (s *Selector) Selected() (DialogItem, bool) {
	if s.cursor < 0 || s.cursor >= len(s.visible) {
		return DialogItem{}, false
	}
	return s.visible[s.cursor], true
}

func (s *Selector) SetCursorID(id string) {
	for i, item := range s.visible {
		if item.ID == id {
			s.cursor = i
			return
		}
	}
}

func (s *Selector) HandleMsg(msg tea.Msg) DialogAction {
	key, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return ActionNone{}
	}
	item, closed, handled := s.update(key)
	if !handled {
		return ActionNone{}
	}
	if closed {
		return ActionClose{}
	}
	if item != nil {
		return ActionSelect{Kind: s.id, Value: item.ID, Index: s.cursor}
	}
	return ActionNone{}
}

func (s *Selector) update(msg tea.KeyPressMsg) (*DialogItem, bool, bool) {
	km := DefaultDialogKeyMap()
	switch {
	case key.Matches(msg, km.Up):
		s.move(-1)
		return nil, false, true
	case key.Matches(msg, km.Down):
		s.move(1)
		return nil, false, true
	case key.Matches(msg, km.PageUp):
		s.move(-10)
		return nil, false, true
	case key.Matches(msg, km.PageDown):
		s.move(10)
		return nil, false, true
	case key.Matches(msg, km.Select):
		item, ok := s.Selected()
		if !ok {
			return nil, false, true
		}
		return &item, false, true
	case key.Matches(msg, km.Cancel):
		return nil, true, true
	case key.Matches(msg, km.Backspace):
		if !s.filter || s.query == "" {
			return nil, false, false
		}
		runes := []rune(s.query)
		s.query = string(runes[:len(runes)-1])
		s.cursor = 0
		s.Refilter()
		return nil, false, true
	}
	if index, ok := s.digit(msg.Text); ok {
		s.cursor = index
		item := s.visible[index]
		return &item, false, true
	}
	if s.filter && msg.Text != "" {
		s.query += msg.Text
		s.cursor = 0
		s.Refilter()
		return nil, false, true
	}
	return nil, false, false
}

// digit is the option a number key picks in a numbered selector.
func (s *Selector) digit(text string) (int, bool) {
	if !s.numbered || s.filter || len(text) != 1 || text[0] < '1' || text[0] > '9' {
		return 0, false
	}
	index := int(text[0] - '1')
	return index, index < len(s.visible)
}

func (s *Selector) move(delta int) {
	count := len(s.visible)
	if count == 0 {
		s.cursor = 0
		return
	}
	s.cursor = (s.cursor + delta) % count
	if s.cursor < 0 {
		s.cursor += count
	}
}

func (s *Selector) refilter() {
	if !s.filter || s.query == "" {
		s.visible = append([]DialogItem(nil), s.items...)
	} else {
		s.visible = rankSelectorItems(s.query, s.items)
	}
	if s.cursor >= len(s.visible) {
		s.cursor = max(len(s.visible)-1, 0)
	}
}

func rankSelectorItems(query string, items []DialogItem) []DialogItem {
	haystack := make([]string, len(items))
	index := make(map[string][]int, len(items))
	for i, item := range items {
		text := item.Label
		if item.Search != "" {
			text += " " + item.Search
		}
		haystack[i] = text
		index[text] = append(index[text], i)
	}
	matches := RankMatches(query, haystack, len(haystack))
	out := make([]DialogItem, 0, len(matches))
	for _, match := range matches {
		list := index[match]
		if len(list) == 0 {
			continue
		}
		out = append(out, items[list[0]])
		index[match] = list[1:]
	}
	return out
}

func (s *Selector) Render(width int) string {
	st := s.st
	return DialogFrame(st, width, DialogChrome{Title: s.title, Help: s.hint}, func(inner int) string {
		maxRows := s.maxRows
		if maxRows <= 0 {
			maxRows = selectorMaxRows
		}
		reserveCurrent := false
		labelWidth := 0
		for _, item := range s.visible {
			if item.Current {
				reserveCurrent = true
			}
			labelWidth = max(labelWidth, lipgloss.Width(item.Label))
		}
		limit := max(inner*2/5, 1)
		if labelWidth > limit {
			labelWidth = limit
		}
		lines := make([]string, 0, maxRows+8)
		if s.body != "" {
			lines = append(lines, FitBlock(st.Dialog.Text.Bold(true).Width(inner).Render(s.body), inner), "")
		}
		if s.subtitle != "" {
			lines = append(lines, Fit(st.Dialog.Dim.Render(s.subtitle), inner))
		}
		if s.filter {
			field := st.Dialog.Accent.Render("> ")
			if s.query == "" {
				field += st.Dialog.Dim.Render("type to search")
			} else {
				field += st.Dialog.Text.Render(s.query)
			}
			lines = append(lines, Fit(field, inner))
		}
		start := 0
		if s.cursor >= maxRows {
			start = s.cursor - maxRows + 1
		}
		if start > len(s.visible)-maxRows {
			start = max(len(s.visible)-maxRows, 0)
		}
		end := min(start+maxRows, len(s.visible))
		for i := start; i < end; i++ {
			item := s.visible[i]
			if s.numbered {
				item.Label = fmt.Sprintf("%d. %s", i+1, item.Label)
			}
			lines = append(lines, renderSelectorItem(item, i == s.cursor, labelWidth, reserveCurrent, inner, st))
		}
		if len(s.visible) == 0 && s.empty != "" {
			lines = append(lines, Fit(st.Dialog.Dim.Render(s.empty), inner))
		}
		if len(s.visible) > 0 && (len(s.visible) > maxRows || s.filter) {
			lines = append(lines, Fit(st.Dialog.Dim.Render(fmt.Sprintf("(%d/%d)", s.cursor+1, len(s.visible))), inner))
		}
		if item, ok := s.Selected(); ok && item.Doc != "" {
			lines = append(lines, FitBlock(st.Dialog.Dim.Width(inner).Render(item.Doc), inner))
		}
		if s.status != "" {
			lines = append(lines, Fit(st.Dialog.Dim.Render(s.status), inner))
		}
		return strings.Join(lines, "\n")
	})
}

func renderSelectorItem(item DialogItem, selected bool, labelWidth int, reserveCurrent bool, width int, st *Styles) string {
	arrow := "  "
	if selected {
		arrow = "→ "
	}
	check := ""
	if reserveCurrent {
		if item.Current {
			check = "✓ "
		} else {
			check = "  "
		}
	}
	value := item.Value
	if value == "" {
		value = item.Detail
	}
	label := item.Label
	if pad := labelWidth - lipgloss.Width(label); pad > 0 {
		label += strings.Repeat(" ", pad)
	}
	gap := strings.Repeat(" ", ColumnGap)
	if selected {
		row := arrow + check + label
		if value != "" {
			row += gap + value
		}
		if item.Tag != "" {
			row += gap + item.Tag
		}
		return st.Dialog.Selected.Width(width).Render(Fit(row, width))
	}
	row := arrow
	if check != "" {
		if item.Current {
			row += st.Dialog.Success.Render(check)
		} else {
			row += check
		}
	}
	row += st.Dialog.Text.Render(label)
	if value != "" {
		row += gap + st.Dialog.Dim.Render(value)
	}
	if item.Tag != "" {
		row += gap + st.Dialog.Muted.Render(item.Tag)
	}
	return Fit(row, width)
}

func DialogItemsFromStrings(values []string) []DialogItem {
	items := make([]DialogItem, 0, len(values))
	for _, value := range values {
		items = append(items, DialogItem{ID: value, Label: value})
	}
	return items
}
