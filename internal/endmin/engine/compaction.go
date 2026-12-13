package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/availability"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/failover"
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
	result, err := walkCompactor(ctx, host, failover.NewLedger(nil), prefs, excluded, ev)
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

func walkCompactor(ctx context.Context, host ports.Host, ledger *failover.Ledger, prefs, excluded []string, ev CompactionEvent) (CompactionResult, error) {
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
	var result CompactionResult
	try := func(selected string) error {
		provider, id, _ := strings.Cut(selected, "/")
		response, err := host.Complete(ctx, request(host, ports.ModelRef{Provider: provider, ID: id}, ev))
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if response.StopReason != CompactionStopReason {
			if kind := failover.ClassifyText(response.ErrorMessage); kind != failover.None && response.ErrorMessage != "" {
				return failover.With(kind, errors.New(response.ErrorMessage))
			}
			return cancelled(NotCompletedText(selected, response.StopReason))
		}
		summary := strings.TrimSpace(textContent(response.Content))
		if summary == "" {
			return cancelled(EmptySummaryText(selected))
		}
		result = CompactionResult{Summary: summary + modifiedPaths(ev.ModifiedPaths), ModelID: id, Provider: provider, Usage: response.Usage}
		return nil
	}
	_, walkErr := failover.Walk(ctx, failover.WalkOptions{
		Slot:     "compactor",
		List:     keys,
		Runnable: compactorRunnable(ctx, host, excluded),
		Ledger:   ledger,
		Try:      try,
	})
	if walkErr != nil {
		if ctx.Err() != nil {
			return CompactionResult{}, walkErr
		}
		var exhausted *failover.ExhaustedError
		if errors.As(walkErr, &exhausted) {
			return CompactionResult{}, cancelled(NoEligibleText(prefs))
		}
		return CompactionResult{}, walkErr
	}
	if ctx.Err() != nil {
		return CompactionResult{}, cancelled(ReasonAborted)
	}
	return result, nil
}

func compactorRunnable(ctx context.Context, host ports.Host, excluded []string) failover.Runnable {
	cfg := modelconfig.Config{ExcludeProviders: excluded}
	return func(key string) (bool, string) {
		provider, id, ok := strings.Cut(strings.TrimSpace(key), "/")
		if !ok || provider == "" || id == "" {
			return false, "not a provider/model key"
		}
		if cfg.Excluded(provider) {
			return false, "provider excluded"
		}
		if _, found := host.Find(provider, id); !found {
			return false, ReasonNotRegistered
		}
		if _, err := host.APIKey(ctx, provider); err != nil {
			return false, err.Error()
		}
		return true, ""
	}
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
	if ev.Reason != ReasonManual && inStageSession(e.host) {
		return CompactionResult{Cancel: true}
	}
	if ctx.Err() != nil {
		return cancelResult(ctx, e.host, ReasonAborted)
	}
	result, err := walkCompactor(ctx, e.host, e.ledger, e.cfg.Models.Chain(role.Compactor), e.cfg.Models.ExcludeProviders, ev)
	if err != nil {
		reason := err.Error()
		if c, ok := errors.AsType[*cancelError](err); ok {
			reason = c.reason
		}
		return cancelResult(ctx, e.host, reason)
	}
	return result
}
