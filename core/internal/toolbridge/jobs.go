package toolbridge

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

const (
	WaitToolName     = "worker_wait"
	BackgroundParam  = "background"
	JobPendingFmt    = "%s is still running in the background as job %s after %s. End your turn now with one short line and no other tool call: ending the turn does not cancel the job, and its result comes back to you as the next message once it finishes. %s"
	JobBlocksAll     = "Other tools are unavailable until it finishes."
	jobAbandonWait   = 10 * time.Second
	waitToolSchema   = `{"type":"object","additionalProperties":false,"required":["job"],"properties":{"job":{"type":"string","description":"The job id from the still-running notice."}}}`
	busyWaits        = 4
	jobDetachedFmt   = "%s is running in the background as job %s while you work. Call %s with {\"job\":%q} for its result, or end your turn: its result then comes back to you as the next message. %s"
	jobBlocksChanges = "Until it finishes, only tools that read are available."
	jobAbandonedFmt  = "%s showed no progress for %d waits of %s and was cancelled. Edits it made remain in the working tree; inspect them with read-only tools before dispatching again with a narrower prompt."
	jobBusyFmt       = "%s is still running as job %s. Call %s with {\"job\":%q} first."
	jobUnknownFmt    = "no running job %q; it was cancelled, or its result already came to you as a message"
	jobSteeredFmt    = "The user sent a message while %s keeps running in the background as job %s:\n\n%s\n\nAnswer it briefly, then end your turn: the job keeps running and its result comes back to you as the next message."
	jobFinishedFmt   = "%s, job %s, finished in the background. Its result:\n\n%s"
	jobFailedFmt     = "%s, job %s, failed in the background:\n\n%s"
	jobDeliveredFmt  = "%s, job %s, already finished and its result came to you as a message."
	handoffHeldFmt   = "Not saved: the user wrote while you worked:\n%s\n\nIf it changes what an earlier stage settled, call workflow_control with action jump, that stage and a brief of the change. Otherwise take it into this stage's handoff, and save it again."
	jobLatestFmt     = "\n\nIts latest progress, %s ago: %s"
	steeringNoteFmt  = "\n\n[The user sent a message while you were working. Address it before continuing.]\n%s"
)

var waitToolDescription = prompt.New("toolbridge/worker_wait", `Wait for a bridge tool call that is still running in the background, such as a delegated task or a long check, and return its result if it finishes within this call. Pass the job id from the pending notice. If it is still running after that, end your turn: its result comes back to you as the next message.`)

type JobOutcome struct {
	Text      string
	IsError   bool
	Terminate bool
	Err       error
	Images    []llm.Image
}

type Job struct {
	ID       string
	Tool     string
	Parallel bool
	Cancel   context.CancelFunc
	Done     chan struct{}
	Out      JobOutcome

	sinkMu   sync.Mutex
	sink     func(string)
	moves    atomic.Int64
	deferred atomic.Bool
	claimed  atomic.Bool

	latest atomic.Pointer[jobNote]

	tickMu sync.Mutex
	waits  int
	seen   int64
	total  int
}

type jobNote struct {
	text string
	at   time.Time
}

func NewJob(id, tool string, cancel context.CancelFunc) *Job {
	return &Job{ID: id, Tool: tool, Cancel: cancel, Done: make(chan struct{})}
}

func (j *Job) stalled(max int, bounded bool) bool {
	j.tickMu.Lock()
	defer j.tickMu.Unlock()
	moves := j.moves.Load()
	if moves == j.seen {
		j.waits++
	} else {
		j.waits = 0
	}
	j.seen = moves
	j.total++
	return j.waits >= max || bounded && j.total >= max*busyWaits
}

func (j *Job) claim() bool { return j.claimed.CompareAndSwap(false, true) }

func (j *Job) Deferred() bool { return j.deferred.Load() }

func (j *Job) blocks() string {
	if j.Parallel {
		return jobBlocksChanges
	}
	return JobBlocksAll
}

