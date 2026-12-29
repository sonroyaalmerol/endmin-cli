package cli

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

const metricsUsage = `metrics commands:
  endmin metrics insights [--agent-dir <path>] [--since <duration>] [--json]

insights reads the metrics history of every project and reports which models work best in
endmin, which tools and skills each uses and fails at, where each leaves its stage's scope, and
how all of it differs by language, system, project, workflow and version. --since 720h reads the
last 30 days; the history is kept as long as the storage.keep_metrics setting says.`

func Metrics(args []string, stdout io.Writer) (err error) {
	if len(args) == 0 || args[0] != "insights" {
		return errors.New(metricsUsage)
	}
	flags, agentDir := Flags("metrics insights")
	since := flags.Duration("since", 0, "read only the last duration of history, such as 720h")
	asJSON := flags.Bool("json", false, "print the insights as JSON")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	dir, err := AgentDir(*agentDir)
	if err != nil {
		return err
	}
	store, err := workflow.Open(dir, nil)
	if err != nil {
		return err
	}
	defer base.JoinErr(&err, store.Close)
	var from time.Time
	if *since > 0 {
		from = time.Now().Add(-*since)
	}
	history, err := store.ReadMetricHistory(from)
	if err != nil {
		return err
	}
	in := metrics.BuildInsights(history)
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(in)
	}
	return writeInsights(stdout, in)
}

func pct(rate float64, samples int64) string {
	if samples == 0 {
		return "-"
	}
	return fmt.Sprintf("%.1f%%", 100*rate)
}

func driftRate(t metrics.Tally) string {
	if t.ToolCalls == 0 {
		return "-"
	}
	return fmt.Sprintf("%.1f", t.DriftPer100Tools())
}

func contextShares(t metrics.Tally) string {
	total := t.SystemBytes + t.SchemaBytes + t.DialogueBytes + t.ToolResultsBytes
	if total == 0 {
		return "-"
	}
	share := func(bytes int64) float64 { return 100 * float64(bytes) / float64(total) }
	return fmt.Sprintf("%.0f/%.0f/%.0f/%.0f%%", share(t.SystemBytes), share(t.SchemaBytes), share(t.DialogueBytes), share(t.ToolResultsBytes))
}

