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
)

const (
	WaitToolName        = "worker_wait"
	BackgroundParam     = "background"
	JobPendingFmt       = "%s is still running in the background as job %s after %s (%d of %d waits without progress). Call %s with {\"job\":%q} to keep waiting for its result. %s"
	JobBlocksAll        = "Other tools are unavailable until it finishes."
	jobAbandonWait      = 10 * time.Second
	waitToolDescription = "Keep waiting for a bridge tool call that is still running in the background, such as implement_worker or discover_worker, and return its result once it finishes. Pass the job id from the pending notice."
	waitToolSchema      = `{"type":"object","additionalProperties":false,"required":["job"],"properties":{"job":{"type":"string","description":"The job id from the still-running notice."}}}`
	busyWaits           = 4
	jobDetachedFmt      = "%s is running in the background as job %s while you work. Call %s with {\"job\":%q} for its result before you end your turn, which cancels it. %s"
	jobBlocksChanges    = "Until it finishes, only tools that read are available."
	jobAbandonedFmt     = "%s showed no progress for %d waits of %s and was cancelled. Edits it made remain in the working tree; inspect them with read-only tools before dispatching again with a narrower prompt."
	jobBusyFmt          = "%s is still running as job %s. Call %s with {\"job\":%q} first."
	jobUnknownFmt       = "no running job %q; it already finished or was cancelled"
	jobSteeredFmt       = "The user sent a message while %s keeps running in the background as job %s:\n\n%s\n\nAnswer it briefly, then call %s with {\"job\":%q} to keep waiting. Ending your turn cancels the job, so only do that when told to stop."
	handoffHeldFmt      = "Not saved: the user wrote while you worked:\n%s\n\nIf it changes what an earlier stage settled, call workflow_control with action jump, that stage and a brief of the change. Otherwise take it into this stage's handoff, and save it again."
	steeringNoteFmt     = "\n\n[The user sent a message while you were working. Address it before continuing.]\n%s"
)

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

	sinkMu sync.Mutex
	sink   func(string)
	waits  int
	moves  atomic.Int64
	seen   int64
	total  int
}

func NewJob(id, tool string, cancel context.CancelFunc) *Job {
	return &Job{ID: id, Tool: tool, Cancel: cancel, Done: make(chan struct{})}
}

func (j *Job) idle() bool {
	moves := j.moves.Load()
	idle := moves == j.seen
	j.seen = moves
	return idle
}

func (j *Job) blocks() string {
	if j.Parallel {
		return jobBlocksChanges
	}
	return JobBlocksAll
}

func (j *Job) Progress(message string) {
	j.moves.Add(1)
	j.sinkMu.Lock()
	sink := j.sink
	j.sinkMu.Unlock()
	if sink != nil {
		sink(message)
	}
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
		job.Cancel()
	}
}

func waitTool() mcp.Tool {
	return mcp.Tool{Name: WaitToolName, Description: waitToolDescription, InputSchema: json.RawMessage(waitToolSchema)}
}

func (b *Handler) Busy(name string) (mcp.Result, bool) {
	if name == WaitToolName {
		return mcp.Result{}, false
	}
	job := b.host.Jobs().Blocking(b.Parallel(name))
	if job == nil {
		return mcp.Result{}, false
	}
	return mcp.Result{IsError: true, Text: fmt.Sprintf(jobBusyFmt, job.Tool, job.ID, WaitToolName, job.ID)}, true
}

type jobMode int

const (
	jobAwait jobMode = iota
	jobBackground
)

func (b *Handler) startJob(ctx context.Context, name string, params json.RawMessage, mode jobMode, progress func(string)) (*Job, error) {
	host := b.host
	jobCtx, cancel, stop := host.JobContext(ctx)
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
		result.Text = host.Gate().ToModel(jobCtx, modelio.Input{Source: source, Text: result.Text})
		err = host.Gate().Err(jobCtx, source, err)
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
			return b.deliver(ctx, job.Out)
		case <-ctx.Done():
			job.setSink(nil)
			b.host.Jobs().Remove(job.ID)
			job.Cancel()
			return mcp.Result{}, ctx.Err()
		case <-b.host.Steered():
			select {
			case <-job.Done:
				b.host.Jobs().Remove(job.ID)
				return b.deliver(ctx, job.Out)
			default:
			}
			texts := b.host.TakeSteering(b.host.SessionID())
			if len(texts) == 0 {
				continue
			}
			job.setSink(nil)
			return mcp.Result{Text: fmt.Sprintf(jobSteeredFmt, job.Tool, job.ID, strings.Join(texts, "\n\n"), WaitToolName, job.ID)}, nil
		case <-timer.C:
			job.setSink(nil)
			job.total++
			if job.idle() {
				job.waits++
			} else {
				job.waits = 0
			}
			if job.waits >= max || job.total >= max*busyWaits {
				b.host.Jobs().Remove(job.ID)
				job.Cancel()
				waitTimer := time.NewTimer(jobAbandonWait)
				defer waitTimer.Stop()
				select {
				case <-job.Done:
				case <-ctx.Done():
				case <-waitTimer.C:
				}
				return mcp.Result{IsError: true, Text: fmt.Sprintf(jobAbandonedFmt, job.Tool, max, budget)}, nil
			}
			return mcp.Result{Text: fmt.Sprintf(JobPendingFmt, job.Tool, job.ID, budget, job.waits, max, WaitToolName, job.ID, job.blocks())}, nil
		}
	}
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
