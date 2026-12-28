package coding

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	specpkg "github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

type PlanParams struct {
	From  int    `json:"from,omitempty"`
	Notes string `json:"notes,omitempty"`
	RunID string `json:"runId,omitempty"`
}

type passVerdict int

const (
	passApproved passVerdict = iota
	passChanges
	passWaiting
)

func (e *Engine) implementStalled(runID string) bool {
	saved, err := e.store.ReadState(runID)
	return err == nil && implementExhausted(saved)
}

func (e *Engine) passVerdict(runID string) (passVerdict, string) {
	saved, err := e.store.ReadState(runID)
	switch {
	case err != nil:
		return passWaiting, ""
	case saved.PassReviewPending == "":
		return passApproved, ""
	case strings.HasPrefix(saved.PassReviewPending, fmt.Sprintf(PassReviewChangesFmt, ToolImplementWorkerName)):
		return passChanges, saved.PassReviewPending
	}
	return passWaiting, saved.PassReviewPending
}

func (e *Engine) implementPlan(ctx context.Context, p PlanParams, onUpdate adapter.Update) (adapter.ToolResult, error) {
	if p.RunID == "" {
		return adapter.ToolResult{}, errors.New(ErrImplementPlanStage)
	}
	steps, digest := e.planSteps(p.RunID)
	if len(steps) == 0 {
		return adapter.ToolResult{IsError: true, Text: PlanNoStepsText}, nil
	}
	from := max(p.From, 1)
	if from > len(steps) {
		return adapter.ToolResult{IsError: true, Text: fmt.Sprintf(PlanFromFmt, from, len(steps))}, nil
	}
	var done []string
	state, err := e.store.ReadState(p.RunID)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	state.AdoptPlan(digest)
	for n := from; n <= len(steps); n++ {
		if p.From == 0 && state.PlanStepApproved(n) {
			continue
		}
		line, stop, err := e.planStep(ctx, p, n, len(steps), steps[n-1], onUpdate)
		if err != nil {
			return adapter.ToolResult{}, err
		}
		if stop != "" {
			if e.implementStalled(p.RunID) {
				return adapter.ToolResult{Text: planSummary(done) + fmt.Sprintf(PlanStalledFmt, n, len(steps), stop)}, nil
			}
			text := planSummary(done) + fmt.Sprintf(PlanStoppedFmt, n, len(steps), stop)
			if n < len(steps) {
				text += fmt.Sprintf(PlanGoOnFmt, n+1)
			}
			return adapter.ToolResult{Text: text}, nil
		}
		state, err = e.store.UpdateState(p.RunID, func(s *workflow.State) {
			s.AdoptPlan(digest)
			s.ApprovePlanStep(n)
		})
		if err != nil {
			return adapter.ToolResult{}, err
		}
		done = append(done, line)
	}
	var pending []string
	for i := range steps {
		if !state.PlanStepApproved(i + 1) {
			pending = append(pending, fmt.Sprint(i+1))
		}
	}
	if len(pending) > 0 {
		return adapter.ToolResult{Text: planSummary(done) + fmt.Sprintf(PlanPendingFmt, ToolImplementPlanName, strings.Join(pending, ", "))}, nil
	}
	return adapter.ToolResult{Text: planSummary(done) + PlanDoneText}, nil
}

func (e *Engine) planStep(ctx context.Context, p PlanParams, n, total int, step string, onUpdate adapter.Update) (string, string, error) {
	prompt := fmt.Sprintf(PlanStepFmt, n, total, step)
	var notes string
	if text := strings.TrimSpace(p.Notes); text != "" {
		notes = fmt.Sprintf(PlanNotesFmt, text)
	}
	var continuation string
	var changed []string
	var last string
	for pass := 1; ; pass++ {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		if reason := e.reserveImplementCall(p.RunID); reason != "" {
			if last != "" {
				reason += "\n\n" + last
			}
			return "", reason, nil
		}
		res, files, err := e.implementPass(ctx, ImplementParams{Prompt: prompt + notes + continuation, RunID: p.RunID, PlanStep: step}, onUpdate)
		if err != nil {
			return "", "", err
		}
		changed = mergeSorted(changed, files)
		last = res.Text + passChanged(changed)
		if res.IsError {
			if res.Details[detailUnsubmitted] == true {
				continuation = PlanResumeText + passChanged(changed)
				if report, _ := res.Details[detailPartialReport].(string); report != "" {
					continuation += fmt.Sprintf(PlanResumeReportFmt, report)
				}
				if recent, _ := res.Details[detailRecentTools].(string); recent != "" {
					continuation += fmt.Sprintf(PlanResumeToolsFmt, recent)
				}
				continue
			}
			return "", last, nil
		}
		continuation = ""
		verdict, findings := e.passVerdict(p.RunID)
		switch verdict {
		case passApproved:
			report, _ := res.Details[detailArtifactKey].(string)
			return fmt.Sprintf(PlanStepDoneFmt, n, total, pass, report, strings.Join(changed, ", ")), "", nil
		case passChanges:
			last = res.Text
			prompt = fmt.Sprintf(PlanFixFmt, n, total, step, findings)
		default:
			return "", res.Text, nil
		}
	}
}

func (e *Engine) planSteps(id string) (steps []string, digest string) {
	plan, err := e.store.ReadFile(e.store.ArtifactPath(id, workflow.StagePlan))
	if err != nil {
		return nil, ""
	}
	return specpkg.Steps(string(plan)), workflow.PlanDigestOf(string(plan))
}

func planSummary(done []string) string {
	if len(done) == 0 {
		return ""
	}
	return strings.Join(done, "\n") + "\n\n"
}

var passArtifact = regexp.MustCompile(`^(implement|review)(-[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12})?\.md$`)

func (e *Engine) executeProgress(id string) string {
	dir := e.store.StageOutput(id, workflow.StageExecute)
	files, err := e.store.ReadDir(dir)
	if err != nil {
		return ""
	}
	var reports []fs.FileInfo
	for _, file := range files {
		if !passArtifact.MatchString(file.Name()) {
			continue
		}
		if info, err := file.Info(); err == nil && info.Mode().IsRegular() {
			reports = append(reports, info)
		}
	}
	if len(reports) == 0 {
		return ""
	}
	slices.SortFunc(reports, func(a, b fs.FileInfo) int {
		if order := b.ModTime().Compare(a.ModTime()); order != 0 {
			return order
		}
		return strings.Compare(a.Name(), b.Name())
	})
	var paths []string
	for _, report := range reports[:min(6, len(reports))] {
		paths = append(paths, filepath.Join(dir, report.Name()))
	}
	return "Previous Execute work exists. Use read_file on these recent reports and compare the plan and current changes before dispatching workers. Confirm the last approved step from review evidence. Resume unfinished work without repeating approved steps. A report name alone does not establish approval. Recent reports: " + strings.Join(paths, ", ")
}
