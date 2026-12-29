package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/catalog"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/conversation"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/history"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/leases"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/routing"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/runs"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/transcript"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/changes"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/lease"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/call"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/github"
	leasetools "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/leases"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/preview"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/rfc"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/home"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/ops"
)

// Every conversation is home's. Home, or a workflow, calls another workflow,
// which comes in front of it and takes the user's messages until it ends;
// then its caller carries on. The callers wait in a stack, home at the
// bottom, each in no driver and no session: it carries on in new ones built
// from the transcript and its own store, as after a restart. A type is in
// the stack once at most, so calls never go round in a circle.

// EventTranscript carries an item of the conversation's transcript, so the
// run keeps it with its other events.
const EventTranscript = runs.EventTranscript

// CmdStop ends the workflow in front, and its caller carries on; with
// StopAll every workflow ends and home has the conversation.
const (
	CmdStop = "stop"
	StopAll = leases.StopAll
)

const (
	errOnStackFmt      = "the %s workflow is waiting for the work in front already; a workflow is in the stack once. Finish with what it needs, and it carries on"
	errCallPending     = "a call to another workflow is under way already; end your turn"
	errStartHome       = "home is where the conversation is, not a workflow to start"
	errSelfCall        = "a workflow cannot call itself"
	errUnknownRunFmt   = "no run %s ended in this conversation%s"
	knownRunsFmt       = "; runs that did: %s"
	notifyStartFailed  = "The %s workflow could not start: %s"
	notifyNothingToEnd = "No workflow is running; the conversation is already Endmin's."
	notifyEnded        = "The %s workflow ended (%s); the %s workflow carries on."
	notifyEndedHome    = "The %s workflow ended (%s); the conversation is Endmin's again."
	notifyCalledFmt    = "%s called %s: %s"
	notifyStoppedAll   = "Every workflow ended; the conversation is Endmin's again."
	notifyCarryFailed  = "The %s workflow could not carry on: %s"
	notifyUsageFmt     = "/%s needs the task, such as /%s fix the flaky retry test."
	whyUser            = "the user asked for it"
	reportStopped      = "Stopped by the user."
	startFailedNote    = "<harness-note>\nThe %s workflow you started could not start: %s. Tell the user, and do the work another way or ask them.\n</harness-note>\n\n"
	stagedNote         = "<harness-note>\nA fixed rule finds that this message looks like work for a workflow. Start one with workflow_start, or say in one line why it needs none.\n</harness-note>\n\n"
	fromNoteFmt        = "<harness-note>\nA fixed rule finds that this message refers to run %s of the %s workflow, which ended %s. If the work builds on it, pass from %s to workflow_start, so the workflow gets its report as written.\n</harness-note>\n\n"
)

// frame is a workflow in the stack.
type frame struct {
	workflow string
	// runID is empty for home, and for a workflow until its run started.
	runID string
	// call is what started it; nil for home and a run the caller chose.
	call *adapter.Call
	// before is the project as it was when the run started, so what it
	// changed is known once it ends; nil outside Git.
	before *changes.Snapshot
}

// by is the run that called f: that of the frame below it.
func (s *stackState) byOf(i int) string {
	if i <= 0 {
		return ""
	}
	return s.frames[i-1].runID
}

// stackState is what the host keeps of home and the workflows called.
type stackState struct {
	mu sync.Mutex
	// frames are home, then each workflow called on top of the one below.
	frames []frame
	// finished says the run in front handed back already.
	finished bool
	// pending is a call accepted in a turn and not started yet.
	pending *adapter.Call
	// log is the conversation, kept by the daemon.
	log transcript.Log
}

func (s *stackState) top() frame {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.frames) == 0 {
		return frame{workflow: TypeHome}
	}
	return s.frames[len(s.frames)-1]
}

func (s *stackState) depth() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.frames)
}

func (s *stackState) holds(workflow string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.frames, func(f frame) bool { return f.workflow == workflow })
}

// Stack is each workflow in the stack, home first, as the footer names it.
type StackFrame struct {
	Workflow string `json:"workflow"`
	Title    string `json:"title"`
	RunID    string `json:"runId,omitempty"`
}

func (h *Host) stackFrames() []StackFrame {
	h.stack.mu.Lock()
	defer h.stack.mu.Unlock()
	out := make([]StackFrame, len(h.stack.frames))
	for i, f := range h.stack.frames {
		out[i] = StackFrame{Workflow: f.workflow, Title: h.titleOf(f.workflow), RunID: f.runID}
	}
	return out
}

