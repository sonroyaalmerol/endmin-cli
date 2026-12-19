package core

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
)

const (
	WaitToolName = "worker_wait"
	// backgroundParam asks a call that may overlap others to answer at once.
	backgroundParam     = "background"
	defaultCallBudget   = 150 * time.Second
	defaultMaxJobWaits  = 8
	jobAbandonWait      = 10 * time.Second
	waitToolDescription = "Keep waiting for a bridge tool call that is still running in the background, such as implement_worker or discover_worker, and return its result once it finishes. Pass the job id from the pending notice."
	waitToolSchema      = `{"type":"object","additionalProperties":false,"required":["job"],"properties":{"job":{"type":"string","description":"The job id from the still-running notice."}}}`
	// busyWaits is how many times the waits a job at work is given before it
	// is given up all the same.
	busyWaits        = 4
	jobPendingFmt    = "%s is still running in the background as job %s after %s (%d of %d waits without progress). Call %s with {\"job\":%q} to keep waiting for its result. %s"
	jobDetachedFmt   = "%s is running in the background as job %s while you work. Call %s with {\"job\":%q} for its result before you end your turn, which cancels it. %s"
	jobBlocksAll     = "Other tools are unavailable until it finishes."
	jobBlocksChanges = "Until it finishes, only tools that read are available."
	jobAbandonedFmt  = "%s showed no progress for %d waits of %s and was cancelled. Edits it made remain in the working tree; inspect them with read-only tools before dispatching again with a narrower prompt."
	jobBusyFmt       = "%s is still running as job %s. Call %s with {\"job\":%q} first."
	jobUnknownFmt    = "no running job %q; it already finished or was cancelled"
	jobSteeredFmt    = "The user sent a message while %s keeps running in the background as job %s:\n\n%s\n\nAnswer it briefly, then call %s with {\"job\":%q} to keep waiting. Ending your turn cancels the job, so only do that if the user asked to stop."
	handoffHeldFmt   = "Not saved: the user wrote while you worked:\n%s\n\nIf it changes what an earlier stage settled, call workflow_control with action jump, that stage and a brief of the change. Otherwise take it into this stage's handoff, and save it again."
	steeringNoteFmt  = "\n\n[The user sent a message while you were working. Address it before continuing.]\n%s"
)

type jobOutcome struct {
	text      string
	isError   bool
	terminate bool
	err       error
	images    []llm.Image
}

type bridgeJob struct {
	id   string
	tool string
	// parallel is for a job that calls that only read may overlap.
	parallel bool
	cancel   context.CancelFunc
	done     chan struct{}
	out      jobOutcome

	sinkMu sync.Mutex
	sink   func(string)
	// waits counts the waits in a row in which the job showed no progress,
	// and moves its progress, so a job at work is not given up.
	waits int
	moves atomic.Int64
	seen  int64
	total int
}

// idle says whether the job showed no progress since it was last asked.
func (j *bridgeJob) idle() bool {
	moves := j.moves.Load()
	idle := moves == j.seen
	j.seen = moves
	return idle
}

func (j *bridgeJob) blocks() string {
	if j.parallel {
		return jobBlocksChanges
	}
	return jobBlocksAll
}

func (j *bridgeJob) progress(message string) {
	j.moves.Add(1)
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

const issuedMax = 1024

type jobTable struct {
	mu     sync.Mutex
	jobs   []*bridgeJob
	issued map[string]bool // recent IDs given out, also of jobs that ended
	order  []string
}

func (t *jobTable) wasIssued(id string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.issued[id]
}

func (t *jobTable) add(job *bridgeJob) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.jobs = append(t.jobs, job)
	if t.issued == nil {
		t.issued = map[string]bool{}
	}
	if t.issued[job.id] {
		return
	}
	t.issued[job.id] = true
	t.order = append(t.order, job.id)
	if len(t.order) > issuedMax {
		delete(t.issued, t.order[0])
		t.order = slices.Delete(t.order, 0, 1)
	}
}

