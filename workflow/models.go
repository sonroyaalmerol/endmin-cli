package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

const (
	LevelInfo    = "info"
	LevelWarning = "warning"

	ModelConfigFallbacks = "model_fallbacks"

	continuationPrompt = "The previous model failed mid-turn. Inspect the workspace for partial changes, then continue the stage."
)

func (h *Host) Current() *endmin.Current {
	model, effort := h.sess.settings()
	current := endmin.Current{Provider: endmin.DriverProvider, ID: model, Thinking: effort}
	return &current
}

func (h *Host) Find(provider, id string) (endmin.ModelRef, bool) {
	if id == "" {
		return endmin.ModelRef{}, false
	}
	if provider == endmin.DriverProvider {
		return endmin.ModelRef{Provider: provider, ID: id}, true
	}
	if _, ok := h.opts.Models.Provider(provider); !ok {
		return endmin.ModelRef{}, false
	}
	return endmin.ModelRef{Provider: provider, ID: id}, true
}

func (h *Host) SetModel(model endmin.ModelRef) bool {
	if model.ID == "" {
		return false
	}
	key := model.ID
	if model.Provider != "" && model.Provider != endmin.DriverProvider {
		key = model.Key()
	}
	id, ok := h.normalizeModel(key)
	if !ok {
		return false
	}
	session := h.sess.setModel(id)
	if session != nil {
		if !h.serves(h.activeRuntime(), id) {
			h.sess.setPendingSwitch(id)
		} else {
			wire := id
			if h.opts.Runtimes != nil {
				if _, resolved, err := h.opts.Runtimes.Resolve(id); err == nil {
					wire = resolved
				}
			}
			if wire != "" {
				ctx, cancel := context.WithTimeout(h.driverCtx, defaultTimeout)
				if err := session.SetModel(ctx, wire); err != nil {
					h.Notify(LevelWarning, fmt.Sprintf("%s: %s", id, err))
					h.log.Debug("workflow: set model", "model", id, "error", err)
				}
				cancel()
			}
		}
	}
	h.emit(EventModelUpdate, h.SessionID(), map[string]any{"model": id})
	return true
}

func (h *Host) PinModel(id string) bool {
	id, ok := h.normalizeModel(id)
	if !ok {
		return false
	}
	h.sess.setPin(id)
	return h.SetModel(endmin.ModelRef{Provider: endmin.DriverProvider, ID: id})
}

func (h *Host) UnpinModel() {
	h.sess.setPin("")
}

// primaryList is the model pool for the main thread: the configured primary
// chain with the pinned model, when any, in front.
func (h *Host) primaryList() []string {
	models := h.normalizeModels(h.opts.Models.Chain(role.Primary))
	pin, ok := h.normalizeModel(h.sess.pinModel())
	if !ok {
		return models
	}
	out := make([]string, 0, len(models)+1)
	seen := map[string]bool{pin: true}
	out = append(out, pin)
	for _, model := range models {
		if model == "" || seen[model] {
			continue
		}
		seen[model] = true
		out = append(out, model)
	}
	return out
}

func (h *Host) normalizeModels(keys []string) []string {
	out := make([]string, 0, len(keys))
	seen := make(map[string]bool, len(keys))
	for _, key := range keys {
		model, ok := h.normalizeModel(key)
		if !ok || seen[model] {
			continue
		}
		seen[model] = true
		out = append(out, model)
	}
	return out
}

func (h *Host) usable(model string) bool {
	runnable := h.opts.Runnable
	if runnable == nil && h.opts.Runtimes != nil {
		runnable = h.opts.Runtimes.Runnable(h.driverCtx)
	}
	if runnable != nil {
		if ok, _ := runnable(model); !ok {
			return false
		}
	}
	if ok, _ := h.ledger.Usable(model); !ok {
		return false
	}
	return true
}

func (h *Host) nextModel(list []string, current string) (string, bool) {
	return h.nextModelWhere(list, current, func(string) bool { return true })
}

func (h *Host) nextModelWhere(list []string, current string, ok func(string) bool) (string, bool) {
	for _, model := range list {
		if model == "" || model == current || !ok(model) {
			continue
		}
		if !h.usable(model) {
			continue
		}
		return model, true
	}
	return "", false
}

func leadModel(list []string, first string) []string {
	if first == "" {
		return list
	}
	out := make([]string, 0, len(list)+1)
	out = append(out, first)
	for _, model := range list {
		if model == "" || model == first {
			continue
		}
		out = append(out, model)
	}
	return out
}

func (h *Host) usableAfter(list []string, chosen string) []string {
	out := make([]string, 0, len(list))
	found := chosen == ""
	for _, model := range list {
		if !found {
			found = model == chosen
			continue
		}
		if !h.usable(model) {
			continue
		}
		out = append(out, model)
	}
	return out
}

func (h *Host) SetThinking(level string) {
	if level == "" {
		return
	}
	session := h.sess.setEffort(level)
	if session != nil {
		ctx, cancel := context.WithTimeout(h.driverCtx, defaultTimeout)
		if err := session.SetEffort(ctx, level); err != nil {
			h.log.Debug("workflow: set effort", "effort", level, "error", err)
		}
		cancel()
	}
	h.emit(EventEffortUpdate, h.SessionID(), map[string]any{"effort": level})
}

func (h *Host) keys() llm.KeyResolver {
	return llm.KeyResolver{Providers: h.opts.Models.Providers, AgentDir: h.opts.AgentDir, Secrets: h.opts.Secrets}
}