func (h *Host) homeType() adapter.Type {
	if t, err := h.LookupType(TypeHome); err == nil {
		return t
	}
	return home.Type(h.Workflows())
}

func (h *Host) typeOf(name string) (adapter.Type, error) {
	if name == TypeHome {
		return h.homeType(), nil
	}
	return h.LookupType(name)
}

// homeInFront says whether home has the conversation now.
func (h *Host) homeInFront() bool {
	return h.driver.TypeName() == TypeHome
}

// recordInput keeps what the user wrote: to home, or to the workflow in
// front. Home's model also gets what a fixed rule finds in it.
func (h *Host) recordInput(text string) {
	text = strings.TrimSpace(text)
	if text == "" || strings.HasPrefix(text, "/") {
		return
	}
	if !h.homeInFront() {
		marker, live := workflow.StageMarker(h)
		h.stack.log.Add(transcript.Item{Kind: transcript.Steered, Workflow: h.driver.TypeName(), RunID: h.workflowRun(), Stage: stageLabel(marker.Stage, live), Attempt: h.driver.StageAttempt(), Text: text})
		return
	}
	h.stack.log.Add(transcript.Item{Kind: transcript.Asked, Text: text})
	last, ended := h.stack.log.LastRun()
	if workflow.ShouldStartWorkflowWith(text, nil) || (ended && workflow.ShouldStartFollowUpWith(text, nil)) {
		h.addNote(stagedNote)
	}
	if ended && (workflow.RefersBack(text) || workflow.IsGoAhead(text)) {
		h.addNote(fmt.Sprintf(fromNoteFmt, last.RunID, last.Workflow, last.Outcome, last.RunID))
	}
}

// recordReply keeps the answer of home, or of the run in front, as it
// streams.
func (h *Host) recordReply(text string) {
	if h.homeInFront() {
		h.stack.log.Say("", text)
	} else if run := h.workflowRun(); run != "" {
		h.stack.log.Say(run, text)
	}
}

func (h *Host) workflowRun() string {
	return h.stack.top().runID
}

// callWorkflow is the session in front calling another workflow: it is
// checked now, the caller pauses as its turn ends, and the callee starts
// once the turn settled.
func (h *Host) callWorkflow(call adapter.Call) error {
	wt, err := h.checkCall(call.Workflow)
	if err != nil {
		return err
	}
	call.Workflow = wt.Name
	if call.From != "" {
		prior, err := h.finishedRun(call.From)
		if err != nil {
			return err
		}
		call.Prior = &prior
	}
	h.stack.mu.Lock()
	if h.stack.pending != nil {
		h.stack.mu.Unlock()
		return errors.New(errCallPending)
	}
	h.stack.pending = &call
	h.stack.mu.Unlock()
	if err := h.pause(h.driverCtx, call); err != nil {
		h.stack.mu.Lock()
		h.stack.pending = nil
		h.stack.mu.Unlock()
		return err
	}
	h.enqueue(conversation.Item{Do: func(ctx context.Context) error {
		return h.push(ctx, wt, call)
	}})
	return nil
}

func (h *Host) checkCall(name string) (adapter.Type, error) {
	wt, err := h.LookupType(name)
	if err != nil {
		return adapter.Type{}, err
	}
	if wt.Name == TypeHome {
		return adapter.Type{}, errors.New(errStartHome)
	}
	if wt.Name == h.driver.TypeName() {
		return adapter.Type{}, errors.New(errSelfCall)
	}
	if h.stack.holds(wt.Name) {
		return adapter.Type{}, fmt.Errorf(errOnStackFmt, wt.Title)
	}
	return wt, nil
}

// pause has the session in front keep what it needs to carry on later.
func (h *Host) pause(ctx context.Context, call adapter.Call) error {
	caller := h.stack.top()
	checkpoint, err := h.driver.Suspend(ctx, call)
	if err != nil {
		return err
	}
	if caller.runID != "" {
		h.stack.log.Add(transcript.Item{Kind: transcript.Paused, Workflow: caller.workflow, RunID: caller.runID, Called: call.Workflow, Why: call.Why, Text: strings.TrimSpace(checkpoint)})
	}
	return nil
}

