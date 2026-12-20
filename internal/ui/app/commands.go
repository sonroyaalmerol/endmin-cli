package app

import (
	"cmp"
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
	"github.com/sonroyaalmerol/endmin-cli/internal/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/memory/hindsight"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings/agy"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/chatlog"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/dashboard"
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
	{name: "/model", desc: "choose the model"},
	{name: "/thinking", desc: "choose the thinking effort"},
	{name: "/effort", desc: "choose the thinking effort"},
	{name: "/models", desc: "choose the models of home, each workflow and the workers"},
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
	for _, t := range core.Workflows() {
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

func validateSetting(key, value string, models []modelRow) (string, error) {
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

type accountArgs struct {
	provider string
	add      bool
	name     string
}

func parseAccountArgs(arg string) accountArgs {
	fields := strings.Fields(arg)
	if len(fields) == 0 {
		return accountArgs{}
	}
	args := accountArgs{provider: fields[0]}
	for i := 1; i < len(fields); i++ {
		if fields[i] != "--add" {
			continue
		}
		args.add = true
		if i+1 < len(fields) {
			args.name = fields[i+1]
		}
		break
	}
	return args
}

func (a *App) loginCommand(arg string) Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	args := parseAccountArgs(arg)
	if args.add {
		return a.addAccount(args.provider, args.name)
	}
	if args.provider != "" {
		return a.loginProvider(args.provider)
	}
	statuses, err := svc.Providers()
	if err != nil {
		a.notice(levelError, providersPrefix+err.Error())
		return nil
	}
	if logins := svc.SignIns(); len(logins) > 0 {
		items := append(signInItems(logins), overlay.DialogItem{ID: loginAPIKey, Label: "Use an API key"})
		a.choose("Login", items, false, func(item overlay.DialogItem) Cmd {
			if item.ID != loginAPIKey {
				return a.loginProvider(item.ID)
			}
			a.openLoginProviders(statuses)
			return nil
		})
		return nil
	}
	a.openLoginProviders(statuses)
	return nil
}

func (a *App) openLoginProviders(statuses []settings.ProviderStatus) {
	items := make([]overlay.DialogItem, 0, len(statuses)+1)
	for _, status := range statuses {
		if status.Name == agyProvider {
			continue
		}
		items = append(items, overlay.DialogItem{
			ID:     status.Name,
			Label:  pages.ProviderLabel(status),
			Tag:    "[" + status.Name + "]",
			Value:  providerStatusValue(status),
			Doc:    status.Name + " · " + status.EnvVar,
			Search: status.Name + " " + status.Label + " " + status.EnvVar,
		})
	}
	items = append(items, overlay.DialogItem{
		ID:    agyProvider,
		Label: agyProvider,
		Tag:   "[" + agyProvider + "]",
		Value: "paste a token",
		Doc:   "sign in with the antigravity token",
	})
	a.choose("Login", items, true, func(item overlay.DialogItem) Cmd {
		return a.loginProvider(item.ID)
	})
	sel := a.topSelector()
	if sel == nil {
		return
	}
	sel.SetEmpty("no providers to log in to")
}

func (a *App) loginProvider(name string) Cmd {
	return a.signInAccount(name, a.accountReplaceSlug(settings.SignInProvider(name)))
}

func (a *App) accountReplaceSlug(provider string) string {
	if choice := a.accountFor(provider); choice != "" {
		return choice
	}
	return a.defaultAccountSlug(provider)
}

func (a *App) agyToken(account string) Cmd {
	svc := a.opts.Config
	a.ask("paste the "+agyProvider+" token", true, "", func(raw string) Cmd {
		return func() Msg {
			if err := svc.AgySaveToken(raw, account); err != nil {
				return configResultMsg{level: levelError, text: agy.ErrorMessage(err)}
			}
			return configResultMsg{level: levelSuccess, text: "saved the " + agyProvider + " token", next: a.loadModels}
		}
	})
	return nil
}

func (a *App) logoutCommand(arg string) Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	if name := strings.TrimSpace(arg); name != "" {
		return a.logoutProvider(name)
	}
	stored, err := svc.StoredProviders()
	if err != nil {
		a.notice(levelError, providersPrefix+err.Error())
		return nil
	}
	items := make([]overlay.DialogItem, 0, len(stored)+1)
	for _, name := range stored {
		items = append(items, overlay.DialogItem{ID: name, Label: name})
	}
	agyListed := svc.AgyIdentity("") != "" || svc.AgyConnected("")
	if !agyListed {
		if accounts, err := svc.Accounts(agyProvider); err == nil && len(accounts) > 0 {
			agyListed = true
		}
	}
	if agyListed {
		items = append(items, overlay.DialogItem{ID: agyProvider, Label: agyProvider})
	}
	if len(items) == 0 {
		a.notice("info", "nothing to log out")
		return nil
	}
	a.choose("Logout", items, false, func(item overlay.DialogItem) Cmd {
		return a.logoutProvider(item.ID)
	})
	return nil
}

func (a *App) logoutProvider(name string) Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	return func() Msg {
		if err := svc.Logout(name); err != nil {
			return configResultMsg{level: levelError, text: "logout: " + err.Error()}
		}
		text := "logged out " + name
		if name != agyProvider {
			if statuses, err := svc.Providers(); err == nil {
				for _, status := range statuses {
					if status.Name == name && status.Configured {
						text += "; still configured via " + status.Source
					}
				}
			}
		}
		return configResultMsg{level: levelSuccess, text: text, next: a.loadModels}
	}
}

