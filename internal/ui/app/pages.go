package app

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/dashboard"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/modelrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/overlay"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/pages"
)

const (
	settingsTitle    = "Settings"
	settingsHint     = "enter change · ctrl+r reset · type to search · esc close"
	settingsAskHint  = "enter save · esc back · empty resets to the default"
	settingsListHint = "enter remove or add · esc back"

	linkModel    = "open:model"
	linkAccounts = "open:accounts"
	linkPools    = "open:pools"
	linkLogin    = "open:login"
	linkLogout   = "open:logout"

	settingReset = "reset:"
	listAdd      = "add:"
	listClear    = "clear:"
)

func (a *App) settingsCommand() Cmd {
	return a.openSettingsList("", "")
}

func (a *App) openSettingsList(query, key string) Cmd {
	svc := a.opts.Config
	if svc == nil {
		return a.configUnavailable()
	}
	entries, err := svc.Settings()
	if err != nil {
		a.notice("error", "settings: "+err.Error())
		return nil
	}
	a.chooseKeepID(dialogSettings, settingsTitle, a.settingsItems(entries), true, func(item overlay.DialogItem) Cmd {
		return a.pickSetting(item.ID, a.currentQuery())
	})
	sel := a.selectorByID(dialogSettings)
	if sel == nil {
		return nil
	}
	sel.SetHint(settingsHint)
	sel.SetQuery(query)
	if key != "" {
		sel.SetCursorID(key)
	}
	a.pick.keys = a.settingsKeys()
	return nil
}

func (a *App) settingsItems(entries []settings.Entry) []overlay.DialogItem {
	bySection := map[string][]settings.Entry{}
	for _, entry := range entries {
		bySection[entry.Section] = append(bySection[entry.Section], entry)
	}
	items := make([]overlay.DialogItem, 0, len(entries)+4)
	last := ""
	add := func(group string, item overlay.DialogItem) {
		if group != last {
			item.Group, last = group, group
		}
		item.Search = group + " " + item.Search
		items = append(items, item)
	}
	sections := append(slices.Clone(settings.Sections), "")
	for _, section := range sections {
		group := section
		if group == "" {
			group = "Other"
		}
		if section == settings.SectionModels {
			for _, link := range a.settingsLinks() {
				add(group, link)
			}
		}
		for _, entry := range bySection[section] {
			add(group, settingItem(entry))
		}
	}
	return items
}

func (a *App) settingsLinks() []overlay.DialogItem {
	model := "auto"
	if pinned := a.modelStatus().Pinned; pinned != "" {
		model = modelrow.Label(modelrow.Row{ID: pinned})
	} else if primary := a.homeModel(); primary != "" {
		model = "auto · " + modelrow.Label(modelrow.Row{ID: primary})
	}
	pools := 0
	for _, slot := range a.scopedSlots() {
		if !slot.Default && len(slot.List) > 0 {
			pools++
		}
	}
	signedIn := 0
	accounts := 0
	if statuses, err := a.opts.Config.Providers(); err == nil {
		for _, status := range statuses {
			if status.Configured {
				signedIn++
			}
			if list, err := a.opts.Config.Accounts(status.Name); err == nil {
				accounts += len(list)
			}
		}
	}
	return []overlay.DialogItem{
		{ID: linkModel, Label: "Model", Value: model, Doc: "The model of what you talk to now: home, or the workflow in front. Ctrl+S there saves it to that pool.", Search: "model home orchestrator /model"},
		{ID: linkAccounts, Label: "Accounts", Value: count(accounts, "account"), Doc: "The accounts of each provider. Switch one for this session, make one the default, rename, sign in again or forget it. /account", Search: "accounts account /account"},
		{ID: linkPools, Label: "Models", Value: count(pools, "role") + " set", Doc: "Which models home, each workflow's orchestrator and each worker run on, in the order they are tried.", Search: "scoped models pools roles home orchestrator /model"},
		{ID: linkLogin, Label: "Sign in", Value: count(signedIn, "provider"), Doc: "Sign in to a model provider, or store its API key.", Search: "login provider api key /login"},
		{ID: linkLogout, Label: "Sign out", Doc: "Forget a provider's stored key or sign-in.", Search: "logout provider /logout"},
	}
}

