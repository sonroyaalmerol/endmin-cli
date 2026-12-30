package coding

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/progress"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/approved"
)

const (
	passReviewCallerLimit = 40
	reviewNoVerdict       = "none"
	// passReviewReturns is how many reviews in a row may ask for changes before
	// the stage counts as stalled. A reviewer that words the same finding anew
	// each time passes the check for repeated findings.
	passReviewReturns = 5
)

// reviewsPasses is false only while the whole change is verified at the end,
// so that something always reviews it.
func (e *Engine) reviewsPasses() bool {
	return e.cfg.Setting == nil || e.cfg.Setting(PassReviewSetting) != "false" || !e.verifies()
}

// reviewPass waits for the independent reviewer before returning control to
// the orchestrator. Only a reviewer can clear a pending pass across resumes.
func (e *Engine) reviewPass(ctx context.Context, run, assignment string, changed []string, res *adapter.ToolResult, update adapter.Update) error {
	var prior string
	var unreviewed []string
	_, err := e.store.UpdateState(run, func(s *workflow.State) {
		prior = s.PassReviewPending
		s.PassReviewPending = PassReviewWaiting
		s.PassReviewMissed = assignment
		s.PassReviewFiles = mergeSorted(s.PassReviewFiles, changed)
		unreviewed = slices.Clone(s.PassReviewFiles)
	})
	if err != nil {
		return err
	}
	if !e.reviewsPasses() {
		res.Text += "\n\n" + PassReviewLater
		_, err := e.store.UpdateState(run, func(s *workflow.State) { s.PassReviewPending, s.PassReviewMissed = "", "" })
		return err
	}
	seen, diff, err := e.passDiff(ctx, run, unreviewed)
	var verdict spec.Outcome
	var report string
	if err == nil {
		if diff == "" {
			diff = PassReviewNoDiff
		}
		paths, earlier := strings.Join(unreviewed, "\n"), prior
		if paths == "" {
			paths = PassReviewNone
		}
		if earlier == "" {
			earlier = PassReviewNone
		}
		task := fmt.Sprintf(PassReviewTaskFmt, assignment, paths, earlier) + e.passContext(ctx, run, diff, unreviewed)
		verdict, report, err = e.verify(ctx, run, task, VerifyInput{Pass: true, Handoff: e.passHandoff(*res), Diff: diff}, update)
	}
	if err == nil && verdict == spec.OutcomeApprove {
		_, latest, readErr := e.passDiff(ctx, run, unreviewed)
		if latest == "" {
			latest = PassReviewNoDiff
		}
		if readErr != nil || latest != diff {
			err = errors.Join(errors.New("pass changed during review"), readErr)
			verdict = ""
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := e.recordReview(run, metrics.ReviewPass, verdict, diff); err != nil {
		return err
	}
	pending := ""
	switch {
	case err != nil:
		report = err.Error()
		pending = PassReviewWaiting
	case verdict == spec.OutcomeChanges:
		pending = fmt.Sprintf(PassReviewChangesFmt, ToolImplementWorkerName)
	case verdict != spec.OutcomeApprove:
		pending = PassReviewWaiting
	}
	if pending != "" {
		pending += "\n" + report
		if verdict != spec.OutcomeChanges {
			pending += unresolvedChanges(prior)
		}
		res.Text += "\n\n" + pending
	} else {
		res.Text += "\n\n" + PassReviewApproved + "\n" + report
	}
	_, saveErr := e.store.UpdateState(run, func(s *workflow.State) {
		s.PassReviewPending = pending
		if verdict != "" {
			s.PassReviewMissed = ""
		}
		switch verdict {
		case spec.OutcomeApprove:
			s.PassReviewReturns = 0
		case spec.OutcomeChanges:
			s.PassReviewReturns++
			if s.PassReviewReturns >= passReviewReturns && s.Stalled == "" {
				s.Stalled = stalledReviews
			}
		}
		if pending == "" {
			s.PassReviewFiles = slices.DeleteFunc(s.PassReviewFiles, func(file string) bool { return slices.Contains(unreviewed, file) })
		}
	})
	if pending == "" {
		saveErr = errors.Join(saveErr, seen.Keep(e.store, run, approved.Reviewed))
	}
	return saveErr
}

func (e *Engine) recordReview(run, kind string, verdict spec.Outcome, diff string) error {
	data := ReviewedData{Kind: kind, Verdict: cmp.Or(string(verdict), reviewNoVerdict)}
	change := progress.Key(diff)
	if _, err := e.store.UpdateState(run, func(st *workflow.State) {
		data.Findings = ""
		open, had := st.OpenFindings[kind]
		switch verdict {
		case spec.OutcomeApprove:
			if had {
				data.Findings = metrics.FindingsFixed
				if open == change {
					data.Findings = metrics.FindingsWithdrawn
				}
				delete(st.OpenFindings, kind)
			}
		case spec.OutcomeChanges:
			if had {
				data.Findings = metrics.FindingsRepeated
			}
			if st.OpenFindings == nil {
				st.OpenFindings = map[string]string{}
			}
			st.OpenFindings[kind] = change
		}
	}); err != nil {
		return err
	}
	e.Emit(EventReviewed, data)
	return nil
}

func (e *Engine) passDiff(ctx context.Context, run string, files []string) (approved.Versions, string, error) {
	now, err := approved.Read(e.host.Cwd(), files)
	if err != nil {
		return nil, "", err
	}
	since, unseen, err := now.Diff(e.store, run, approved.Reviewed, files)
	if err != nil {
		return nil, "", err
	}
	diff, err := e.filesDiff(ctx, unseen)
	if err != nil {
		return nil, "", err
	}
	return now, since + diff, nil
}

func (e *Engine) passContext(ctx context.Context, run, diff string, files []string) string {
	var out string
	if graph, err := codegraph.Build(ctx, e.host.Cwd(), e.codeGraphOptions()); err == nil {
		inDiff := diffFiles(diff)
		callers := slices.DeleteFunc(graph.DiffImpact(diff).Decls, func(d codegraph.Decl) bool { return slices.Contains(inDiff, d.File) })
		if len(callers) > 0 {
			shown := codegraph.FormatDecls(callers[:min(len(callers), passReviewCallerLimit)])
			if hidden := len(callers) - passReviewCallerLimit; hidden > 0 {
				shown += fmt.Sprintf(PassReviewMoreFmt, hidden)
			}
			out += fmt.Sprintf(PassReviewCallersFmt, shown)
		}
	}
	unplanned := slices.DeleteFunc(e.unplanned(run), func(file string) bool { return !slices.Contains(files, file) })
	if len(unplanned) > 0 {
		out += fmt.Sprintf(PassReviewUnplannedFmt, strings.Join(unplanned, "\n"))
	}
	return out
}

// retryMissedReview reviews again what the last review gave no verdict on, as
// a model told to wait for one may well go on instead.
func (e *Engine) retryMissedReview(ctx context.Context, run string, update adapter.Update) (retried bool, _ error) {
	saved, err := e.store.ReadState(run)
	if err != nil || saved.PassReviewMissed == "" || len(saved.PassReviewFiles) == 0 {
		return false, nil
	}
	res := adapter.ToolResult{Text: PassReviewRetried}
	return true, e.reviewPass(ctx, run, saved.PassReviewMissed, nil, &res, update)
}

func unresolvedChanges(prior string) string {
	at := strings.Index(prior, fmt.Sprintf(PassReviewChangesFmt, ToolImplementWorkerName))
	if at < 0 {
		return ""
	}
	return "\n" + prior[at:]
}

func (e *Engine) passHandoff(res adapter.ToolResult) string {
	artifact, _ := res.Details[detailArtifactKey].(string)
	if artifact == "" {
		return res.Text
	}
	report, err := e.store.ReadFile(artifact)
	if err != nil {
		return res.Text
	}
	return res.Text + "\n\n" + string(report)
}

// mergeSorted adds files to a sorted set of them.
func mergeSorted(set, files []string) []string {
	for _, file := range files {
		if i, found := slices.BinarySearch(set, file); !found {
			set = slices.Insert(set, i, file)
		}
	}
	return set
}

// markdownVerdict reads the outcome under a review's Verdict heading. It
// accepts the verdict on the heading line or the next non-empty one, with
// emphasis or trailing punctuation, since weak models rarely match the format.
func markdownVerdict(text string) (spec.Outcome, bool) {
	const trim = " \t#*_`:.-"
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lead := strings.TrimSpace(line)
		rest, ok := strings.CutPrefix(strings.ToLower(strings.Trim(lead, trim)), "verdict")
		if !ok || !strings.HasPrefix(lead, "#") && !strings.HasPrefix(lead, "*") {
			continue
		}
		value := strings.Trim(rest, trim)
		for j := i + 1; value == "" && j < len(lines); j++ {
			value = strings.ToLower(strings.Trim(lines[j], trim))
		}
		word, _, _ := strings.Cut(value, " ")
		switch verdict := spec.Outcome(strings.Trim(word, trim)); verdict {
		case spec.OutcomeApprove, spec.OutcomeChanges, spec.OutcomeBlocked:
			return verdict, true
		}
		return "", false
	}
	return "", false
}
