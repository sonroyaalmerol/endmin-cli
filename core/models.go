package core

import (
	"context"
	"fmt"
	"maps"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/conversation"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/execrun"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

const (
	LevelInfo    = "info"
	LevelWarning = "warning"

	ModelConfigFallbacks = "model_fallbacks"

	bridgeUnreached    = "it never reached Endmin's tools"
	bridgeUnreachedFmt = "%s: %s never reached Endmin's tools, and the model settings have no model on another provider to go on with."
	continuationPrompt = "The previous model failed mid-turn. Inspect the workspace for partial changes, then continue the stage."
)

func (h *Host) Current() *spec.Current {
	model, effort := h.sess.settings()
	current := spec.Current{Provider: spec.DriverProvider, ID: model, Thinking: effort}
	return &current
}

func (h *Host) Find(provider, id string) (spec.ModelRef, bool) {
	if id == "" {
		return spec.ModelRef{}, false
	}
	if provider == spec.DriverProvider {
		return spec.ModelRef{Provider: provider, ID: id}, true
	}
	if _, ok := h.models().Provider(provider); !ok {
		return spec.ModelRef{}, false
	}
	return spec.ModelRef{Provider: provider, ID: id}, true
}

// models is the model config as the settings hold it now, read on every call
// so a change applies from the next turn. When it cannot be read the last one
// read stays in force.
func (h *Host) models() spec.ModelConfig {
	load := h.opts.ModelConfig
	if load == nil {
		return h.opts.Models
	}
	cfg, err := load()
	if err != nil {
		if last := h.lastModels.Load(); last != nil {
			h.log.Warn("workflow: read the model config; keeping the last one", "error", err)
			return *last
		}
		h.log.Warn("workflow: read the model config", "error", err)
		return h.opts.Models
	}
	h.lastModels.Store(&cfg)
	return cfg
}

func (h *Host) SetModel(model spec.ModelRef) bool {
	if model.ID == "" {
		return false
	}
	key := model.ID
	if model.Provider != "" && model.Provider != spec.DriverProvider {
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
	// Remember the pinned pool even when the user goes back to automatic
	// before the next turn has a chance to follow the settings.
	h.sess.setPool(h.leadList())
	return h.SetModel(spec.ModelRef{Provider: spec.DriverProvider, ID: id})
}

func (h *Host) UnpinModel() {
	h.sess.setPin("")
	h.followSoon()
}

// ModelStatus is which models a run works with, as the run has them when
// asked.
type ModelStatus struct {
	// Current is the model of the open session.
	Current string `json:"current,omitempty"`
	// Lead leads the session in front: the pinned model, or else the first
	// usable one of its pool.
	Lead string `json:"lead,omitempty"`
	// Role is the model role whose pool leads it, and Leader what that is
	// as the user reads it: Home, or a workflow's orchestrator.
	Role   string `json:"role,omitempty"`
	Leader string `json:"leader,omitempty"`
	Pinned string `json:"pinned,omitempty"`
	Effort string `json:"effort,omitempty"`
	// EffortSet says the run chose Effort itself; otherwise it follows the
	// default in the settings.
	EffortSet bool `json:"effortSet,omitempty"`
	// Worker is the model the latest worker ran on.
	Worker string `json:"worker,omitempty"`
	// Accounts are the accounts the run uses, by provider, where it uses
	// one other than the default.
	Accounts map[string]string `json:"accounts,omitempty"`
}

func (h *Host) modelStatus() ModelStatus {
	status := h.sess.modelStatus()
	status.Worker = h.vitals.WorkerModel()
	status.Accounts = h.accountChoices()
	status.Role, status.Leader = h.leadRole().String(), h.leadLabel()
	status.Lead = status.Pinned
	if status.Lead == "" {
		for _, model := range h.normalizeModels(h.models().Pool(h.leadRole())) {
			if ok, _ := h.ledger.Usable(model); ok {
				status.Lead = model
				break
			}
		}
	}
	if status.Lead == "" {
		status.Lead = status.Current
	}
	return status
}

// contextWindow is the window of model as the settings or models.dev know
// it, or as its agent last reported it.
func (h *Host) contextWindow(model string) int64 {
	if model == "" {
		return 0
	}
	if size := agent.ContextWindow(h.models(), model); size > 0 {
		return int64(size)
	}
	return h.meter.ReportedWindow(model)
}

// followSoon brings the open session in line with the pin and the settings as
// soon as no turn runs, so that a change shows at once rather than at the next
// turn. It queues nothing when nothing would change.
func (h *Host) followSoon() {
	h.statusChanged()
	if !h.wouldFollow() {
		return
	}
	if !h.following.CompareAndSwap(false, true) {
		return
	}
	h.enqueue(conversation.Item{Do: func(ctx context.Context) error {
		h.following.Store(false)
		session, err := h.sess.currentSession()
		if err != nil {
			return nil
		}
		if next := h.followSettings(ctx, session); next != session {
			h.queue.SetActive(next)
		}
		return nil
	}})
}

// wouldFollow says whether followSettings would change the open session.
func (h *Host) wouldFollow() bool {
	session, err := h.sess.currentSession()
	if err != nil {
		return false
	}
	if want := h.sess.desiredEffort(); want != "" && want != session.Effort() {
		return true
	}
	return h.sess.poolDiffers(h.leadList())
}

// leadRole is the role whose pool leads the session in front: home's, or
// the orchestrator of the workflow in front.
func (h *Host) leadRole() spec.Role {
	if t, err := h.LookupType(h.driver.TypeName()); err == nil && t.Lead != "" {
		return t.Lead
	}
	return spec.Orchestrator
}

// leadList is the model pool of the session in front, with the model pinned
// for it, when any, first.
func (h *Host) leadList() []string {
	models := h.normalizeModels(h.models().Pool(h.leadRole()))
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
	return llm.KeyResolver{Providers: h.models().Providers, AgentDir: h.opts.AgentDir, Secrets: h.opts.Secrets}
}

func (h *Host) client() *llm.Client {
	client := llm.NewClient(h.models(), h.keys(), h.opts.Doer, h.toModel)
	client.Metrics = h.recorder()
	if source, ok := h.opts.Secrets.(llm.AccountSource); ok {
		client.Accounts = source
	}
	return client
}

func (h *Host) APIKey(ctx context.Context, provider string) (string, error) {
	if provider == "" || provider == spec.DriverProvider {
		return "", ErrUnsupported
	}
	return h.keys().APIKey(ctx, provider)
}

func (h *Host) Complete(ctx context.Context, req spec.CompleteRequest) (spec.CompleteResponse, error) {
	if key := req.Model.Key(); llm.IsDecisionModel(key) {
		return spec.CompleteResponse{}, fmt.Errorf("%s is a decision model: it answers the classifier's questions, and cannot write text; give its role a model that can", key)
	}
	if key, ok := h.agentModel(req.Model); ok {
		return h.completeWithAgent(ctx, key, req)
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
	if system := req.SystemPrompt.String(); system != "" {
		chat.Messages = append(chat.Messages, llm.Message{Role: "system", Content: system})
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
		return spec.CompleteResponse{}, err
	}
	return completionResponse(response), nil
}

// Decide asks a decision model, such as Clef, which answers with
// probabilities instead of text.
func (h *Host) Decide(ctx context.Context, req llm.DecideRequest) ([]llm.DecideAnswer, error) {
	return h.client().Decide(ctx, req)
}

var _ llm.Decider = (*Host)(nil)

func completionResponse(response llm.ChatResponse) spec.CompleteResponse {
	out := spec.CompleteResponse{StopReason: completionStopReason(response), Usage: response.Usage}
	if response.Content != "" {
		out.Content = []spec.ContentBlock{{Type: "text", Text: response.Content}}
	}
	for _, call := range response.ToolCalls {
		out.ToolCalls = append(out.ToolCalls, spec.ToolCall{ID: call.ID, Name: call.Name, Arguments: call.Arguments})
	}
	if response.FinishReason == "content_filter" {
		out.StopReason = coding.StopReasonError
		out.ErrorMessage = "the provider filtered the completion"
	}
	if out.StopReason == coding.StopReasonError && out.ErrorMessage == "" {
		out.ErrorMessage = "the provider returned no content"
	}
	return out
}

func completionStopReason(response llm.ChatResponse) string {
	switch response.FinishReason {
	case "":
		if response.Content == "" && len(response.ToolCalls) == 0 {
			return coding.StopReasonError
		}
		return "stop"
	case "content_filter":
		return coding.StopReasonError
	default:
		return response.FinishReason
	}
}

func (h *Host) Available(ctx context.Context) ([]spec.Model, error) {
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
	out := make([]spec.Model, 0, len(models.AvailableModels))
	for _, model := range models.AvailableModels {
		out = append(out, spec.Model{
			Provider:     spec.DriverProvider,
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

func ExecRunner(env []string) adapter.Runner {
	return execrun.Runner{Env: env}
}

type HostModel struct {
	ID   string
	Name string
}

func (h *Host) AvailableModels(ctx context.Context) ([]HostModel, error) {
	available, err := h.Available(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]HostModel, 0, len(available))
	for _, model := range available {
		id := model.ID
		if model.Provider != "" && model.Provider != spec.DriverProvider {
			id = model.Key()
		}
		out = append(out, HostModel{ID: id, Name: model.Name})
	}
	return out, nil
}

func (h *Host) SetModelID(model string) bool {
	return h.SetModel(spec.ModelRef{Provider: spec.DriverProvider, ID: model})
}

func (h *Host) SetEffortLevel(level string) {
	h.SetThinking(level)
}

// leadLabel names what leads the session in front: Home, or the workflow's
// orchestrator.
func (h *Host) leadLabel() string {
	role := h.leadRole()
	if role == spec.Home {
		return role.Spec().Label
	}
	return h.titleOf(h.driver.TypeName()) + " " + strings.ToLower(role.Spec().Label)
}

func (h *Host) accountFor(provider string) string {
	h.accountsMu.RLock()
	defer h.accountsMu.RUnlock()
	return h.accounts[provider]
}

func (h *Host) accountChoices() map[string]string {
	h.accountsMu.RLock()
	defer h.accountsMu.RUnlock()
	if len(h.accounts) == 0 {
		return nil
	}
	return maps.Clone(h.accounts)
}

func (h *Host) setAccountChoice(provider, account string) {
	h.accountsMu.Lock()
	defer h.accountsMu.Unlock()
	if account == "" {
		delete(h.accounts, provider)
		return
	}
	if h.accounts == nil {
		h.accounts = map[string]string{}
	}
	h.accounts[provider] = account
}

func (h *Host) setAccounts(accounts map[string]string) {
	h.accountsMu.Lock()
	defer h.accountsMu.Unlock()
	h.accounts = maps.Clone(accounts)
}

func (h *Host) accountCtx(ctx context.Context) context.Context {
	return llm.WithAccounts(ctx, h.accountFor)
}
