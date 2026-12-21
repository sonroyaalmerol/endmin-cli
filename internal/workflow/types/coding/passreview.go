package coding

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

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
	diff, err := e.filesDiff(ctx, unreviewed)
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
		task := fmt.Sprintf(PassReviewTaskFmt, assignment, paths, earlier)
		verdict, report, err = e.verify(ctx, run, task, VerifyInput{Pass: true, Handoff: e.passHandoff(*res), Diff: diff}, update)
	}
	if ctx.Err() != nil {
		return ctx.Err()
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
		if pending == "" {
			s.PassReviewFiles = slices.DeleteFunc(s.PassReviewFiles, func(file string) bool { return slices.Contains(unreviewed, file) })
		}
	})
	return saveErr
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
