package workflow

import (
	"context"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
)

func (h *Host) Resume() error {
	h.enqueue(queueItem{resume: true})
	return nil
}

func (h *Host) Snapshot() Snapshot {
	snapshot := h.sess.snapshot()
	snapshot.WorkflowType = h.workflowType
	return snapshot
}

func (h *Host) resumeRun(ctx context.Context) error {
	if h.resume == nil {
		return nil
	}
	if !h.resume.reattached {
		h.Notify(LevelWarning, "could not reattach the agent session; continuing in a new one")
	}
	before := h.SessionID()
	cont := h.driver.OnResume(ctx, endmin.ResumeEvent{Reattached: h.resume.reattached, Interrupted: h.resume.interrupted})
	if cont {
		if _, ok := endmin.StageMarker(h); ok {
			h.SendUserMessage(continuationPrompt, endmin.SendOpts{})
		} else {
			h.Notify(LevelInfo, "previous turn was interrupted; send a message to continue")
		}
	}
	if after := h.SessionID(); after != before {
		h.driver.OnSessionStart(ctx)
	}
	return nil
}