func (t *jobTable) get(id string) *bridgeJob {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, job := range t.jobs {
		if job.id == id {
			return job
		}
	}
	return nil
}

func (t *jobTable) remove(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.jobs = slices.DeleteFunc(t.jobs, func(job *bridgeJob) bool { return job.id == id })
}

func (t *jobTable) pending() *bridgeJob {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.jobs) == 0 {
		return nil
	}
	return t.jobs[0]
}

// blocking is a running job that a call, parallel or not, has to wait for.
func (t *jobTable) blocking(parallel bool) *bridgeJob {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, job := range t.jobs {
		if !parallel || !job.parallel {
			return job
		}
	}
	return nil
}

func (t *jobTable) cancelAll() {
	t.mu.Lock()
	jobs := t.jobs
	t.jobs = nil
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

func waitTool() mcp.Tool {
	return mcp.Tool{Name: WaitToolName, Description: waitToolDescription, InputSchema: json.RawMessage(waitToolSchema)}
}

func (b *bridgeHandler) busy(name string) (mcp.Result, bool) {
	if name == WaitToolName {
		return mcp.Result{}, false
	}
	job := b.host.jobs.blocking(b.Parallel(name))
	if job == nil {
		return mcp.Result{}, false
	}
	return mcp.Result{IsError: true, Text: fmt.Sprintf(jobBusyFmt, job.tool, job.id, WaitToolName, job.id)}, true
}

func (b *bridgeHandler) startJob(ctx context.Context, name string, params json.RawMessage, background bool, progress func(string)) (mcp.Result, error) {
	host := b.host
	jobCtx, cancel := context.WithCancel(base.WithProgramGetter(context.WithoutCancel(ctx), host.getProgram))
	stop := func() bool { return false }
	if host.driverCtx != nil {
		stop = context.AfterFunc(host.driverCtx, cancel)
	}
	job := &bridgeJob{id: host.NewID(), tool: name, parallel: b.Parallel(name), cancel: cancel, done: make(chan struct{})}
	job.setSink(progress)
	host.vitals.Sign()
	host.jobs.add(job)
	started := host.spawn(func() {
		defer close(job.done)
		defer host.vitals.Sign()
		defer cancel()
		defer stop()
		note := ""
		watched := host.watchModel(jobCtx, name, params, &note)
		result, err := host.driver.Execute(jobCtx, name, job.id, params, job.progress)
		watched()
		result.Text += note
		// Screened here, where a question to the user can take its time: the
		// agent's call waits on the job and is told it is still running.
		source := toolloop.CallSource(name, params)
		result.Text = host.toModel.ToModel(jobCtx, modelio.Input{Source: source, Text: result.Text})
		err = host.toModel.Err(jobCtx, source, err)
		job.out = jobOutcome{text: result.Text, isError: result.IsError, terminate: result.Terminate, err: err, images: result.Images}
	})
	if !started {
		host.jobs.remove(job.id)
		stop()
		cancel()
		return mcp.Result{}, context.Canceled
	}
	if background {
		return b.detach(job), nil
	}
	return b.await(ctx, job)
}

// detach answers a call at once while its job keeps running, so the model
// can work beside it and collect the result with a wait.
func (b *bridgeHandler) detach(job *bridgeJob) mcp.Result {
	job.setSink(nil)
	return mcp.Result{Text: fmt.Sprintf(jobDetachedFmt, job.tool, job.id, WaitToolName, job.id, job.blocks())}
}

func (b *bridgeHandler) wait(ctx context.Context, args json.RawMessage, progress func(string)) (mcp.Result, error) {
	var p struct {
		Job string `json:"job"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return mcp.Result{IsError: true, Text: "invalid arguments: " + err.Error()}, nil
	}
	id := strings.TrimSpace(p.Job)
	job := b.host.jobs.get(id)
	if job == nil {
		return mcp.Result{IsError: true, Text: fmt.Sprintf(jobUnknownFmt, id)}, nil
	}
	job.setSink(progress)
	return b.await(ctx, job)
}

func (b *bridgeHandler) await(ctx context.Context, job *bridgeJob) (mcp.Result, error) {
	budget := b.host.callBudgetValue()
	max := b.host.maxJobWaitsValue()
	timer := time.NewTimer(budget)
	defer timer.Stop()
	for {
		select {
		case <-job.done:
			b.host.jobs.remove(job.id)
			return b.deliver(ctx, job.out)
		case <-ctx.Done():
			job.setSink(nil)
			b.host.jobs.remove(job.id)
			job.cancel()
			return mcp.Result{}, ctx.Err()
		case <-b.host.queue.Steered():
			// Agents such as agy never pull steering themselves; while they
			// wait on a job, this call is the only way to reach them. A job
			// that already finished delivers its result instead, and Call
			// appends the message to it.
			select {
			case <-job.done:
				b.host.jobs.remove(job.id)
				return b.deliver(ctx, job.out)
			default:
			}
			texts := b.host.takeSteering(b.host.SessionID())
			if len(texts) == 0 {
				continue
			}
			job.setSink(nil)
			return mcp.Result{Text: fmt.Sprintf(jobSteeredFmt, job.tool, job.id, strings.Join(texts, "\n\n"), WaitToolName, job.id)}, nil
		case <-timer.C:
			job.setSink(nil)
			job.total++
			if job.idle() {
				job.waits++
			} else {
				job.waits = 0
			}
			if job.waits >= max || job.total >= max*busyWaits {
				b.host.jobs.remove(job.id)
				job.cancel()
				waitTimer := time.NewTimer(jobAbandonWait)
				defer waitTimer.Stop()
				select {
				case <-job.done:
				case <-ctx.Done():
				case <-waitTimer.C:
				}
				return mcp.Result{IsError: true, Text: fmt.Sprintf(jobAbandonedFmt, job.tool, max, budget)}, nil
			}
			return mcp.Result{Text: fmt.Sprintf(jobPendingFmt, job.tool, job.id, budget, job.waits, max, WaitToolName, job.id, job.blocks())}, nil
		}
	}
}

// withSteering appends queued steer messages to a bridge result, so an agent
// that never pulls steering still sees them at its next tool call.
func (b *bridgeHandler) withSteering(result mcp.Result) mcp.Result {
	if texts := b.host.takeSteering(b.host.SessionID()); len(texts) > 0 {
		result.Text += fmt.Sprintf(steeringNoteFmt, strings.Join(texts, "\n\n"))
	}
	return result
}

const (
	// endedTurnCalls is how many calls a turn that was told to end may still
	// make before it is cancelled.
	endedTurnCalls = 3
	endedTurnText  = "Your handoff is saved and this stage is over. End your turn now with a short reply: nothing else runs in this stage."
)

// pastEnd refuses a call in a turn that handed off. A model that does not
// stop is cancelled in the end.
func (h *Host) pastEnd() (string, bool) {
	ended, calls := h.queue.PastEnd()
	if !ended {
		return "", false
	}
	if calls >= endedTurnCalls {
		h.spawn(h.cancelTurn)
	}
	return endedTurnText, true
}

func (b *bridgeHandler) deliver(ctx context.Context, out jobOutcome) (mcp.Result, error) {
	if out.err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return mcp.Result{}, ctxErr
		}
		return mcp.Result{IsError: true, Text: out.err.Error()}, nil
	}
	if out.terminate {
		// The turn ends by itself: a cancel would reach the agent before the
		// result, which it would then show as failed.
		b.host.queue.SetTerminate()
	}
	return mcp.Result{Text: out.text, IsError: out.isError, Images: out.images}, nil
}

func isWait(call acp.ToolCallUpdate) bool {
	if call.Name == WaitToolName || call.Title == WaitToolName {
		return true
	}
	match, bridged := matchBridgeCall(call)
	return bridged && match.tool == WaitToolName
}
