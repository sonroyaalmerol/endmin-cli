package tui

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/workflow"
)

const (
	teaKeyTab = tea.KeyTab
	teaKeyEsc = tea.KeyEscape
)

func TestCommandList(t *testing.T) {
	commands := commandNames(commandList())
	if !slices.Contains(commands, "/model") || !slices.Contains(commands, "/quit") {
		t.Fatalf("missing local commands: %v", commands)
	}
	for _, command := range workflow.Commands() {
		if !slices.Contains(commands, "/"+command) {
			t.Fatalf("missing workflow command %q", "/"+command)
		}
	}
}

func TestLocalCommand(t *testing.T) {
	cases := []struct {
		text string
		name string
		arg  string
		ok   bool
	}{
		{"/model fast", "/model", "fast", true},
		{"/quit", "/quit", "", true},
		{"/workflow", "", "", false},
		{"hello", "", "", false},
		{"", "", "", false},
	}
	for _, tc := range cases {
		name, arg, ok := localCommand(tc.text)
		if name != tc.name || arg != tc.arg || ok != tc.ok {
			t.Fatalf("localCommand(%q) = %q %q %v", tc.text, name, arg, ok)
		}
	}
}

func TestWorkflowCommand(t *testing.T) {
	if name, ok := workflowCommand("/workflow-next"); !ok || name != "/workflow-next" {
		t.Fatalf("workflowCommand = %q %v", name, ok)
	}
	if _, ok := workflowCommand("/model"); ok {
		t.Fatal("/model is a local command")
	}
	if _, ok := workflowCommand("workflow-next"); ok {
		t.Fatal("workflow commands need the leading slash")
	}
}

func TestHotkeysText(t *testing.T) {
	text := hotkeysText()
	if !strings.Contains(text, "ctrl+o") || !strings.Contains(text, "/model") {
		t.Fatalf("hotkeys = %q", text)
	}
}