const (
	scopedTitle    = "Models"
	scopedSubtitle = "Home holds the conversation, each workflow's orchestrator leads its runs, and the workers do their tasks. An empty pool falls back to the one named."
	scopedHint     = "enter pick a pool · esc close"
	scopedResetAll = "reset"

	scopedCustom    = "\x00custom"
	scopedAdd       = "add"
	scopedEffort    = "effort"
	scopedRemove    = "remove"
	scopedUp        = "up"
	scopedDown      = "down"
	scopedReset     = "reset"
	scopedCopy      = "copy"
	scopedDone      = "done"
	scopedKeyFormat = "provider/id"

	dialogScoped     = "scoped"
	dialogScopedSlot = "scoped-slot"
	dialogScopedAdd  = "scoped-add"
)

func slotByRole(slots []settings.ConfigSlot, r spec.Role) (settings.ConfigSlot, bool) {
	for _, slot := range slots {
		if slot.Name == r.String() {
			return slot, true
		}
	}
	return settings.ConfigSlot{}, false
}

// poolText shows a pool's entries in order, each with the effort it names.
func poolText(list []string, efforts map[string][]string) string {
	labels := make([]string, 0, len(list))
	for _, key := range list {
		labels = append(labels, withEffort(listedEffort(efforts, key)))
	}
	return strings.Join(labels, " → ")
}

func scopedEffective(r spec.Role, slots []settings.ConfigSlot, session string, efforts map[string][]string) string {
	if slot, ok := slotByRole(slots, r); ok && len(slot.List) > 0 {
		return poolText(slot.List, efforts)
	}
	for parent := r.Spec().Inherits; parent != ""; parent = parent.Spec().Inherits {
		if slot, found := slotByRole(slots, parent); found && len(slot.List) > 0 {
			return "as " + roleName(parent) + ": " + poolText(slot.List, efforts)
		}
	}
	if session == "" {
		session = "none"
	}
	return "unset: the session's model (" + session + ")"
}

// roleName is a role as the Models screen names it, with its scope where
// the label alone is ambiguous.
func roleName(r spec.Role) string {
	about := r.Spec()
	if about.Leads && about.Scope != spec.ScopeConversation && about.Scope != spec.ScopeShared {
		return string(about.Scope) + " " + strings.ToLower(about.Label)
	}
	return about.Label
}

func scopedHintFor(r spec.Role) string {
	about := r.Spec()
	hint := about.Hint
	if about.Leads {
		hint += " /model and Ctrl+P change it for one conversation."
	}
	if about.Inherits == "" {
		return hint
	}
	return hint + " Empty, it uses the " + roleName(about.Inherits) + " pool."
}

