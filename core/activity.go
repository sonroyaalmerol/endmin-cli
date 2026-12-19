package core

import (
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/telemetry"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
)

// Activity is what a run is doing right now. It is computed from the work the
// run holds each time it is asked for, never kept, so it cannot go stale: a UI
// asks again for every frame instead of working it out from events, which can
// get lost.
type Activity struct {
	// Busy is true while the run has work in hand or queued.
	Busy bool `json:"busy"`
	// WaitingForUser is true while a question to the user is open.
	WaitingForUser bool `json:"waitingForUser,omitempty"`
	// Doing names the step a worker or tool is on; empty when it is the
	// primary model's turn.
	Doing string `json:"doing,omitempty"`
	// LastSign is when a model, tool or worker last showed a sign of life.
	// Timers and redraws do not count.
	LastSign time.Time `json:"lastSign,omitzero"`
	// Usage and Cache are the session's model usage and prompt cache.
	Usage Usage `json:"usage"`
	Cache Cache `json:"cache"`
	// Models are the models the run works with.
	Models ModelStatus `json:"models"`
	// Workflow is the type the run works in, and Stage the stage it is at,
	// when the type has stages.
	Workflow string `json:"workflow,omitempty"`
	Stage    string `json:"stage,omitempty"`
}

// Quiet is how long the run has gone without a sign of life; zero when it is
// not busy or waits for the user, who may take their time.
func (a Activity) Quiet(now time.Time) time.Duration {
	if !a.Busy || a.WaitingForUser || a.LastSign.IsZero() {
		return 0
	}
	return max(now.Sub(a.LastSign), 0)
}

// Activity is what the session is doing right now.
func (h *Host) Activity() Activity {
	job := h.jobs.pending()
	activity := Activity{Busy: h.queue.Busy() || job != nil, LastSign: h.vitals.LastSign()}
	activity.Models = h.modelStatus()
	activity.Workflow = h.driver.TypeName()
	activity.Stage = stageLabel(h.sess.stageInfo())
	activity.Usage, activity.Cache = h.meter.Status(activity.Busy, time.Now())
	activity.Usage.Window = h.contextWindow(activity.Models.Current)
	if !activity.Busy {
		return activity
	}
	activity.WaitingForUser = h.ui.waiting()
	if job != nil {
		// Workers only run inside a tool call, so one that never said it
		// was done cannot show up without one.
		activity.Doing = h.vitals.Doing()
		if activity.Doing == "" {
			activity.Doing = job.tool
		}
	}
	return activity
}

// WorkerAlive notes that a worker's model is answering, between its steps.
func (h *Host) WorkerAlive() { h.vitals.Sign() }

// Activity is what the run is doing right now.
func (r *Run) Activity() Activity {
	activity := r.host.Activity()
	if at := r.runtimeSigns.LastSign(); at.After(activity.LastSign) {
		activity.LastSign = at
	}
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed {
		activity.Busy = false
	}
	return activity
}

// The session's token usage and prompt cache are kept here, once, from the
// agent's events, and every frontend reads them from Activity: what the
// footer of one shows is what another shows.

// EventSessionStatus carries Activity whenever it changes, and when the cache
// goes cold, for frontends that do not ask for it.
const EventSessionStatus agent.EventType = "session_status"

type Usage = telemetry.Usage
type Cache = telemetry.Cache

// statusEvery bounds how often EventSessionStatus is sent.
const statusEvery = 500 * time.Millisecond

// statusSender sends EventSessionStatus at most every statusEvery, and once
// more when the cache expires, so that a frontend sees it go cold.
type statusSender struct {
	mu      sync.Mutex
	pending *time.Timer
	cold    *time.Timer
	last    time.Time
	closed  bool
}

// statusChanged sends the status soon.
func (h *Host) statusChanged() {
	s := &h.status
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.pending != nil {
		return
	}
	wait := max(statusEvery-time.Since(s.last), 0)
	s.pending = time.AfterFunc(wait, h.sendStatus)
}

func (h *Host) sendStatus() {
	s := &h.status
	s.mu.Lock()
	s.pending = nil
	s.last = time.Now()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return
	}
	h.emit(EventSessionStatus, h.SessionID(), h.Activity())
	if expiry := h.meter.Expiry(); expiry.After(time.Now()) {
		s.mu.Lock()
		if !s.closed {
			if s.cold != nil {
				s.cold.Stop()
			}
			s.cold = time.AfterFunc(time.Until(expiry)+time.Second, h.statusChanged)
		}
		s.mu.Unlock()
	}
}

// stopStatus ends the timers when the host closes.
func (h *Host) stopStatus() {
	s := &h.status
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for _, timer := range []*time.Timer{s.pending, s.cold} {
		if timer != nil {
			timer.Stop()
		}
	}
}
