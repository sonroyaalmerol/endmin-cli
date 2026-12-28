package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings/agy"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/hindsight"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/chatlog"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/dashboard"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/modelrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/overlay"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/pages"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

type commandDef struct {
	name string
	desc string
}

var localCommands = []commandDef{
	{name: "/model", desc: "switch the model, or set the saved models of home, workflows and workers"},
	{name: "/thinking", desc: "choose the thinking effort"},
	{name: "/effort", desc: "choose the thinking effort"},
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
	{name: "/context", desc: "inspect the latest prompt, reply limit and repeated reads"},
	{name: "/trace", desc: "show recent model, tool and workflow events"},
	{name: "/metrics", desc: "open token and cost metrics dashboard"},
	{name: "/mouse", desc: "toggle mouse clicks"},
	{name: "/quit", desc: "quit endmin"},
	{name: "/exit", desc: "quit endmin"},
}

// command is what can be typed after a slash.
type command struct{ name, desc string }

func commandList(cwd string) []command {
	commands := make([]command, 0, len(localCommands))
	for _, local := range localCommands {
		commands = append(commands, command(local))
	}
	for _, name := range core.Commands() {
		item := command{name: "/" + name}
		switch item.name {
		case stopSlash:
			item.desc = stopDesc
		case leasesSlash:
			item.desc = leasesDesc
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
	for _, t := range core.WorkflowsIn(cwd) {
		commands = append(commands, command{name: "/" + t.Name, desc: fmt.Sprintf(startWorkflowFmt, t.Title, strings.ToLower(strings.TrimSuffix(t.Description, ".")))})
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

func (a *App) configUnavailable() Cmd {
	a.notice(levelWarning, "settings are not available")
	return nil
}

func validateSetting(key, value string, models []modelrow.Row) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	switch key {
	case "default.effort":
		if !slices.Contains(spec.Efforts, value) {
			return "", fmt.Errorf("default.effort must be one of %s", strings.Join(spec.Efforts, ", "))
		}
	}
	return "", nil
}

func overrideFlag(key string) string {
	for name, mapped := range settings.StartupMapping() {
		if mapped == key {
			return "--" + name
		}
	}
	return ""
}

func (a *App) settingValue(key string) string {
	svc := a.opts.Config
	if svc == nil {
		return ""
	}
	entries, err := svc.Settings()
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		if entry.Key == key {
			return entry.Value
		}
	}
	return ""
}

func (a *App) reloadCommand() Cmd {
	a.models = nil
	a.rows = nil
	cmds := []Cmd{a.loadModels()}
	if svc := a.opts.Config; svc != nil {
		entries, err := svc.Settings()
		if err != nil {
			a.notice(levelError, "reload: "+err.Error())
			return nil
		}
		for _, entry := range entries {
			switch entry.Key {
			case "tui.mouse":
				a.setMouse(entry.Value != "off")
			}
		}
	}
	a.notice("info", "reloaded")
	return Batch(cmds...)
}

const (
	agyProvider        = "antigravity"
	loginAPIKey        = "api-key"
	providersPrefix    = "providers: "
	scopedModelsPrefix = "scoped models: "
)

func providerSourceText(status settings.ProviderStatus) string {
	if !status.Configured {
		if status.EnvVar != "" {
			return "not configured ($" + status.EnvVar + ")"
		}
		return "not configured"
	}
	switch status.Source {
	case "secret":
		return "stored"
	case "env":
		if status.EnvVar != "" {
			return "env ($" + status.EnvVar + ")"
		}
		return "env"
	case "file":
		return "file"
	}
	return "configured"
}

func providerStatusValue(status settings.ProviderStatus) string {
	if !status.Configured {
		return "• not configured"
	}
	return "✓ " + providerSourceText(status)
}

func sortProviderStatuses(statuses []settings.ProviderStatus) {
	slices.SortStableFunc(statuses, func(left, right settings.ProviderStatus) int {
		switch {
		case left.Configured == right.Configured:
			return 0
		case left.Configured:
			return -1
		default:
			return 1
		}
	})
}

func (a *App) providersCommand() Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	statuses, err := svc.Providers()
	if err != nil {
		a.notice(levelError, providersPrefix+err.Error())
		return nil
	}
	sortProviderStatuses(statuses)
	rows := make([]chatlog.BlockRow, 0, len(statuses)+2)
	for _, status := range statuses {
		mark := "•"
		if status.Configured {
			mark = "✓"
		}
		rows = append(rows, chatlog.BlockRow{
			Mark:  mark,
			Label: pages.ProviderLabel(status),
			Value: providerSourceText(status),
			Good:  status.Configured,
		})
		if status.Name == agyProvider {
			continue
		}
		if accounts, err := svc.Accounts(status.Name); err == nil && len(accounts) > 1 {
			rows = append(rows, chatlog.BlockRow{
				Mark:  " ",
				Label: "",
				Value: "account: " + accountListText(accounts),
				Good:  status.Configured,
			})
		}
	}
	agyAccounts, agyErr := svc.Accounts(agyProvider)
	if agyErr == nil && len(agyAccounts) > 0 {
		for _, account := range agyAccounts {
			value := account.Slug
			if account.Default {
				value += " (default)"
			}
			if account.Name != "" {
				value += " · " + account.Name
			}
			mark := "•"
			if account.Connected {
				mark = "✓"
			} else {
				value += " · not connected"
			}
			rows = append(rows, chatlog.BlockRow{Mark: mark, Label: agyProvider, Value: value, Good: account.Connected})
		}
	} else {
		identity := svc.AgyIdentity("")
		if identity == "" && svc.AgyConnected("") {
			identity = "connected"
		}
		agyMark := "•"
		agyValue := identity
		if agyValue == "" {
			agyValue = "not signed in"
		} else {
			agyMark = "✓"
		}
		rows = append(rows, chatlog.BlockRow{Mark: agyMark, Label: agyProvider, Value: agyValue, Good: agyMark == "✓"})
	}
	a.tr.PushTable("Providers", rows)
	return nil
}

type agyUpdateMsg struct {
	out agy.Update
	err error
	ran bool
}

func (a *App) updateAgyCommand(ran bool) Cmd {
	svc, ctx := a.opts.Config, a.ctx
	if svc == nil {
		return a.configUnavailable()
	}
	if !ran {
		a.notice("info", "installing or updating agy…")
	}
	return Batch(func() Msg {
		out, err := svc.AgyUpdateNow(ctx)
		return agyUpdateMsg{out: out, err: err, ran: ran}
	})
}

func (a *App) agyUpdated(msg agyUpdateMsg) Cmd {
	out := msg.out
	command := strings.Join(out.Command, " ")
	switch {
	case msg.err != nil:
		a.notice("error", "agy: "+msg.err.Error())
	case out.Package != "" && command == "":
		a.notice("info", fmt.Sprintf("agy %s came with the package %s; update it the way you installed that", out.Before, out.Package))
	case out.Package != "":
		if strings.Contains(command, " -Syu ") {
			command += "\n\nIt updates the rest of the system too, as Arch does not support updating one package alone."
		}
		a.notice("info", fmt.Sprintf("agy %s came with the package %s, so only the package manager can update it. Run this on the daemon's machine, then /reload:\n\n%s", out.Before, out.Package, command))
		return nil
	case out.Installed:
		text := fmt.Sprintf("installed agy %s at %s", out.After, out.Path)
		if out.Restart {
			text += "; restart endmin to use it"
		}
		a.notice("success", text+". Sign in with /login")
		return a.loadModels()
	case out.Before == out.After:
		a.notice("success", "agy "+out.After+" is already the latest")
	default:
		a.notice("success", fmt.Sprintf("updated agy from %s to %s; new sessions use it", out.Before, out.After))
		return a.loadModels()
	}
	return nil
}

const (
	hindsightUsage = "usage: /hindsight [list|on <id>|off <id>|warn <id>|refuse <id>|rm <id>]"
	hindsightHint  = 80
)

func (a *App) hindsightCommand(arg string) Cmd {
	if a.opts.AgentDir == "" {
		a.notice("warning", "hindsight rules are unavailable in this session")
		return nil
	}
	repo, err := memory.ResolveRepoID(a.ctx, a.opts.Cwd)
	if err != nil {
		repo = memory.RepoIdentity{}
	}
	engine, err := hindsight.Open(a.opts.AgentDir, repo.ID)
	if err != nil {
		a.notice("warning", err.Error())
		return nil
	}
	fields := strings.Fields(arg)
	if len(fields) == 0 || len(fields) == 1 && fields[0] == "list" {
		rules := engine.Rules()
		if len(rules) == 0 {
			a.notice("info", "no hindsight rules yet")
			return nil
		}
		rows := make([]chatlog.BlockRow, 0, len(rules))
		for _, rule := range rules {
			value := fmt.Sprintf("%s %s %s %d/%d – %s",
				rule.Tool, rule.Action, onOff(rule.Enabled), rule.Hits, rule.Helped, base.ClipRunes(rule.Hint, hindsightHint))
			rows = append(rows, chatlog.BlockRow{Label: rule.ID, Value: strings.TrimSpace(value), Good: rule.Enabled})
		}
		a.tr.PushTable("Hindsight rules", rows)
		return nil
	}
	if len(fields) != 2 {
		a.notice("warning", hindsightUsage)
		return nil
	}
	id, verb := fields[1], fields[0]
	switch verb {
	case "on", "off", "warn", "refuse":
		action := ""
		if verb == "warn" || verb == "refuse" {
			action = verb
		}
		if err := engine.Set(id, verb != "off", action); err != nil {
			a.notice("warning", err.Error())
			return nil
		}
		done := "enabled"
		switch verb {
		case "off":
			done = "disabled"
		case "warn", "refuse":
			done = "set to " + verb
		}
		a.notice("info", "hindsight rule "+id+" "+done)
	case "rm":
		if err := engine.Delete(id); err != nil {
			a.notice("warning", err.Error())
			return nil
		}
		a.notice("info", "hindsight rule "+id+" removed")
	default:
		a.notice("warning", hindsightUsage)
	}
	return nil
}

type DaemonStatus struct {
	Version   string
	AgentDir  string
	Socket    string
	StartedAt time.Time
	Runs      int
	Screens   int
	WebURL    string
	Tailnet   string
	Service   string
}

type Daemon interface {
	Status(ctx context.Context) (DaemonStatus, error)
	Restart() error
	Stop() error
	Logs(lines int) (string, error)
}

type frontendEvent struct {
	event view.Event
	local bool
}

const (
	defaultDaemonLogLines = 40
	maxDaemonLogLines     = 500
	daemonUsage           = "usage: /daemon [status|restart|stop|logs [N]]"
	daemonStopRemote      = "daemon stop is only allowed from a local connection"
	daemonStopTimeout     = 500 * time.Millisecond
)

var daemonActionDelay = 100 * time.Millisecond

type daemonStatusMsg struct {
	st  DaemonStatus
	err error
}

type daemonLogsMsg struct {
	text  string
	lines int
	err   error
}

type daemonStopConfirmMsg struct {
	service string
}

func (a *App) daemonCommand(arg string) Cmd {
	if a.opts.Daemon == nil {
		a.notice("warning", "daemon management is unavailable in this session")
		return nil
	}
	fields := strings.Fields(arg)
	if len(fields) == 0 {
		return a.daemonPicker()
	}
	switch fields[0] {
	case "status":
		if len(fields) == 1 {
			return a.daemonStatusCmd()
		}
	case "logs":
		if len(fields) <= 2 {
			return a.daemonLogsCmd(fields[1:])
		}
	case "restart":
		if len(fields) == 1 {
			return a.daemonRestart()
		}
	case "stop":
		if len(fields) == 1 {
			return a.daemonStop()
		}
	}
	a.notice("warning", daemonUsage)
	return nil
}

func (a *App) daemonPicker() Cmd {
	stopDetail := "stop the daemon"
	if !a.lastEventLocal {
		stopDetail = "stop the daemon (local only)"
	}
	items := []overlay.DialogItem{
		{ID: "status", Label: "status", Detail: "show daemon status"},
		{ID: "logs", Label: "logs", Detail: "show recent daemon logs"},
		{ID: "restart", Label: "restart", Detail: "restart the daemon"},
		{ID: "stop", Label: "stop", Detail: stopDetail},
	}
	a.choose("Daemon", items, false, func(item overlay.DialogItem) Cmd {
		return a.daemonCommand(item.ID)
	})
	return nil
}

func (a *App) daemonStatusCmd() Cmd {
	d, ctx := a.opts.Daemon, a.ctx
	return func() Msg {
		st, err := d.Status(ctx)
		return daemonStatusMsg{st: st, err: err}
	}
}

func (a *App) daemonStatused(msg daemonStatusMsg) Cmd {
	if msg.err != nil {
		a.notice("error", "daemon: "+msg.err.Error())
		return nil
	}
	st := msg.st
	var rows []chatlog.BlockRow
	add := func(label, value string) {
		if value == "" {
			return
		}
		rows = append(rows, chatlog.BlockRow{Mark: "•", Label: label, Value: value})
	}
	add("Version", st.Version)
	if !st.StartedAt.IsZero() {
		add("Uptime", dashboard.Duration(a.currentTime().Sub(st.StartedAt)))
	}
	add("Agent dir", st.AgentDir)
	add("Socket", st.Socket)
	add("Active runs", strconv.Itoa(st.Runs))
	add("Open screens", strconv.Itoa(st.Screens))
	add("Web UI", st.WebURL)
	add("Tailnet", st.Tailnet)
	add("Service", st.Service)
	a.tr.PushTable("Daemon", rows)
	return nil
}

func (a *App) daemonLogsCmd(args []string) Cmd {
	n := defaultDaemonLogLines
	if len(args) > 0 {
		parsed, err := strconv.Atoi(args[0])
		if err != nil || parsed <= 0 {
			a.notice("warning", "usage: /daemon logs [N]")
			return nil
		}
		n = parsed
	}
	if n > maxDaemonLogLines {
		n = maxDaemonLogLines
	}
	d := a.opts.Daemon
	return func() Msg {
		text, err := d.Logs(n)
		return daemonLogsMsg{text: text, lines: n, err: err}
	}
}

func (a *App) daemonLogged(msg daemonLogsMsg) {
	switch {
	case errors.Is(msg.err, os.ErrNotExist):
		a.notice("info", "no daemon log at "+a.daemonLogPath())
	case msg.err != nil:
		a.notice("error", "daemon logs: "+msg.err.Error())
	case strings.TrimSpace(msg.text) == "":
		a.notice("info", "the daemon log is empty")
	default:
		a.tr.PushNode(view.Node{
			Kind:     view.Block,
			Label:    fmt.Sprintf("Daemon logs (last %d lines)", msg.lines),
			Children: []view.Node{{Kind: view.Code, Text: msg.text, Tone: view.Muted}},
		})
	}
}

func (a *App) daemonLogPath() string {
	if a.opts.AgentDir == "" {
		return "daemon.log"
	}
	return filepath.Join(a.opts.AgentDir, "daemon.log")
}

func daemonAction(ctx context.Context, op string, act func() error) Cmd {
	return func() Msg {
		if daemonActionDelay > 0 {
			timer := time.NewTimer(daemonActionDelay)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return nil
			case <-timer.C:
			}
		}
		if err := act(); err != nil {
			return actionErrMsg{op: op, err: err}
		}
		return nil
	}
}

