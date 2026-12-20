package pages

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/clock"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/dashboard"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

const DoUsage = "usage/"

type UsagePage struct {
	Gen     int
	Entries []*UsageEntry
}

type UsageEntry struct {
	Provider string
	Account  string
	Label    string
	Loading  bool
	Quota    core.ProviderQuota
	Err      error
}

func (e *UsageEntry) kind() agent.PlanKind {
	for _, group := range e.Quota.Groups {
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

func (p *UsagePage) Nodes(c *clock.Frame, inUse func(e *UsageEntry) bool) []view.Node {
	head := view.Node{ID: "usage", Kind: view.Block, Label: "Plans & usage", Detail: p.status(c)}
	head.Children = []view.Node{Text(view.Muted, "How much each AI provider you set up has left. Bars fill up as you use a limit; at 100% that provider stops answering until the limit resets.")}
	head.Actions = []view.Action{
		{Do: DoUsage + "refresh", Key: "r", Label: "check again"},
		{Do: DoUsage + "close", Key: "esc", Label: "close"},
	}
	out := []view.Node{head}
	if len(p.Entries) == 0 {
		return append(out, Text(view.Muted, "No provider is set up yet. Run /setup to connect one."))
	}
	for _, section := range usageSections {
		block := view.Node{ID: "usage/" + string(section.kind), Kind: view.Block, Label: section.title, Detail: section.about}
		entries := slices.Clone(p.Entries)
		slices.SortStableFunc(entries, func(x, y *UsageEntry) int { return BoolOrder(inUse(x), inUse(y)) })
		for _, entry := range entries {
			if entry.shown() && entry.kind() == section.kind {
				extra := ""
				if inUse(entry) {
					extra = "in use now"
				}
				block.Children = append(block.Children, entry.node(c, extra))
			}
		}
		if len(block.Children) > 0 {
			out = append(out, block)
		}
	}
	var failed, silent []view.Node
	var quiet []string
	for _, entry := range p.Entries {
		switch {
		case entry.Loading:
			silent = append(silent, Text(view.Dim, entry.Label+" · checking…"))
		case entry.Err != nil:
			failed = append(failed, view.Node{Kind: view.Text, Spans: []view.Span{
				{Text: entry.Label, Tone: view.Strong},
				{Text: " · could not check: " + entry.Err.Error(), Tone: view.Warning},
			}})
		case !entry.shown():
			quiet = append(quiet, entry.Label)
		}
	}
	if len(failed)+len(silent) > 0 {
		out = append(out, view.Node{ID: "usage/pending", Kind: view.Block, Label: "Not shown yet", Detail: "press r to check again", Children: append(silent, failed...)})
	}
	if len(quiet) > 0 {
		out = append(out, view.Node{ID: "usage/quiet", Kind: view.Block, Label: "Usage not shared", Children: []view.Node{
			Text(view.Muted, strings.Join(quiet, ", ")+": these providers do not tell apps how much is left. Their own website shows it."),
		}})
	}
	return out
}

func (p *UsagePage) status(c *clock.Frame) string {
	var last time.Time
	for _, entry := range p.Entries {
		if entry.Loading {
			return "checking…"
		}
		if entry.Quota.Fetched.After(last) {
			last = entry.Quota.Fetched
		}
	}
	if last.IsZero() {
		return ""
	}
	return "checked " + c.Ago(last)
}

func (e *UsageEntry) shown() bool {
	return !e.Loading && e.Err == nil && len(e.Quota.Groups) > 0
}

func (e *UsageEntry) node(c *clock.Frame, extra string) view.Node {
	block := view.Node{ID: "usage/" + e.Provider + "/" + e.Account, Kind: view.Block, Label: e.Label}
	var details []string
	if extra != "" {
		details = append(details, extra)
	}
	for _, group := range e.Quota.Groups {
		if group.Plan != "" {
			details = append(details, group.Plan+" plan")
			break
		}
	}
	block.Detail = strings.Join(details, " · ")
	named := len(e.Quota.Groups) > 1
	for _, group := range e.Quota.Groups {
		if named {
			block.Children = append(block.Children, Text(view.Strong, group.Name))
		}
		buckets := slices.Clone(group.Buckets)
		slices.SortStableFunc(buckets, func(x, y agent.QuotaBucket) int { return windowRank(x.Window) - windowRank(y.Window) })
		for _, bucket := range buckets {
			block.Children = append(block.Children, meterNode(Refilled(bucket, c), c))
		}
		if group.Balance != nil {
			block.Children = append(block.Children, balanceNode(*group.Balance, group.Kind))
		}
		if group.Note != "" {
			block.Children = append(block.Children, Text(view.Warning, group.Note))
		}
	}
	return block
}

func meterNode(bucket agent.QuotaBucket, c *clock.Frame) view.Node {
	used := Used(bucket)
	label := WindowName(bucket.Window)
	if bucket.Scope != "" {
		label += " (" + bucket.Scope + ")"
	}
	var parts []string
	if bucket.Limit > 0 {
		parts = append(parts, fmt.Sprintf("%s of %s %s", dashboard.Quantity(bucket.Used), dashboard.Quantity(bucket.Limit), cmp.Or(bucket.Unit, "used")))
	}
	parts = append(parts, fmt.Sprintf("%d%% left", max(fullPercent-used, 0)))
	parts = append(parts, resetPhrase(bucket, c))
	return view.Node{
		Kind:   view.Meter,
		Label:  label,
		Fill:   float64(used) / fullPercent,
		Text:   fmt.Sprintf("%d%% used", used),
		Detail: strings.Join(parts, " · "),
		Tone:   UsedTone(used),
	}
}

func balanceNode(balance agent.Balance, kind agent.PlanKind) view.Node {
	label := "Credit left  "
	if kind == agent.PlanSubscription {
		label = "Extra credit beyond the limits  "
	}
	spans := []view.Span{{Text: label, Tone: view.Muted}, {Text: Money(balance.Amount, balance.Currency), Tone: view.Strong}}
	if balance.Amount <= 0 && kind == agent.PlanBalance {
		spans[1].Tone = view.Error
	}
	if balance.Granted > 0 {
		spans = append(spans, view.Span{Text: " · " + Money(balance.Granted, balance.Currency) + " of it is free credit", Tone: view.Dim})
	}
	if balance.Spent > 0 {
		spans = append(spans, view.Span{Text: " · " + Money(balance.Spent, balance.Currency) + " spent", Tone: view.Dim})
	}
	return view.Node{Kind: view.Text, Spans: spans}
}

func resetPhrase(bucket agent.QuotaBucket, c *clock.Frame) string {
	if bucket.Reset.IsZero() {
		if Used(bucket) == 0 {
			return "the clock starts with your next request"
		}
		return "no reset time given"
	}
	return "resets " + ResetTime(bucket.Reset, c.Now) + " (in " + c.Until(bucket.Reset) + ")"
}