func (a *App) currentQuery() string {
	sel := a.topSelector()
	if sel == nil {
		return ""
	}
	return sel.Query()
}

func (a *App) settingsKeys() []pickKey {
	return []pickKey{
		{key: "ctrl+r", label: "reset", do: func() Cmd { return a.resetSetting(a.currentQuery()) }},
	}
}

func (a *App) resetSetting(query string) Cmd {
	sel := a.topSelector()
	if sel == nil {
		return nil
	}
	item, ok := sel.Selected()
	if !ok {
		return nil
	}
	entry, ok := a.settingEntry(item.ID)
	if !ok {
		return nil
	}
	return a.submitSetting(entry, "", query)
}

func (a *App) pickSetting(key, query string) Cmd {
	var cmd Cmd
	switch key {
	case linkModel:
		a.overlay.Clear()
		a.pick = pickState{}
		a.openModelSelector()
	case linkAccounts:
		a.openAccountProviders(func() Cmd { return a.openSettingsList(query, key) })
	case linkPools:
		cmd = a.scopedModelsCommand("", func() Cmd { return a.openSettingsList(query, key) })
	case linkLogin:
		cmd = a.loginCommand("")
	case linkLogout:
		cmd = a.logoutCommand("")
	default:
		return a.pickEntry(key, query)
	}
	if top := a.overlay.Top(); top != nil && top.ID() != dialogSettings && a.pick.onClose == nil {
		a.pick.onClose = func() Cmd { return a.openSettingsList(query, key) }
	}
	return cmd
}

func (a *App) pickEntry(key, query string) Cmd {
	entry, ok := a.settingEntry(key)
	if !ok {
		return nil
	}
	switch {
	case entry.Kind == settings.KindBool:
		return a.submitSetting(entry, strconv.FormatBool(effective(entry) != "true"), query)
	case entry.Kind == settings.KindEnum:
		return a.chooseSetting(entry, query)
	case entry.Kind == settings.KindList:
		return a.editList(entry, query)
	}
	return a.settingsAsk(entry, query, "")
}

func (a *App) chooseSetting(entry settings.Entry, query string) Cmd {
	value := effective(entry)
	items := make([]overlay.DialogItem, 0, len(entry.Enum)+1)
	for _, option := range entry.Enum {
		item := overlay.DialogItem{ID: option, Label: option, Current: option == value}
		if option == entry.Default {
			item.Value = "default"
		}
		items = append(items, item)
	}
	if entry.Source == settings.SourceDB {
		items = append(items, overlay.DialogItem{ID: settingReset, Label: "reset to the default", Value: entry.Default})
	}
	a.choose(settingLabel(entry), items, false, func(item overlay.DialogItem) Cmd {
		if item.ID == settingReset {
			return a.submitSetting(entry, "", query)
		}
		return a.submitSetting(entry, item.ID, query)
	})
	a.pick.onClose = func() Cmd { return a.openSettingsList(query, entry.Key) }
	if sel := a.topSelector(); sel != nil {
		sel.SetBody(settingDoc(entry))
		sel.SetCursorID(value)
	}
	return nil
}

