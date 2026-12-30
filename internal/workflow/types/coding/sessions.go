package coding

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/progress"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	specpkg "github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	projectfiles "github.com/sonroyaalmerol/endmin-cli/internal/workflow/changes"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/design"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/kept"
)

func (e *Engine) OnToolCall(ctx context.Context, ev adapter.ToolCallEvent) (*workflow.Block, map[string]any) {
	marker, gated := e.GatedMarker()
	if !gated {
		return nil, nil
	}
	e.NoteToolCall(ev)
	if reason := e.nativeVirtual(marker, ev); reason != "" {
		return &workflow.Block{Block: true, Reason: reason}, nil
	}
	if block := e.fast.Block(ctx, marker, ev.ToolName, ev.Input); block != nil {
		return block, nil
	}
	if block := e.scope.Block(ctx, marker, ev); block != nil {
		return block, nil
	}
	return e.decide(ctx, marker, ev)
}

func (e *Engine) OnInput(ctx context.Context, ev adapter.InputEvent) adapter.InputResult {
	if ev.Source != engine.SourceExtension {
		e.discover.ClearAwaiting()
	}
	return e.Engine.OnInput(ctx, ev)
}

func (e *Engine) OnAgentSettled(ctx context.Context, ev adapter.SettledEvent) {
	e.fast.WindowSettle(ctx)
	e.Engine.OnAgentSettled(ctx, ev)
}

func writesDesign(input map[string]any) bool {
	action, ok := input["action"].(string)
	return !ok || design.Writes(action)
}

func cloneInput(input map[string]any) map[string]any {
	out := make(map[string]any, len(input)+1)
	maps.Copy(out, input)
	return out
}

func (e *Engine) nativeVirtual(marker specpkg.Marker, ev adapter.ToolCallEvent) string {
	switch ev.ToolName {
	case "read", "ls", "grep", "find", "edit", "write":
	default:
		return ""
	}
	paths := toolloop.InputEditPaths(ev.Input)
	if path, ok := ev.Input["path"].(string); ok {
		paths = append(paths, path)
	}
	for _, path := range paths {
		if reason := e.nativeVirtualProblem(marker, ev.ToolName, path); reason != "" {
			return reason
		}
	}
	return ""
}

func (e *Engine) reserveScoutCall(id, prompt string) string {
	refusal := ""
	if _, err := e.store.UpdateState(id, func(s *workflow.State) {
		switch {
		case len(s.Trails["scoutStopped"]) > 0:
			refusal = workflow.ErrScoutStalled
		case !engine.AddTrail(s, "scoutPrompt", progress.Key(progress.Normalize(prompt))):
			refusal = workflow.ErrScoutRepeat
		}
	}); err != nil {
		return ""
	}
	return refusal
}

func (e *Engine) recordScoutResult(id string, res adapter.ToolResult, callErr error) {
	marker, live := e.LiveMarker()
	if !live || marker.Stage != workflow.StageResearch || marker.ID != id {
		return
	}
	trail := "scoutReport"
	text := res.Text
	if callErr != nil || res.IsError {
		trail = "scoutFailure"
	}
	if callErr != nil {
		text = callErr.Error()
	}
	_, err := e.store.UpdateState(id, func(s *workflow.State) {
		if !engine.AddTrail(s, trail, progress.Key(progress.Normalize(text))) {
			engine.AddTrail(s, "scoutStopped", trail)
		}
	})
	if err != nil {
		return
	}
}

func (e *Engine) reserveImplementCall(id string) string {
	return e.reservePass(id, workflow.ErrImplementCapFmt, func(s *workflow.State) *int {
		return &s.ImplementCalls
	}, func(s *workflow.State) string {
		return s.Stalled
	})
}

func (e *Engine) reserveRefineCall(id string) string {
	return e.reservePass(id, workflow.ErrRefineCapFmt, func(s *workflow.State) *int {
		return &s.RefineCalls
	}, func(s *workflow.State) string {
		return s.RefineStalled
	})
}

