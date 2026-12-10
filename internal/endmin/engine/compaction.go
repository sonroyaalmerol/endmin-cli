package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/availability"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

const (
	CompactionMaxModifiedPaths = 60
	CompactionMaxTokens        = 6144
)

type CompactionEvent struct {
	Reason             string   `json:"reason"`
	CustomInstructions string   `json:"customInstructions"`
	PreviousSummary    string   `json:"previousSummary"`
	Transcript         string   `json:"transcript"`
	ModifiedPaths      []string `json:"modifiedPaths"`
}

type CompactionResult struct {
	Cancel   bool            `json:"cancel"`
	Summary  string          `json:"summary,omitempty"`
	ModelID  string          `json:"modelId,omitempty"`
	Provider string          `json:"provider,omitempty"`
	Usage    json.RawMessage `json:"usage,omitempty"`
}

type cancelError struct {
	reason string
}

func (e *cancelError) Error() string {
	return e.reason
}

func cancelled(reason string) error {
	return &cancelError{reason: reason}
}

func inStageSession(host ports.Host) bool {
	return len(host.CustomEntries(workflow.MarkerType)) > 0
}

func BeforeCompact(ctx context.Context, host ports.Host, doer availability.Doer, endpoints availability.Endpoints, prefs, excluded []string, ev CompactionEvent) CompactionResult {
	if ev.Reason != ReasonManual && inStageSession(host) {
		return CompactionResult{Cancel: true}
	}
	if ctx.Err() != nil {
		return cancelResult(ctx, host, ReasonAborted)
	}
	result, err := summarize(ctx, host, doer, endpoints, prefs, excluded, ev)
	if err != nil {
		reason := err.Error()
		if c, ok := errors.AsType[*cancelError](err); ok {
			reason = c.reason
		}
		return cancelResult(ctx, host, reason)
	}
	return result
}

func cancelResult(ctx context.Context, host ports.Host, reason string) CompactionResult {
	if ctx.Err() == nil {
		host.Notify(ports.LevelWarning, CancelledText(reason))
	}
	return CompactionResult{Cancel: true}
}

func summarize(ctx context.Context, host ports.Host, doer availability.Doer, endpoints availability.Endpoints, prefs, excluded []string, ev CompactionEvent) (CompactionResult, error) {
	keys, stale, err := compactionKeys(ctx, host, prefs, excluded)
	if err != nil {
		return CompactionResult{}, err
	}
	if len(stale) > 0 {
		host.Notify(ports.LevelWarning, StalePrefsText(stale))
	}
	if len(keys) == 0 {
		return CompactionResult{}, cancelled(NoEligibleText(prefs))
	}
	candidates := availability.ModelCandidates(host, doer, endpoints, keys)
	selected, err := availability.ResolveModel(ctx, host, role.Compactor, keys[0], candidates, false)
	if err != nil {
		return CompactionResult{}, err
	}
	if selected == "" {
		return CompactionResult{}, cancelled(NoEligibleText(prefs))
	}
	provider, id, _ := strings.Cut(selected, "/")
	model, ok := host.Find(provider, id)
	if !ok {
		return CompactionResult{}, cancelled(ReasonNotRegistered)
	}

	response, err := host.Complete(ctx, request(host, model, ev))
	if err != nil {
		if ctx.Err() == nil && availability.AvailabilityFailure(err.Error()) {
			if _, chooseErr := availability.ChooseReplacement(ctx, host, role.Compactor, keys[0], selected, candidates, availability.FailureLabel(err.Error()), true); chooseErr != nil {
				return CompactionResult{}, chooseErr
			}
		}
		return CompactionResult{}, err
	}
	if ctx.Err() != nil {
		return CompactionResult{}, cancelled(ReasonAborted)
	}
	if response.StopReason != CompactionStopReason {
		if availability.AvailabilityFailure(response.ErrorMessage) {
			if _, chooseErr := availability.ChooseReplacement(ctx, host, role.Compactor, keys[0], selected, candidates, availability.FailureLabel(response.ErrorMessage), true); chooseErr != nil {
				return CompactionResult{}, chooseErr
			}
		}
		return CompactionResult{}, cancelled(NotCompletedText(selected, response.StopReason))
	}
	summary := strings.TrimSpace(textContent(response.Content))
	if summary == "" {
		return CompactionResult{}, cancelled(EmptySummaryText(selected))
	}
	return CompactionResult{Summary: summary + modifiedPaths(ev.ModifiedPaths), ModelID: id, Provider: provider, Usage: response.Usage}, nil
}

func compactionKeys(ctx context.Context, host ports.Host, prefs, excluded []string) (keys, stale []string, err error) {
	listed, err := host.Available(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", availability.DetailModelsUnavailable, err)
	}
	cfg := modelconfig.Config{ExcludeProviders: excluded}
	listed = slices.DeleteFunc(listed, func(model ports.Model) bool {
		return cfg.Excluded(model.Provider)
	})
	keys, stale = modelconfig.Apply(prefs, ports.Keys(listed))
	if current := host.Current(); current != nil {
		keys = slices.DeleteFunc(keys, func(key string) bool {
			_, id, _ := strings.Cut(key, "/")
			return strings.EqualFold(id, current.ID)
		})
	}
	return keys, stale, nil
}

func request(host ports.Host, model ports.ModelRef, ev CompactionEvent) ports.CompleteRequest {
	return ports.CompleteRequest{
		Model:          model,
		SystemPrompt:   SystemPrompt,
		Messages:       []ports.Message{{Role: CompactionRoleUser, Content: UserContent(ev.CustomInstructions, ev.PreviousSummary, ev.Transcript), Timestamp: host.Now().UnixMilli()}},
		MaxTokens:      ports.CapMaxTokens(host, model, CompactionMaxTokens),
		Reasoning:      CompactionReasoning,
		CacheRetention: CompactionCacheRetention,
		SessionID:      host.NewID(),
	}
}

func textContent(blocks []ports.ContentBlock) string {
	var texts []string
	for _, block := range blocks {
		if block.Type == CompactionBlockTypeText {
			texts = append(texts, block.Text)
		}
	}
	return strings.Join(texts, "\n")
}

func modifiedPaths(paths []string) string {
	modified := slices.Compact(slices.Sorted(slices.Values(paths)))
	if len(modified) == 0 {
		return ""
	}
	shown := modified
	suffix := ""
	if len(modified) > CompactionMaxModifiedPaths {
		shown = modified[:CompactionMaxModifiedPaths]
		suffix = MorePathsText(len(modified) - CompactionMaxModifiedPaths)
	}
	return ModifiedPathsText(strings.Join(shown, ", ")) + suffix
}

func (e *Engine) OnBeforeCompact(ctx context.Context, ev CompactionEvent) CompactionResult {
	return BeforeCompact(ctx, e.host, e.doer, e.cfg.Endpoints, e.cfg.Models.Chain(role.Compactor), e.cfg.Models.ExcludeProviders, ev)
}
