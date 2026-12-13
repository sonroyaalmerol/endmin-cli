package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/chat"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/dialog"
)

const (
	dialogModel    = "model"
	dialogEffort   = "effort"
	dialogSettings = "settings"
	dialogScoped   = "scoped"
	dialogResume   = "resume"
	dialogStage    = "stage"
	dialogChoose   = "choose"
	dialogAsk      = "ask"
	dialogUI       = "ui"
	permissionID   = "permission:"
)

type selectorItem = dialog.Item

type pickState struct {
	onPick func(selectorItem) tea.Cmd
	keep   bool
	keys   func(string) (tea.Cmd, bool)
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

func selectorItemsFromStrings(values []string) []selectorItem {
	return dialog.ItemsFromStrings(values)
}

func (a *app) topSelector() *dialog.Selector {
	sel, _ := a.overlay.Top().(*dialog.Selector)
	return sel
}

func (a *app) selectorByID(id string) *dialog.Selector {
	sel, _ := a.overlay.Get(id).(*dialog.Selector)
	return sel
}

func (a *app) selectorByTitlePrefix(prefix string) *dialog.Selector {
	for i := a.overlay.Len() - 1; i >= 0; i-- {
		sel, ok := a.overlay.At(i).(*dialog.Selector)
		if ok && strings.HasPrefix(sel.Title(), prefix) {
			return sel
		}
	}
	return nil
}

func (a *app) promptPending() bool {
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

func (a *app) choose(title string, items []selectorItem, filter bool, onPick func(selectorItem) tea.Cmd) {
	a.chooseDialog(dialogChoose, title, items, filter, false, onPick)
}

func (a *app) chooseKeep(title string, items []selectorItem, filter bool, onPick func(selectorItem) tea.Cmd) {
	a.chooseDialog(dialogChoose, title, items, filter, true, onPick)
}

func (a *app) chooseKeepID(id, title string, items []selectorItem, filter bool, onPick func(selectorItem) tea.Cmd) {
	a.chooseDialog(id, title, items, filter, true, onPick)
}

func (a *app) chooseDialog(id, title string, items []selectorItem, filter, keep bool, onPick func(selectorItem) tea.Cmd) {
	if a.promptPending() {
		a.notice("warning", "finish the pending prompt first")
		return
	}
	a.overlay.Clear()
	a.pick = pickState{onPick: onPick, keep: keep}
	a.overlay.Push(dialog.NewSelector(&a.st, id, title, items, filter))
}

func (a *app) ask(prompt string, secret bool, initial string, onSubmit func(string) tea.Cmd) {
	a.openAsk(askState{prompt: prompt, secret: secret, onSubmit: onSubmit}, initial)
}

func (a *app) openAsk(state askState, initial string) tea.Cmd {
	if a.promptPending() {
		a.notice("warning", "finish the pending prompt first")
		return nil
	}
	a.overlay.Clear()
	a.pick = pickState{}
	a.askSpec = askHooks{draft: a.ed.value(), onSubmit: state.onSubmit, onCancel: state.onCancel}
	d := dialog.NewAsk(&a.st, dialogAsk, state.prompt, state.secret)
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

func (a *app) cancelDialog() {
	a.pick = pickState{}
	a.overlay.Pop()
	a.resumeQueued()
}

func (a *app) cancelAsk() tea.Cmd {
	hooks := a.askSpec
	a.clearAsk()
	a.ed.mask = false
	a.ed.kill = ""
	a.ed.setPlaceholder(editorPlaceholder)
	a.ed.setValue(hooks.draft)
	a.comp.close()
	if hooks.onCancel != nil {
		return hooks.onCancel()
	}
	return nil
}

func (a *app) submitAsk(value string) tea.Cmd {
	hooks := a.askSpec
	a.clearAsk()
	a.ed.mask = false
	a.ed.kill = ""
	a.ed.setPlaceholder(editorPlaceholder)
	a.ed.setValue(hooks.draft)
	a.comp.close()
	if hooks.onSubmit != nil {
		return hooks.onSubmit(value)
	}
	return nil
}

func (a *app) clearAsk() {
	a.askSpec = askHooks{}
	a.overlay.Pop()
}

func (a *app) dialogKey(top dialog.Dialog, msg tea.KeyPressMsg) tea.Cmd {
	key := msg.String()
	if sel, ok := top.(*dialog.Selector); ok {
		if key == "ctrl+s" && (sel.ID() == dialogModel || sel.ID() == dialogEffort) {
			return a.saveSelectorDefault()
		}
		if key == "tab" && sel.ID() == dialogResume {
			a.toggleResumeScope()
			return nil
		}
		if key == "esc" && strings.HasPrefix(sel.ID(), permissionID) {
			if prompt, ok := a.currentPermission(); ok {
				if _, rejected := rejectOption(prompt); !rejected {
					return nil
				}
			}
		}
		if key == "ctrl+c" {
			if strings.HasPrefix(sel.ID(), permissionID) {
				prompt, ok := a.currentPermission()
				if !ok {
					return a.ctrlC()
				}
				if _, ok := rejectOption(prompt); !ok {
					return a.ctrlC()
				}
			}
			a.overlay.Pop()
			return a.closedDialog(top)
		}
		if a.pick.keys != nil {
			if cmd, handled := a.pick.keys(key); handled {
				return cmd
			}
		}
		return a.applyDialogAction(top, a.overlay.HandleMsg(msg))
	}
	action := top.HandleMsg(msg)
	if _, ok := action.(dialog.ActionNone); ok {
		if key == "enter" || key == "esc" {
			return nil
		}
		cmd := a.ed.update(msg)
		a.refreshCompletion()
		return cmd
	}
	return a.applyDialogAction(top, action)
}

func (a *app) applyDialogAction(closed dialog.Dialog, action dialog.Action) tea.Cmd {
	switch value := action.(type) {
	case dialog.ActionClose:
		return a.closedDialog(closed)
	case dialog.ActionSelect:
		return a.selectedDialog(closed, value)
	case dialog.ActionAnswer:
		return a.answeredDialog(value)
	case dialog.ActionCmd:
		return value.Cmd
	}
	return nil
}

func (a *app) closedDialog(closed dialog.Dialog) tea.Cmd {
	id := closed.ID()
	switch {
	case strings.HasPrefix(id, permissionID):
		return a.rejectPermission()
	case id == dialogAsk:
		return a.cancelAsk()
	case strings.HasPrefix(id, dialogUI+":"):
		request, ok := a.currentUI(id)
		if !ok {
			return nil
		}
		a.releaseUI()
		a.showUI()
		return a.respondUI(request, "", false)
	case id == dialogResume:
		a.pick = pickState{}
		a.resumeQueued()
		if prompt := a.takePickPrompt(); prompt != "" {
			return a.submit(prompt, false)
		}
		return nil
	default:
		a.pick = pickState{}
		a.resumeQueued()
		return nil
	}
}

func (a *app) selectedDialog(closed dialog.Dialog, action dialog.ActionSelect) tea.Cmd {
	id := closed.ID()
	switch {
	case strings.HasPrefix(id, permissionID):
		prompt, ok := a.currentPermission()
		a.overlay.Pop()
		a.nextPermission()
		if !ok {
			return nil
		}
		return a.respondPermission(prompt.RequestID, action.Value)
	case strings.HasPrefix(id, dialogUI+":"):
		request, ok := a.currentUI(id)
		a.overlay.Pop()
		a.releaseUI()
		a.showUI()
		if !ok {
			return nil
		}
		return a.respondUI(request, action.Value, true)
	case id == dialogModel:
		a.overlay.Pop()
		return a.applyModel(action.Value)
	case id == dialogEffort:
		a.overlay.Pop()
		return a.applyEffort(action.Value)
	case id == dialogResume:
		a.overlay.Pop()
		a.pick = pickState{}
		sel, _ := closed.(*dialog.Selector)
		item, ok := sel.Selected()
		if !ok {
			a.resumeQueued()
			return nil
		}
		if strings.HasSuffix(item.Label, inUseSuffix) && item.ID != a.journalPath() {
			a.resumeQueued()
			a.notice("error", "session is open in another endmin-cli")
			return a.commitCmd()
		}
		a.resumeQueued()
		cmd := a.resumeFrom(item.ID)
		if prompt := a.takePickPrompt(); prompt != "" {
			return tea.Batch(cmd, a.submit(prompt, false))
		}
		return cmd
	}
	sel, ok := closed.(*dialog.Selector)
	if !ok {
		return nil
	}
	item, has := sel.Selected()
	if !has {
		item = dialog.Item{ID: action.Value}
	}
	onPick := a.pick.onPick
	keep := a.pick.keep
	if onPick == nil {
		return nil
	}
	if !keep {
		a.overlay.Pop()
		a.pick = pickState{}
		a.resumeQueued()
	}
	return onPick(item)
}

func (a *app) answeredDialog(action dialog.ActionAnswer) tea.Cmd {
	switch action.ID {
	case dialogAsk:
		if action.Cancel {
			return a.cancelAsk()
		}
		return a.submitAsk(action.Value)
	}
	if strings.HasPrefix(action.ID, dialogUI+":") {
		request, ok := a.currentUI(action.ID)
		a.overlay.Pop()
		a.releaseUI()
		a.showUI()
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

func (a *app) resumeQueued() {
	if a.overlay.Len() > 0 {
		return
	}
	if len(a.perms) > 0 {
		a.showPermission()
		return
	}
	a.showUI()
}

func (a *app) saveSelectorDefault() tea.Cmd {
	sel := a.topSelector()
	if sel == nil {
		return nil
	}
	item, ok := sel.Selected()
	if !ok {
		return nil
	}
	kind := sel.ID()
	a.overlay.Pop()
	key := "default.model"
	var apply tea.Cmd
	if kind == dialogEffort {
		key = "default.effort"
		apply = a.applyEffort(item.ID)
	} else {
		apply = a.applyModel(item.ID)
	}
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

func (a *app) openModelSelector() {
	sel := dialog.NewSelector(&a.st, dialogModel, modelSelectorTitle, a.modelSelectorItems(), true)
	a.overlay.Push(sel)
	sel.SetHint(modelSelectorHint)
	sel.SetEmpty(a.modelSelectorEmpty())
	sel.SetCursorID(a.model)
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
	sel := dialog.NewSelector(&a.st, dialogEffort, "Thinking", items, false)
	a.overlay.Push(sel)
	sel.SetCursorID(a.effort)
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

func (a *app) currentPermission() (permissionPromptData, bool) {
	if a.permPrompt != nil {
		return *a.permPrompt, true
	}
	if len(a.perms) == 0 {
		return permissionPromptData{}, false
	}
	return a.perms[0], true
}

func (a *app) queuePermission(prompt permissionPromptData) {
	a.perms = append(a.perms, prompt)
	if a.overlay.Len() == 0 {
		a.showPermission()
	}
}

func (a *app) showPermission() {
	if len(a.perms) == 0 {
		a.permPrompt = nil
		return
	}
	prompt := a.perms[0]
	items := make([]selectorItem, 0, len(prompt.Options))
	for _, option := range prompt.Options {
		items = append(items, selectorItem{ID: option.OptionID, Label: option.Name, Detail: option.Kind})
	}
	a.permPrompt = &prompt
	a.overlay.Push(dialog.NewSelector(&a.st, permissionID+prompt.RequestID, chat.ToolTitle(prompt.ToolCall), items, false))
}

func (a *app) nextPermission() {
	if len(a.perms) > 0 {
		a.perms = a.perms[1:]
	}
	a.permPrompt = nil
	if len(a.perms) > 0 {
		a.showPermission()
		return
	}
	a.showUI()
}

func (a *app) rejectPermission() tea.Cmd {
	prompt, ok := a.currentPermission()
	a.overlay.Pop()
	a.nextPermission()
	if !ok {
		return nil
	}
	option, ok := rejectOption(prompt)
	if !ok {
		return nil
	}
	return a.respondPermission(prompt.RequestID, option.OptionID)
}

func (a *app) resolvePermission(requestID string) {
	kept := a.perms[:0]
	for _, prompt := range a.perms {
		if prompt.RequestID != requestID {
			kept = append(kept, prompt)
		}
	}
	a.perms = kept
	if a.permPrompt != nil && a.permPrompt.RequestID == requestID {
		a.overlay.Pop()
		a.permPrompt = nil
		a.resumeQueued()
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
	if a.overlay.Len() > 0 || a.uiActive != nil {
		a.uiQueue = append(a.uiQueue, request)
		return
	}
	a.showUIRequest(request)
}

func (a *app) showUI() {
	if len(a.uiQueue) == 0 || a.overlay.Len() > 0 || a.uiActive != nil {
		return
	}
	request := a.uiQueue[0]
	a.uiQueue = a.uiQueue[1:]
	a.showUIRequest(request)
}

func (a *app) showUIRequest(request uiRequestData) {
	id := dialogUI + ":" + request.RequestID
	a.uiActive = &request
	switch request.Kind {
	case "editor":
		a.uiDraft = a.ed.value()
		a.ed.setValue(request.Content)
		a.refreshCompletion()
		p := dialog.NewPrompt(&a.st, id, request.Title)
		p.Value = a.ed.value
		a.overlay.Push(p)
	default:
		a.overlay.Push(dialog.NewSelector(&a.st, id, request.Title, selectorItemsFromStrings(request.Options), false))
	}
}

func (a *app) currentUI(id string) (uiRequestData, bool) {
	if a.uiActive == nil || id != dialogUI+":"+a.uiActive.RequestID {
		return uiRequestData{}, false
	}
	return *a.uiActive, true
}

func (a *app) releaseUI() {
	if a.uiActive == nil {
		return
	}
	if a.uiActive.Kind == "editor" {
		a.ed.setValue(a.uiDraft)
		a.uiDraft = ""
		a.refreshCompletion()
	}
	a.uiActive = nil
}

func (a *app) respondUI(request uiRequestData, value string, ok bool) tea.Cmd {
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