func (e *Engine) reservePass(id, refusalFmt string, count func(*workflow.State) *int, stalled func(*workflow.State) string) string {
	refusal := ""
	if _, err := e.store.UpdateState(id, func(s *workflow.State) {
		if reason := stalled(s); reason != "" {
			refusal = fmt.Sprintf(refusalFmt, reason)
			return
		}
		n := count(s)
		*n++
	}); err != nil {
		return ""
	}
	return refusal
}

const (
	stalledTree       = "the tree did not change"
	stalledFindings   = "the review repeated the same findings"
	stalledCall       = "the same call repeated"
	stalledReviews    = "review after review asked for changes"
	stalledRefine     = "the refine tree repeated"
	trailOpen         = "open"
	trailFindings     = "findings"
	trailRefineOpen   = "refine-open"
	trailVerifyReport = "verify-report"
	trailVerifyTree   = "verify-tree"
)

type passKind int

const (
	passImplement passKind = iota
	passRefine
)

func (e *Engine) recordImplementResult(ctx context.Context, id, prompt string, changed []string, res adapter.ToolResult, callErr error, kind passKind) (int, bool) {
	marker, live := e.LiveMarker()
	if !live || marker.Stage != workflow.StageExecute || marker.ID != id {
		return 0, false
	}
	failed := callErr != nil || res.IsError
	verdict, findings := e.passVerdict(id)
	tree := e.treeKey(ctx, id, changed)
	tracked := e.inRepository(ctx)
	st, err := e.store.UpdateState(id, func(s *workflow.State) {
		s.NoImplementer = callErr == nil && res.Details[DetailNoModel] == true
		if failed {
			s.WorkerFailures++
		}
		if kind == passRefine {
			if failed {
				if !engine.AddTrail(s, trailRefineOpen, progress.Key(trailRefineOpen, tree)) && tracked && s.RefineStalled == "" {
					s.RefineStalled = stalledTree
				}
				return
			}
			fresh := engine.AddTrail(s, "refine", progress.Key(tree))
			if len(changed) == 0 && tracked && s.RefineStalled == "" {
				s.RefineStalled = stalledTree
			}
			if !fresh && tracked && s.RefineStalled == "" {
				s.RefineStalled = stalledRefine
			}
			return
		}
		if !failed && verdict == passApproved {
			if !engine.AddTrail(s, "approved", progress.Key("approved", prompt, tree)) && s.Stalled == "" {
				s.Stalled = stalledCall
			}
			return
		}
		if !engine.AddTrail(s, trailOpen, progress.Key(trailOpen, tree)) && tracked && s.Stalled == "" {
			s.Stalled = stalledTree
		}
		if !failed && verdict == passChanges {
			if !engine.AddTrail(s, trailFindings, progress.Key(trailFindings, progress.Normalize(findings))) && s.Stalled == "" {
				s.Stalled = stalledFindings
			}
		}
	})
	if err != nil {
		return 0, false
	}
	return st.ImplementCalls, true
}

func bindStageWorker(marker specpkg.Marker, input map[string]any) (*workflow.Block, map[string]any) {
	var params workflow.WorkerParams
	if _, present := input["stage"]; present {
		stage, _ := input["stage"].(string)
		params.Stage = &stage
	}
	if _, present := input["runId"]; present {
		runID, _ := input["runId"].(string)
		params.RunID = &runID
	}
	if model, ok := input["model"].(string); ok {
		params.Model = &model
	}
	if _, present := input["reviewPaths"]; present {
		paths := []string{}
		if list, ok := input["reviewPaths"].([]any); ok {
			for _, item := range list {
				if path, ok := item.(string); ok {
					paths = append(paths, path)
				}
			}
		}
		params.ReviewPaths = paths
	}
	if block := workflow.BindStageWorker(marker, &params); block != nil {
		return block, nil
	}
	out := cloneInput(input)
	if params.RunID == nil {
		delete(out, "runId")
	} else {
		out["runId"] = *params.RunID
	}
	if params.Stage != nil {
		out["stage"] = *params.Stage
	}
	return nil, out
}

