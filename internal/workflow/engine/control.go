package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/vfs"
)

type controlParams struct {
	Action string  `json:"action"`
	Stage  *string `json:"stage"`
	Brief  *string `json:"brief"`
}

func (e *Engine) workflowControl(ctx context.Context, raw json.RawMessage) (adapter.ToolResult, error) {
	var p controlParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return adapter.ToolResult{}, err
	}
	host := e.host
	marker, live := e.LiveMarker()
	if !live {
		return adapter.ToolResult{}, errors.New(ErrNoActiveStage)
	}
	session := host.SessionID()
	reply := func(text string, terminate bool) (adapter.ToolResult, error) {
		return adapter.ToolResult{Text: text, Terminate: terminate}, nil
	}
	lenient := e.stagePreset(marker).LenientArgs
	switch workflow.NormalizeEnum(p.Action, lenient) {
	case "pause":
		if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Paused = true }); err != nil {
			return adapter.ToolResult{}, err
		}
		return reply(fmt.Sprintf(ReplyPausingFmt, e.flow.Stages[marker.Stage].Label), false)
	case "resume":
		saved, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Paused = false })
		if err != nil {
			return adapter.ToolResult{}, err
		}
		if saved.Outcome != "" {
			e.EmitTransition(true, e.transitionLabel(marker.Stage, saved, e.recoveryProgressed(ctx, marker, saved)))
			e.SetHandoffReady(session)
			return reply(ReplyResumingNow, true)
		}
		return reply(ReplyResumed, false)
	case "stop":
		if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Completed = true; st.Cancelled = true }); err != nil {
			return adapter.ToolResult{}, err
		}
		e.releaseStage(marker)
		e.finish(marker.ID, adapter.OutcomeStopped)
		return reply(ReplyStopped, false)
	}
	if p.Stage == nil || *p.Stage == "" {
		return adapter.ToolResult{}, errors.New(workflow.ErrJumpNeedsTarget)
	}
	target, ok := e.flow.Index(workflow.NormalizeEnum(*p.Stage, lenient))
	if !ok {
		return adapter.ToolResult{}, fmt.Errorf(ErrInvalidStageFmt, *p.Stage)
	}
	if problem := workflow.JumpProblem(e.flow, marker.Stage, target, p.Brief); problem != "" {
		return adapter.ToolResult{}, errors.New(problem)
	}
	brief := ""
	if p.Brief != nil {
		brief = strings.TrimSpace(*p.Brief)
	}
	record := e.hooks.Leaving(ctx, marker, target, brief)
	if err := e.JumpTo(marker, target, p.Brief); err != nil {
		return adapter.ToolResult{}, err
	}
	if record != "" {
		if _, err := e.store.AppendNote(marker.ID, workflow.RedoNote(e.flow.Stages[target]), record); err != nil {
			return adapter.ToolResult{}, err
		}
	}
	e.EmitTransition(true, e.flow.Stages[target].Label)
	e.SetHandoffReady(session)
	return reply(fmt.Sprintf(ReplySwitchingFmt, e.flow.Stages[target].Label), true)
}

// JumpTo has the run move to target when the turn settles.
func (e *Engine) JumpTo(marker spec.Marker, target int, brief *string) error {
	if problem := workflow.JumpProblem(e.flow, marker.Stage, target, brief); problem != "" {
		return errors.New(problem)
	}
	text := ""
	if brief != nil {
		text = strings.TrimSpace(*brief)
	}
	if target > marker.Stage {
		if err := e.jumpBrief(e.store.RunDir(marker.ID), target, brief); err != nil {
			return err
		}
		if err := e.store.WriteFile(e.store.ArtifactPath(marker.ID, e.flow.Prior(target)), []byte(text+"\n"), 0o600); err != nil {
			return err
		}
	} else if text != "" {
		if _, err := e.store.AppendNote(marker.ID, workflow.RedoNote(e.flow.Stages[target]), fmt.Sprintf(RedoNoteFmt, text)); err != nil {
			return err
		}
	}
	_, err := e.store.UpdateState(marker.ID, func(st *workflow.State) { st.Jump = &target })
	return err
}

func (e *Engine) storeBrief(dir, markdown string) error {
	run := e.flow.Run(dir, vfs.StoreFiles{Store: e.store})
	violations, _, err := run.Accept(spec.StageOutput{
		Stage:    spec.StageBrief,
		Outcome:  spec.OutcomeAdvance,
		Markdown: markdown,
	})
	if err != nil {
		return err
	}
	if len(violations) > 0 {
		return errors.New(violations[0].Detail)
	}
	return nil
}

func (e *Engine) jumpBrief(dir string, target int, brief *string) error {
	if brief == nil {
		return nil
	}
	if err := e.storeBrief(dir, *brief); err != nil {
		return fmt.Errorf("%w: %s", err, workflow.JumpNeedsBriefText(e.flow.Label(target)))
	}
	return nil
}
