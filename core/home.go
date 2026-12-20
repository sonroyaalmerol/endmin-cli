package core

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/conversation"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/transcript"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/home"
)

// Every conversation is home's. Home hands work to one workflow at a time,
// which is in front, taking the user's messages, until it finishes; then the
// conversation is home's again, in a new home session that starts from the
// transcript.

// EventTranscript carries an item of the conversation's transcript, so the
// run keeps it with its other events.
const EventTranscript agent.EventType = "transcript"

// CmdStop ends the workflow in front and hands the conversation back to
// home.
const CmdStop = "stop"

const (
	errWorkflowRunning = "the %s workflow is still running; let it finish, or end it with /" + CmdStop + ", before starting another"
	errStartHome       = "home is where the conversation is, not a workflow to start"
	errUnknownRunFmt   = "no run %s ended in this conversation%s"
	knownRunsFmt       = "; runs that did: %s"
	notifyStartFailed  = "The %s workflow could not start: %s"
	notifyNothingToEnd = "No workflow is running; the conversation is already Endmin's."
	notifyEnded        = "The %s workflow ended (%s); the conversation is Endmin's again."
	notifyUsageFmt     = "/%s needs the task, such as /%s fix the flaky retry test."
	startFailedNote    = "<harness-note>\nThe %s workflow you started could not start: %s. Tell the user, and do the work another way or ask them.\n</harness-note>\n\n"
	stagedNote         = "<harness-note>\nA fixed rule finds that this message looks like work for a workflow. Start one with workflow_start, or say in one line why it needs none.\n</harness-note>\n\n"
	fromNoteFmt        = "<harness-note>\nA fixed rule finds that this message refers to run %s of the %s workflow, which ended %s. If the work builds on it, pass from %s to workflow_start, so the workflow gets its report as written.\n</harness-note>\n\n"
)

// homeState is what the host keeps of home and the workflow in front.
type homeState struct {
	mu sync.Mutex
	// driver is home's driver, kept while a workflow is in front.
	driver adapter.Driver
	// runID is the run of the workflow in front; finished says it handed
	// back already.
	runID    string
	finished bool
	// log is the conversation, kept by the daemon.
	log transcript.Log
}

func (h *Host) homeType() adapter.Type {
	if t, err := LookupType(TypeHome); err == nil {
		return t
	}
	return home.Type(Workflows())
}

// inFront says whether home has the conversation now.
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
		h.home.log.Add(transcript.Item{Kind: transcript.Steered, Workflow: h.driver.TypeName(), RunID: h.workflowRun(), Text: text})
		return
	}
	h.home.log.Add(transcript.Item{Kind: transcript.Asked, Text: text})
	last, ended := h.home.log.LastRun()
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
		h.home.log.Say("", text)
	} else if run := h.workflowRun(); run != "" {
		h.home.log.Say(run, text)
	}
}

func (h *Host) workflowRun() string {
	h.home.mu.Lock()
	defer h.home.mu.Unlock()
	return h.home.runID
}

// beginWorkflow is home's model handing work to a workflow: it is checked
// now and started once the turn settles.
func (h *Host) beginWorkflow(name string, brief adapter.Brief) error {
	if !h.homeInFront() {
		return fmt.Errorf(errWorkflowRunning, titleOf(h.driver.TypeName()))
	}
	wt, err := LookupType(name)
	if err != nil {
		return err
	}
	if wt.Name == TypeHome {
		return errors.New(errStartHome)
	}
	if brief.From != "" {
		prior, err := h.finishedRun(brief.From)
		if err != nil {
			return err
		}
		brief.Prior = &prior
	}
	h.enqueue(conversation.Item{Do: func(ctx context.Context) error {
		return h.startWorkflow(ctx, wt, brief)
	}})
	return nil
}

// finishedRun is a run that ended in this conversation, as it handed back.
func (h *Host) finishedRun(id string) (adapter.Finished, error) {
	var ended []string
	for _, item := range h.home.log.Items() {
		if item.Kind != transcript.Ended {
			continue
		}
		if item.RunID == id {
			return adapter.Finished{Workflow: item.Workflow, RunID: item.RunID, Outcome: adapter.Outcome(item.Outcome), Report: item.Text}, nil
		}
		ended = append(ended, item.RunID)
	}
	known := ""
	if len(ended) > 0 {
		known = fmt.Sprintf(knownRunsFmt, strings.Join(ended, ", "))
	}
	return adapter.Finished{}, fmt.Errorf(errUnknownRunFmt, id, known)
}

// startWorkflow puts wt in front and starts brief's work in it. When it
// cannot start, home keeps the conversation and its model is told why.
func (h *Host) startWorkflow(ctx context.Context, wt adapter.Type, brief adapter.Brief) error {
	if !h.homeInFront() {
		return fmt.Errorf(errWorkflowRunning, titleOf(h.driver.TypeName()))
	}
	brief.Project = conversation.ProjectFacts(ctx, h.opts.Cwd, h.opts.Env)
	driver, err := h.newDriver(wt)
	if err != nil {
		h.startFailed(wt, err)
		return nil
	}
	h.sess.moveSeat(TypeHome, wt.Name)
	h.useType(wt, driver)
	h.emitWorkflow()
	if err := h.restartRuntimes(ctx); err != nil {
		h.log.Warn("workflow: stop the agent before starting a workflow", "error", err)
	}
	return h.launch(ctx, wt, brief)
}

