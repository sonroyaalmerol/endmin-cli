package app

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

const doUsage = "usage/"

// usageTimeout bounds how long one provider may take to answer.
const usageTimeout = 30 * time.Second

// usagePage shows every account the user has with a provider and what it
// has left: the limits of a subscription, the credit of a balance.
type usagePage struct {
	gen     int
	entries []*usageEntry
}

// usageEntry is one account of a provider.
type usageEntry struct {
	provider string
	account  string
	label    string
	inUse    bool
	loading  bool
	quota    core.ProviderQuota
	err      error
}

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
	a.usagePage = &usagePage{entries: a.usageEntries()}
	return a.loadUsage(false)
}

// usageEntries are the accounts of every provider set up, those in use first.
func (a *App) usageEntries() []*usageEntry {
	inUse := map[string]bool{}
	for _, model := range a.quotaModels() {
		if provider, _, ok := splitModelID(model); ok {
			inUse[provider] = true
		}
	}
	var entries []*usageEntry
	if svc := a.opts.Config; svc != nil {
		statuses, err := svc.Providers()
		if err != nil {
			a.notice(levelWarning, "usage: "+err.Error())
		}
		for _, status := range statuses {
			if !status.Configured {
				continue
			}
			label := providerLabel(status)
			accounts, err := svc.Accounts(status.Name)
			if err != nil || len(accounts) == 0 {
				entries = append(entries, &usageEntry{provider: status.Name, label: label, inUse: inUse[status.Name]})
				continue
			}
			chosen := cmp.Or(a.accountFor(status.Name), defaultSlugOf(accounts))
			for _, account := range accounts {
				entry := &usageEntry{provider: status.Name, account: account.Slug, label: label, inUse: inUse[status.Name] && account.Slug == chosen}
				if len(accounts) > 1 {
					entry.label += " · " + cmp.Or(account.Name, account.Slug)
				}
				entries = append(entries, entry)
			}
		}
	}
	for provider := range inUse {
		if !slices.ContainsFunc(entries, func(e *usageEntry) bool { return e.provider == provider }) {
			entries = append(entries, &usageEntry{provider: provider, label: failover.ProviderLabel(provider), inUse: true})
		}
	}
	slices.SortStableFunc(entries, func(x, y *usageEntry) int {
		if x.inUse != y.inUse {
			if x.inUse {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(x.label), strings.ToLower(y.label))
	})
	return entries
}

// loadUsage asks every provider at once; each answer fills its own entry.
func (a *App) loadUsage(fresh bool) Cmd {
	page, backend := a.usagePage, a.opts.Backend
	if page == nil || backend == nil {
		return nil
	}
	page.gen++
	gen, ctx := page.gen, a.ctx
	cmds := make([]Cmd, 0, len(page.entries))
	for _, entry := range page.entries {
		entry.loading = true
		provider, account := entry.provider, entry.account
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
	if page == nil || msg.gen != page.gen {
		return
	}
	for _, entry := range page.entries {
		if entry.provider == msg.provider && entry.account == msg.account {
			entry.loading, entry.quota, entry.err = false, msg.quota, msg.err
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

// usageKind is how an entry is charged, by what its provider reported.
func (e *usageEntry) kind() agent.PlanKind {
	for _, group := range e.quota.Groups {
		if group.Kind != "" {
			return group.Kind
		}
		if group.Balance != nil && len(group.Buckets) == 0 {
			return agent.PlanBalance
		}
	}
	return agent.PlanSubscription
}

var usageSections = []struct {
	kind         agent.PlanKind
	title, about string
}{
	{agent.PlanSubscription, "Subscriptions", "You pay a fixed price; each limit refills on its own schedule."},
	{agent.PlanAllowance, "Pay as you go, with a free share", "A free share refills each day; beyond it, use is billed."},
	{agent.PlanBalance, "Prepaid balances", "Each request spends credit you bought; nothing refills until you top up."},
}

// nodes is the page: one section for each way of paying, and the providers
// that could not say.
func (p *usagePage) nodes(now time.Time) []view.Node {
	head := view.Node{ID: "usage", Kind: view.Block, Label: "Plans & usage", Detail: p.status(now)}
	head.Children = []view.Node{text(view.Muted, "How much each AI provider you set up has left. Bars fill up as you use a limit; at 100% that provider stops answering until the limit resets.")}
	head.Actions = []view.Action{
		{Do: doUsage + "refresh", Key: "r", Label: "check again"},
		{Do: doUsage + "close", Key: "esc", Label: "close"},
	}
	out := []view.Node{head}
	if len(p.entries) == 0 {
		return append(out, text(view.Muted, "No provider is set up yet. Run /setup to connect one."))
	}
	for _, section := range usageSections {
		block := view.Node{ID: "usage/" + string(section.kind), Kind: view.Block, Label: section.title, Detail: section.about}
		for _, entry := range p.entries {
			if entry.shown() && entry.kind() == section.kind {
				block.Children = append(block.Children, entry.node(now))
			}
		}
		if len(block.Children) > 0 {
			out = append(out, block)
		}
	}
	var failed, silent []view.Node
	var quiet []string
	for _, entry := range p.entries {
		switch {
		case entry.loading:
			silent = append(silent, text(view.Dim, entry.label+" · checking…"))
		case entry.err != nil:
			failed = append(failed, view.Node{Kind: view.Text, Spans: []view.Span{
				{Text: entry.label, Tone: view.Strong},
				{Text: " · could not check: " + entry.err.Error(), Tone: view.Warning},
			}})
		case !entry.shown():
			quiet = append(quiet, entry.label)
		}
	}
	if len(failed)+len(silent) > 0 {
		out = append(out, view.Node{ID: "usage/pending", Kind: view.Block, Label: "Not shown yet", Detail: "press r to check again", Children: append(silent, failed...)})
	}
	if len(quiet) > 0 {
		out = append(out, view.Node{ID: "usage/quiet", Kind: view.Block, Label: "Usage not shared", Children: []view.Node{
			text(view.Muted, strings.Join(quiet, ", ")+": these providers do not tell apps how much is left. Their own website shows it."),
		}})
	}
	return out
}

func (p *usagePage) status(now time.Time) string {
	var last time.Time
	for _, entry := range p.entries {
		if entry.loading {
			return "checking…"
		}
		if entry.quota.Fetched.After(last) {
			last = entry.quota.Fetched
		}
	}
	if last.IsZero() {
		return ""
	}
	return "checked " + ago(now.Sub(last))
}

// shown says whether the entry has numbers or a remark to show.
func (e *usageEntry) shown() bool {
	return !e.loading && e.err == nil && len(e.quota.Groups) > 0
}

func (e *usageEntry) node(now time.Time) view.Node {
	block := view.Node{ID: "usage/" + e.provider + "/" + e.account, Kind: view.Block, Label: e.label}
	var details []string
	if e.inUse {
		details = append(details, "in use now")
	}
	for _, group := range e.quota.Groups {
		if group.Plan != "" {
			details = append(details, group.Plan+" plan")
			break
		}
	}
	block.Detail = strings.Join(details, " · ")
	named := len(e.quota.Groups) > 1
	for _, group := range e.quota.Groups {
		if named {
			block.Children = append(block.Children, text(view.Strong, group.Name))
		}
		buckets := slices.Clone(group.Buckets)
		slices.SortStableFunc(buckets, func(x, y agent.QuotaBucket) int { return quotaWindowRank(x.Window) - quotaWindowRank(y.Window) })
		for _, bucket := range buckets {
			block.Children = append(block.Children, meterNode(bucket, now))
		}
		if group.Balance != nil {
			block.Children = append(block.Children, balanceNode(*group.Balance, group.Kind))
		}
		if group.Note != "" {
			block.Children = append(block.Children, text(view.Warning, group.Note))
		}
	}
	return block
}

func meterNode(bucket agent.QuotaBucket, now time.Time) view.Node {
	used := quotaUsed(bucket)
	label := windowName(bucket.Window)
	if bucket.Scope != "" {
		label += " (" + bucket.Scope + ")"
	}
	var parts []string
	if bucket.Limit > 0 {
		parts = append(parts, fmt.Sprintf("%s of %s %s", formatCount(bucket.Used), formatCount(bucket.Limit), cmp.Or(bucket.Unit, "used")))
	}
	parts = append(parts, fmt.Sprintf("%d%% left", max(100-used, 0)))
	parts = append(parts, resetPhrase(bucket, now))
	return view.Node{
		Kind:   view.Meter,
		Label:  label,
		Fill:   float64(used) / 100,
		Text:   fmt.Sprintf("%d%% used", used),
		Detail: strings.Join(parts, " · "),
		Tone:   usedTone(used),
	}
}

func balanceNode(balance agent.Balance, kind agent.PlanKind) view.Node {
	label := "Credit left  "
	if kind == agent.PlanSubscription {
		label = "Extra credit beyond the limits  "
	}
	spans := []view.Span{{Text: label, Tone: view.Muted}, {Text: money(balance.Amount, balance.Currency), Tone: view.Strong}}
	if balance.Amount <= 0 && kind == agent.PlanBalance {
		spans[1].Tone = view.Error
	}
	if balance.Granted > 0 {
		spans = append(spans, view.Span{Text: " · " + money(balance.Granted, balance.Currency) + " of it is free credit", Tone: view.Dim})
	}
	if balance.Spent > 0 {
		spans = append(spans, view.Span{Text: " · " + money(balance.Spent, balance.Currency) + " spent", Tone: view.Dim})
	}
	return view.Node{Kind: view.Text, Spans: spans}
}

// windowName says what a limit is in plain words.
func windowName(window string) string {
	switch window {
	case "5h":
		return "5-hour limit"
	case "session":
		return "Session limit"
	case "daily":
		return "Daily limit"
	case "weekly":
		return "Weekly limit"
	case "monthly":
		return "Monthly limit"
	}
	if hours, ok := strings.CutSuffix(window, "h"); ok {
		return hours + "-hour limit"
	}
	return strings.ToUpper(window[:min(len(window), 1)]) + window[min(len(window), 1):] + " limit"
}

// resetPhrase says when a limit refills, as a date and as a wait.
func resetPhrase(bucket agent.QuotaBucket, now time.Time) string {
	if bucket.Reset.IsZero() {
		if quotaUsed(bucket) == 0 {
			return "the clock starts with your next request"
		}
		return "no reset time given"
	}
	wait := bucket.Reset.Sub(now)
	if wait <= 0 {
		return "refilling now"
	}
	return "resets " + quotaResetTime(bucket.Reset, now) + " (in " + span(wait) + ")"
}

func usedTone(used int) view.Tone {
	switch {
	case used >= 90:
		return view.Error
	case used >= 70:
		return view.Warning
	}
	return view.Accent
}

// span reads a wait the way people say it: 45 min, 2h 13m, 3 days 4h.
func span(d time.Duration) string {
	d = d.Round(time.Minute)
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%d min", max(int(d.Minutes()), 1))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	}
	days := int(d.Hours()) / 24
	unit := "days"
	if days == 1 {
		unit = "day"
	}
	if hours := int(d.Hours()) % 24; hours > 0 {
		return fmt.Sprintf("%d %s %dh", days, unit, hours)
	}
	return fmt.Sprintf("%d %s", days, unit)
}

func ago(d time.Duration) string {
	if d < time.Minute {
		return "just now"
	}
	return span(d) + " ago"
}

var currencySigns = map[string]string{"USD": "$", "EUR": "€", "GBP": "£", "CNY": "¥", "JPY": "¥", "CAD": "CA$", "AUD": "A$"}

// money writes an amount with its currency's sign, or its code.
func money(amount float64, currency string) string {
	value := fmt.Sprintf("%.2f", amount)
	if sign, ok := currencySigns[strings.ToUpper(currency)]; ok {
		return sign + value
	}
	return strings.TrimSpace(value + " " + currency)
}

// formatCount writes a count short: 950, 12.5k, 3.2M.
func formatCount(n float64) string {
	switch {
	case n >= 1e9:
		return trimZero(fmt.Sprintf("%.1f", n/1e9)) + "B"
	case n >= 1e6:
		return trimZero(fmt.Sprintf("%.1f", n/1e6)) + "M"
	case n >= 1e4:
		return trimZero(fmt.Sprintf("%.1f", n/1e3)) + "k"
	}
	return fmt.Sprintf("%.0f", math.Round(n))
}
