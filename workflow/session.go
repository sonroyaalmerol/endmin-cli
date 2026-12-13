package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agyagent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/failover"
)

type stageData struct {
	Stage  int    `json:"stage"`
	Name   string `json:"name,omitempty"`
	Live   bool   `json:"live"`
	Driver string `json:"driver,omitempty"`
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
		Effort:       h.sess.desiredEffort(),
	}
	offsets := make(map[*hostRuntime]int64, len(h.runtimes))
	for _, hr := range h.runtimes {
		if profile := hr.profileOf(); profile != nil {
			offsets[hr] = h.logSize(profile.LogFile)
		}
	}
	list := h.stageList(stage, live)
	if first := h.sess.takeForceFirst(); first != "" {
		list = leadModel(list, first)
	}
	var session *agent.Session
	var chosen string
	var hr *hostRuntime
	var err error
	switch {
	case spec.ResumeID != "":
		options.ResumeID = spec.ResumeID
		options.Model = h.sess.desiredModel()
		hr = h.runtimes[0]
		if options.Model != "" {
			hr, err = h.runtimeFor(ctx, h.kindOf(options.Model))
		}
		if err == nil {
			session, err = hr.newSession(ctx, options)
		}
	case len(list) > 0:
		chosen, session, hr, err = h.startStage(ctx, options, list, stageTitle(stage, live))
	default:
		options.Model = h.sess.desiredModel()
		hr = h.runtimes[0]
		if options.Model != "" {
			hr, err = h.runtimeFor(ctx, h.kindOf(options.Model))
		}
		if err == nil {
			session, err = hr.newSession(ctx, options)
		}
	}
	if err != nil {
		return false, err
	}
	if chosen != "" {
		h.configureFallbacks(ctx, session, list, chosen)
	}
	profile := hr.profileOf()
	if profile != nil {
		if err := h.checkFallback(ctx, profile, offsets[hr]); err != nil {
			closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultTimeout)
			closeErr := session.Close(closeCtx)
			cancel()
			if closeErr != nil {
				h.log.Warn("workflow: close session", "error", closeErr)
			}
			return false, err
		}
	}
	previous := h.sess.swap(session, hr)
	if !h.refreshModel() {
		if model := h.announcedModel(session, chosen); model != "" {
			h.emit(EventModelUpdate, session.ID(), map[string]any{"model": model})
		}
	}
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
		h.sess.setKickoff(spec.Send.Text)
		h.SendUserMessage(spec.Send.Text, spec.Send.Opts)
	}
	h.emit(EventSessionStart, session.ID(), stageData{Stage: stage, Name: stageLabel(stage, live), Live: live, Driver: hr.driver})
	return false, nil
}

func (h *Host) announcedModel(session *agent.Session, chosen string) string {
	if models := session.Models(); models != nil && models.CurrentModelID != "" {
		return models.CurrentModelID
	}
	if chosen != "" {
		return chosen
	}
	return h.sess.desiredModel()
}

func stageTitle(stage int, live bool) string {
	label := stageLabel(stage, live)
	if label == "" {
		return ""
	}
	return strings.ToUpper(label[:1]) + label[1:]
}

func (h *Host) startStage(ctx context.Context, options agent.SessionOptions, list []string, slot string) (string, *agent.Session, *hostRuntime, error) {
	var started *agent.Session
	var runtime *hostRuntime
	chosen, err := failover.Walk(ctx, failover.WalkOptions{
		Slot:     slot,
		List:     list,
		Runnable: h.opts.Runnable,
		Ledger:   h.ledger,
		Try: func(model string) error {
			options.Model = model
			hr, err := h.runtimeFor(ctx, h.kindOf(model))
			if err != nil {
				return failover.With(failover.StartFailed, err)
			}
			session, err := hr.newSession(ctx, options)
			if err != nil {
				return failover.With(failover.StartFailed, err)
			}
			if err := h.confirmModel(ctx, hr, session, model); err != nil {
				h.closeSession(ctx, session)
				return err
			}
			started = session
			runtime = hr
			return nil
		},
		OnSkip: func(model, reason string) {
			h.Notify(LevelWarning, fmt.Sprintf("%s: skipped %s — %s", slot, model, reason))
		},
	})
	if err != nil {
		return "", nil, nil, err
	}
	return chosen, started, runtime, nil
}

func (h *Host) confirmModel(ctx context.Context, hr *hostRuntime, session *agent.Session, model string) error {
	models := session.Models()
	if models == nil || models.CurrentModelID == model {
		return nil
	}
	if hr.driver != DriverAPI && len(models.AvailableModels) > 0 && !available(models, model) {
		return failover.With(failover.Rejected, fmt.Errorf("model %q is not offered by the driver", model))
	}
	if err := session.SetModel(ctx, model); err != nil {
		return failover.With(failover.Rejected, err)
	}
	return nil
}

func available(models *acp.SessionModels, model string) bool {
	for _, candidate := range models.AvailableModels {
		if candidate.ModelID == model {
			return true
		}
	}
	return false
}

func (h *Host) closeSession(ctx context.Context, session *agent.Session) {
	if session == nil {
		return
	}
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultTimeout)
	defer cancel()
	if err := session.Close(closeCtx); err != nil {
		h.log.Debug("workflow: close session", "error", err)
	}
}

func (h *Host) configureFallbacks(ctx context.Context, session *agent.Session, list []string, chosen string) {
	if !advertisesFallbacks(session) {
		return
	}
	kind := h.kindOf(chosen)
	candidates := make([]string, 0, len(list))
	for _, model := range h.usableAfter(list, chosen) {
		if h.kindOf(model) == kind {
			candidates = append(candidates, model)
		}
	}
	data, err := json.Marshal(candidates)
	if err != nil {
		h.log.Debug("workflow: encode model fallbacks", "error", err)
		return
	}
	setCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultTimeout)
	defer cancel()
	if err := session.SetConfig(setCtx, ModelConfigFallbacks, string(data)); err != nil {
		h.log.Debug("workflow: set model fallbacks", "error", err)
	}
}

func advertisesFallbacks(session *agent.Session) bool {
	if session == nil {
		return false
	}
	for _, option := range session.ConfigOptions() {
		if option.ID == ModelConfigFallbacks {
			return true
		}
	}
	return false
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
	for attempt := range fallbackPolls {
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
