package engine

import (
	"context"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/router"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

func (e *Engine) onInputRouter(ctx context.Context, ev InputEvent) (InputResult, bool) {
	cfg := e.cfg.Models.RouterConfig()
	if !cfg.PrimaryEnabled() {
		return InputResult{}, false
	}
	host := e.host
	if !routerEligible(ev, host, e.hasQueued()) {
		return InputResult{}, false
	}
	marker, live := e.liveMarker()
	if !live && e.closedMarkerBlocksRouting() {
		return InputResult{}, false
	}
	verdict, _, err := router.DefaultClassifier().Verdict(ctx, host, cfg, ev.Text, router.DeciderReady(host, cfg))
	if err != nil {
		return InputResult{}, false
	}
	switch action := router.DecideStage(cfg.Thresholds(), verdict, live, marker.Stage); action.Kind {
	case router.ActionJump:
		if workflow.IsWorkflowControl(ev.Text) && !workflow.RequestsStageMove(ev.Text) {
			return InputResult{}, false
		}
		text := ev.Text
		if err := e.jumpLocked(marker, action.Stage, &text); err != nil {
			return InputResult{}, false
		}
		host.Notify(ports.LevelInfo, fmt.Sprintf(NotifyRouterSwitchingFmt, workflow.Stages[action.Stage].Label))
		return InputResult{Action: InputHandled, SendAfter: &ports.SendSpec{Text: NextAuto, Opts: ports.SendOpts{ExpandTemplates: true}}}, true
	case router.ActionStart:
		if workflow.NeverStarts(ev.Text) {
			return InputResult{}, false
		}
		if !e.inGit(ctx, host.Cwd()) {
			return InputResult{}, false
		}
		prior := e.priorContext()
		stage := action.Stage
		seed := RoutedFollowupContext
		if prior == nil {
			seed = RoutedContext
			if stage > workflow.StageDesign {
				stage = workflow.StageResearch
			}
		} else if stage > workflow.StagePlan {
			stage = workflow.StagePlan
		}
		e.setQueued(&queuedTask{Task: ev.Text, SessionID: host.SessionID(), Prior: prior, Stage: stage, Context: &seed})
		host.Notify(ports.LevelInfo, fmt.Sprintf(NotifyRouterStartingFmt, workflow.Stages[stage].Label))
		return InputResult{Action: InputHandled, SendAfter: dispatchSpec()}, true
	case router.ActionVeto:
		if !live && e.afterCompletedRun() && !workflow.NeverStarts(ev.Text) && workflow.ShouldStartFollowUpWith(ev.Text, e.currentPreset().IntentVerbs) {
			return InputResult{}, false
		}
		return InputResult{}, true
	}
	return InputResult{}, false
}

func routerEligible(ev InputEvent, sess ports.Session, queued bool) bool {
	return ev.Source != SourceExtension && !ev.HasImages && !strings.HasPrefix(ev.Text, "/") && sess.IsIdle() && !queued && len(ev.Text) <= workflow.HandoffBytes
}
