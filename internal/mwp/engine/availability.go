package engine

import (
	"context"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/snry-agy/internal/mwp/availability"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/ports"
)

func (e *Engine) OnAgentEnd(ctx context.Context, ev AgentEndEvent) {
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
	if ended == nil || aborted || !e.host.UI().HasUI() || e.currentKey() != ended.Model {
		return
	}
	saved, err := availability.LoadReplacement(e.agentDir, availability.RolePrimary)
	if err != nil {
		return
	}
	original := ended.Model
	if saved != nil && saved.Selected == ended.Model {
		original = saved.Original
	}
	candidates, err := availability.PrimaryCandidates(ctx, e.host.Models(), e.doer, e.cfg.Endpoints, original, ended.Model, e.cfg.Models.Preferences, e.cfg.Models.Excluded)
	if err != nil {
		e.notifyModelsUnavailable(err)
		return
	}
	selected, err := availability.ChooseReplacement(ctx, e.host, availability.RolePrimary, original, ended.Model, candidates, ended.Reason, true)
	if err != nil {
		return
	}
	if selected != "" && e.useModel(ctx, selected) {
		e.host.UI().Notify(ports.LevelInfo, availability.UsingFutureTurnsText(selected))
	}
}

func (e *Engine) onInputAvailability(ctx context.Context, ev InputEvent) bool {
	sess := e.host.Session()
	if strings.HasPrefix(ev.Text, "/") || !sess.IsIdle() {
		return false
	}
	role := availability.RolePrimary
	saved, err := availability.LoadReplacement(e.agentDir, role)
	if err != nil {
		return false
	}
	current := e.currentKey()
	if current == "" {
		unresolved := availability.UnconfiguredPrimary
		candidates, err := availability.PrimaryCandidates(ctx, e.host.Models(), e.doer, e.cfg.Endpoints, unresolved, unresolved, e.cfg.Models.Preferences, e.cfg.Models.Excluded)
		if err != nil {
			if e.host.UI().HasUI() {
				e.notifyModelsUnavailable(err)
				e.host.UI().Notify(ports.LevelWarning, availability.NotifyNoPrimaryPromptNotSent)
			}
			return true
		}
		selected, err := availability.ChooseReplacement(ctx, e.host, role, unresolved, unresolved, candidates, availability.FailureNoActiveModel, false)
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
	candidates, err := availability.PrimaryCandidates(ctx, e.host.Models(), e.doer, e.cfg.Endpoints, saved.Original, current, e.cfg.Models.Preferences, e.cfg.Models.Excluded)
	if err != nil {
		e.notifyModelsUnavailable(err)
		return false
	}
	next, err := availability.ResolveModel(ctx, e.host, role, saved.Original, candidates, true)
	if err != nil {
		return false
	}
	if next == "" || (next != current && !e.useModel(ctx, next)) {
		if e.host.UI().HasUI() {
			e.host.UI().Notify(ports.LevelWarning, availability.NotifyNoPrimaryPromptNotSent)
		}
		return true
	}
	return false
}

func (e *Engine) notifyModelsUnavailable(err error) {
	if e.host.UI().HasUI() {
		e.host.UI().Notify(ports.LevelWarning, ModelsUnavailableText(err))
	}
}

func (e *Engine) useModel(ctx context.Context, key string) bool {
	models := e.host.Models()
	provider, id, _ := strings.Cut(key, "/")
	model, ok := models.Find(provider, id)
	if !ok || !models.SetModel(model) {
		e.host.UI().Notify(ports.LevelWarning, availability.ActivateFailedText(key))
		return false
	}
	return true
}

func (e *Engine) cmdReplacementClear(args string) error {
	role := availability.Role(strings.TrimSpace(args))
	if !slices.Contains(availability.Roles, role) {
		e.host.UI().Notify(ports.LevelWarning, availability.NotifyUsageReplacementClear)
		return nil
	}
	if err := availability.ClearReplacement(e.agentDir, role); err != nil {
		return err
	}
	e.host.UI().Notify(ports.LevelInfo, availability.ClearedOverrideText(role))
	return nil
}
