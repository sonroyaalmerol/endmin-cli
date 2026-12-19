package app

import (
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/core"
)

type commandDef struct {
	name string
	desc string
}

var localCommands = []commandDef{
	{name: "/model", desc: "choose the model"},
	{name: "/thinking", desc: "choose the thinking effort"},
	{name: "/effort", desc: "choose the thinking effort"},
	{name: "/scoped-models", desc: "configure primary and scoped task model pools"},
	{name: "/new", desc: "start a new session"},
	{name: "/resume", desc: "resume a previous session"},
	{name: "/session", desc: "show session info"},
	{name: "/setup", desc: "set up models, GitHub, other devices and more"},
	{name: "/settings", desc: "edit settings"},
	{name: "/providers", desc: "show provider status"},
	{name: "/account", desc: "choose the account of a provider"},
	{name: "/usage", desc: "see how much each provider has left, and when it resets"},
	{name: "/login", desc: "store a provider API key"},
	{name: "/logout", desc: "remove a stored API key"},
	{name: "/update-agy", desc: "install or update the agy CLI"},
	{name: "/name", desc: "name the session"},
	{name: "/export", desc: "export the transcript"},
	{name: "/copy", desc: "copy the last reply"},
	{name: "/reload", desc: "reload settings and models"},
	{name: "/daemon", desc: "manage the daemon (status, restart, stop, logs)"},
	{name: "/hindsight", desc: "list and edit learned tool-call rules (list, on, off, warn, refuse, rm)"},
	{name: "/hotkeys", desc: "show keyboard shortcuts"},
	{name: "/metrics", desc: "open token and cost metrics dashboard"},
	{name: "/mouse", desc: "toggle mouse clicks"},
	{name: "/quit", desc: "quit endmin"},
	{name: "/exit", desc: "quit endmin"},
}

type blockRow struct {
	mark   string
	label  string
	value  string
	good   bool
	accent bool
}

// command is what can be typed after a slash.
type command struct{ name, desc string }

func commandList() []command {
	commands := make([]command, 0, len(localCommands))
	for _, local := range localCommands {
		commands = append(commands, command(local))
	}
	for _, name := range core.Commands() {
		item := command{name: "/" + name}
		switch item.name {
		case switchWorkflowSlash:
			item.desc = switchWorkflowDesc
		case secretsSlash:
			item.desc = secretsDesc
		case instructionsSlash:
			item.desc = instructionsDesc
		case memorySlash:
			item.desc = memoryDesc
		case skillsSlash:
			item.desc = skillsDesc
		case undoSlash:
			item.desc = undoDesc
		case redoSlash:
			item.desc = redoDesc
		case gitInitSlash:
			item.desc = gitInitDesc
		case awaySlash:
			item.desc = awayDesc
		case changesSlash:
			item.desc = changesDesc
		}
		commands = append(commands, item)
	}
	return commands
}

// skillDescRunes bounds how much of a skill's description the list shows.
const skillDescRunes = 80

// withSkills adds the skills the user can run to commands.
func withSkills(commands []command, skills []core.SkillCommand) []command {
	for _, s := range skills {
		desc := "skill: " + s.Description
		if runes := []rune(desc); len(runes) > skillDescRunes {
			desc = string(runes[:skillDescRunes-1]) + "…"
		}
		commands = append(commands, command{name: "/" + s.Name, desc: desc})
	}
	return commands
}

func workflowCommand(text string) (string, bool) {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return "", false
	}
	for _, name := range core.Commands() {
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