func (a *App) editList(entry settings.Entry, query string) Cmd {
	list := listValues(effective(entry))
	items := make([]overlay.DialogItem, 0, len(list)+2)
	for i, value := range list {
		items = append(items, overlay.DialogItem{ID: strconv.Itoa(i), Label: value, Doc: "Enter removes it."})
	}
	items = append(items, overlay.DialogItem{ID: listAdd, Label: "add…"})
	if len(list) > 0 {
		items = append(items, overlay.DialogItem{ID: listClear, Label: "remove all"})
	}
	reopen := func() Cmd {
		if fresh, ok := a.settingEntry(entry.Key); ok {
			return a.editList(fresh, query)
		}
		return nil
	}
	a.choose(settingLabel(entry), items, false, func(item overlay.DialogItem) Cmd {
		switch item.ID {
		case listAdd:
			return a.openAsk(askState{
				prompt:   "Add to " + strings.ToLower(settingLabel(entry)),
				doc:      entry.Doc,
				hint:     "enter add · esc back",
				onSubmit: func(value string) Cmd { return a.storeList(entry, append(list, splitEntries(value)...), reopen) },
				onCancel: reopen,
			}, "")
		case listClear:
			return a.storeList(entry, nil, reopen)
		}
		at, err := strconv.Atoi(item.ID)
		if err != nil || at < 0 || at >= len(list) {
			return nil
		}
		return a.storeList(entry, append(append([]string(nil), list[:at]...), list[at+1:]...), reopen)
	})
	a.pick.onClose = func() Cmd { return a.openSettingsList(query, entry.Key) }
	if sel := a.topSelector(); sel != nil {
		sel.SetBody(settingDoc(entry))
		sel.SetHint(settingsListHint)
		sel.SetCursorID(listAdd)
	}
	return nil
}

func (a *App) storeList(entry settings.Entry, list []string, then func() Cmd) Cmd {
	if list == nil {
		list = []string{}
	}
	raw, err := json.Marshal(list)
	if err != nil {
		a.notice("error", err.Error())
		return then()
	}
	if err := a.storeSetting(entry, string(raw)); err != nil {
		a.notice("error", "settings: "+err.Error())
	} else {
		a.savedNotice(entry, string(raw), "")
	}
	return then()
}

func splitEntries(raw string) []string {
	var out []string
	for _, value := range strings.Split(raw, ",") {
		if value = strings.TrimSpace(value); value != "" {
			out = append(out, value)
		}
	}
	return out
}

func (a *App) settingsAsk(entry settings.Entry, query, failed string) Cmd {
	initial := entry.Value
	if entry.Source != settings.SourceDB {
		initial = ""
	}
	cmd := a.openAsk(askState{
		prompt: settingLabel(entry),
		doc:    settingDoc(entry),
		hint:   kindHint(entry) + settingsAskHint,
		validate: func(value string) error {
			_, err := validateSetting(entry.Key, value, a.modelRows())
			return err
		},
		onSubmit: func(value string) Cmd { return a.submitSetting(entry, value, query) },
		onCancel: func() Cmd { return a.openSettingsList(query, entry.Key) },
	}, initial)
	if ask, ok := a.overlay.Top().(*overlay.Ask); ok && failed != "" {
		ask.SetErr(failed)
	}
	return cmd
}

func kindHint(entry settings.Entry) string {
	switch entry.Kind {
	case settings.KindDuration:
		return "a duration such as 90s, 30m or 12h · "
	case settings.KindInt:
		return "a whole number · "
	}
	return ""
}

func (a *App) submitSetting(entry settings.Entry, value, query string) Cmd {
	if a.opts.Config == nil {
		return a.configUnavailable()
	}
	warn, err := validateSetting(entry.Key, value, a.modelRows())
	if err == nil {
		err = a.storeSetting(entry, value)
	}
	if err != nil {
		if entry.Kind == settings.KindBool || entry.Kind == settings.KindEnum {
			a.notice("error", err.Error())
			return a.openSettingsList(query, entry.Key)
		}
		cmd := a.settingsAsk(entry, query, err.Error())
		if ask, ok := a.overlay.Top().(*overlay.Ask); ok {
			ask.Initial = value
		}
		return cmd
	}
	a.savedNotice(entry, value, warn)
	if entry.Key == "tui.mouse" {
		a.setMouse(a.settingValue("tui.mouse") != "off")
	}
	return a.openSettingsList(query, entry.Key)
}

