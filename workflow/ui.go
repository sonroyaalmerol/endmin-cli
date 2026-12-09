package workflow

import (
	"context"
	"fmt"
	"time"
)

type uiNotify struct {
	Level   string `json:"level"`
	Message string `json:"message"`
}

type uiStatus struct {
	Key  string `json:"key"`
	Text string `json:"text"`
}

type uiWidget struct {
	Key   string   `json:"key"`
	Lines []string `json:"lines"`
}

type uiRequest struct {
	RequestID string   `json:"requestId"`
	Kind      string   `json:"kind"`
	Title     string   `json:"title"`
	Options   []string `json:"options,omitempty"`
	Content   string   `json:"content,omitempty"`
}

func (h *Host) Notify(level, message string) {
	h.emit(EventUINotify, h.SessionID(), uiNotify{Level: level, Message: message})
}

func (h *Host) SetStatus(key, text string) {
	h.emit(EventUIStatus, h.SessionID(), uiStatus{Key: key, Text: text})
}

func (h *Host) SetWidget(key string, lines []string) {
	h.emit(EventUIWidget, h.SessionID(), uiWidget{Key: key, Lines: append([]string(nil), lines...)})
}

func (h *Host) HasUI() bool {
	return h.opts.HasUI
}

func (h *Host) Select(ctx context.Context, title string, options []string) (string, bool) {
	if !h.opts.HasUI {
		return "", false
	}
	answer, ok := h.requestUI(ctx, "select", func(id string) uiRequest {
		return uiRequest{RequestID: id, Kind: "select", Title: title, Options: append([]string(nil), options...)}
	})
	if !ok {
		return "", false
	}
	return answer.value, answer.ok
}

func (h *Host) Editor(ctx context.Context, title, content string) {
	if !h.opts.HasUI {
		return
	}
	h.requestUI(ctx, "editor", func(id string) uiRequest {
		return uiRequest{RequestID: id, Kind: "editor", Title: title, Content: content}
	})
}

func (h *Host) requestUI(ctx context.Context, kind string, build func(id string) uiRequest) (uiAnswer, bool) {
	id := fmt.Sprintf("ui-%d", h.uiSeq.Add(1))
	waiter := make(chan uiAnswer, 1)
	h.uiMu.Lock()
	h.uiWait[id] = waiter
	h.uiMu.Unlock()
	h.emit(EventUIRequest, h.SessionID(), build(id))
	timer := time.NewTimer(h.opts.UITimeout)
	defer timer.Stop()
	select {
	case answer := <-waiter:
		h.forgetUI(id)
		return answer, true
	case <-timer.C:
		h.forgetUI(id)
		return uiAnswer{}, false
	case <-ctx.Done():
		h.forgetUI(id)
		return uiAnswer{}, false
	}
}

func (h *Host) forgetUI(id string) {
	h.uiMu.Lock()
	delete(h.uiWait, id)
	h.uiMu.Unlock()
}