// finishedRun is a run that ended in this conversation, as it handed back.
func (h *Host) finishedRun(id string) (adapter.Finished, error) {
	var ended []string
	for _, item := range h.stack.log.Items() {
		if item.Kind != transcript.Ended || item.RunID == "" {
			continue
		}
		if item.RunID == id {
			return adapter.Finished{Workflow: item.Workflow, RunID: item.RunID, Outcome: adapter.Outcome(item.Outcome), Report: item.Text, Changed: item.Changed, Value: item.Value, Checks: item.Checks}, nil
		}
		ended = append(ended, item.RunID)
	}
	known := ""
	if len(ended) > 0 {
		known = fmt.Sprintf(knownRunsFmt, strings.Join(ended, ", "))
	}
	return adapter.Finished{}, fmt.Errorf(errUnknownRunFmt, id, known)
}

// push puts wt in front of the caller and starts call's work in it. When it
// cannot start, the caller carries on, told why.
func (h *Host) push(ctx context.Context, wt adapter.Type, call adapter.Call) error {
	h.stack.mu.Lock()
	h.stack.pending = nil
	h.stack.mu.Unlock()
	caller := h.stack.top()
	driver, err := h.newDriver(wt, &call)
	if err != nil {
		return h.callFailed(ctx, caller, call, err)
	}
	if !caller.isHome() {
		h.Notify(LevelInfo, fmt.Sprintf(notifyCalledFmt, h.titleOf(caller.workflow), wt.Title, call.Why))
	}
	h.sess.moveSeat(caller.workflow, wt.Name)
	// In the stack before it is in front, so the frontends see both at once.
	h.stack.mu.Lock()
	h.stack.frames = append(h.stack.frames, frame{workflow: wt.Name, call: &call})
	h.stack.mu.Unlock()
	h.front(ctx, wt, driver)
	return h.launch(ctx, wt, call)
}

func (f frame) isHome() bool { return f.workflow == TypeHome }

// front makes driver, of type wt, the one in front, and closes the one it
// replaces.
func (h *Host) front(ctx context.Context, wt adapter.Type, driver adapter.Driver) {
	old := h.useType(wt, driver)
	h.emitWorkflow()
	if err := h.restartRuntimes(ctx); err != nil {
		h.log.Warn("workflow: stop the agent before changing the workflow in front", "error", err)
	}
	if old != nil {
		if err := old.Close(); err != nil {
			h.log.Warn("workflow: close the driver that was in front", "error", err)
		}
	}
}

// launch starts call's work in wt, which is in front already, on top of its
// caller.
func (h *Host) launch(ctx context.Context, wt adapter.Type, call adapter.Call) error {
	brief := call.Brief
	if brief.Project == "" {
		brief.Project = conversation.ProjectFacts(ctx, h.opts.Cwd, h.opts.Env)
	}
	var before *changes.Snapshot
	if snap, err := changes.Take(ctx, h.opts.Cwd); err == nil {
		before = &snap
	}
	h.stack.mu.Lock()
	h.stack.finished = false
	h.stack.mu.Unlock()
	sessionBefore := h.SessionID()
	if err := h.driver.Start(ctx, brief); err != nil {
		h.stack.mu.Lock()
		h.stack.frames = h.stack.frames[:len(h.stack.frames)-1]
		h.stack.mu.Unlock()
		caller := h.stack.top()
		h.sess.moveSeat(wt.Name, caller.workflow)
		h.sess.forgetSeat(wt.Name)
		return h.callFailed(ctx, caller, call, err)
	}
	if h.SessionID() != sessionBefore {
		h.driver.OnSessionStart(ctx)
	}
	id := markerRunID(h.sess.snapshot().Entries)
	if id == "" {
		suffix, err := base.RandomHex(3)
		if err != nil {
			return err
		}
		id = wt.Name + "-" + suffix
	}
	h.stack.mu.Lock()
	i := len(h.stack.frames) - 1
	h.stack.frames[i].runID, h.stack.frames[i].before = id, before
	by := h.stack.byOf(i)
	h.stack.mu.Unlock()
	from := ""
	if call.Prior != nil {
		from = call.Prior.RunID
	}
	h.stack.log.Add(transcript.Item{Kind: transcript.Started, Workflow: wt.Name, Entry: brief.Entry, RunID: id, From: from, By: by, Why: call.Why, Context: brief.Context, Text: brief.Task, Args: brief.Args, Before: before})
	h.emitWorkflow()
	return nil
}