func (a *App) storeSetting(entry settings.Entry, value string) error {
	svc := a.opts.Config
	value = strings.TrimSpace(value)
	if value == "" {
		return svc.Unset(entry.Key)
	}
	return svc.Set(entry.Key, value)
}

func (a *App) savedNotice(entry settings.Entry, value, warn string) {
	if warn != "" {
		a.notice("warning", warn)
	}
	text := settingLabel(entry) + " reset"
	if entry.Default != "" {
		text += " to " + shownValue(entry.Kind, entry.Default)
	}
	if value = strings.TrimSpace(value); value != "" {
		text = settingLabel(entry) + ": " + shownValue(entry.Kind, value)
	}
	a.notice("success", text)
	if entry.Source == settings.SourceFlag {
		if flag := overrideFlag(entry.Key); flag != "" {
			a.notice("warning", entry.Key+" is set by "+flag+" for this process; the saved value applies next start")
		}
	}
}

func (a *App) settingEntry(key string) (settings.Entry, bool) {
	svc := a.opts.Config
	if svc == nil {
		return settings.Entry{}, false
	}
	entries, err := svc.Settings()
	if err != nil {
		return settings.Entry{}, false
	}
	for _, entry := range entries {
		if entry.Key == key {
			return entry, true
		}
	}
	return settings.Entry{}, false
}

func settingItem(entry settings.Entry) overlay.DialogItem {
	var tag string
	switch entry.Source {
	case settings.SourceFlag:
		tag = "set by flag"
	case settings.SourceDB:
		tag = "changed"
	}
	return overlay.DialogItem{
		ID:     entry.Key,
		Label:  settingLabel(entry),
		Value:  shownValue(entry.Kind, effective(entry)),
		Tag:    tag,
		Doc:    settingDoc(entry),
		Search: entry.Key + " " + entry.Doc,
	}
}

func settingLabel(entry settings.Entry) string {
	if entry.Label != "" {
		return entry.Label
	}
	return entry.Key
}

func settingDoc(entry settings.Entry) string {
	parts := []string{strings.TrimSpace(entry.Doc)}
	if entry.Default != "" || entry.Kind == settings.KindList {
		parts = append(parts, "Default: "+shownValue(entry.Kind, entry.Default)+".")
	}
	parts = append(parts, "Key: "+entry.Key)
	return strings.Join(parts, " ")
}

func effective(entry settings.Entry) string {
	if entry.Value != "" {
		return entry.Value
	}
	return entry.Default
}

func shownValue(kind settings.Kind, value string) string {
	switch kind {
	case settings.KindBool:
		if value == "true" {
			return "on"
		}
		return "off"
	case settings.KindDuration:
		if value == "" {
			return "not set"
		}
		return shownDuration(value)
	case settings.KindList:
		if list := listValues(value); len(list) > 0 {
			return strings.Join(list, ", ")
		}
		return "none"
	}
	if value == "" {
		return "not set"
	}
	return value
}

func shownDuration(value string) string {
	d, err := time.ParseDuration(value)
	if err != nil {
		return value
	}
	const day = 24 * time.Hour
	switch {
	case d == 0:
		return "0s"
	case d%day == 0:
		return count(int(d/day), "day")
	}
	text := d.String()
	if strings.HasSuffix(text, "m0s") {
		text = strings.TrimSuffix(text, "0s")
	}
	if strings.HasSuffix(text, "h0m") {
		text = strings.TrimSuffix(text, "0m")
	}
	return text
}

func listValues(raw string) []string {
	var list []string
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return splitEntries(raw)
	}
	return list
}

func count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

const metricsTickEvery = time.Second

type metricsTickMsg struct {
	gen int
}

type metricsStoredRunsMsg struct {
	runs []string
	err  error
}

type metricsRunLoadedMsg struct {
	runID     string
	envelopes []metrics.Envelope
	err       error
}

type metricsInsightsMsg struct {
	insights metrics.Insights
	err      error
}

