package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
)

const (
	WaitToolName        = "worker_wait"
	defaultCallBudget   = 150 * time.Second
	defaultMaxJobWaits  = 8
	jobAbandonWait      = 10 * time.Second
	waitToolDescription = "Keep waiting for a bridge tool call that is still running in the background, such as implement_worker or discover_worker, and return its result once it finishes. Pass the job id from the pending notice."
	waitToolSchema      = `{"type":"object","additionalProperties":false,"required":["job"],"properties":{"job":{"type":"string","description":"The job id from the still-running notice."}}}`
	jobPendingFmt       = "%s is still running in the background as job %s after %s (wait %d of %d). Call %s with {\"job\":%q} to keep waiting for its result. Other tools are unavailable until it finishes."
	jobAbandonedFmt     = "%s exceeded the wait limit (%d waits of %s) and was cancelled. Edits it made remain in the working tree; inspect them with read-only tools before dispatching again with a narrower prompt."
	jobBusyFmt          = "%s is still running as job %s. Call %s with {\"job\":%q} first."
	jobUnknownFmt       = "no running job %q; it already finished or was cancelled"
)

type jobOutcome struct {
	text      string
	isError   bool
	terminate bool
	err       error
}

type bridgeJob struct {
	id     string
	tool   string
	cancel context.CancelFunc
	done   chan struct{}
	out    jobOutcome

	sinkMu sync.Mutex
	sink   func(string)
	waits  int
}

func (j *bridgeJob) progress(message string) {
	j.sinkMu.Lock()
	sink := j.sink
	j.sinkMu.Unlock()
	if sink != nil {
		sink(message)
	}
}

func (j *bridgeJob) setSink(sink func(string)) {
	j.sinkMu.Lock()
	j.sink = sink
	j.sinkMu.Unlock()
}

type jobTable struct {
	mu   sync.Mutex
	jobs map[string]*bridgeJob
}

func (t *jobTable) add(job *bridgeJob) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.jobs == nil {
		t.jobs = map[string]*bridgeJob{}
	}
	t.jobs[job.id] = job
}

func (t *jobTable) get(id string) *bridgeJob {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.jobs[id]
}

func (t *jobTable) remove(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.jobs, id)
}

func (t *jobTable) pending() *bridgeJob {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, job := range t.jobs {
		return job
	}
	return nil
}

func (t *jobTable) cancelAll() {
	t.mu.Lock()
	jobs := make([]*bridgeJob, 0, len(t.jobs))
	for id, job := range t.jobs {
		jobs = append(jobs, job)
		delete(t.jobs, id)
	}
	t.mu.Unlock()
	for _, job := range jobs {
		job.cancel()
	}
}

func (h *Host) callBudgetValue() time.Duration {
	if h.callBudget > 0 {
		return h.callBudget
	}
	return defaultCallBudget
}

func (h *Host) maxJobWaitsValue() int {
	if h.maxJobWaits > 0 {
		return h.maxJobWaits
	}
	return defaultMaxJobWaits
}

func (h *Host) cancelJobs() {
	h.jobs.cancelAll()
}

func waitTool() endmin.MCPTool {
	return endmin.MCPTool{Name: WaitToolName, Description: waitToolDescription, InputSchema: json.RawMessage(waitToolSchema)}
}

func (b *bridgeHandler) busy(name string) (endmin.MCPResult, bool) {
	if name == WaitToolName {
		return endmin.MCPResult{}, false
	}
	job := b.host.jobs.pending()
	if job == nil {
		return endmin.MCPResult{}, false
	}
	return endmin.MCPResult{IsError: true, Text: fmt.Sprintf(jobBusyFmt, job.tool, job.id, WaitToolName, job.id)}, true
}

func (b *bridgeHandler) startJob(ctx context.Context, name string, params json.RawMessage, progress func(string)) (endmin.MCPResult, error) {
	host := b.host
	jobCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := func() bool { return false }
	if host.driverCtx != nil {
		stop = context.AfterFunc(host.driverCtx, cancel)
	}
	job := &bridgeJob{id: host.NewID(), tool: name, cancel: cancel, done: make(chan struct{})}
	job.setSink(progress)
	host.jobs.add(job)
	started := host.spawn(func() {
		defer close(job.done)
		defer cancel()
		defer stop()
		result, err := host.driver.Execute(jobCtx, name, job.id, params, job.progress)
		job.out = jobOutcome{text: result.Text, isError: result.IsError, terminate: result.Terminate, err: err}
	})
	if !started {
		host.jobs.remove(job.id)
		stop()
		cancel()
		return endmin.MCPResult{}, context.Canceled
	}
	return b.await(ctx, job)
}

func (b *bridgeHandler) wait(ctx context.Context, args json.RawMessage, progress func(string)) (endmin.MCPResult, error) {
	var p struct {
		Job string `json:"job"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return endmin.MCPResult{IsError: true, Text: "invalid arguments: " + err.Error()}, nil
	}
	id := strings.TrimSpace(p.Job)
	job := b.host.jobs.get(id)
	if job == nil {
		return endmin.MCPResult{IsError: true, Text: fmt.Sprintf(jobUnknownFmt, id)}, nil
	}
	job.setSink(progress)
	return b.await(ctx, job)
}

func (b *bridgeHandler) await(ctx context.Context, job *bridgeJob) (endmin.MCPResult, error) {
	budget := b.host.callBudgetValue()
	max := b.host.maxJobWaitsValue()
	timer := time.NewTimer(budget)
	defer timer.Stop()
	select {
	case <-job.done:
		b.host.jobs.remove(job.id)
		return b.deliver(ctx, job.out)
	case <-ctx.Done():
		job.setSink(nil)
		b.host.jobs.remove(job.id)
		job.cancel()
		return endmin.MCPResult{}, ctx.Err()
	case <-timer.C:
		job.setSink(nil)
		job.waits++
		if job.waits >= max {
			b.host.jobs.remove(job.id)
			job.cancel()
			waitTimer := time.NewTimer(jobAbandonWait)
			defer waitTimer.Stop()
			select {
			case <-job.done:
			case <-ctx.Done():
			case <-waitTimer.C:
			}
			return endmin.MCPResult{IsError: true, Text: fmt.Sprintf(jobAbandonedFmt, job.tool, max, budget)}, nil
		}
		return endmin.MCPResult{Text: fmt.Sprintf(jobPendingFmt, job.tool, job.id, budget, job.waits, max, WaitToolName, job.id)}, nil
	}
}

func (b *bridgeHandler) deliver(ctx context.Context, out jobOutcome) (endmin.MCPResult, error) {
	if out.err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return endmin.MCPResult{}, ctxErr
		}
		return endmin.MCPResult{IsError: true, Text: out.err.Error()}, nil
	}
	if out.terminate {
		b.host.queue.setTerminate()
		b.host.spawn(b.host.cancelTurn)
	}
	return endmin.MCPResult{Text: out.text, IsError: out.isError}, nil
}
