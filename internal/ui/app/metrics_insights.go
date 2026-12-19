package app

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

// The insights tab reads the metrics history of every project, whatever the
// scope, as its questions are about the models and the harness, not one run.

const (
	maxInsightRows = 15
	// minToolCalls is how many calls a tool and model pair needs before its
	// error rate is worth a row.
	minToolCalls = 5
)

type metricsInsightsMsg struct {
	insights metrics.Insights
	err      error
}

func (p *metricsPage) loadInsights() Cmd {
	if p.source == nil || p.insightsLoading {
		return nil
	}
	p.insightsLoading = true
	source := p.source
	return func() Msg {
		history, err := source.MetricHistory(time.Time{})
		return metricsInsightsMsg{insights: metrics.BuildInsights(history), err: err}
	}
}

func (p *metricsPage) applyInsights(msg metricsInsightsMsg) {
	p.insightsLoading = false
	p.insights, p.insightsErr = &msg.insights, msg.err
}

func (p *metricsPage) insightsNodes() []view.Node {
	switch {
	case p.insightsErr != nil:
		return []view.Node{text(view.Warning, "metrics history unavailable: "+p.insightsErr.Error())}
	case p.insights == nil:
		return []view.Node{text(view.Muted, "reading the metrics history of every project…")}
	case p.insights.Units == 0:
		return []view.Node{text(view.Muted, "no metrics history yet: it fills as runs and sessions work")}
	}
	in := *p.insights
	out := []view.Node{text(view.Dim, fmt.Sprintf("All projects · %d runs and sessions · %s to %s · kept for storage.keep_metrics",
		in.Units, in.Since.Local().Format(time.DateOnly), in.Until.Local().Format(time.DateOnly)))}
	for _, section := range insightSections(in) {
		out = append(out, view.Node{Kind: view.Block, Label: section.title, Children: section.nodes})
	}
	return out
}

func insightSections(in metrics.Insights) []metricsSection {
	return []metricsSection{
		{title: "Models — score in this harness (handoffs, checks, tool errors, scope, failed calls)", nodes: modelTable(in.Models)},
		{title: "Scope drift — by model and stage", nodes: driftTable(in.ModelStages)},
		{title: "Tools — most used", nodes: toolTable(in.Tools)},
		{title: "Tool failures — by tool and model", nodes: toolFailureTable(in.Tools)},
		{title: fmt.Sprintf("Skills — model reads in %d of %d runs and sessions", in.Total.SkillUnits, in.Units), nodes: skillTable(in.Skills)},
		{title: "Harness events — what the workflow said of the work", nodes: eventTable(in.Events)},
		{title: "Environments — by language, system, project, workflow and version", nodes: envTable(in.Environments)},
	}
}

func table(columns []view.Column, rows [][]view.Cell) []view.Node {
	if len(rows) == 0 {
		return []view.Node{text(view.Muted, "no data")}
	}
	return []view.Node{{Kind: view.Table, Columns: columns, Rows: rows}}
}

func cols(labels ...string) []view.Column {
	out := make([]view.Column, len(labels))
	for i, label := range labels {
		out[i] = view.Column{Label: label, Right: i > 0}
	}
	return out
}

func cell(s string) view.Cell { return view.Cell{Text: s} }

func countCell(n int64) view.Cell { return view.Cell{Text: fmt.Sprintf("%d", n)} }

// rateCell is a share of samples, n/a without any; high marks a rate that is
// bad when high.
func rateCell(rate float64, samples int64, badAt float64) view.Cell {
	if samples == 0 {
		return view.Cell{Text: "–", Tone: view.Dim}
	}
	c := view.Cell{Text: formatPercent(rate)}
	if badAt > 0 && rate >= badAt {
		c.Tone = view.Warning
	}
	return c
}

func goodRateCell(rate float64, samples int64) view.Cell {
	if samples == 0 {
		return view.Cell{Text: "–", Tone: view.Dim}
	}
	c := view.Cell{Text: formatPercent(rate)}
	if rate < 0.5 {
		c.Tone = view.Warning
	}
	return c
}

func scoreCell(t metrics.Tally) view.Cell {
	score := t.Score()
	c := view.Cell{Text: fmt.Sprintf("%.0f", score)}
	switch {
	case t.Units < 3:
		c.Tone = view.Dim
	case score >= 80:
		c.Tone = view.Success
	case score < 50:
		c.Tone = view.Warning
	}
	return c
}

func driftCell(t metrics.Tally) view.Cell {
	if t.ToolCalls == 0 {
		return view.Cell{Text: "–", Tone: view.Dim}
	}
	c := view.Cell{Text: fmt.Sprintf("%.1f", t.DriftPer100Tools())}
	if t.DriftPer100Tools() >= 5 {
		c.Tone = view.Warning
	}
	return c
}

func costCell(usd float64) view.Cell {
	if usd <= 0 {
		return view.Cell{Text: "–", Tone: view.Dim}
	}
	return cell(formatUSD(usd, true))
}

func modelTable(rows []metrics.ModelRow) []view.Node {
	var cells [][]view.Cell
	for _, r := range rows[:min(len(rows), maxInsightRows)] {
		cells = append(cells, []view.Cell{
			cell(r.Model), countCell(int64(r.Units)), scoreCell(r.Tally),
			goodRateCell(r.HandoffAcceptRate(), r.HandoffsAccepted+r.HandoffsRejected),
			goodRateCell(r.CheckPassRate(), r.ChecksPassed+r.ChecksFailed),
			rateCell(r.ToolErrorRate(), r.ToolCalls, 0.1),
			driftCell(r.Tally),
			rateCell(r.CallFailRate(), r.Calls, 0.05),
			rateCell(r.LengthStopRate(), r.Turns, 0.05),
			cell(fmt.Sprintf("%.0f", r.TokensPerSecond())),
			cell(formatDuration(r.AvgTTFT())),
			costCell(r.CostUSD), costCell(r.CostPerHandoff()),
		})
	}
	return table(cols("model", "runs", "score", "handoff ok", "checks ok", "tool err", "drift/100", "call fail", "cut off", "tok/s", "ttft", "cost", "$/handoff"), cells)
}

