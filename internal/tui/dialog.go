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
	onSubmit func(string) tea.Cmd
	draft    string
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
	if a.uiReq != nil || a.selKind == selPermission || a.selKind == selUI {
		a.notice("warning", "finish the pending prompt first")
		return
	}
	if a.dlg == nil {
		a.dlg = &dialog{}
	}
	a.dlg.ask = &askState{prompt: prompt, secret: secret, onSubmit: onSubmit, draft: a.ed.value()}
	a.sel = nil
	a.selKind = selNone
	a.comp.close()
	a.ed.mask = secret
	a.ed.setValue(initial)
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
	a.ed.setValue(ask.draft)
	a.comp.close()
	return nil
}

func (a *app) submitAsk(ask *askState) tea.Cmd {
	value := a.ed.value()
	a.dlg = nil
	a.ed.mask = false
	a.ed.kill = ""
	a.ed.setValue(ask.draft)
	a.comp.close()
	return ask.onSubmit(value)
}
