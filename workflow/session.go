package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agyagent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
)

type stageData struct {
	Stage int    `json:"stage"`
	Name  string `json:"name,omitempty"`
	Live  bool   `json:"live"`
}

func (h *Host) SessionID() string {
	return h.sess.id()
}

func (h *Host) Cwd() string {
	return h.opts.Cwd
}

func (h *Host) IsIdle() bool {
	return h.queue.isIdle()
}

func (h *Host) WaitForIdle(ctx context.Context) error {
	for {
		prompting, idle := h.queue.idleState()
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
	return entrySet(h.sess.entriesCopy()).CustomEntries(customType)
}

func (h *Host) LastAssistantStop() string {
	return h.queue.lastStopValue()
}

func (h *Host) AppendEntry(customType string, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		h.log.Warn("workflow: append entry", "error", err)
		raw = []byte("null")
	}
	h.sess.appendEntry(endmin.Entry{Type: customType, Data: raw})
}

func (h *Host) SendUserMessage(text string, opts endmin.SendOpts) {
	h.queue.recordSent(text)
	h.enqueue(queueItem{text: text, steer: opts.DeliverAs == endmin.DeliverAsSteer})
}

func (h *Host) NewSession(ctx context.Context, spec endmin.NewSessionSpec) (bool, error) {
	if ctx == nil {
		return false, ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	entries := slices.Clone(spec.Entries)
	stage, live := stageOf(entries)
	options := agent.SessionOptions{
		Cwd:          h.opts.Cwd,
		AddDirs:      slices.Clone(h.addDirs),
		McpServers:   []acp.McpServer{h.bridge.server()},
		SystemPrompt: h.systemPrompt,
		Mode:         modeForStage(stage, live),
		Model:        h.sess.desiredModel(),
		Effort:       h.sess.desiredEffort(),
	}
	profile := h.opts.AgentProfile
	var logOffset int64
	if profile != nil {
		logOffset = h.logSize(profile.LogFile)
	}
	session, err := h.rt.NewSession(ctx, options)
	if err != nil {
		return false, err
	}
	if profile != nil {
		if err := h.checkFallback(ctx, profile, logOffset); err != nil {
			closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultTimeout)
			closeErr := session.Close(closeCtx)
			cancel()
			if closeErr != nil {
				h.log.Warn("workflow: close session", "error", closeErr)
			}
			return false, err
		}
	}
	previous := h.sess.swap(session)
	h.refreshModel()
	h.setEntries(entries)
	if previous != nil {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultTimeout)
		if err := previous.Close(closeCtx); err != nil {
			h.log.Warn("workflow: close session", "error", err)
		}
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
	return h.queue.pending()
}

func (h *Host) lastSent() []string {
	return h.queue.sentTexts()
}

func (h *Host) cancelTurn() {
	if err := h.cancelActive(); err != nil {
		h.emitError(h.SessionID(), err.Error())
	}
}

const (
	defaultFallbackWait = 50 * time.Millisecond
	fallbackPolls       = 10
)

func (h *Host) logSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

func (h *Host) checkFallback(ctx context.Context, profile *agyagent.Profile, offset int64) error {
	fell, err := h.pollFallback(ctx, profile, offset)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if errors.Is(err, fs.ErrNotExist) {
			h.unverifiedOnce.Do(func() {
				h.emit(EventAgentUnverified, h.SessionID(), AgentFallback{Agent: profile.Name, LogFile: profile.LogFile, Reason: "the agy log is missing; the custom agent is unverified"})
			})
			return nil
		}
		h.log.Debug("workflow: fallback check", "error", err)
		return nil
	}
	if !fell {
		return nil
	}
	h.emit(EventAgentFallback, h.SessionID(), AgentFallback{Agent: profile.Name, LogFile: profile.LogFile, Reason: "agy fell back to the default agent"})
	h.emitError(h.SessionID(), agyagent.ErrAgentFallback.Error())
	return agyagent.ErrAgentFallback
}

func (h *Host) pollFallback(ctx context.Context, profile *agyagent.Profile, offset int64) (bool, error) {
	wait := h.fallbackWait
	if wait <= 0 {
		wait = defaultFallbackWait
	}
	var lastErr error
	for attempt := 0; attempt < fallbackPolls; attempt++ {
		fell, _, err := agyagent.FallbackSince(profile.LogFile, profile.Name, offset)
		switch {
		case err != nil:
			lastErr = err
		case fell:
			return true, nil
		default:
			lastErr = nil
		}
		if attempt == fallbackPolls-1 {
			break
		}
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return false, ctx.Err()
		}
	}
	return false, lastErr
}