func (j *Job) Progress(message string) {
	j.moves.Add(1)
	if message != "" {
		j.latest.Store(&jobNote{text: message, at: time.Now()})
	}
	j.sinkMu.Lock()
	sink := j.sink
	j.sinkMu.Unlock()
	if sink != nil {
		sink(message)
	}
}

// Status returns the latest nonempty progress message and when it arrived.
func (j *Job) Status() (string, time.Time) {
	if n := j.latest.Load(); n != nil {
		return n.text, n.at
	}
	return "", time.Time{}
}

func (j *Job) Latest() string {
	text, at := j.Status()
	if text == "" {
		return ""
	}
	return fmt.Sprintf(jobLatestFmt, time.Since(at).Round(time.Second), text)
}

func (j *Job) setSink(sink func(string)) {
	j.sinkMu.Lock()
	j.sink = sink
	j.sinkMu.Unlock()
}

const issuedMax = 1024

type JobTable struct {
	mu     sync.Mutex
	jobs   []*Job
	issued map[string]bool
	order  []string
}

func (t *JobTable) WasIssued(id string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.issued[id]
}

func (t *JobTable) Add(job *Job) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.jobs = append(t.jobs, job)
	if t.issued == nil {
		t.issued = map[string]bool{}
	}
	if t.issued[job.ID] {
		return
	}
	t.issued[job.ID] = true
	t.order = append(t.order, job.ID)
	if len(t.order) > issuedMax {
		delete(t.issued, t.order[0])
		t.order = slices.Delete(t.order, 0, 1)
	}
}

func (t *JobTable) Get(id string) *Job {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, job := range t.jobs {
		if job.ID == id {
			return job
		}
	}
	return nil
}

func (t *JobTable) Remove(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.jobs = slices.DeleteFunc(t.jobs, func(job *Job) bool { return job.ID == id })
}

func (t *JobTable) Pending() *Job {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.jobs) == 0 {
		return nil
	}
	return t.jobs[0]
}

func (t *JobTable) Blocking(parallel bool) *Job {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, job := range t.jobs {
		if !parallel || !job.Parallel {
			return job
		}
	}
	return nil
}

func (t *JobTable) CancelAll() {
	t.mu.Lock()
	jobs := t.jobs
	t.jobs = nil
	t.mu.Unlock()
	for _, job := range jobs {
		job.claim()
		job.Cancel()
	}
}

func (t *JobTable) All() []*Job {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.jobs)
}

func waitTool() mcp.Tool {
	return mcp.Tool{Name: WaitToolName, Description: waitToolDescription.Text().String(), InputSchema: json.RawMessage(waitToolSchema)}
}

func (b *Handler) Busy(name string) (mcp.Result, bool) {
	if name == WaitToolName {
		return mcp.Result{}, false
	}
	job := b.host.Jobs().Blocking(b.Parallel(name))
	if job == nil {
		return mcp.Result{}, false
	}
	return mcp.Result{IsError: true, Text: fmt.Sprintf(jobBusyFmt, job.Tool, job.ID, WaitToolName, job.ID) + job.Latest()}, true
}

type jobMode int

const (
	jobAwait jobMode = iota
	jobBackground
)

func (b *Handler) startJob(ctx context.Context, name string, params json.RawMessage, mode jobMode, progress func(string)) (*Job, error) {
	host := b.host
	jobCtx, cancel, stop := host.JobContext(ctx)
	observe := host.ObserveResult(name)
	job := NewJob(host.NewID(), name, cancel)
	job.Parallel = b.Parallel(name)
	job.setSink(progress)
	host.VitalSign()
	host.Jobs().Add(job)
	started := host.Spawn(func() {
		defer close(job.Done)
		defer host.VitalSign()
		defer cancel()
		defer stop()
		note := ""
		watched := host.WatchModel(jobCtx, name, params, &note)
		result, err := host.DriverExecute(jobCtx, name, job.ID, params, job.Progress)
		watched()
		result.Text += note
		source := toolloop.CallSource(name, params)
		result.Text = host.Gate().ToModel(jobCtx, modelio.Input{ToolResult: true, Source: source, Text: result.Text})
		err = host.Gate().Err(jobCtx, source, err)
		if err == nil {
			observe(result.Text, result.IsError)
		}
		job.Out = JobOutcome{Text: result.Text, IsError: result.IsError, Terminate: result.Terminate, Err: err, Images: result.Images}
	})
	if !started {
		host.Jobs().Remove(job.ID)
		stop()
		cancel()
		return nil, context.Canceled
	}
	return job, nil
}

