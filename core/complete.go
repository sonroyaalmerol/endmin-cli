package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// completeWithAgent answers a completion with a model that comes as an agent
// process, such as agy, for who has no other: in a process of its own, with no
// tools, for this one answer. It is slower than an API, so callers prefer one.
func (h *Host) completeWithAgent(ctx context.Context, key string, req spec.CompleteRequest) (spec.CompleteResponse, error) {
	var prompt base.TextBuffer
	for i, message := range req.Messages {
		if i > 0 {
			prompt.Add("\n\n")
		}
		if message.Role == "assistant" {
			prompt.Add("You answered before:\n")
		}
		prompt.Add(message.Content)
	}
	if req.ResponseFormat != nil && len(req.ResponseFormat.Schema) > 0 {
		prompt.Add("\n\nThe answer is only one JSON object of this schema, without code fences:\n")
		prompt.Add(string(req.ResponseFormat.Schema))
	}
	text, err := h.askAgent(ctx, key, req.Reasoning, req.SystemPrompt, prompt.String())
	if err != nil {
		return spec.CompleteResponse{}, err
	}
	return completionResponse(llm.ChatResponse{Content: strings.TrimSpace(text), FinishReason: "stop"}), nil
}

func (h *Host) askAgent(ctx context.Context, key, effort string, system prompt.Text, prompt string) (string, error) {
	if spec.IsAntigravity(key) {
		output, err := h.runAgentLoop(ctx, key, &toolloop.Loop{
			Client: h.client(), Stage: spec.StageBrief, SystemPrompt: system,
			Prompt:    prompt + "\n\nHand the answer in as the markdown of the report, with outcome advance, and nothing else in it.",
			Workspace: os.TempDir(), Builtins: []string{}, Effort: effort,
		})
		return output.Markdown, err
	}
	if h.opts.Registry == nil {
		return "", fmt.Errorf("%w: %s", ErrUnsupported, key)
	}
	backend, ref, err := h.opts.Registry.Resolve(key)
	if err != nil {
		return "", err
	}
	if backend.Kind() != agent.KindACP {
		return "", fmt.Errorf("%w: %s", ErrUnsupported, key)
	}
	dir, err := os.MkdirTemp("", "endmin-ask-")
	if err != nil {
		return "", err
	}
	result, err := backend.ExecuteWorker(ctx, agent.WorkerRequest{Model: ref.ID, Prompt: system.String() + "\n\n" + prompt + "\n\nAnswer directly, without using any tool.", Cwd: dir, ReadOnly: true, Effort: effort, Gate: h.toModel})
	return result.Text, errors.Join(err, os.RemoveAll(dir))
}

// agentModel is the key of the model req asks for when it comes as an agent
// process, which the API client cannot call.
func (h *Host) agentModel(ref spec.ModelRef) (string, bool) {
	key := ref.Provider + "/" + ref.ID
	if ref.Provider == spec.DriverProvider {
		// What the session runs on is filed under this provider, with the
		// whole key as its id.
		if strings.Contains(ref.ID, "/") {
			key = ref.ID
		}
	}
	if spec.IsAntigravity(key) {
		return key, true
	}
	name, _, _ := strings.Cut(key, "/")
	provider, known := h.models().Provider(name)
	return key, known && provider.TransportKind() == spec.ProviderKindACP
}
