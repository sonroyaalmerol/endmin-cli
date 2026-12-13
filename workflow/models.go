package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
)

const (
	LevelWarning = "warning"

	ModelConfigFallbacks = "model_fallbacks"

	DriverAPI = "api"
	DriverACP = "acp"
	DriverAgy = "agy"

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
	if model.ID == "" || model.Provider != endmin.DriverProvider {
		return false
	}
	session := h.sess.setModel(model.ID)
	if session != nil {
		ctx, cancel := context.WithTimeout(h.driverCtx, defaultTimeout)
		if err := session.SetModel(ctx, model.ID); err != nil {
			h.Notify(LevelWarning, fmt.Sprintf("%s: %s", model.ID, err))
			h.log.Debug("workflow: set model", "model", model.ID, "error", err)
		}
		cancel()
	}
	h.emit(EventModelUpdate, h.SessionID(), map[string]any{"model": model.ID})
	return true
}

func (h *Host) PinModel(id string) bool {
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	if h.opts.Driver != DriverAPI && modelconfig.IsAntigravity(id) {
		id = modelconfig.AntigravityID(id)
	}
	h.sess.setPin(id)
	return h.SetModel(endmin.ModelRef{Provider: endmin.DriverProvider, ID: id})
}

func (h *Host) stageList(stage int, live bool) []string {
	name := stageLabel(stage, live)
	if name == "" {
		return nil
	}
	models := h.driverModels(h.opts.Models.StageList(name))
	pin := strings.TrimSpace(h.sess.pinModel())
	if pin == "" {
		return models
	}
	if h.opts.Driver != DriverAPI && modelconfig.IsAntigravity(pin) {
		pin = modelconfig.AntigravityID(pin)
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

func (h *Host) driverModels(keys []string) []string {
	out := make([]string, 0, len(keys))
	seen := make(map[string]bool, len(keys))
	for _, key := range keys {
		model := key
		if h.opts.Driver != DriverAPI {
			if !modelconfig.IsAntigravity(key) {
				continue
			}
			model = modelconfig.AntigravityID(key)
		}
		if model == "" || seen[model] {
			continue
		}
		seen[model] = true
		out = append(out, model)
	}
	return out
}

func (h *Host) usable(model string) bool {
	if h.opts.Runnable != nil {
		if ok, _ := h.opts.Runnable(model); !ok {
			return false
		}
	}
	if ok, _ := h.ledger.Usable(model); !ok {
		return false
	}
	return true
}

func (h *Host) nextModel(list []string, current string) (string, bool) {
	for _, model := range list {
		if model == "" || model == current {
			continue
		}
		if !h.usable(model) {
			continue
		}
		return model, true
	}
	return "", false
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

func (h *Host) Available(context.Context) ([]endmin.Model, error) {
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
		if h.opts.NoAntigravity && modelconfig.IsAntigravity(model.ModelID) {
			continue
		}
		out = append(out, endmin.Model{
			Provider:     endmin.DriverProvider,
			ID:           model.ModelID,
			Name:         model.Name,
			ProviderName: h.opts.ProviderName,
		})
	}
	return out, nil
}

func (h *Host) refreshModel() {
	session, err := h.sess.currentSession()
	if err != nil {
		return
	}
	models := session.Models()
	if models == nil || models.CurrentModelID == "" {
		return
	}
	if _, changed := h.sess.updateModel(models.CurrentModelID); changed {
		h.emit(EventModelUpdate, session.ID(), map[string]any{"model": models.CurrentModelID})
	}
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
		out = append(out, Model{ID: model.ID, Name: model.Name})
	}
	return out, nil
}

func (h *Host) SetModelID(model string) bool {
	return h.SetModel(endmin.ModelRef{Provider: endmin.DriverProvider, ID: model})
}

func (h *Host) SetEffortLevel(level string) {
	h.SetThinking(level)
}