func (a *App) scopedSlots() []settings.ConfigSlot {
	svc := a.opts.Config
	if svc == nil {
		return nil
	}
	slots, err := svc.Chains()
	if err != nil {
		return nil
	}
	return slots
}

func (a *App) scopedListItems() []overlay.DialogItem {
	return scopedItems(a.scopedSlots(), a.modelStatus().Current, a.efforts)
}

func (a *App) scopedModelsCommand(arg string) Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	if strings.TrimSpace(arg) == scopedResetAll {
		a.choose("Reset all scoped models", overlay.DialogItemsFromStrings([]string{"yes", "no"}), false, func(item overlay.DialogItem) Cmd {
			if item.ID != "yes" {
				return nil
			}
			return a.resetAllChains()
		})
		return nil
	}
	slots, err := svc.Chains()
	if err != nil {
		a.notice(levelError, scopedModelsPrefix+err.Error())
		return nil
	}
	a.openScopedList(slots, "")
	return nil
}

func (a *App) openScopedList(slots []settings.ConfigSlot, cursor string) {
	a.scopedName = ""
	a.chooseKeepID(dialogScoped, scopedTitle, scopedItems(slots, a.modelStatus().Current, a.efforts), true, func(item overlay.DialogItem) Cmd {
		r, ok := spec.ParseRole(item.ID)
		if !ok {
			return nil
		}
		return a.openScopedMenu(r)
	})
	sel := a.selectorByID(dialogScoped)
	if sel == nil {
		return
	}
	sel.SetSubtitle(scopedSubtitle)
	sel.SetHint(scopedHint)
	if cursor != "" {
		sel.SetCursorID(cursor)
	}
}

func (a *App) returnToScopedList(cursor string) Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	slots, err := svc.Chains()
	if err != nil {
		a.notice(levelError, scopedModelsPrefix+err.Error())
		return nil
	}
	if sel := a.selectorByID(dialogScoped); sel != nil {
		query := sel.Query()
		sel.SetItemsKeep(scopedItems(slots, a.modelStatus().Current, a.efforts))
		sel.SetQuery(query)
		if cursor != "" {
			sel.SetCursorID(cursor)
		}
		return nil
	}
	a.openScopedList(slots, cursor)
	return nil
}

func scopedItems(slots []settings.ConfigSlot, session string, efforts map[string][]string) []overlay.DialogItem {
	items := make([]overlay.DialogItem, 0, len(spec.AllRoles))
	for _, scope := range spec.Scopes {
		for _, r := range spec.AllRoles {
			if r.Spec().Scope != scope {
				continue
			}
			items = append(items, overlay.DialogItem{
				ID:     r.String(),
				Label:  r.Spec().Label,
				Value:  scopedEffective(r, slots, session, efforts),
				Doc:    scopedHintFor(r),
				Search: r.String() + " " + r.Spec().Label + " " + string(scope),
				Group:  string(scope),
			})
		}
	}
	return items
}

func (a *App) scopedSlotRole() (spec.Role, bool) {
	if a.scopedName == "" {
		return "", false
	}
	return spec.ParseRole(a.scopedName)
}

func (a *App) scopedMenuItems(r spec.Role) []overlay.DialogItem {
	return []overlay.DialogItem{
		{ID: scopedAdd, Label: "add model", Doc: "append a model to " + r.String()},
		{ID: scopedEffort, Label: "set effort", Doc: "choose how hard a model of " + r.String() + " thinks"},
		{ID: scopedRemove, Label: "remove model"},
		{ID: scopedUp, Label: "move up"},
		{ID: scopedDown, Label: "move down"},
		{ID: scopedCopy, Label: "copy another pool", Doc: "make " + roleName(r) + " use the same models as another pool, to change from there"},
		{ID: scopedReset, Label: "clear", Doc: emptyDoc(r)},
		{ID: scopedDone, Label: "done"},
	}
}

