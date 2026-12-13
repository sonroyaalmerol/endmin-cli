package tui

import tea "charm.land/bubbletea/v2"

type dialog struct {
	onPick func(selectorItem) tea.Cmd
	ask    *askState
	keys   func(key string) (tea.Cmd, bool)
	keep   bool
}

type askState struct {
	prompt   string
	secret   bool
	doc      string
	hint     string
	onSubmit func(string) tea.Cmd
	onCancel func() tea.Cmd
	validate func(string) error
	draft    string
	err      string
}

type configResultMsg struct {
	level string
	text  string
	next  func() tea.Cmd
}

func (a *app) choose(title string, items []selectorItem, filter bool, onPick func(selectorItem) tea.Cmd) {
	a.chooseDialog(title, items, filter, false, onPick)
}

func (a *app) chooseKeep(title string, items []selectorItem, filter bool, onPick func(selectorItem) tea.Cmd) {
	a.chooseDialog(title, items, filter, true, onPick)
}

func (a *app) chooseDialog(title string, items []selectorItem, filter, keep bool, onPick func(selectorItem) tea.Cmd) {
	if a.uiReq != nil || a.selKind == selPermission || a.selKind == selUI {
		a.notice("warning", "finish the pending prompt first")
		return
	}
	a.dlg = &dialog{onPick: onPick, keep: keep}
	a.sel = newSelector(title, items, filter)
	a.selKind = selDialog
}

func (a *app) ask(prompt string, secret bool, initial string, onSubmit func(string) tea.Cmd) {
	a.openAsk(askState{prompt: prompt, secret: secret, onSubmit: onSubmit}, initial)
}

func (a *app) openAsk(state askState, initial string) tea.Cmd {
	if a.uiReq != nil || a.selKind == selPermission || a.selKind == selUI {
		a.notice("warning", "finish the pending prompt first")
		return nil
	}
	if a.dlg == nil {
		a.dlg = &dialog{}
	}
	state.draft = a.ed.value()
	a.dlg.ask = &state
	a.sel = nil
	a.selKind = selNone
	a.comp.close()
	a.ed.mask = state.secret
	a.ed.setPlaceholder("")
	a.ed.setValue(initial)
	return nil
}

func (a *app) cancelDialog() {
	a.dlg = nil
	a.closeSelector()
}

func (a *app) cancelAsk() tea.Cmd {
	ask := a.dlg.ask
	a.dlg = nil
	a.ed.mask = false
	a.ed.kill = ""
	a.ed.setPlaceholder(editorPlaceholder)
	a.ed.setValue(ask.draft)
	a.comp.close()
	if ask.onCancel != nil {
		return ask.onCancel()
	}
	return nil
}

func (a *app) submitAsk(ask *askState) tea.Cmd {
	value := a.ed.value()
	if ask.validate != nil {
		if err := ask.validate(value); err != nil {
			ask.err = err.Error()
			return nil
		}
	}
	a.dlg = nil
	a.ed.mask = false
	a.ed.kill = ""
	a.ed.setPlaceholder(editorPlaceholder)
	a.ed.setValue(ask.draft)
	a.comp.close()
	return ask.onSubmit(value)
}