func (a *App) openMetricsPage() Cmd {
	if a.metricsPage != nil {
		return nil
	}
	a.usagePage = nil
	a.metricsPage = pages.NewMetricsPage(a.opts.Metrics)
	a.metricsPage.RebuildScopes(a.activeSession, a.currentRunID())
	a.metricsTickGen++
	a.metricsTickArmed = true
	return Batch(a.metricsStoredRunsCmd(), a.metricsTickCmd(a.metricsTickGen))
}

func (a *App) closeMetricsPage() {
	if a.metricsPage == nil {
		return
	}
	a.metricsPage = nil
	a.metricsTickArmed = false
}

func (a *App) toggleMetricsPage() Cmd {
	if a.metricsPage != nil {
		a.closeMetricsPage()
		return nil
	}
	return a.openMetricsPage()
}

func (a *App) currentRunID() string {
	if a.run == nil {
		return ""
	}
	return a.run.Checkpoint().WorkflowRunID
}

func (a *App) metricsTick(msg metricsTickMsg) Cmd {
	if a.metricsPage == nil || !a.metricsTickArmed || msg.gen != a.metricsTickGen {
		return nil
	}
	return a.metricsTickCmd(msg.gen)
}

func (a *App) metricsTickCmd(gen int) Cmd {
	return after(a.ctx, metricsTickEvery, metricsTickMsg{gen: gen})
}

func (a *App) metricsStoredRunsCmd() Cmd {
	source := a.opts.Metrics
	if source == nil {
		return nil
	}
	return func() Msg {
		runs, err := source.StoredRuns()
		return metricsStoredRunsMsg{runs: runs, err: err}
	}
}

func (a *App) metricsRunCmd(runID string) Cmd {
	source := a.opts.Metrics
	if source == nil {
		return nil
	}
	return func() Msg {
		envelopes, err := source.ReadRunMetrics(runID)
		return metricsRunLoadedMsg{runID: runID, envelopes: envelopes, err: err}
	}
}

func (a *App) metricsInsightsCmd(page *pages.MetricsPage) Cmd {
	source := a.opts.Metrics
	if source == nil || !page.StartInsights() {
		return nil
	}
	return func() Msg {
		history, err := source.MetricHistory(time.Time{})
		return metricsInsightsMsg{insights: metrics.BuildInsights(history), err: err}
	}
}

func (a *App) metricsStoredRuns(msg metricsStoredRunsMsg) Cmd {
	if a.metricsPage == nil {
		return nil
	}
	a.metricsPage.ApplyStoredRuns(msg.runs, msg.err)
	a.metricsPage.RebuildScopes(a.activeSession, a.currentRunID())
	if runID, ok := a.metricsPage.PrepareLoad(); ok {
		return a.metricsRunCmd(runID)
	}
	return nil
}

func (a *App) metricsRunLoaded(msg metricsRunLoadedMsg) Cmd {
	if a.metricsPage == nil {
		return nil
	}
	a.metricsPage.ApplyRunLoaded(msg.runID, msg.envelopes, msg.err)
	return nil
}