// launch starts brief's work in wt, which is in front already.
func (h *Host) launch(ctx context.Context, wt adapter.Type, brief adapter.Brief) error {
	if brief.Project == "" {
		brief.Project = conversation.ProjectFacts(ctx, h.opts.Cwd, h.opts.Env)
	}
	h.home.mu.Lock()
	h.home.runID, h.home.finished = "", false
	h.home.mu.Unlock()
	before := h.SessionID()
	if err := h.driver.Start(ctx, brief); err != nil {
		h.startFailed(wt, err)
		return h.backHome(ctx)
	}
	if h.SessionID() != before {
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
	h.home.mu.Lock()
	h.home.runID = id
	h.home.mu.Unlock()
	from := ""
	if brief.Prior != nil {
		from = brief.Prior.RunID
	}
	h.home.log.Add(transcript.Item{Kind: transcript.Started, Workflow: wt.Name, Entry: brief.Entry, RunID: id, From: from, Text: brief.Task})
	return nil
}

func (h *Host) startFailed(wt adapter.Type, err error) {
	h.Notify(LevelWarning, fmt.Sprintf(notifyStartFailed, wt.Title, err))
	h.addNote(fmt.Sprintf(startFailedNote, wt.Title, err))
}

// workflowFinished is the workflow in front handing back. It may be called
// in the middle of a turn, so home takes over once the queue gets to it.
func (h *Host) workflowFinished(f adapter.Finished) {
	h.home.mu.Lock()
	if h.home.finished {
		h.home.mu.Unlock()
		return
	}
	h.home.finished = true
	if f.RunID == "" {
		f.RunID = h.home.runID
	}
	h.home.mu.Unlock()
	if f.Workflow == "" {
		f.Workflow = h.driver.TypeName()
	}
	h.home.log.Add(transcript.Item{Kind: transcript.Ended, Workflow: f.Workflow, RunID: f.RunID, Outcome: string(f.Outcome), Text: strings.TrimSpace(f.Report)})
	h.Notify(LevelInfo, fmt.Sprintf(notifyEnded, titleOf(f.Workflow), f.Outcome))
	h.enqueue(conversation.Item{Do: h.backHome})
}

// backHome gives the conversation back to home, in a new session that
// starts from the transcript.
func (h *Host) backHome(ctx context.Context) error {
	if h.homeInFront() {
		return nil
	}
	// A workflow run starts from its own pool each time; only home's seat
	// is kept.
	h.sess.moveSeat(h.driver.TypeName(), TypeHome)
	h.sess.forgetSeat(h.driver.TypeName())
	old := h.useType(h.homeType(), h.home.driver)
	h.emitWorkflow()
	if err := h.restartRuntimes(ctx); err != nil {
		h.log.Warn("workflow: stop the agent before going back home", "error", err)
	}
	h.home.mu.Lock()
	h.home.runID = ""
	h.home.mu.Unlock()
	_, err := h.NewSession(ctx, spec.NewSessionSpec{})
	if err == nil {
		h.driver.OnSessionStart(ctx)
	}
	return errors.Join(err, old.Close())
}

// stopWorkflow ends the workflow in front for the user. A workflow that
// knows how to stop does; any other is left as it is and hands back.
func (h *Host) stopWorkflow(ctx context.Context) error {
	if h.homeInFront() {
		h.Notify(LevelInfo, notifyNothingToEnd)
		return nil
	}
	if err := h.driver.Stop(ctx); err != nil {
		h.log.Warn("workflow: stop the workflow", "error", err)
	}
	h.workflowFinished(adapter.Finished{Outcome: adapter.OutcomeStopped})
	return nil
}

// requestStop answers /stop: the turn under way stops at once, and the
// workflow ends when the queue gets to it.
func (h *Host) requestStop(ctx context.Context) {
	if err := h.Abort(ctx); err != nil {
		h.emitError(h.SessionID(), err.Error())
	}
	h.enqueue(conversation.Item{Do: h.stopWorkflow})
}

// workflowCommand is /coding, /ops and the like: the user starting a
// workflow themselves, with the task after the command.
func workflowCommand(text string) (adapter.Type, string, bool) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/") {
		return adapter.Type{}, "", false
	}
	name, args, _ := strings.Cut(strings.TrimPrefix(trimmed, "/"), " ")
	for _, t := range Workflows() {
		if t.Name == name {
			return t, strings.TrimSpace(args), true
		}
	}
	return adapter.Type{}, "", false
}

// requestWorkflow starts wt for the user with task.
func (h *Host) requestWorkflow(wt adapter.Type, task string) {
	if task == "" {
		h.Notify(LevelWarning, fmt.Sprintf(notifyUsageFmt, wt.Name, wt.Name))
		return
	}
	h.enqueue(conversation.Item{Do: func(ctx context.Context) error {
		if !h.homeInFront() {
			h.Notify(LevelWarning, fmt.Sprintf(errWorkflowRunning, titleOf(h.driver.TypeName())))
			return nil
		}
		h.home.log.Add(transcript.Item{Kind: transcript.Asked, Text: "/" + wt.Name + " " + task})
		return h.startWorkflow(ctx, wt, adapter.Brief{Task: task})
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
	return h.home.log.Render()
}

func entriesOf(resume *HostResume) []spec.Entry {
	if resume == nil {
		return nil
	}
	return resume.Entries
}