// callFailed tells caller, in front again, that its call could not start.
func (h *Host) callFailed(ctx context.Context, caller frame, call adapter.Call, err error) error {
	title := h.titleOf(call.Workflow)
	h.Notify(LevelWarning, fmt.Sprintf(notifyStartFailed, title, err))
	failed := adapter.Finished{Workflow: call.Workflow, Outcome: adapter.OutcomeBlocked, Report: err.Error()}
	h.stack.log.Add(transcript.Item{Kind: transcript.Ended, Workflow: call.Workflow, By: caller.runID, Outcome: string(failed.Outcome), Text: failed.Report})
	if caller.isHome() && h.homeInFront() {
		h.addNote(fmt.Sprintf(startFailedNote, title, err))
		return nil
	}
	return h.carryOn(ctx, caller, &call, &failed, false)
}

// workflowFinished is the run in front handing back. It may be called in
// the middle of a turn, so its caller carries on once the queue gets to it.
func (h *Host) workflowFinished(f adapter.Finished) {
	h.handBack(f, func(frame) bool { return true })
}

func (h *Host) handBack(f adapter.Finished, owns func(frame) bool) {
	h.stack.mu.Lock()
	depth := len(h.stack.frames)
	if h.stack.finished || depth < 2 || !owns(h.stack.frames[depth-1]) {
		h.stack.mu.Unlock()
		return
	}
	h.stack.finished = true
	call := h.stack.frames[depth-1].call
	h.stack.mu.Unlock()
	h.enqueue(conversation.Item{Do: func(ctx context.Context) error { return h.pop(ctx, depth, call, f) }})
}

// pop ends the run in front with f, and its caller carries on. depth is
// the stack's when the run handed back, and call is the call that started
// it: a pop for a run that is gone already, or is not the one that started
// call, does nothing.
func (h *Host) pop(ctx context.Context, depth int, call *adapter.Call, f adapter.Finished) error {
	h.stack.mu.Lock()
	if len(h.stack.frames) < 2 || len(h.stack.frames) != depth || h.stack.frames[depth-1].call != call {
		h.stack.mu.Unlock()
		return nil
	}
	i := len(h.stack.frames) - 1
	done, by := h.stack.frames[i], h.stack.byOf(i)
	h.stack.frames = h.stack.frames[:i]
	caller := h.stack.frames[i-1]
	h.stack.mu.Unlock()
	f = h.ended(ctx, done, by, f)
	h.sess.moveSeat(done.workflow, caller.workflow)
	h.sess.forgetSeat(done.workflow)
	if caller.isHome() {
		h.Notify(LevelInfo, fmt.Sprintf(notifyEndedHome, h.titleOf(done.workflow), f.Outcome))
	} else {
		h.Notify(LevelInfo, fmt.Sprintf(notifyEnded, h.titleOf(done.workflow), f.Outcome, h.titleOf(caller.workflow)))
	}
	return h.carryOn(ctx, caller, done.call, &f, false)
}

// ended records how done ended, with what it changed in the project.
func (h *Host) ended(ctx context.Context, done frame, by string, f adapter.Finished) adapter.Finished {
	f.Workflow = done.workflow
	f.RunID = done.runID
	if done.before != nil {
		if changed, err := changes.Since(ctx, h.opts.Cwd, *done.before); err == nil {
			f.Changed = changed
		}
	}
	h.stack.log.Add(transcript.Item{Kind: transcript.Ended, Workflow: f.Workflow, RunID: f.RunID, By: by, Outcome: string(f.Outcome), Changed: f.Changed, Text: strings.TrimSpace(f.Report), Value: f.Value, Checks: f.Checks})
	if f.RunID != "" {
		h.insights.RecordRunFinished(f.RunID, string(f.Outcome))
		h.leases.Event(ctx, lease.Event{Kind: lease.RunEnds, Run: f.RunID})
	}
	return f
}

// carryOn puts caller in front again, in a new driver and session that
// carry its work on from what was kept, with how its call ended.
func (h *Host) carryOn(ctx context.Context, caller frame, call *adapter.Call, result *adapter.Finished, interrupted bool) error {
	wt, err := h.typeOf(caller.workflow)
	if err != nil {
		return err
	}
	if h.driver.TypeName() != caller.workflow {
		driver, err := h.newDriver(wt, caller.call)
		if err != nil {
			return err
		}
		h.front(ctx, wt, driver)
	}
	h.stack.mu.Lock()
	h.stack.finished = false
	h.stack.mu.Unlock()
	if caller.isHome() {
		h.leases.Event(ctx, lease.Event{Kind: lease.Home})
	}
	before := h.SessionID()
	err = h.driver.Resume(ctx, h.returnFor(caller, call, result, interrupted))
	if h.SessionID() != before {
		h.driver.OnSessionStart(ctx)
	}
	if err == nil || caller.isHome() {
		return err
	}
	// A run that cannot carry on ends, and its own caller is told why.
	h.Notify(LevelWarning, fmt.Sprintf(notifyCarryFailed, wt.Title, err))
	h.workflowFinished(adapter.Finished{Outcome: adapter.OutcomeBlocked, Report: fmt.Sprintf(notifyCarryFailed, wt.Title, err)})
	return nil
}