func (a *App) metricsEvent(do string) Cmd {
	page := a.metricsPage
	if page == nil {
		return nil
	}
	switch do {
	case "close":
		a.closeMetricsPage()
	case "next":
		page.NextTab()
	case "scope":
		runID, ok := page.CycleScope()
		if !ok {
			return nil
		}
		return a.metricsRunCmd(runID)
	case "refresh":
		page.StartRefresh()
		var cmds []Cmd
		if a.opts.Metrics != nil {
			cmds = append(cmds, a.metricsStoredRunsCmd())
		}
		if page.Tab() == dashboard.Insights {
			if cmd := a.metricsInsightsCmd(page); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
		return Batch(cmds...)
	default:
		index, err := strconv.Atoi(do)
		if err != nil || index < 1 || index > len(dashboard.Tabs) {
			return nil
		}
		page.SetTab(dashboard.Tab(index - 1))
	}
	if page.WantsInsights() {
		return a.metricsInsightsCmd(page)
	}
	return nil
}

const doUsage = pages.DoUsage

const usageTimeout = 30 * time.Second

type usageLoadedMsg struct {
	gen               int
	provider, account string
	quota             core.ProviderQuota
	err               error
}

func (a *App) toggleUsagePage() Cmd {
	if a.usagePage != nil {
		a.usagePage = nil
		return nil
	}
	a.closeMetricsPage()
	a.usagePage = &pages.UsagePage{Entries: a.usageEntries()}
	return a.loadUsage(false)
}

func (a *App) usageEntries() []*pages.UsageEntry {
	var entries []*pages.UsageEntry
	if svc := a.opts.Config; svc != nil {
		statuses, err := svc.Providers()
		if err != nil {
			a.notice(levelWarning, "usage: "+err.Error())
		}
		for _, status := range statuses {
			if !status.Configured {
				continue
			}
			label := pages.ProviderLabel(status)
			accounts, err := svc.Accounts(status.Name)
			if err != nil || len(accounts) == 0 {
				entries = append(entries, &pages.UsageEntry{Provider: status.Name, Label: label})
				continue
			}
			for _, account := range accounts {
				entry := &pages.UsageEntry{Provider: status.Name, Account: account.Slug, Label: label}
				if len(accounts) > 1 {
					entry.Label += " · " + cmp.Or(account.Name, account.Slug)
				}
				entries = append(entries, entry)
			}
		}
	}
	for _, model := range a.quotaModels() {
		provider, _, ok := pages.SplitModelID(model)
		if ok && !slices.ContainsFunc(entries, func(e *pages.UsageEntry) bool { return e.Provider == provider }) {
			entries = append(entries, &pages.UsageEntry{Provider: provider, Label: failover.ProviderLabel(provider)})
		}
	}
	slices.SortStableFunc(entries, func(x, y *pages.UsageEntry) int {
		return strings.Compare(strings.ToLower(x.Label), strings.ToLower(y.Label))
	})
	return entries
}

func (a *App) usageInUse() func(e *pages.UsageEntry) bool {
	chosen := map[string]string{}
	for _, model := range a.quotaModels() {
		if provider, _, ok := pages.SplitModelID(model); ok {
			chosen[provider] = a.accountFor(provider)
		}
	}
	return func(e *pages.UsageEntry) bool {
		account, ok := chosen[e.Provider]
		if !ok {
			return false
		}
		if e.Account == "" || account == e.Account {
			return true
		}
		return account == "" && e.Account == a.defaultAccountSlug(e.Provider)
	}
}

func (a *App) loadUsage(fresh bool) Cmd {
	page, backend := a.usagePage, a.opts.Backend
	if page == nil || backend == nil {
		return nil
	}
	page.Gen++
	gen, ctx := page.Gen, a.ctx
	cmds := make([]Cmd, 0, len(page.Entries))
	for _, entry := range page.Entries {
		entry.Loading = true
		provider, account := entry.Provider, entry.Account
		cmds = append(cmds, func() Msg {
			ctx, cancel := context.WithTimeout(ctx, usageTimeout)
			defer cancel()
			quota, err := backend.ProviderQuota(ctx, provider, account, fresh)
			return usageLoadedMsg{gen: gen, provider: provider, account: account, quota: quota, err: err}
		})
	}
	return Batch(cmds...)
}

func (a *App) usageLoaded(msg usageLoadedMsg) {
	page := a.usagePage
	if page == nil || msg.gen != page.Gen {
		return
	}
	for _, entry := range page.Entries {
		if entry.Provider == msg.provider && entry.Account == msg.account {
			entry.Loading, entry.Quota, entry.Err = false, msg.quota, msg.err
		}
	}
}

func (a *App) usageEvent(do string) Cmd {
	switch do {
	case "close":
		a.usagePage = nil
	case "refresh":
		return Batch(a.loadUsage(true), a.refreshQuota(true, false))
	}
	return nil
}