func (e *Engine) startPass(ctx context.Context, run, assignment string) (kept.Pass, error) {
	pass := e.watchPass(ctx, run)
	if run == "" {
		return pass, nil
	}
	before := pass.Snapshot(ctx)
	_, err := e.store.UpdateState(run, func(s *workflow.State) {
		s.Worker = &workflow.WorkerPass{Assignment: assignment, Before: before}
	})
	return pass, err
}

func (e *Engine) finishPass(ctx context.Context, run string, pass kept.Pass, res *adapter.ToolResult, callErr error) ([]string, error) {
	if run == "" {
		return nil, callErr
	}
	inspect, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	changed, err := pass.Finish(inspect)
	if err != nil {
		return changed, errors.Join(callErr, err)
	}
	stop := workerStop(*res, callErr)
	var check string
	if stop != "submitted" {
		if summary := e.evidence.Verification(inspect, run); len(summary) > 0 {
			check = summary[0]
		}
	}
	_, err = e.store.UpdateState(run, func(s *workflow.State) {
		if s.Worker == nil {
			return
		}
		s.Worker.Stop = stop
		s.Worker.Verification = check
		s.Worker.RecentTools, _ = res.Details[detailRecentTools].(string)
		s.Worker.Changed = changed
		if len(changed) > 0 {
			holdChanges(s, res.Details[detailUnsubmitted] != true)
		}
	})
	if stop != "submitted" && len(changed) > 0 {
		res.Text += passChanged(changed) + "\nThese edits still require review. Recheck the current files and continue only unfinished work."
		if check != "" {
			res.Text += "\n" + check
		}
	}
	return changed, errors.Join(callErr, err)
}

func holdChanges(s *workflow.State, retry bool) {
	s.PassReviewFiles = mergeSorted(s.PassReviewFiles, s.Worker.Changed)
	if retry {
		s.PassReviewMissed = s.Worker.Assignment
	}
	if s.PassReviewPending == "" {
		s.PassReviewPending = PassReviewWaiting
	}
}

func workerStop(res adapter.ToolResult, err error) string {
	switch {
	case err == nil && !res.IsError:
		return "submitted"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded) || res.Details["killed"] == true:
		return "execution timeout"
	case errors.Is(err, toolloop.ErrMaxTurns):
		return "turn budget exhausted"
	case res.Details[detailUnsubmitted] == true:
		return "missing report"
	case res.Details[DetailNoModel] == true:
		return "model unavailable"
	case err == nil && strings.Contains(res.Text, "Implementation blocked:"):
		return "blocked"
	}
	if err == nil {
		err = errors.New(res.Text)
	}
	if failover.IsContextOverflow(err) {
		return "context overflow"
	}
	if kind := failover.Classify(err); kind != failover.None {
		return failover.Label(kind)
	}
	return "failed"
}

func (e *Engine) reconcileWorker(ctx context.Context, run string, saved workflow.State) (workflow.State, error) {
	worker := saved.Worker
	if worker == nil || worker.Stop != "" {
		return saved, nil
	}
	var files []string
	if worker.Before.Prints != nil {
		var err error
		files, err = projectfiles.Since(ctx, e.host.Cwd(), worker.Before)
		if err != nil {
			return saved, err
		}
	}
	return e.store.UpdateState(run, func(s *workflow.State) {
		if s.Worker == nil || s.Worker.Stop != "" {
			return
		}
		s.Worker.Stop = "interrupted"
		s.Worker.Changed = files
		if len(files) > 0 {
			holdChanges(s, true)
			s.PassReviewPending += "\nThe daemon stopped during the pass. Verify which changes belong to the task before committing."
		}
	})
}