// returnFor is what caller carries on from.
func (h *Host) returnFor(caller frame, call *adapter.Call, result *adapter.Finished, interrupted bool) adapter.Return {
	ret := adapter.Return{Workflow: caller.workflow, RunID: caller.runID, Call: call, Result: result, Interrupted: interrupted, Held: h.leases.HeldBy(caller.runID)}
	if caller.call != nil {
		ret.Brief = caller.call.Brief
	}
	if caller.runID != "" {
		ret.Conversation = h.stack.log.RenderRun(caller.runID)
		for _, item := range h.stack.log.Items() {
			if item.Kind == transcript.Paused && item.RunID == caller.runID {
				ret.Checkpoint = item.Text
			}
		}
	}
	return ret
}

// stopWorkflow ends the run in front for the user, and its caller carries
// on. A workflow that knows how to stop does; any other is left as it is.
func (h *Host) stopWorkflow(ctx context.Context) error {
	if h.homeInFront() {
		h.Notify(LevelInfo, notifyNothingToEnd)
		return nil
	}
	if err := h.driver.Stop(ctx); err != nil {
		h.log.Warn("workflow: stop the workflow", "error", err)
	}
	h.stack.mu.Lock()
	if h.stack.finished {
		// The workflow handed back as it stopped; its pop is queued.
		h.stack.mu.Unlock()
		return nil
	}
	h.stack.finished = true
	depth := len(h.stack.frames)
	call := h.stack.frames[depth-1].call
	h.stack.mu.Unlock()
	return h.pop(ctx, depth, call, adapter.Finished{Outcome: adapter.OutcomeStopped, Report: reportStopped})
}

// stopAll ends every workflow in the stack, the one in front first, and home
// has the conversation; none of the callers carries on in between.
func (h *Host) stopAll(ctx context.Context) error {
	if h.homeInFront() {
		h.Notify(LevelInfo, notifyNothingToEnd)
		return nil
	}
	if err := h.driver.Stop(ctx); err != nil {
		h.log.Warn("workflow: stop the workflow", "error", err)
	}
	h.stack.mu.Lock()
	frames := slices.Clone(h.stack.frames)
	h.stack.mu.Unlock()
	for i := len(frames) - 1; i > 0; i-- {
		h.ended(ctx, frames[i], frames[i-1].runID, adapter.Finished{Outcome: adapter.OutcomeStopped, Report: reportStopped})
		h.sess.forgetSeat(frames[i].workflow)
	}
	h.stack.mu.Lock()
	h.stack.frames = h.stack.frames[:1]
	h.stack.mu.Unlock()
	h.Notify(LevelInfo, notifyStoppedAll)
	return h.carryOn(ctx, h.stack.top(), nil, nil, false)
}

// requestStop answers /stop and /stop all: the turn under way stops at once,
// and the workflows end when the queue gets to it.
func (h *Host) requestStop(ctx context.Context, args string) {
	if err := h.Abort(ctx); err != nil {
		h.emitError(h.SessionID(), err.Error())
	}
	stop := h.stopWorkflow
	if strings.EqualFold(strings.TrimSpace(args), StopAll) {
		stop = h.stopAll
	}
	h.enqueue(conversation.Item{Do: stop})
}

// workflowCommand is /coding, /ops and the like: the user starting a
// workflow themselves, with the task after the command.
func (h *Host) workflowCommand(text string) (adapter.Type, string, bool) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/") {
		return adapter.Type{}, "", false
	}
	name, args, _ := strings.Cut(strings.TrimPrefix(trimmed, "/"), " ")
	for _, t := range h.Workflows() {
		if t.Name == name {
			return t, strings.TrimSpace(args), true
		}
	}
	return adapter.Type{}, "", false
}

