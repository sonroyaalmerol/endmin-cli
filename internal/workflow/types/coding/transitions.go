package coding

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/evidence"
)

const (
	remainingHeading = "Remaining risks"
)

var remainingBullet = regexp.MustCompile(`^(?:[-*+]|\d+[.)])\s+`)

func remainingValue(report string) json.RawMessage {
	out := adapter.Remaining{Remaining: []string{}}
	var items []string
	inFence := false
	for line := range strings.SplitSeq(evidence.SectionBody(report, remainingHeading), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
		}
		if !inFence && remainingBullet.MatchString(trimmed) {
			items = append(items, remainingBullet.ReplaceAllString(trimmed, ""))
			continue
		}
		if trimmed == "" && !inFence {
			continue
		}
		text := trimmed
		if inFence {
			text = line
		}
		if len(items) == 0 {
			items = append(items, trimmed)
			continue
		}
		items[len(items)-1] += "\n" + text
	}
	for _, item := range items {
		if item == "" || strings.EqualFold(strings.TrimSuffix(item, "."), "none") {
			continue
		}
		out.Remaining = append(out.Remaining, item)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		panic(err)
	}
	return raw
}

const (
	recoverySummaryBytes = 12000
	recoveryListBytes    = 1500

	recoveryHeading      = "\n## Run record at this recovery\n"
	recoveryAttemptsFmt  = "Passes: %d implementation, %d refine, %d failed.\n"
	recoveryFilesFmt     = "\n### Files the run modified\n%s\n"
	recoveryTestsFmt     = "\n### Failing tests of the latest check\n%s\n"
	recoveryNoContextFmt = "\nThe working context is unavailable: %v\n"
	recoveryNoFilesFmt   = "\nThe modified files are unavailable: %v\n"
)

func (e *Engine) recoverySummary(ctx context.Context, id string, saved workflow.State) string {
	var out base.TextBuffer
	out.Add(recoveryHeading)
	out.Addf(recoveryAttemptsFmt, saved.ImplementCalls, saved.RefineCalls, saved.WorkerFailures)
	files, err := e.runFiles(ctx, id)
	if err != nil {
		out.Addf(recoveryNoFilesFmt, err)
	}
	if saved.Fast {
		files = mergeSorted(files, e.fast.ChangedFiles(id, saved))
	}
	if len(files) > 0 {
		out.Addf(recoveryFilesFmt, base.ClipBytes(strings.Join(files, "\n"), recoveryListBytes))
	}
	var tests []string
	for _, test := range e.evidence.FailedTests(id) {
		tests = append(tests, test.Package+" "+test.Name)
	}
	if len(tests) > 0 {
		out.Addf(recoveryTestsFmt, base.ClipBytes(strings.Join(tests, "\n"), recoveryListBytes))
	}
	standing, err := e.store.WorkingContext(id, safeguards{e: e}.WorkingInput(ctx, id))
	if err != nil {
		out.Addf(recoveryNoContextFmt, err)
	}
	out.Add("\n" + standing + "\n")
	return base.ClipBytes(out.String(), recoverySummaryBytes)
}

func (e *Engine) executeRecord(ctx context.Context, id string) string {
	var parts []string
	if e.baseline(id) != nil {
		if files, err := e.runFiles(ctx, id); err == nil && len(files) > 0 {
			parts = append(parts, "Files the run changed so far: "+strings.Join(files, ", ")+".")
		}
	}
	if changes := strings.TrimSpace(section(e.lastImplementReport(id), "Changes")); changes != "" {
		parts = append(parts, "The last implementation pass reported:\n"+changes)
	}
	if len(parts) == 0 {
		return ""
	}
	return fmt.Sprintf(ExecuteRecordFmt, strings.Join(parts, "\n\n"))
}

func (e *Engine) lastImplementReport(id string) string {
	output := e.store.StageOutput(id, workflow.StageExecute)
	entries, err := e.store.ReadDir(output)
	if err != nil {
		return ""
	}
	var newest fs.DirEntry
	var newestAt time.Time
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "implement") || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if newest == nil || info.ModTime().After(newestAt) {
			newest, newestAt = entry, info.ModTime()
		}
	}
	if newest == nil {
		return ""
	}
	data, err := e.store.ReadFile(filepath.Join(output, newest.Name()))
	if err != nil {
		return ""
	}
	return string(data)
}

func (e *Engine) unfinishedRecovery(ctx context.Context, marker spec.Marker, saved workflow.State, outcome workflow.Outcome) string {
	if marker.Stage != workflow.StageResearch || outcome != workflow.OutcomeDone || saved.Recoveries == 0 {
		return ""
	}
	files, err := e.ownFiles(ctx, marker.ID)
	if err != nil || len(files) == 0 {
		return ""
	}
	return fmt.Sprintf(ErrRecoveryUncommittedFmt, len(files))
}

func blockedWithCommits(marker spec.Marker, outcome workflow.Outcome, markdown string) string {
	if marker.Stage != workflow.StageExecute || outcome != workflow.OutcomeBlocked || strings.TrimSpace(section(markdown, commitHeading)) == "" {
		return ""
	}
	return ErrBlockedWithCommits
}

const passReviewExhaustedFmt = "Review findings are still open and the implementer stopped making progress in this stage. Answer each finding under ## " + evidence.DeviationsHeading + " and hand off with outcome done, or end Execute with outcome blocked and the evidence.\n\n%s"

func implementExhausted(s workflow.State) bool {
	return s.Stalled != ""
}

func hasDeviations(markdown string) bool {
	body := strings.ToLower(strings.TrimSpace(section(markdown, evidence.DeviationsHeading)))
	body = strings.Trim(body, " \t\r\n-.*_`")
	return body != "" && body != "none" && body != "n/a"
}

func pendingFindings(pending string) (string, bool) {
	header := fmt.Sprintf(PassReviewChangesFmt, ToolImplementWorkerName)
	_, after, found := strings.Cut(pending, header)
	if !found {
		return "", false
	}
	return strings.TrimSpace(after), true
}

func pendingReason(pending string) string {
	reason := strings.TrimPrefix(strings.TrimSpace(pending), PassReviewWaiting)
	reason, _, _ = strings.Cut(reason, fmt.Sprintf(PassReviewChangesFmt, ToolImplementWorkerName))
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return VerifyNoVerdict
	}
	return reason
}
