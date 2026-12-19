package core

import (
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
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

// vitals are a session's signs of life and what its workers are on.
type vitals struct {
	last    atomic.Int64 // Unix nanoseconds
	mu      sync.Mutex
	workers []workerStep
	// model is the one the latest worker ran on; it stays when the worker
	// is done.
	model string
}

type workerStep struct{ id, doing string }

// sign notes a sign of life. It is called for every chunk a model streams.
func (v *vitals) sign() { v.last.Store(time.Now().UnixNano()) }

func (v *vitals) lastSign() time.Time {
	if at := v.last.Load(); at != 0 {
		return time.Unix(0, at)
	}
	return time.Time{}
}

// worker keeps the step a worker is on.
func (v *vitals) worker(activity worker.Activity) {
	v.sign()
	v.mu.Lock()
	defer v.mu.Unlock()
	if activity.Model != "" {
		v.model = activity.Model
	}
	at := slices.IndexFunc(v.workers, func(w workerStep) bool { return w.id == activity.Worker })
	if activity.Done {
		if at >= 0 {
			v.workers = slices.Delete(v.workers, at, at+1)
		}
		return
	}
	step := workerStep{id: activity.Worker, doing: activity.Label + ": waiting for the model"}
	if activity.Kind == toolloop.LoopToolStart {
		step.doing = activity.Label + ": " + activity.Name
	}
	if at < 0 {
		v.workers = append(v.workers, step)
		return
	}
	v.workers[at] = step
}

func (v *vitals) workerModel() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.model
}

func (v *vitals) doing() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.workers) == 0 {
		return ""
	}
	return v.workers[len(v.workers)-1].doing
}

// Activity is what the session is doing right now.
func (h *Host) Activity() Activity {
	job := h.jobs.pending()
	activity := Activity{Busy: h.queue.busy() || job != nil, LastSign: h.vitals.lastSign()}
	activity.Models = h.modelStatus()
	activity.Workflow = h.driver.typeName()
	activity.Stage = stageLabel(h.sess.stageInfo())
	activity.Usage, activity.Cache = h.meter.status(activity.Busy, time.Now())
	activity.Usage.Window = h.contextWindow(activity.Models.Current)
	if !activity.Busy {
		return activity
	}
	activity.WaitingForUser = h.ui.waiting()
	if job != nil {
		// Workers only run inside a tool call, so one that never said it
		// was done cannot show up without one.
		activity.Doing = h.vitals.doing()
		if activity.Doing == "" {
			activity.Doing = job.tool
		}
	}
	return activity
}

// WorkerAlive notes that a worker's model is answering, between its steps.
func (h *Host) WorkerAlive() { h.vitals.sign() }

// Activity is what the run is doing right now.
func (r *Run) Activity() Activity {
	activity := r.host.Activity()
	if at := r.runtimeSigns.lastSign(); at.After(activity.LastSign) {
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
