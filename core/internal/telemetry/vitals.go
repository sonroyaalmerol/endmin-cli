package telemetry

import (
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

// Vitals are a session's signs of life and what its workers are on.
type Vitals struct {
	last    atomic.Int64 // Unix nanoseconds
	mu      sync.Mutex
	workers []workerStep
	// model is the one the latest worker ran on; it stays when the worker
	// is done.
	model string
}

type workerStep struct{ id, doing string }

// sign notes a sign of life. It is called for every chunk a model streams.
func (v *Vitals) Sign() { v.last.Store(time.Now().UnixNano()) }

func (v *Vitals) LastSign() time.Time {
	if at := v.last.Load(); at != 0 {
		return time.Unix(0, at)
	}
	return time.Time{}
}

// worker keeps the step a worker is on.
func (v *Vitals) Worker(activity worker.Activity) {
	v.Sign()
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

func (v *Vitals) WorkerModel() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.model
}

func (v *Vitals) Doing() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.workers) == 0 {
		return ""
	}
	return v.workers[len(v.workers)-1].doing
}
