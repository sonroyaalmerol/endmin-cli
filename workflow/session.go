package workflow

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/sonroyaalmerol/snry-agy/acp"
	"github.com/sonroyaalmerol/snry-agy/agent"
	"github.com/sonroyaalmerol/snry-ai-logic/mwp"
)

type errorData struct {
	Message string `json:"message"`
}

type stageData struct {
	Stage int    `json:"stage"`
	Name  string `json:"name,omitempty"`
	Live  bool   `json:"live"`
}

func (h *Host) SessionID() string {
	h.sessMu.Lock()
	defer h.sessMu.Unlock()
	if h.sess == nil {
		return ""
	}
	return h.sess.ID()
}

func (h *Host) Cwd() string {
	return h.opts.Cwd
}

func (h *Host) IsIdle() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.prompting
}

func (h *Host) WaitForIdle(ctx context.Context) error {
	for {
		h.mu.Lock()
		prompting := h.prompting
		idle := h.idle
		h.mu.Unlock()
		if !prompting {
			return nil
		}
		select {
		case <-idle:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (h *Host) CustomEntries(customType string) []json.RawMessage {
	h.sessMu.Lock()
	defer h.sessMu.Unlock()
	var out []json.RawMessage
	for _, entry := range h.entries {
		if entry.Type == customType {
			out = append(out, append(json.RawMessage(nil), entry.Data...))
		}
	}
	return out
}

func (h *Host) LastAssistantStop() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lastStop == "" {
		return "stop"
	}
	return h.lastStop
}

func (h *Host) AppendEntry(customType string, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		raw = []byte("null")
	}
	h.sessMu.Lock()
	h.entries = append(h.entries, mwp.Entry{Type: customType, Data: raw})
	h.sessMu.Unlock()
}

func (h *Host) SendUserMessage(text string, opts mwp.SendOpts) {
	h.mu.Lock()
	h.sent = append(h.sent, text)
	h.mu.Unlock()
	h.enqueue(queueItem{text: text, steer: opts.DeliverAs == mwp.DeliverAsSteer})
}

func (h *Host) NewSession(ctx context.Context, spec mwp.NewSessionSpec) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	entries := append([]mwp.Entry(nil), spec.Entries...)
	stage, live := stageOf(entries)
	options := agent.SessionOptions{
		Cwd:          h.opts.Cwd,
		AddDirs:      append([]string(nil), h.addDirs...),
		McpServers:   []acp.McpServer{h.bridge.server()},
		SystemPrompt: h.systemPrompt,
		Mode:         modeForStage(stage, live),
		Model:        h.desiredModel(),
		Effort:       h.desiredEffort(),
	}
	session, err := h.rt.NewSession(ctx, options)
	if err != nil {
		return false, err
	}
	previous := h.swapSession(session)
	h.refreshModel()
	h.setEntries(entries)
	if previous != nil {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), DefaultTimeout)
		_ = previous.Close(closeCtx)
		cancel()
	}
	if spec.Setup != nil {
		if err := spec.Setup(session.ID()); err != nil {
			return false, err
		}
	}
	if spec.Send != nil {
		h.SendUserMessage(spec.Send.Text, spec.Send.Opts)
	}
	h.emit(EventSessionStart, session.ID(), stageData{Stage: stage, Name: stageLabel(stage, live), Live: live})
	return false, nil
}

func parseCommand(text string) (string, string, bool) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/") {
		return "", "", false
	}
	name, args, _ := strings.Cut(strings.TrimPrefix(trimmed, "/"), " ")
	if !commandNames[name] {
		return "", "", false
	}
	return name, args, true
}

func (h *Host) pending() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.queue)
}

func (h *Host) lastSent() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.sent...)
}

func (h *Host) cancelTurn() {
	if err := h.cancelActive(); err != nil {
		h.emit(EventError, h.SessionID(), errorData{Message: err.Error()})
	}
}