// within runs a call that may outlast what the agent waits for, such as a
// test suite: one still running after the budget goes on as a job. Until then
// it is no job, so it holds up no other call and a user's message waits for it.
func (b *Handler) within(ctx context.Context, name string, args json.RawMessage, call func(context.Context) (mcp.Result, error)) (mcp.Result, error) {
	host := b.host
	var observe func(string, bool)
	if host.WorkspaceCallable(name) {
		observe = host.ObserveResult(name)
	}
	if b.Parallel(name) {
		result, err := call(ctx)
		if err == nil && observe != nil {
			ctx, cancel := context.WithTimeout(ctx, host.CallBudget())
			defer cancel()
			result.Text = host.Gate().ToModel(ctx, modelio.Input{ToolResult: true, Source: toolloop.CallSource(name, args), Text: result.Text})
			observe(result.Text, result.IsError)
		}
		return result, err
	}
	jobCtx, cancel, stop := host.JobContext(ctx)
	job := NewJob(host.NewID(), name, cancel)
	started := host.Spawn(func() {
		defer close(job.Done)
		defer host.VitalSign()
		defer cancel()
		defer stop()
		result, err := call(jobCtx)
		source := toolloop.CallSource(name, args)
		result.Text = host.Gate().ToModel(jobCtx, modelio.Input{ToolResult: true, Source: source, Text: result.Text})
		if err == nil && observe != nil {
			observe(result.Text, result.IsError)
		}
		job.Out = JobOutcome{Text: result.Text, IsError: result.IsError, Err: host.Gate().Err(jobCtx, source, err), Images: result.Images}
	})
	if !started {
		stop()
		cancel()
		return mcp.Result{}, context.Canceled
	}
	budget := host.CallBudget()
	timer := time.NewTimer(budget)
	defer timer.Stop()
	select {
	case <-job.Done:
		return b.deliver(ctx, job.Out)
	case <-ctx.Done():
		cancel()
		<-job.Done
		return mcp.Result{}, ctx.Err()
	case <-timer.C:
	}
	host.Jobs().Add(job)
	Defer(host, job)
	return mcp.Result{Text: fmt.Sprintf(JobPendingFmt, name, job.ID, budget, job.blocks())}, nil
}

func (b *Handler) Detach(job *Job) mcp.Result {
	job.setSink(nil)
	return mcp.Result{Text: fmt.Sprintf(jobDetachedFmt, job.Tool, job.ID, WaitToolName, job.ID, job.blocks())}
}