func (a *App) openScopedMenu(r spec.Role) Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	slots, err := svc.Chains()
	if err != nil {
		a.notice(levelError, scopedModelsPrefix+err.Error())
		return nil
	}
	a.scopedName = r.String()
	items := a.scopedMenuItems(r)
	a.chooseKeepID(dialogScopedSlot, r.Spec().Label, items, false, func(item overlay.DialogItem) Cmd {
		return a.scopedAction(r, item.ID)
	})
	sel := a.selectorByID(dialogScopedSlot)
	if sel == nil {
		return nil
	}
	sel.SetSubtitle(scopedEffective(r, slots, a.modelStatus().Current, a.efforts))
	sel.SetHint(scopedHintFor(r))
	return nil
}

func (a *App) scopedAction(r spec.Role, action string) Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	slots, err := svc.Chains()
	if err != nil {
		a.notice(levelError, scopedModelsPrefix+err.Error())
		return nil
	}
	slot, _ := slotByRole(slots, r)
	switch action {
	case scopedDone:
		return a.returnToScopedList(r.String())
	case scopedAdd:
		return a.chooseScopedAdd(r, slot)
	case scopedRemove, scopedUp, scopedDown, scopedEffort:
		return a.chooseScopedEntry(r, slot, action)
	case scopedCopy:
		return a.chooseScopedCopy(r, slots)
	case scopedReset:
		if err := svc.ResetChain(r.String()); err != nil {
			a.notice(levelError, scopedModelsPrefix+err.Error())
			return nil
		}
		return a.scopedSaved("cleared "+roleName(r), r)
	}
	return nil
}

func emptyDoc(r spec.Role) string {
	if parent := r.Spec().Inherits; parent != "" {
		return "empty the pool, so it uses the " + roleName(parent) + " pool"
	}
	return "empty the pool, so it uses the session's model"
}

// chooseScopedCopy gives r the models of a pool the user picks.
func (a *App) chooseScopedCopy(r spec.Role, slots []settings.ConfigSlot) Cmd {
	var items []overlay.DialogItem
	for _, other := range spec.AllRoles {
		slot, ok := slotByRole(slots, other)
		if other == r || !ok || len(slot.List) == 0 {
			continue
		}
		items = append(items, overlay.DialogItem{ID: other.String(), Label: roleName(other), Value: poolText(slot.List, a.efforts), Group: string(other.Spec().Scope)})
	}
	if len(items) == 0 {
		a.notice(levelInfo, "no other pool has models yet")
		return nil
	}
	a.choose("Copy which pool to "+roleName(r)+"?", items, false, func(item overlay.DialogItem) Cmd {
		from, ok := spec.ParseRole(item.ID)
		if !ok {
			return nil
		}
		slot, _ := slotByRole(slots, from)
		var list []string
		for _, key := range slot.List {
			if scopedAllows(r, key) {
				list = append(list, key)
			}
		}
		if len(list) == 0 {
			a.notice(levelWarning, "none of the "+roleName(from)+" models can be used for "+roleName(r))
			return nil
		}
		if err := a.opts.Config.SetChain(r.String(), list); err != nil {
			a.notice(levelError, scopedModelsPrefix+err.Error())
			return nil
		}
		return a.scopedSaved(roleName(r)+" now uses the "+roleName(from)+" models", r)
	})
	return nil
}

func (a *App) scopedCandidates(r spec.Role) []modelRow {
	rows := a.modelRows()
	out := make([]modelRow, 0, len(rows))
	for _, row := range rows {
		if !scopedAllows(r, row.ID) {
			continue
		}
		out = append(out, row)
	}
	return out
}

