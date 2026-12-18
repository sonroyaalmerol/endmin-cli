package app

import "github.com/sonroyaalmerol/endmin-cli/internal/ui/view"

func says(lines ...string) []view.Node {
	out := make([]view.Node, len(lines))
	for i, line := range lines {
		out[i] = text(view.Plain, line)
	}
	return out
}

func bars(items []barItem, format func(float64) string) []view.Node {
	if len(items) == 0 {
		return []view.Node{text(view.Muted, "no data")}
	}
	node := view.Node{Kind: view.Chart}
	for _, item := range topBars(items) {
		node.Points = append(node.Points, view.Point{Label: item.Label, Value: item.Value, Text: format(item.Value)})
	}
	return []view.Node{node}
}

// maxSpark is how many of the last calls a line of them shows.
const maxSpark = 200

func spark(values []float64, format func(float64) string) []view.Node {
	if len(values) == 0 {
		return []view.Node{text(view.Muted, "no data")}
	}
	node := view.Node{Kind: view.Spark}
	for _, value := range values[max(len(values)-maxSpark, 0):] {
		node.Points = append(node.Points, view.Point{Value: value, Text: format(value)})
	}
	return []view.Node{node}
}

// nodes is the page: its sections, and what can be done there.
func (p *metricsPage) nodes() []view.Node {
	tabs := view.Node{ID: "metrics", Kind: view.Block, Label: "Token & cost metrics", Detail: p.scope().label}
	for i, name := range metricsTabs {
		tone := view.Dim
		if i == p.tab {
			tone = view.Accent
		}
		tabs.Children = append(tabs.Children, view.Node{Kind: view.Text, Text: name, Tone: tone, Do: doMetrics + itoa(i+1)})
		tabs.Actions = append(tabs.Actions, view.Action{Do: doMetrics + itoa(i+1), Key: itoa(i + 1)})
	}
	tabs.Children = []view.Node{{Kind: view.Row, Children: tabs.Children}}
	tabs.Actions = append(tabs.Actions,
		view.Action{Do: doMetrics + "next", Key: "tab", Label: "next tab"},
		view.Action{Do: doMetrics + "scope", Key: "s", Label: "scope"},
		view.Action{Do: doMetrics + "refresh", Key: "r", Label: "refresh"},
		view.Action{Do: doMetrics + "close", Key: "esc", Label: "close"})
	out := []view.Node{tabs}
	if p.tab == metricsTabInsights {
		return append(out, p.insightsNodes()...)
	}
	if p.storedErr != nil {
		out = append(out, text(view.Warning, "stored runs unavailable: "+p.storedErr.Error()))
	}
	snap, envelopes, placeholder := p.resolve()
	if placeholder == "" && snap.Totals.Calls == 0 && len(envelopes) == 0 {
		placeholder = "no calls recorded yet for this scope"
	}
	if placeholder != "" {
		return append(out, text(view.Muted, placeholder))
	}
	var sections []metricsSection
	switch p.tab {
	case metricsTabTokens:
		sections = p.tokenSections(snap)
	case metricsTabLatency:
		sections = p.latencySections(snap, envelopes)
	case metricsTabTools:
		sections = p.toolSections(snap)
	default:
		sections = p.overviewSections(snap, envelopes)
	}
	for _, section := range sections {
		out = append(out, view.Node{Kind: view.Block, Label: section.title, Children: section.nodes})
	}
	return out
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
		page.tab = (page.tab + 1) % metricsTabCount
	case "scope":
		return page.cycleScope()
	case "refresh":
		return page.refresh()
	case "1", "2", "3", "4", "5":
		page.tab = int(do[0] - '1')
	}
	if page.tab == metricsTabInsights && page.insights == nil {
		return page.loadInsights()
	}
	return nil
}