// requestWorkflow is the user calling wt with task, on top of whatever is in
// front.
func (h *Host) requestWorkflow(wt adapter.Type, task string) {
	if task == "" {
		h.Notify(LevelWarning, fmt.Sprintf(notifyUsageFmt, wt.Name, wt.Name))
		return
	}
	h.enqueue(conversation.Item{Do: func(ctx context.Context) error {
		if _, err := h.checkCall(wt.Name); err != nil {
			h.Notify(LevelWarning, err.Error())
			return nil
		}
		if h.homeInFront() {
			h.stack.log.Add(transcript.Item{Kind: transcript.Asked, Text: "/" + wt.Name + " " + task})
		}
		call := adapter.Call{Workflow: wt.Name, Why: whyUser, Brief: adapter.Brief{Task: task}}
		if err := h.pause(ctx, call); err != nil {
			h.Notify(LevelWarning, fmt.Sprintf(notifyStartFailed, wt.Title, err))
			return nil
		}
		return h.push(ctx, wt, call)
	}})
}

// recordTranscript keeps an item with the run's events, which restore it.
func (h *Host) recordTranscript(item transcript.Item) {
	h.emit(EventTranscript, h.SessionID(), item)
}

// conversationFor is the conversation a new session starts from: home's has
// the transcript, a workflow's its brief.
func (h *Host) conversationFor() string {
	if !h.homeInFront() {
		return ""
	}
	return h.stack.log.Render()
}

// restoreStack rebuilds the stack from the transcript: home, then each run
// that started and did not end, called by the one before.
func restoreStack(items []transcript.Item) []frame {
	frames := []frame{{workflow: TypeHome}}
	var log transcript.Log
	log.Seed(items)
	for _, item := range log.Stack() {
		call := adapter.Call{Workflow: item.Workflow, Why: item.Why, Brief: adapter.Brief{Task: item.Text, Entry: item.Entry, Context: item.Context, From: item.From, Args: item.Args}}
		frames = append(frames, frame{workflow: item.Workflow, runID: item.RunID, call: &call, before: item.Before})
	}
	return frames
}

// lostCall is the call the run in front made that never started, when the
// daemon stopped in between.
func lostCall(items []transcript.Item, run string) *adapter.Call {
	if run == "" {
		return nil
	}
	var lost *adapter.Call
	for _, item := range items {
		switch {
		case item.Kind == transcript.Paused && item.RunID == run:
			lost = &adapter.Call{Workflow: item.Called, Why: item.Why}
		case item.By == run && (item.Kind == transcript.Started || item.Kind == transcript.Ended):
			lost = nil
		}
	}
	return lost
}

func entriesOf(resume *HostResume) []spec.Entry {
	if resume == nil {
		return nil
	}
	return resume.Entries
}

const foreignCommandFmt = "/%s is not a command of the %s workflow; /%s ends it and gives the conversation back"

// WorkflowInfo is the workflow type a session runs, as EventWorkflowUpdate
// reports it.
type WorkflowInfo struct {
	Name  string `json:"name"`
	Title string `json:"title"`
	// Stack is home and the workflows called on top of it, the one in
	// front last.
	Stack []StackFrame `json:"stack,omitempty"`
}

func (h *Host) emitWorkflow() {
	name := h.driver.TypeName()
	h.emit(EventWorkflowUpdate, h.SessionID(), WorkflowInfo{Name: name, Title: h.titleOf(name), Stack: h.stackFrames()})
}

func (h *Host) typeHasCommand(name string) bool {
	return slices.ContainsFunc(h.describe().Commands, func(c adapter.CommandSpec) bool { return c.Name == name })
}

// startTask begins the session's first message. Nothing is lost by moving
// now, so when another workflow type clearly fits better the session switches
// without asking and says why. A type with a run command starts a run; one
// without answers the message directly.
func (h *Host) startTask(ctx context.Context, text string, images []llm.Image) error {
	h.setRequest(text)
	h.emitUserImages(images)
	// The first session started before anyone could be asked; it has said
	// nothing yet, so starting again costs nothing.
	if h.guide.SettleTrust(ctx) {
		if _, err := h.NewSession(ctx, spec.NewSessionSpec{}); err != nil {
			return err
		}
	}
	skill := false
	if prompt, ok := h.guide.SkillPrompt(text); ok {
		text, skill = prompt, true
	}
	// Settled before the run store gets the text, while the source can still
	// be named.
	text = h.toModel.ToModel(ctx, modelio.Input{Source: "your message", Text: text})
	// A caller that chose a workflow starts it with the message as its task;
	// home gets the conversation back when it ends.
	// A workflow starts from text alone: a message with images is home's,
	// which sees them and starts the workflow itself.
	if !h.homeInFront() {
		wt, err := h.LookupType(h.driver.TypeName())
		if err != nil {
			return err
		}
		if !skill && len(images) == 0 {
			h.stack.log.Add(transcript.Item{Kind: transcript.Asked, Text: text})
			brief := adapter.Brief{Task: text, Entry: h.opts.Entry}
			if brief.Entry != "" {
				brief.Context = text
			}
			return h.launch(ctx, wt, adapter.Call{Workflow: wt.Name, Why: whyUser, Brief: brief})
		}
		h.stack.mu.Lock()
		h.stack.frames = h.stack.frames[:1]
		h.stack.mu.Unlock()
		if err := h.carryOn(ctx, h.stack.top(), nil, nil, false); err != nil {
			return err
		}
	}
	h.recordInput(text)
	h.queue.RecordSent(text)
	return h.turnWith(ctx, text, images)
}

