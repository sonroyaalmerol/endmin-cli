package coding

import (
	"context"
	"errors"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// memoryConsolidateMaxTokens bounds one consolidation completion: a topic set is
// small, so a runaway reply is cut off instead of being paid for.
const memoryConsolidateMaxTokens = 4096

// hostCompleter adapts the host's one-shot completion to memory.Completer. The
// store never imports the provider client; it only knows how to ask for a JSON
// object.
type hostCompleter struct {
	host spec.Host
}

func (c hostCompleter) CompleteJSON(ctx context.Context, model, system, user string) (string, error) {
	provider, id, ok := strings.Cut(model, "/")
	if !ok || provider == "" || id == "" {
		return "", errors.New("memory: the consolidation model is not a provider/model key")
	}
	response, err := c.host.Complete(ctx, spec.CompleteRequest{
		Model:        spec.ModelRef{Provider: provider, ID: id},
		SystemPrompt: system,
		Messages:     []spec.Message{{Role: "user", Content: user}},
		MaxTokens:    memoryConsolidateMaxTokens,
	})
	if err != nil {
		return "", err
	}
	blocks := make([]string, 0, len(response.Content))
	for _, block := range response.Content {
		if block.Type == "text" {
			blocks = append(blocks, block.Text)
		}
	}
	return strings.Join(blocks, ""), nil
}

// MemoryConsolidator is the model-backed consolidation pass the host runs in the
// background. Its chain mirrors the classifier's provider resolution: the
// compactor role first, then the classifier and the reviewer, so a deployment
// that configures any of them gets model-driven consolidation. A nil result
// means no callable model is configured and the store's deterministic fallback
// handles it.
func (e *Engine) MemoryConsolidator() memory.Consolidator {
	if e == nil || e.host == nil {
		return nil
	}
	var models []string
	for _, role := range []spec.Role{spec.Compactor, spec.Classifier, spec.Reviewer} {
		for _, key := range e.cfg.Models.Chain(role) {
			// A driver model cannot be called through the provider client, and
			// a decision model writes no text.
			if strings.TrimSpace(key) == "" || spec.IsAntigravity(key) || spec.IsPattern(key) || spec.IsDecisionModel(key) {
				continue
			}
			models = append(models, key)
		}
		if len(models) > 0 {
			break
		}
	}
	if len(models) == 0 {
		return nil
	}
	return memory.NewModelConsolidator(hostCompleter{host: e.host}, models)
}