func driftTable(rows []metrics.ModelStageRow) []view.Node {
	rows = slices.DeleteFunc(slices.Clone(rows), func(r metrics.ModelStageRow) bool { return r.ScopeDrifts == 0 })
	slices.SortFunc(rows, func(a, b metrics.ModelStageRow) int {
		return cmp.Or(cmp.Compare(b.DriftPer100Tools(), a.DriftPer100Tools()), cmp.Compare(b.ScopeDrifts, a.ScopeDrifts))
	})
	var cells [][]view.Cell
	for _, r := range rows[:min(len(rows), maxInsightRows)] {
		cells = append(cells, []view.Cell{
			cell(r.Model), cell(r.Stage), countCell(r.ScopeDrifts), countCell(r.ToolCalls), driftCell(r.Tally),
			goodRateCell(r.HandoffAcceptRate(), r.HandoffsAccepted+r.HandoffsRejected),
		})
	}
	return table(cols("model", "stage", "drifts", "tool calls", "drift/100", "handoff ok"), cells)
}

func toolTable(rows []metrics.ToolRow) []view.Node {
	var cells [][]view.Cell
	for _, r := range rows[:min(len(rows), maxInsightRows)] {
		var top []string
		for _, m := range r.ByModel[:min(len(r.ByModel), 3)] {
			top = append(top, fmt.Sprintf("%s %d", m.Model, m.Calls))
		}
		var avg time.Duration
		if r.Calls > 0 {
			avg = r.Duration / time.Duration(r.Calls)
		}
		cells = append(cells, []view.Cell{
			cell(r.Tool), countCell(r.Calls), rateCell(r.ErrorRate(), r.Calls, 0.1), countCell(r.Denied),
			cell(formatDuration(avg)), cell(formatTokens(r.ResultBytes / max(r.Calls, 1))), cell(strings.Join(top, ", ")),
		})
	}
	columns := cols("tool", "calls", "err", "denied", "avg time", "avg bytes", "used most by")
	columns[len(columns)-1].Right = false
	return table(columns, cells)
}

type toolModel struct {
	tool string
	metrics.ToolModelRow
}

func toolFailureTable(rows []metrics.ToolRow) []view.Node {
	var pairs []toolModel
	for _, r := range rows {
		for _, m := range r.ByModel {
			if m.Errors > 0 && m.Calls >= minToolCalls {
				pairs = append(pairs, toolModel{tool: r.Tool, ToolModelRow: m})
			}
		}
	}
	slices.SortFunc(pairs, func(a, b toolModel) int {
		return cmp.Or(cmp.Compare(b.ErrorRate(), a.ErrorRate()), cmp.Compare(b.Errors, a.Errors))
	})
	var cells [][]view.Cell
	for _, p := range pairs[:min(len(pairs), maxInsightRows)] {
		cells = append(cells, []view.Cell{cell(p.tool), cell(p.Model), countCell(p.Calls), countCell(p.Errors), rateCell(p.ErrorRate(), p.Calls, 0.1)})
	}
	return table(cols("tool", "model", "calls", "errors", "err"), cells)
}

func skillTable(rows []metrics.SkillRow) []view.Node {
	var cells [][]view.Cell
	for _, r := range rows[:min(len(rows), maxInsightRows)] {
		var by []string
		for _, m := range r.ByModel[:min(len(r.ByModel), 3)] {
			by = append(by, fmt.Sprintf("%s %d", m.Key, m.Count))
		}
		cells = append(cells, []view.Cell{cell(r.Skill), countCell(r.Reads), countCell(r.Failed), countCell(r.Invocations), cell(strings.Join(by, ", "))})
	}
	columns := cols("skill", "reads", "failed/denied", "user invocations", "read most by")
	columns[4].Right = false
	return table(columns, cells)
}

func eventTable(rows []metrics.EventRow) []view.Node {
	var cells [][]view.Cell
	for _, r := range rows[:min(len(rows), maxInsightRows)] {
		cells = append(cells, []view.Cell{cell(r.Kind), cell(r.Subject), cell(r.Model), cell(r.Stage), countCell(r.Count)})
	}
	columns := cols("event", "subject", "model", "stage", "count")
	for i := range 4 {
		columns[i].Right = false
	}
	return table(columns, cells)
}

func envTable(rows []metrics.EnvRow) []view.Node {
	var cells [][]view.Cell
	shown := map[string]int{}
	for _, r := range rows {
		if shown[r.Dimension] >= 5 {
			continue
		}
		shown[r.Dimension]++
		cells = append(cells, []view.Cell{
			cell(r.Dimension), cell(r.Value), countCell(int64(r.Units)), scoreCell(r.Tally),
			goodRateCell(r.HandoffAcceptRate(), r.HandoffsAccepted+r.HandoffsRejected),
			rateCell(r.ToolErrorRate(), r.ToolCalls, 0.1), driftCell(r.Tally), costCell(r.CostUSD),
		})
	}
	columns := cols("by", "value", "runs", "score", "handoff ok", "tool err", "drift/100", "cost")
	columns[1].Right = false
	return table(columns, cells)
}