func (a *App) daemonRestart() Cmd {
	a.notice("info", "restarting daemon; frontends will reconnect…")
	return daemonAction(a.parent, "daemon restart", a.opts.Daemon.Restart)
}

func (a *App) daemonStop() Cmd {
	if !a.lastEventLocal {
		a.notice("warning", daemonStopRemote)
		return nil
	}
	d, ctx := a.opts.Daemon, a.ctx
	return func() Msg {
		checkCtx, cancel := context.WithTimeout(ctx, daemonStopTimeout)
		defer cancel()
		st, err := d.Status(checkCtx)
		if err != nil {
			return daemonStopConfirmMsg{}
		}
		return daemonStopConfirmMsg{service: st.Service}
	}
}

func (a *App) daemonStopConfirm(msg daemonStopConfirmMsg) Cmd {
	detail := "stop the daemon"
	if msg.service == "installed" {
		detail = "stop the daemon; as an installed service launchd/systemd may restart it"
	}
	items := []overlay.DialogItem{
		{ID: "stop", Label: "Stop daemon", Detail: detail},
		{ID: "cancel", Label: "Cancel"},
	}
	a.choose("Stop the daemon?", items, false, func(item overlay.DialogItem) Cmd {
		if item.ID != "stop" {
			return nil
		}
		if !a.lastEventLocal {
			a.notice("warning", daemonStopRemote)
			return nil
		}
		a.notice("info", "stopping daemon…")
		a.effect(view.Quit, "", "")
		return daemonAction(a.parent, "daemon stop", a.opts.Daemon.Stop)
	})
	return nil
}

// startsWorkflow is /coding, /ops and the like: a workflow started with the
// task that follows.
func (a *App) startsWorkflow(text string) (adapter.Type, bool) {
	name, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(text), "/"), " ")
	if !strings.HasPrefix(strings.TrimSpace(text), "/") {
		return adapter.Type{}, false
	}
	t, err := core.LookupTypeIn(a.opts.Cwd, name)
	if err != nil || t.Name != name || t.Name == core.TypeHome {
		return adapter.Type{}, false
	}
	return t, true
}