func (b *Handler) wait(ctx context.Context, args json.RawMessage, progress func(string)) (mcp.Result, error) {
	var p struct {
		Job string `json:"job"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return mcp.Result{IsError: true, Text: "invalid arguments: " + err.Error()}, nil
	}
	id := strings.TrimSpace(p.Job)
	job := b.host.Jobs().Get(id)
	if job == nil {
		if result, ok := b.host.TakeFinishedJob(id); ok {
			return result, nil
		}
		return mcp.Result{IsError: true, Text: fmt.Sprintf(jobUnknownFmt, id)}, nil
	}
	job.setSink(progress)
	return b.Await(ctx, job)
}

func (b *Handler) Await(ctx context.Context, job *Job) (mcp.Result, error) {
	budget := b.host.CallBudget()
	max := b.host.MaxJobWaits()
	timer := time.NewTimer(budget)
	defer timer.Stop()
	for {
		select {
		case <-job.Done:
			b.host.Jobs().Remove(job.ID)
			if !job.claim() {
				if result, ok := b.host.TakeFinishedJob(job.ID); ok {
					return result, nil
				}
				return mcp.Result{Text: fmt.Sprintf(jobDeliveredFmt, job.Tool, job.ID)}, nil
			}
			return b.deliver(ctx, job.Out)
		case <-ctx.Done():
			job.setSink(nil)
			if !job.Deferred() {
				b.host.Jobs().Remove(job.ID)
				job.Cancel()
			}
			return mcp.Result{}, ctx.Err()
		case <-b.host.Steered():
			select {
			case <-job.Done:
				continue
			default:
			}
			texts := b.host.TakeSteering(b.host.SessionID())
			if len(texts) == 0 {
				continue
			}
			Defer(b.host, job)
			return mcp.Result{Text: fmt.Sprintf(jobSteeredFmt, job.Tool, job.ID, strings.Join(texts, "\n\n")) + job.Latest()}, nil
		case <-timer.C:
			if !job.Deferred() && job.stalled(max, true) {
				b.host.Jobs().Remove(job.ID)
				job.claim()
				return mcp.Result{IsError: true, Text: abandon(job, max, budget)}, nil
			}
			Defer(b.host, job)
			return mcp.Result{Text: fmt.Sprintf(JobPendingFmt, job.Tool, job.ID, budget, job.blocks()) + job.Latest()}, nil
		}
	}
}

func abandon(job *Job, max int, budget time.Duration) string {
	job.Cancel()
	timer := time.NewTimer(jobAbandonWait)
	defer timer.Stop()
	select {
	case <-job.Done:
	case <-timer.C:
	}
	return fmt.Sprintf(jobAbandonedFmt, job.Tool, max, budget)
}

func Defer(host JobSink, job *Job) {
	if !job.deferred.CompareAndSwap(false, true) {
		return
	}
	job.setSink(nil)
	budget, max := host.CallBudget(), host.MaxJobWaits()
	watched := host.Spawn(func() {
		ticker := time.NewTicker(budget)
		defer ticker.Stop()
		for {
			select {
			case <-job.Done:
				// Queued before it leaves the table, so a restart in between
				// still finds the job owed.
				if job.claim() {
					host.FinishJob(job.ID, job.Tool, finished(job))
				}
				host.Jobs().Remove(job.ID)
				return
			case <-ticker.C:
				if !job.stalled(max, false) {
					continue
				}
				text := abandon(job, max, budget)
				if job.claim() {
					host.FinishJob(job.ID, job.Tool, mcp.Result{IsError: true, Text: fmt.Sprintf(jobFailedFmt, job.Tool, job.ID, text)})
				}
				host.Jobs().Remove(job.ID)
				return
			}
		}
	})
	if !watched {
		host.Jobs().Remove(job.ID)
		job.claim()
		job.Cancel()
	}
}

func finished(job *Job) mcp.Result {
	out := job.Out
	switch {
	case out.Err != nil:
		return mcp.Result{IsError: true, Text: fmt.Sprintf(jobFailedFmt, job.Tool, job.ID, out.Err.Error())}
	case out.IsError:
		return mcp.Result{IsError: true, Text: fmt.Sprintf(jobFailedFmt, job.Tool, job.ID, out.Text), Images: out.Images}
	}
	return mcp.Result{Text: fmt.Sprintf(jobFinishedFmt, job.Tool, job.ID, out.Text), Images: out.Images}
}

func (b *Handler) withSteering(result mcp.Result) mcp.Result {
	if texts := b.host.TakeSteering(b.host.SessionID()); len(texts) > 0 {
		result.Text += fmt.Sprintf(steeringNoteFmt, strings.Join(texts, "\n\n"))
	}
	return result
}

func (b *Handler) deliver(ctx context.Context, out JobOutcome) (mcp.Result, error) {
	if out.Err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return mcp.Result{}, ctxErr
		}
		return mcp.Result{IsError: true, Text: out.Err.Error()}, nil
	}
	if out.Terminate {
		b.host.SetTerminate()
	}
	return mcp.Result{Text: out.Text, IsError: out.IsError, Images: out.Images}, nil
}