func scopedAddItems(rows []modelRow, r spec.Role, pool []string, efforts map[string][]string) []overlay.DialogItem {
	held := make(map[string][]string, len(pool))
	for _, key := range pool {
		base, effort := listedEffort(efforts, key)
		held[base] = append(held[base], effort)
	}
	items := make([]overlay.DialogItem, 0, len(rows)+1)
	for _, row := range rows {
		item := overlay.DialogItem{
			ID:     row.ID,
			Label:  modelLabel(row),
			Tag:    modelTag(row),
			Doc:    modelDoc(row),
			Search: row.ID + " " + row.Name + " " + row.Description + " " + modelKind(row.ID),
		}
		switch levels, ok := held[row.ID]; {
		case ok:
			item.Current, item.Value = true, withEffort("in pool", strings.Join(slices.DeleteFunc(levels, func(l string) bool { return l == "" }), ", "))
		case r == spec.Classifier && !writes(row.ID):
			item.Value = "recommended"
		}
		items = append(items, item)
	}
	if r == spec.Classifier {
		slices.SortStableFunc(items, func(a, b overlay.DialogItem) int {
			return pages.BoolOrder(!writes(b.ID), !writes(a.ID))
		})
	}
	items = append(items, overlay.DialogItem{ID: scopedCustom, Label: "custom…", Doc: "type a provider/id"})
	return items
}

func scopedAllows(r spec.Role, key string) bool {
	if !writes(key) && r != spec.Classifier {
		return false
	}
	return r.Spec().Antigravity || !spec.IsAntigravity(key)
}

func scopedKeyError(r spec.Role, key string) string {
	switch {
	case !writes(key) && r != spec.Classifier:
		return key + " is a decision model, which writes no text: only the classifier can use it"
	case !r.Spec().Antigravity && spec.IsAntigravity(key):
		return "the " + r.String() + " cannot use antigravity models"
	}
	return "model must be " + scopedKeyFormat
}

func (a *App) chooseScopedAdd(r spec.Role, slot settings.ConfigSlot) Cmd {
	a.scopedName = r.String()
	items := scopedAddItems(a.scopedCandidates(r), r, slot.List, a.efforts)
	a.chooseKeepID(dialogScopedAdd, "Add to "+r.Spec().Label, items, true, func(item overlay.DialogItem) Cmd {
		if item.ID == scopedCustom {
			a.ask("model "+scopedKeyFormat, false, "", func(value string) Cmd {
				value = strings.TrimSpace(value)
				if !validScopedKey(value) || !scopedAllows(r, value) {
					return func() Msg {
						return configResultMsg{level: levelError, text: scopedKeyError(r, value), next: func() Cmd {
							return a.openScopedMenu(r)
						}}
					}
				}
				return a.setChainList(r, appendModel(slot.List, value))
			})
			return nil
		}
		if !writes(item.ID) {
			return a.setChainList(r, appendModel(slot.List, item.ID))
		}
		return a.chooseScopedEffort(r, item.ID, "", func(key string) Cmd {
			return a.setChainList(r, appendModel(slot.List, key))
		})
	})
	return nil
}

const scopedEffortDefault = "\x00default"

// effortDocs say what each effort level asks of a model.
var effortDocs = map[string]string{
	"none":   "No thinking, or as little as the model allows.",
	"low":    "Quick answers with little thinking.",
	"medium": "A balance of speed and depth.",
	"high":   "Thinks harder before it answers.",
	"xhigh":  "Thinks longer still, for hard problems.",
	"max":    "As much thinking as the model allows.",
}

// chooseScopedEffort asks at which effort base runs in r's pool, with
// current, the level it runs at now, under the cursor. A model that lacks a
// level runs at the nearest one it has.
func (a *App) chooseScopedEffort(r spec.Role, base, current string, onPick func(key string) Cmd) Cmd {
	levels := a.efforts[base]
	if len(levels) == 0 {
		levels = spec.Efforts
	}
	standard := overlay.DialogItem{ID: scopedEffortDefault, Label: "model default", Doc: "Send no effort: the model thinks as it does by default."}
	if r.Spec().Leads {
		standard = overlay.DialogItem{ID: scopedEffortDefault, Label: "session effort", Doc: "Follow the effort set with /effort."}
	}
	standard.Current = current == ""
	items := append(make([]overlay.DialogItem, 0, len(levels)+1), standard)
	for _, level := range levels {
		items = append(items, overlay.DialogItem{ID: level, Label: level, Doc: effortDocs[level], Current: level == current})
	}
	a.choose("Effort for "+modelLabel(modelRow{ID: base}), items, false, func(item overlay.DialogItem) Cmd {
		if item.ID == scopedEffortDefault {
			return onPick(base)
		}
		return onPick(spec.WithEffort(base, item.ID))
	})
	if sel := a.selectorByID(dialogChoose); sel != nil {
		sel.SetCursorID(cmp.Or(current, scopedEffortDefault))
	}
	return nil
}

