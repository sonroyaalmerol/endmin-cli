package tui

import (
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/workflow"
)

var localCommands = []string{"/model", "/thinking", "/effort", "/scoped-models", "/stage-models", "/new", "/resume", "/session", "/settings", "/driver", "/providers", "/login", "/logout", "/name", "/export", "/copy", "/reload", "/hotkeys", "/quit", "/exit"}

var hotkeyLines = []string{
	"enter send • shift+enter or ctrl+j newline",
	"esc abort • ctrl+c clear or quit • ctrl+d quit",
	"ctrl+l model • ctrl+shift+p next model • shift+tab effort",
	"in /model or /effort: ctrl+s save as default",
	"ctrl+o tools • ctrl+t thinking • ctrl+z suspend",
	"up/down history • ctrl+g external editor",
	"/model • /thinking • /effort • /scoped-models • /stage-models • /settings",
	"/driver • /providers • /login • /logout • /reload • /hotkeys",
	"/name • /export • /copy • /session • /resume • /new • /quit",
}

func commandList() []string {
	commands := append([]string(nil), localCommands...)
	for _, name := range workflow.Commands() {
		commands = append(commands, "/"+name)
	}
	return commands
}

func workflowCommand(text string) (string, bool) {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return "", false
	}
	for _, name := range workflow.Commands() {
		if fields[0] == "/"+name {
			return fields[0], true
		}
	}
	return "", false
}

func localCommand(text string) (string, string, bool) {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return "", "", false
	}
	name := fields[0]
	for _, candidate := range localCommands {
		if candidate == name {
			return name, strings.TrimSpace(strings.TrimPrefix(text, name)), true
		}
	}
	return "", "", false
}

func hotkeysText() string {
	return strings.Join(hotkeyLines, "\n")
}
