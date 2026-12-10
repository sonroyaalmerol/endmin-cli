package workflow

import (
	"context"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/mwp"
	"github.com/sonroyaalmerol/endmin-cli/internal/mwp/llm"
)

func (h *Host) Current() *mwp.Current {
	model, effort := h.sess.settings()
	current := mwp.Current{Provider: mwp.DriverProvider, ID: model, Thinking: effort}
	return &current
}

func (h *Host) Find(provider, id string) (mwp.ModelRef, bool) {
	if id == "" {
		return mwp.ModelRef{}, false
	}
	if provider == mwp.DriverProvider {
		return mwp.ModelRef{Provider: provider, ID: id}, true
	}
	if _, ok := h.opts.Models.Provider(provider); !ok {
		return mwp.ModelRef{}, false
	}
	return mwp.ModelRef{Provider: provider, ID: id}, true
}

func (h *Host) SetModel(model mwp.ModelRef) bool {
	if model.ID == "" || model.Provider != mwp.DriverProvider {
		return false
	}
	session := h.sess.setModel(model.ID)
	if session != nil {
		ctx, cancel := context.WithTimeout(h.driverCtx, defaultTimeout)
		if err := session.SetModel(ctx, model.ID); err != nil {
			h.log.Debug("workflow: set model", "model", model.ID, "error", err)
		}
		cancel()
	}
	h.emit(EventModelUpdate, h.SessionID(), map[string]any{"model": model.ID})
	return true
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
	return llm.KeyResolver{Providers: h.opts.Models.Providers, AgentDir: h.opts.AgentDir}
}

func (h *Host) client() *llm.Client {
	return llm.NewClient(h.opts.Models, h.keys(), h.opts.Doer)
}

func (h *Host) APIKey(ctx context.Context, provider string) (string, error) {
	if provider == "" || provider == mwp.DriverProvider {
		return "", ErrUnsupported
	}
	return h.keys().APIKey(ctx, provider)
}

func (h *Host) Complete(ctx context.Context, req mwp.CompleteRequest) (mwp.CompleteResponse, error) {
	if req.Model.Provider == mwp.DriverProvider {
		return mwp.CompleteResponse{}, ErrUnsupported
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
		return mwp.CompleteResponse{}, err
	}
	return completionResponse(response), nil
}

func completionResponse(response llm.ChatResponse) mwp.CompleteResponse {
	out := mwp.CompleteResponse{StopReason: completionStopReason(response), Usage: response.Usage}
	if response.Content != "" {
		out.Content = []mwp.ContentBlock{{Type: "text", Text: response.Content}}
	}
	for _, call := range response.ToolCalls {
		out.ToolCalls = append(out.ToolCalls, mwp.ToolCall{ID: call.ID, Name: call.Name, Arguments: call.Arguments})
	}
	if response.FinishReason == "content_filter" {
		out.StopReason = mwp.StopReasonError
		out.ErrorMessage = "the provider filtered the completion"
	}
	if out.StopReason == mwp.StopReasonError && out.ErrorMessage == "" {
		out.ErrorMessage = "the provider returned no content"
	}
	return out
}

func completionStopReason(response llm.ChatResponse) string {
	switch response.FinishReason {
	case "":
		if response.Content == "" && len(response.ToolCalls) == 0 {
			return mwp.StopReasonError
		}
		return "stop"
	case "content_filter":
		return mwp.StopReasonError
	default:
		return response.FinishReason
	}
}

func (h *Host) Available(context.Context) ([]mwp.Model, error) {
	session, err := h.sess.currentSession()
	if err != nil {
		return nil, nil
	}
	models := session.Models()
	if models == nil {
		return nil, nil
	}
	out := make([]mwp.Model, 0, len(models.AvailableModels))
	for _, model := range models.AvailableModels {
		out = append(out, mwp.Model{
			Provider:     mwp.DriverProvider,
			ID:           model.ModelID,
			Name:         model.Name,
			ProviderName: ProviderName,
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

type Runner = mwp.Runner

type Doer = mwp.Doer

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
	return h.SetModel(mwp.ModelRef{Provider: mwp.DriverProvider, ID: model})
}

func (h *Host) SetEffortLevel(level string) {
	h.SetThinking(level)
}