func (a *App) chooseScopedEntry(r spec.Role, slot settings.ConfigSlot, action string) Cmd {
	if len(slot.List) == 0 {
		a.notice("info", r.Spec().Label+" has no models")
		return nil
	}
	if action == scopedEffort && len(slot.List) == 1 {
		return a.setScopedEffort(r, slot.List, 0)
	}
	title := "Move up"
	switch action {
	case scopedRemove:
		title = "Remove model"
	case scopedDown:
		title = "Move down"
	case scopedEffort:
		title = "Set effort"
	}
	items := make([]overlay.DialogItem, 0, len(slot.List))
	for i, id := range slot.List {
		items = append(items, overlay.DialogItem{ID: strconv.Itoa(i), Label: withEffort(listedEffort(a.efforts, id)), Search: id})
	}
	a.scopedName = r.String()
	a.choose(title, items, false, func(item overlay.DialogItem) Cmd {
		index, err := strconv.Atoi(item.ID)
		if err != nil || index < 0 || index >= len(slot.List) {
			return nil
		}
		list := append([]string(nil), slot.List...)
		switch action {
		case scopedEffort:
			return a.setScopedEffort(r, list, index)
		case scopedRemove:
			list = append(list[:index], list[index+1:]...)
		case scopedUp:
			if index == 0 {
				return nil
			}
			list[index-1], list[index] = list[index], list[index-1]
		case scopedDown:
			if index == len(list)-1 {
				return nil
			}
			list[index+1], list[index] = list[index], list[index+1]
		}
		return a.setChainList(r, list)
	})
	return nil
}

// setScopedEffort asks at which effort the entry at index of r's pool runs and
// saves the pool with it, dropping the entry where the pool already holds the
// model at that level.
func (a *App) setScopedEffort(r spec.Role, list []string, index int) Cmd {
	base, effort := listedEffort(a.efforts, list[index])
	return a.chooseScopedEffort(r, base, effort, func(key string) Cmd {
		if at := slices.Index(list, key); at >= 0 && at != index {
			return a.setChainList(r, slices.Delete(list, index, index+1))
		}
		list[index] = key
		return a.setChainList(r, list)
	})
}

func (a *App) setChainList(r spec.Role, list []string) Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	if err := svc.SetChain(r.String(), list); err != nil {
		a.notice(levelError, scopedModelsPrefix+err.Error())
		return nil
	}
	return a.scopedSaved("saved "+r.String(), r)
}

func (a *App) scopedSaved(text string, r spec.Role) Cmd {
	return func() Msg {
		return configResultMsg{level: levelSuccess, text: text, next: func() Cmd {
			return a.openScopedMenu(r)
		}}
	}
}

func (a *App) resetAllChains() Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	if err := svc.ResetAllChains(); err != nil {
		a.notice(levelError, scopedModelsPrefix+err.Error())
		return nil
	}
	return func() Msg {
		return configResultMsg{level: levelSuccess, text: "reset all scoped models"}
	}
}

func appendModel(list []string, id string) []string {
	if slices.Contains(list, id) {
		return list
	}
	return append(append([]string(nil), list...), id)
}

func validScopedKey(key string) bool {
	provider, id, ok := strings.Cut(key, "/")
	return ok && provider != "" && id != "" && !strings.ContainsAny(key, " \t\r\n")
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
func startsWorkflow(text string) (adapter.Type, bool) {
	name, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(text), "/"), " ")
	if !strings.HasPrefix(strings.TrimSpace(text), "/") {
		return adapter.Type{}, false
	}
	for _, t := range core.Workflows() {
		if t.Name == name {
			return t, true
		}
	}
	return adapter.Type{}, false
}
