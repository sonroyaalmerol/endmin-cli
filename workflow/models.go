package workflow

import (
	"context"

	"github.com/sonroyaalmerol/snry-ai-logic/mwp"
)

func (h *Host) Current() *mwp.Current {
	h.sessMu.Lock()
	defer h.sessMu.Unlock()
	current := mwp.Current{Provider: mwp.AntigravityProvider, ID: h.model, Thinking: h.effort}
	return &current
}

func (h *Host) Find(provider, id string) (mwp.ModelRef, bool) {
	if id == "" || provider != mwp.AntigravityProvider {
		return mwp.ModelRef{}, false
	}
	return mwp.ModelRef{Provider: provider, ID: id}, true
}

func (h *Host) SetModel(model mwp.ModelRef) bool {
	if model.ID == "" || model.Provider != mwp.AntigravityProvider {
		return false
	}
	h.sessMu.Lock()
	h.model = model.ID
	session := h.sess
	h.sessMu.Unlock()
	if session != nil {
		ctx, cancel := context.WithTimeout(context.Background(), DefaultTimeout)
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
	h.sessMu.Lock()
	h.effort = level
	session := h.sess
	h.sessMu.Unlock()
	if session != nil {
		ctx, cancel := context.WithTimeout(context.Background(), DefaultTimeout)
		if err := session.SetEffort(ctx, level); err != nil {
			h.log.Debug("workflow: set effort", "effort", level, "error", err)
		}
		cancel()
	}
	h.emit(EventEffortUpdate, h.SessionID(), map[string]any{"effort": level})
}

func (h *Host) APIKey(context.Context, string) (string, error) {
	return "", ErrUnsupported
}

func (h *Host) Complete(context.Context, mwp.CompleteRequest) (mwp.CompleteResponse, error) {
	return mwp.CompleteResponse{}, ErrUnsupported
}

func (h *Host) Available(context.Context) ([]mwp.Model, error) {
	session, err := h.currentSession()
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
			Provider:     mwp.AntigravityProvider,
			ID:           model.ModelID,
			Name:         model.Name,
			ProviderName: ProviderName,
		})
	}
	return out, nil
}

func (h *Host) refreshModel() {
	session, err := h.currentSession()
	if err != nil {
		return
	}
	models := session.Models()
	if models == nil || models.CurrentModelID == "" {
		return
	}
	h.sessMu.Lock()
	previous := h.model
	h.model = models.CurrentModelID
	h.sessMu.Unlock()
	if previous != models.CurrentModelID {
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
	available, err := h.Models().Available(ctx)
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
	return h.SetModel(mwp.ModelRef{Provider: mwp.AntigravityProvider, ID: model})
}

func (h *Host) SetEffortLevel(level string) {
	h.SetThinking(level)
}
