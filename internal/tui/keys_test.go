package tui

import (
	"testing"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
)

var _ help.KeyMap = KeyMap{}

func TestDefaultKeyMapMatches(t *testing.T) {
	km := DefaultKeyMap()
	cases := []struct {
		msg     tea.KeyPressMsg
		binding key.Binding
	}{
		{tea.KeyPressMsg{Code: tea.KeyEscape}, km.Global.Interrupt},
		{tea.KeyPressMsg{Code: tea.KeyEnter}, km.Editor.Submit},
		{tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModAlt}, km.Global.FollowUp},
		{tea.KeyPressMsg{Code: 'q', Mod: tea.ModCtrl}, km.Global.FollowUp},
		{tea.KeyPressMsg{Code: tea.KeyUp, Mod: tea.ModAlt}, km.Global.Dequeue},
		{tea.KeyPressMsg{Code: 'q', Mod: tea.ModAlt}, km.Global.Dequeue},
		{tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl}, km.Global.ExpandTools},
		{tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl}, km.Global.ToggleThinking},
		{tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}, km.Global.CycleEffort},
		{tea.KeyPressMsg{Code: tea.KeyUp}, km.Editor.HistoryPrev},
		{tea.KeyPressMsg{Code: tea.KeyDown}, km.Completer.Next},
		{tea.KeyPressMsg{Code: tea.KeySpace}, km.Dialog.Space},
		{tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl}, km.Dialog.Save},
	}
	for _, c := range cases {
		if !key.Matches(c.msg, c.binding) {
			t.Fatalf("%v did not match its binding", c.msg)
		}
	}
	if key.Matches(tea.KeyPressMsg{Code: 'q'}, km.Global.Interrupt) {
		t.Fatal("an unrelated key matched interrupt")
	}
}
