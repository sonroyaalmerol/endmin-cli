package tui

import (
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/workflow"
)

type commandDef struct {
	name     string
	desc     string
	needsArg bool
}

var localCommands = []commandDef{
	{name: "/model", desc: "choose the model"},
	{name: "/thinking", desc: "choose the thinking effort"},
	{name: "/effort", desc: "choose the thinking effort"},
	{name: "/scoped-models", desc: "pick the models to cycle"},
	{name: "/stage-models", desc: "edit per-stage model chains"},
	{name: "/new", desc: "start a new session"},
	{name: "/resume", desc: "resume a previous session"},
	{name: "/session", desc: "show session info"},
	{name: "/settings", desc: "edit settings"},
	{name: "/driver", desc: "choose the driver"},
	{name: "/providers", desc: "show provider status"},
	{name: "/login", desc: "store a provider API key"},
	{name: "/logout", desc: "remove a stored API key"},
	{name: "/name", desc: "name the session"},
	{name: "/export", desc: "export the transcript"},
	{name: "/copy", desc: "copy the last reply"},
	{name: "/reload", desc: "reload settings and models"},
	{name: "/hotkeys", desc: "show keyboard shortcuts"},
	{name: "/quit", desc: "quit endmin"},
	{name: "/exit", desc: "quit endmin"},
}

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

func commandList() []compItem {
	commands := make([]compItem, 0, len(localCommands))
	for _, command := range localCommands {
		commands = append(commands, compItem{name: command.name, desc: command.desc})
	}
	for _, name := range workflow.Commands() {
		commands = append(commands, compItem{name: "/" + name})
	}
	return commands
}

func exactCommand(text string) (string, bool) {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return "", false
	}
	name := fields[0]
	for _, command := range commandList() {
		if command.name == name {
			return name, true
		}
	}
	return "", false
}

func commandNeedsArg(name string) bool {
	for _, command := range localCommands {
		if command.name == name {
			return command.needsArg
		}
	}
	return false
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
	for _, command := range localCommands {
		if command.name == name {
			return name, strings.TrimSpace(strings.TrimPrefix(text, name)), true
		}
	}
	return "", "", false
}

func hotkeysText() string {
	return strings.Join(hotkeyLines, "\n")
}