func (h *Host) client() *llm.Client {
	return llm.NewClient(h.opts.Models, h.keys(), h.opts.Doer)
}

func (h *Host) APIKey(ctx context.Context, provider string) (string, error) {
	if provider == "" || provider == endmin.DriverProvider {
		return "", ErrUnsupported
	}
	return h.keys().APIKey(ctx, provider)
}

func (h *Host) Complete(ctx context.Context, req endmin.CompleteRequest) (endmin.CompleteResponse, error) {
	if req.Model.Provider == endmin.DriverProvider {
		return endmin.CompleteResponse{}, ErrUnsupported
	}
	chat := llm.ChatRequest{
		Provider:  req.Model.Provider,
		Model:     req.Model.ID,
		MaxTokens: req.MaxTokens,
		// The session id is the stable prefix identifier: reusing it across the
		// turns of one session is what lets the provider's prompt cache hit.
		CacheKey:        req.SessionID,
		CacheRetention:  req.CacheRetention,
		ReasoningEffort: req.Reasoning,
	}
	if strings.TrimSpace(req.SystemPrompt) != "" {
		chat.Messages = append(chat.Messages, llm.Message{Role: "system", Content: req.SystemPrompt})
	}
	for _, message := range req.Messages {
		chat.Messages = append(chat.Messages, llm.Message{Role: message.Role, Content: message.Content})
	}
	for _, tool := range req.Tools {
		chat.Tools = append(chat.Tools, llm.ToolSpec{Name: tool.Name, Description: tool.Description, Parameters: tool.Parameters})
	}
	if req.ToolChoice != nil {
		chat.ToolChoice = &llm.ToolChoice{Type: req.ToolChoice.Type, Name: req.ToolChoice.Name}
	}
	if req.ResponseFormat != nil {
		chat.ResponseFormat = &llm.ResponseFormat{
			Type:   req.ResponseFormat.Type,
			Name:   req.ResponseFormat.Name,
			Schema: req.ResponseFormat.Schema,
			Strict: req.ResponseFormat.Strict,
		}
	}
	response, err := h.client().Complete(ctx, chat)
	if err != nil {
		return endmin.CompleteResponse{}, err
	}
	return completionResponse(response), nil
}

func completionResponse(response llm.ChatResponse) endmin.CompleteResponse {
	out := endmin.CompleteResponse{StopReason: completionStopReason(response), Usage: response.Usage}
	if response.Content != "" {
		out.Content = []endmin.ContentBlock{{Type: "text", Text: response.Content}}
	}
	for _, call := range response.ToolCalls {
		out.ToolCalls = append(out.ToolCalls, endmin.ToolCall{ID: call.ID, Name: call.Name, Arguments: call.Arguments})
	}
	if response.FinishReason == "content_filter" {
		out.StopReason = endmin.StopReasonError
		out.ErrorMessage = "the provider filtered the completion"
	}
	if out.StopReason == endmin.StopReasonError && out.ErrorMessage == "" {
		out.ErrorMessage = "the provider returned no content"
	}
	return out
}

func completionStopReason(response llm.ChatResponse) string {
	switch response.FinishReason {
	case "":
		if response.Content == "" && len(response.ToolCalls) == 0 {
			return endmin.StopReasonError
		}
		return "stop"
	case "content_filter":
		return endmin.StopReasonError
	default:
		return response.FinishReason
	}
}

func (h *Host) Available(ctx context.Context) ([]endmin.Model, error) {
	if h.opts.Runtimes != nil {
		// The registry answers for every backend that has a catalog. An empty
		// answer (or an error) is not authoritative: a runtime that was started
		// by an injected starter may still advertise models through its ACP
		// session, so fall through to the active session instead of probing a
		// new one.
		if models, err := h.opts.Runtimes.Models(ctx); err == nil && len(models) > 0 {
			return models, nil
		}
	}
	session, err := h.sess.currentSession()
	if err != nil {
		return nil, nil
	}
	models := session.Models()
	if models == nil {
		return nil, nil
	}
	out := make([]endmin.Model, 0, len(models.AvailableModels))
	for _, model := range models.AvailableModels {
		out = append(out, endmin.Model{
			Provider:     endmin.DriverProvider,
			ID:           model.ModelID,
			Name:         model.Name,
			ProviderName: h.opts.ProviderName,
		})
	}
	return out, nil
}

func (h *Host) refreshModel() bool {
	session, err := h.sess.currentSession()
	if err != nil {
		return false
	}
	models := session.Models()
	if models == nil || models.CurrentModelID == "" {
		return false
	}
	if _, changed := h.sess.updateModel(models.CurrentModelID); changed {
		h.emit(EventModelUpdate, session.ID(), map[string]any{"model": models.CurrentModelID})
		return true
	}
	return false
}

type Runner = endmin.Runner

func ExecRunner(env []string) Runner {
	return endmin.ExecRunner{Env: env}
}

type Doer = endmin.Doer

type Model struct {
	ID   string
	Name string
}

func (h *Host) AvailableModels(ctx context.Context) ([]Model, error) {
	available, err := h.Available(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Model, 0, len(available))
	for _, model := range available {
		id := model.ID
		if model.Provider != "" && model.Provider != endmin.DriverProvider {
			id = model.Key()
		}
		out = append(out, Model{ID: id, Name: model.Name})
	}
	return out, nil
}

func (h *Host) SetModelID(model string) bool {
	return h.SetModel(endmin.ModelRef{Provider: endmin.DriverProvider, ID: model})
}

func (h *Host) SetEffortLevel(level string) {
	h.SetThinking(level)
}