func (h *Host) titleOf(name string) string {
	if t, err := h.LookupType(name); err == nil && t.Title != "" {
		return t.Title
	}
	return name
}

// newDriver builds a session driver of type wt over this host. Its Finish hands back only while the run that call started is in front.
func (h *Host) newDriver(wt adapter.Type, call *adapter.Call) (adapter.Driver, error) {
	deps := h.deps()
	deps.Finish = func(f adapter.Finished) {
		h.handBack(f, func(top frame) bool { return top.call == call })
	}
	return wt.New(deps)
}

// deps are what a session of any type needs of this host.
func (h *Host) deps() adapter.Deps {
	return adapter.Deps{
		Host:           h,
		Runner:         h.opts.Runner,
		Doer:           h.opts.Doer,
		AgentDir:       h.opts.AgentDir,
		Models:         h.models,
		Secrets:        h.opts.Secrets,
		Guide:          h.guide.Guide,
		Hindsight:      h.hindsightEngine,
		Setting:        h.opts.Setting,
		Env:            h.opts.Env,
		Registry:       h.opts.Registry,
		Memory:         h.memoryStore(),
		Vault:          h.vault,
		ToModel:        h.toModel,
		AgentLoop:      h.runAgentLoop,
		Metrics:        h.recorder(),
		TracerProvider: h.tracerProvider,
		Watch:          h.changes.Watch,
		Previews:       h.opts.Previews,
		GitHub:         h.opts.GitHub,
		Call:           h.callWorkflow,
		Finish:         h.workflowFinished,
		Events: func(kind string, data any) {
			h.recordWorkflowEvent(data)
			h.emit(agent.EventType(kind), h.SessionID(), data)
		},
		OnAccount: func(provider, from, to, reason string) {
			h.emit(EventAccountUpdate, h.SessionID(), AccountUpdate{Provider: provider, Account: to, From: from, Reason: reason})
		},
		Leases: &h.leases,
	}
}

// useType makes driver, of type wt, the one the session runs: its routing
// prompt starts new agent sessions and its tools are the ones offered. It
// returns the driver it replaced, nil the first time.
func (h *Host) useType(wt adapter.Type, driver adapter.Driver) adapter.Driver {
	system := wt.Prompt
	if h.opts.SystemPrompt != "" {
		// The operator's own system prompt replaces the type's.
		system = prompt.Content(h.opts.SystemPrompt)
	}
	sets := wt.ToolSets
	if sets == nil {
		sets = adapter.DescribedToolSets
	}
	description := wt.Describe(h.models())
	known, active := sets(description)
	h.tools.setSets(known, active)
	var parallel, readOnly []string
	for _, tool := range description.Tools {
		if tool.ExecutionMode == adapter.ExecutionParallel {
			parallel = append(parallel, tool.Name)
		}
		if tool.OnlyReads() {
			readOnly = append(readOnly, tool.Name)
		}
	}
	return h.driver.Swap(wt, system, driver, parallel, readOnly)
}

func buildTypes(extra ...adapter.Type) []adapter.Type {
	workflows := append([]adapter.Type{coding.Type(), ops.Type()}, extra...)
	calls := func(t adapter.Type) []adapter.Lending { return []adapter.Lending{call.Lending(workflows, t.Name)} }
	return routing.Crossed(append([]adapter.Type{home.Type(workflows)}, workflows...), calls, slices.Concat([]adapter.Lending{rfc.Lending(), history.Lending(), preview.Lending(), github.Lending()}, leasetools.Lendings())...)
}

func discoverBuiltins() []adapter.Type {
	return catalog.Types("", func(declared, drivers []adapter.Type) []adapter.Type {
		return buildTypes(extraTypes(declared, drivers)...)
	}).Types
}

