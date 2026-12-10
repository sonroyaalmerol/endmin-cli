package engine

import (
	"context"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/snry-agy/internal/mwp/ports"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/router"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/workflow"
)

func (e *Engine) onInputRouter(ctx context.Context, ev InputEvent) (InputResult, bool) {
	cfg := e.cfg.Models.RouterConfig()
	if !cfg.PrimaryEnabled() {
		return InputResult{}, false
	}
	sess := e.host.Session()
	if !routerEligible(ev, sess, e.hasQueued()) {
		return InputResult{}, false
	}
	marker, live := e.liveMarker()
	if !live && e.closedMarkerBlocksRouting() {
		return InputResult{}, false
	}
	models := e.host.Models()
	verdict, _, err := router.DefaultClassifier().Verdict(ctx, models, cfg, ev.Text, router.DeciderReady(models, cfg))
	if err != nil {
		return InputResult{}, false
	}
	ui := e.host.UI()
	switch action := router.DecideStage(cfg.Thresholds(), verdict, live, marker.Stage); action.Kind {
	case router.ActionJump:
		if workflow.IsWorkflowControl(ev.Text) && !workflow.RequestsStageMove(ev.Text) {
			return InputResult{}, false
		}
		text := ev.Text
		if err := e.jumpLocked(marker, action.Stage, &text); err != nil {
			return InputResult{}, false
		}
		ui.Notify(ports.LevelInfo, fmt.Sprintf(NotifyRouterSwitchingFmt, workflow.Stages[action.Stage].Label))
		return InputResult{Action: InputHandled, SendAfter: &ports.SendSpec{Text: NextAuto, Opts: ports.SendOpts{ExpandTemplates: true}}}, true
	case router.ActionStart:
		if workflow.NeverStarts(ev.Text) {
			return InputResult{}, false
		}
		if !e.inGit(ctx, sess.Cwd()) {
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
		e.setQueued(&queuedTask{Task: ev.Text, SessionID: sess.SessionID(), Prior: prior, Stage: stage, Context: &seed})
		ui.Notify(ports.LevelInfo, fmt.Sprintf(NotifyRouterStartingFmt, workflow.Stages[stage].Label))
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
