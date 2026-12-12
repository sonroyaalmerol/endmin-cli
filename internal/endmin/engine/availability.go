package engine

import (
	"context"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/availability"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

func (e *Engine) OnAgentEnd(ctx context.Context, ev AgentEndEvent) {
	e.fastWindowSettle(ctx)
	var failure *modelFailure
	if last := ev.LastAssistant; last.StopReason == StopReasonError && availability.AvailabilityFailure(last.ErrorMessage) {
		if key := e.currentKey(); key != "" {
			failure = &modelFailure{Model: key, Reason: availability.FailureLabel(last.ErrorMessage)}
		}
	}
	e.mu.Lock()
	e.failure = failure
	e.mu.Unlock()
}

func (e *Engine) onSettledAvailability(ctx context.Context, aborted bool) {
	ended := e.takeFailure()
	if ended == nil || aborted || !e.host.HasUI() || e.currentKey() != ended.Model {
		return
	}
	saved, err := availability.LoadReplacement(e.agentDir, role.Primary)
	if err != nil {
		return
	}
	original := ended.Model
	if saved != nil && saved.Selected == ended.Model {
		original = saved.Original
	}
	candidates, err := availability.PrimaryCandidates(ctx, e.host, e.doer, e.cfg.Endpoints, original, ended.Model, e.cfg.Models.Chain(role.Primary), e.cfg.Models.Excluded)
	if err != nil {
		e.notifyModelsUnavailable(err)
		return
	}
	selected, err := availability.ChooseReplacement(ctx, e.host, role.Primary, original, ended.Model, candidates, ended.Reason, true)
	if err != nil {
		return
	}
	if selected != "" && e.useModel(ctx, selected) {
		e.host.Notify(ports.LevelInfo, availability.UsingFutureTurnsText(selected))
	}
}

func (e *Engine) onInputAvailability(ctx context.Context, ev InputEvent) bool {
	host := e.host
	if strings.HasPrefix(ev.Text, "/") || !host.IsIdle() {
		return false
	}
	saved, err := availability.LoadReplacement(e.agentDir, role.Primary)
	if err != nil {
		return false
	}
	current := e.currentKey()
	if current == "" {
		unresolved := availability.UnconfiguredPrimary
		candidates, err := availability.PrimaryCandidates(ctx, e.host, e.doer, e.cfg.Endpoints, unresolved, unresolved, e.cfg.Models.Chain(role.Primary), e.cfg.Models.Excluded)
		if err != nil {
			if e.host.HasUI() {
				e.notifyModelsUnavailable(err)
				e.host.Notify(ports.LevelWarning, availability.NotifyNoPrimaryPromptNotSent)
			}
			return true
		}
		selected, err := availability.ChooseReplacement(ctx, e.host, role.Primary, unresolved, unresolved, candidates, availability.FailureNoActiveModel, false)
		if err != nil {
			return false
		}
		if selected != "" {
			e.useModel(ctx, selected)
		}
		return true
	}
	if saved == nil || (current != saved.Original && current != saved.Selected) {
		return false
	}
	candidates, err := availability.PrimaryCandidates(ctx, e.host, e.doer, e.cfg.Endpoints, saved.Original, current, e.cfg.Models.Chain(role.Primary), e.cfg.Models.Excluded)
	if err != nil {
		e.notifyModelsUnavailable(err)
		return false
	}
	next, err := availability.ResolveModel(ctx, e.host, role.Primary, saved.Original, candidates, true)
	if err != nil {
		return false
	}
	if next == "" || (next != current && !e.useModel(ctx, next)) {
		if e.host.HasUI() {
			e.host.Notify(ports.LevelWarning, availability.NotifyNoPrimaryPromptNotSent)
		}
		return true
	}
	return false
}

func (e *Engine) notifyModelsUnavailable(err error) {
	if e.host.HasUI() {
		e.host.Notify(ports.LevelWarning, ModelsUnavailableText(err))
	}
}

func (e *Engine) useModel(ctx context.Context, key string) bool {
	host := e.host
	provider, id, _ := strings.Cut(key, "/")
	model, ok := host.Find(provider, id)
	if !ok || !host.SetModel(model) {
		e.host.Notify(ports.LevelWarning, availability.ActivateFailedText(key))
		return false
	}
	return true
}

func (e *Engine) cmdReplacementClear(args string) error {
	r, ok := role.Parse(args)
	if !ok || !r.Spec().Replaceable {
		e.host.Notify(ports.LevelWarning, availability.UsageReplacementClearText())
		return nil
	}
	if err := availability.ClearReplacement(e.agentDir, r); err != nil {
		return err
	}
	e.host.Notify(ports.LevelInfo, availability.ClearedOverrideText(r))
	return nil
}