func extraTypes(discovered, drivers []adapter.Type) []adapter.Type {
	seen := map[string]bool{
		TypeHome:   true,
		TypeCoding: true,
		ops.Name:   true,
	}
	var extra []adapter.Type
	for _, typ := range slices.Concat(discovered, drivers) {
		if seen[typ.Name] {
			continue
		}
		seen[typ.Name] = true
		extra = append(extra, typ)
	}
	return extra
}

func NormalizeType(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return DefaultType
	}
	return name
}

func typesFor(cwd string) ([]adapter.Type, []error) {
	if cwd == "" {
		return builtinTypes, nil
	}
	res := catalog.Types(cwd, func(declared, drivers []adapter.Type) []adapter.Type {
		return buildTypes(extraTypes(declared, drivers)...)
	})
	if !res.Project {
		return builtinTypes, res.Errors
	}
	return res.Types, res.Errors
}

func lookupType(types []adapter.Type, name string) (adapter.Type, error) {
	normalized := NormalizeType(name)
	for _, t := range types {
		if t.Name == normalized {
			return t, nil
		}
	}
	return adapter.Type{}, fmt.Errorf("%w: %q", ErrUnknownType, name)
}

func LookupType(name string) (adapter.Type, error) {
	return lookupType(builtinTypes, name)
}

func Types() []adapter.Type {
	return slices.Clone(builtinTypes)
}

// Workflows are the types home hands work to: every type but home.
func Workflows() []adapter.Type {
	return workflowsOf(Types())
}

func LookupTypeIn(cwd, name string) (adapter.Type, error) {
	types, _ := typesFor(cwd)
	return lookupType(types, name)
}

func WorkflowsIn(cwd string) []adapter.Type {
	types, _ := typesFor(cwd)
	return workflowsOf(slices.Clone(types))
}

func workflowsOf(types []adapter.Type) []adapter.Type {
	return slices.DeleteFunc(types, func(t adapter.Type) bool { return t.Name == TypeHome })
}

func (h *Host) LookupType(name string) (adapter.Type, error) {
	return LookupTypeIn(h.opts.Cwd, name)
}

func (h *Host) Types() []adapter.Type {
	types, _ := typesFor(h.opts.Cwd)
	return slices.Clone(types)
}

func (h *Host) Workflows() []adapter.Type {
	return workflowsOf(h.Types())
}

func stageOf(entries []spec.Entry) (int, bool) {
	marker, ok := workflow.StageMarker(entrySet(entries))
	if !ok {
		return 0, false
	}
	return marker.Stage, true
}

func stageLabel(stage int, live bool) string {
	if !live {
		return ""
	}
	switch stage {
	case workflow.StageResearch:
		return "research"
	case workflow.StageDesign:
		return "design"
	case workflow.StagePlan:
		return "plan"
	case workflow.StageExecute:
		return "execute"
	}
	return ""
}

type entrySet []spec.Entry

func (e entrySet) CustomEntries(customType string) []json.RawMessage {
	var out []json.RawMessage
	for _, entry := range e {
		if entry.Type == customType {
			out = append(out, slices.Clone(entry.Data))
		}
	}
	return out
}

func init() {
	prompt.Tools(WaitToolName, TodoToolName)
	prompt.Tools(WorkspaceToolNames...)
	prompt.Tools(PassthroughToolNames...)
}

type leaseHost struct{ *Host }

func (l leaseHost) Scope() leases.Scope {
	l.stack.mu.Lock()
	defer l.stack.mu.Unlock()
	i := len(l.stack.frames) - 1
	starter := l.stack.frames[i]
	scope := leases.Scope{Workflow: starter.workflow, Run: starter.runID, Caller: l.stack.byOf(i), Called: i > 1}
	for _, f := range l.stack.frames {
		scope.Active = append(scope.Active, f.runID)
	}
	return scope
}

func (l leaseHost) Items() []transcript.Item { return l.stack.log.Items() }

func (l leaseHost) Record(item transcript.Item) { l.stack.log.Add(item) }

func (l leaseHost) Note(text string) { l.addNote(text) }

func (l leaseHost) Spawn(fn func()) bool { return l.spawn(fn) }

func (l leaseHost) Context() context.Context { return l.driverCtx }

func (l leaseHost) StatusChanged() { l.statusChanged() }

func (h *Host) EndLeases(ctx context.Context) { h.leases.EndAll(ctx) }