func writeInsights(w io.Writer, in metrics.Insights) error {
	if in.Units == 0 {
		_, err := fmt.Fprintln(w, "No metrics history yet: it fills as runs and sessions work.")
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	var werr error
	put := func(format string, a ...any) {
		if werr == nil {
			_, werr = fmt.Fprintf(tw, format, a...)
		}
	}
	section := func(title string, header ...string) {
		put("\n%s\n%s\n", title, strings.Join(header, "\t"))
	}
	row := func(cells ...any) {
		parts := make([]string, len(cells))
		for i, c := range cells {
			parts[i] = fmt.Sprint(c)
		}
		put("%s\n", strings.Join(parts, "\t"))
	}
	put("%d runs and sessions, %s to %s\n", in.Units, in.Since.Local().Format(time.DateOnly), in.Until.Local().Format(time.DateOnly))

	section("MODELS (score: handoffs 3, checks 2, tool errors 2, scope 2, failed calls 1)",
		"model", "runs", "score", "handoff ok", "checks ok", "tool err", "drift/100", "call fail", "failed/calls", "retries", "cut off", "tok/s", "cost", "$/handoff")
	for _, m := range in.Models {
		row(m.Model, m.Units, fmt.Sprintf("%.0f", m.Score()),
			pct(m.HandoffAcceptRate(), m.HandoffsAccepted+m.HandoffsRejected), pct(m.CheckPassRate(), m.ChecksPassed+m.ChecksFailed),
			pct(m.ToolErrorRate(), m.ToolCalls), driftRate(m.Tally), pct(m.CallFailRate(), m.Calls), fmt.Sprintf("%d/%d", m.FailedCalls, m.Calls), m.Retries,
			pct(m.LengthStopRate(), m.Turns), fmt.Sprintf("%.0f", m.TokensPerSecond()),
			fmt.Sprintf("$%.2f", m.CostUSD), fmt.Sprintf("$%.2f", m.CostPerHandoff()))
	}

	section("SCOPE DRIFT BY MODEL AND STAGE", "model", "stage", "drifts", "tool calls", "drift/100", "handoff ok")
	stages := slices.DeleteFunc(slices.Clone(in.ModelStages), func(r metrics.ModelStageRow) bool { return r.ScopeDrifts == 0 })
	slices.SortFunc(stages, func(a, b metrics.ModelStageRow) int { return cmp.Compare(b.DriftPer100Tools(), a.DriftPer100Tools()) })
	for _, r := range stages {
		row(r.Model, r.Stage, r.ScopeDrifts, r.ToolCalls, driftRate(r.Tally), pct(r.HandoffAcceptRate(), r.HandoffsAccepted+r.HandoffsRejected))
	}

	section("TOOLS BY MODEL", "tool", "model", "calls", "errors", "err", "denied")
	for _, t := range in.Tools {
		row(t.Tool, "all", t.Calls, t.Errors, pct(t.ErrorRate(), t.Calls), t.Denied)
		for _, m := range t.ByModel {
			row("", m.Model, m.Calls, m.Errors, pct(m.ErrorRate(), m.Calls), m.Denied)
		}
	}

	section("REFUSALS AND FAILURES BY TOOL", "tool", "reason", "count")
	for _, t := range in.Tools {
		for _, r := range t.Reasons {
			row(t.Tool, r.Key, r.Count)
		}
	}

	section("REVIEWS", "of", "reviews", "asked for changes", "no verdict", "fixed", "repeated", "withdrawn")
	events := map[string]int64{}
	for _, e := range in.Events {
		if e.Kind == metrics.EventReview || e.Kind == metrics.EventFindings {
			events[e.Subject] += e.Count
		}
	}
	for _, kind := range []string{metrics.ReviewPass, metrics.ReviewFinal} {
		of := func(result string) int64 { return events[metrics.ReviewSubject(kind, result)] }
		changes, blocked, none := of("changes"), of("blocked"), of("none")
		row(kind, of("approve")+changes+blocked+none, changes, blocked+none, of(metrics.FindingsFixed), of(metrics.FindingsRepeated), of(metrics.FindingsWithdrawn))
	}

	put("\nSkill reads in %d of %d runs and sessions\n", in.Total.SkillUnits, in.Units)
	section("SKILLS BY MODEL", "skill", "model", "reads", "failed/denied", "user invocations")
	for _, s := range in.Skills {
		row(s.Skill, "all", s.Reads, s.Failed, s.Invocations)
		for _, m := range s.ByModel {
			row("", m.Key, m.Count, "", "")
		}
	}

	section("HARNESS EVENTS", "event", "subject", "model", "stage", "count")
	for _, e := range in.Events {
		row(e.Kind, cmp.Or(e.Subject, "-"), e.Model, cmp.Or(e.Stage, "-"), e.Count)
	}

	section("ENVIRONMENTS", "by", "value", "runs", "score", "handoff ok", "tool err", "drift/100", "cost")
	for _, e := range in.Environments {
		row(e.Dimension, e.Value, e.Units, fmt.Sprintf("%.0f", e.Score()), pct(e.HandoffAcceptRate(), e.HandoffsAccepted+e.HandoffsRejected),
			pct(e.ToolErrorRate(), e.ToolCalls), driftRate(e.Tally), fmt.Sprintf("$%.2f", e.CostUSD))
	}
	section("RUN REPORT BY MODEL", "model", "repeats", "rereads", "discovery", "first edit", "fresh", "rework", "steers", "recovered", "$/task", "context sys/tools/talk/results")
	report := func(model string, t metrics.Tally) {
		firstEdit, taskCost := "-", "-"
		if t.FirstEdits > 0 {
			firstEdit = t.AvgFirstEdit().Round(time.Second).String()
		}
		if t.TasksDone > 0 {
			taskCost = fmt.Sprintf("$%.2f", t.CostPerTask())
		}
		row(model, t.DuplicateCalls, t.RecoveryReads, t.DiscoveryCalls, firstEdit, pct(t.FreshRate(), t.FreshHandoffs+t.UnfreshHandoffs),
			t.Rework, t.Steers, fmt.Sprintf("%d/%d", t.RecoveriesDone, t.Recoveries), taskCost, contextShares(t))
	}
	report("all", in.Total)
	for _, m := range in.Models {
		report(m.Model, m.Tally)
	}
	return errors.Join(werr, tw.Flush())
}
