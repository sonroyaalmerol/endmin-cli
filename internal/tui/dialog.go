package tui

import (
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/chat"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/dialog"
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

type selectorItem = dialog.Item

type pickState struct {
	onPick func(selectorItem) tea.Cmd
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

func selectorItemsFromStrings(values []string) []selectorItem {
	return dialog.ItemsFromStrings(values)
}

func (a *ui) topSelector() *dialog.Selector {
	sel, _ := a.overlay.Top().(*dialog.Selector)
	return sel
}

func (a *ui) selectorByID(id string) *dialog.Selector {
	sel, _ := a.overlay.Get(id).(*dialog.Selector)
	return sel
}

func (a *ui) selectorByTitlePrefix(prefix string) *dialog.Selector {
	for i := a.overlay.Len() - 1; i >= 0; i-- {
		sel, ok := a.overlay.At(i).(*dialog.Selector)
		if ok && strings.HasPrefix(sel.Title(), prefix) {
			return sel
		}
	}
	return nil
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

func (a *ui) choose(title string, items []selectorItem, filter bool, onPick func(selectorItem) tea.Cmd) {
	a.chooseDialog(dialogChoose, title, items, filter, false, onPick)
}

func (a *ui) chooseKeep(title string, items []selectorItem, filter bool, onPick func(selectorItem) tea.Cmd) {
	a.chooseDialog(dialogChoose, title, items, filter, true, onPick)
}

func (a *ui) chooseKeepID(id, title string, items []selectorItem, filter bool, onPick func(selectorItem) tea.Cmd) {
	a.chooseDialog(id, title, items, filter, true, onPick)
}

func (a *ui) chooseDialog(id, title string, items []selectorItem, filter, keep bool, onPick func(selectorItem) tea.Cmd) {
	if a.promptPending() {
		a.notice("warning", "finish the pending prompt first")
		return
	}
	a.overlay.Clear()
	a.pick = pickState{onPick: onPick, keep: keep}
	a.overlay.Push(dialog.NewSelector(&a.st, id, title, items, filter))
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

func (a *ui) cancelDialog() {
	a.pick = pickState{}
	if top := a.overlay.Top(); top != nil {
		a.overlay.Remove(top.ID())
	}
	a.dialogRemoved()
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

func (a *ui) dialogKey(top dialog.Dialog, msg tea.KeyPressMsg) tea.Cmd {
	km := a.keys
	if sel, ok := top.(*dialog.Selector); ok {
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
	if _, ok := action.(dialog.ActionNone); ok {
		if key.Matches(msg, km.Dialog.Select, km.Dialog.Cancel) {
			return nil
		}
		cmd := a.ed.update(msg)
		a.refreshCompletion()
		return cmd
	}
	return a.applyDialogAction(top, action)
}

func (a *ui) applyDialogAction(closed dialog.Dialog, action dialog.Action) tea.Cmd {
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

func (a *ui) closedDialog(closed dialog.Dialog) tea.Cmd {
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

func (a *ui) selectedDialog(closed dialog.Dialog, action dialog.ActionSelect) tea.Cmd {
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
	case id == dialogResume:
		a.removeDialog(id)
		a.pick = pickState{}
		sel, _ := closed.(*dialog.Selector)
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
		a.pick = pickState{}
		a.removeDialog(id)
	}
	return onPick(item)
}

func (a *ui) answeredDialog(action dialog.ActionAnswer) tea.Cmd {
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
	if err := svc.SetChain(role.Primary.String(), next); err != nil {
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
	sel := dialog.NewSelector(&a.st, dialogModel, modelSelectorTitle, a.modelSelectorItems(), true)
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

func (a *ui) effortChoices() []string {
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

func (a *ui) openEffortSelector() {
	items := selectorItemsFromStrings(a.effortChoices())
	sel := dialog.NewSelector(&a.st, dialogEffort, "Thinking", items, false)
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
	items := make([]selectorItem, 0, len(prompt.Options))
	for _, option := range prompt.Options {
		items = append(items, selectorItem{ID: option.OptionID, Label: option.Name, Detail: option.Kind})
	}
	a.permPrompt = &prompt
	a.overlay.Push(dialog.NewSelector(&a.st, permissionID+prompt.RequestID, chat.ToolTitle(prompt.ToolCall), items, false))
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
	if a.uiActive.Kind == "editor" {
		a.ed.setValue(a.uiDraft)
		a.uiDraft = ""
		a.refreshCompletion()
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
