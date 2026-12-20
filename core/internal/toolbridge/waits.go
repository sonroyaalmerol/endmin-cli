package toolbridge

import (
	"encoding/json"
	"maps"
	"regexp"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
)

// WaitFold makes a tool call that outlives its time limit one call to
// whoever watches. An agent gets "still running" for it and calls worker_wait
// until it ends, which is between the harness and the model: the call that
// started the job stays running instead, and gets its progress and result.
type WaitFold struct {
	isWait func(acp.ToolCallUpdate) bool
	issued func(job string) bool // says whether the harness gave out a job ID

	mu     sync.Mutex
	owners map[string]string // the call that started each job, by job
	waits  map[string]string // the call each worker_wait stands for, by its ID; empty while unknown
}

func NewWaitFold(issued func(string) bool, isWait func(acp.ToolCallUpdate) bool) *WaitFold {
	return &WaitFold{isWait: isWait, issued: issued, owners: map[string]string{}, waits: map[string]string{}}
}

// jobNotice finds the job in jobPendingFmt and jobSteeredFmt.
var jobNotice = regexp.MustCompile(`running in the background as job ([^\s:"\\]+)`)

// fold is the event to show in place of event; false for none.
func (f *WaitFold) Fold(event agent.Event) (agent.Event, bool) {
	call, ok := event.Data.(acp.ToolCallUpdate)
	if !ok || event.Type != agent.EventToolCall && event.Type != agent.EventToolCallUpdate {
		return event, true
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	owner, wait := f.waits[call.ToolCallID]
	wait = wait || f.isWait(call)
	if wait {
		if owner == "" {
			owner = f.ownerIn(call.RawInput)
			f.waits[call.ToolCallID] = owner
		}
		if owner == "" {
			return event, false
		}
		event.Type = agent.EventToolCallUpdate
		call = acp.ToolCallUpdate{ToolCallID: owner, Status: call.Status, Content: call.Content, RawOutput: call.RawOutput}
	}
	switch call.Status {
	case acp.ToolStatusCompleted, acp.ToolStatusFailed:
		if job := f.jobIn(call); job != "" {
			f.owners[job] = call.ToolCallID
			call.Status, call.Content, call.RawOutput = acp.ToolStatusInProgress, nil, nil
		} else {
			f.ended(call.ToolCallID)
		}
	default:
		if wait {
			call.Status = acp.ToolStatusInProgress
		}
	}
	event.Data = call
	return event, true
}

// ownerIn is the call that started the job a wait names. Agents wrap a
// tool's arguments in their own, so the job is looked for in the text.
func (f *WaitFold) ownerIn(input json.RawMessage) string {
	for job, owner := range f.owners {
		if strings.Contains(string(input), job) {
			return owner
		}
	}
	if len(f.owners) == 1 {
		for _, owner := range f.owners {
			return owner
		}
	}
	return ""
}

func JobID(text string) string {
	if match := jobNotice.FindStringSubmatch(text); match != nil {
		return match[1]
	}
	return ""
}
func (f *WaitFold) jobIn(call acp.ToolCallUpdate) string {
	find := func(text string) string {
		if id := JobID(text); id != "" && f.issued(id) {
			return id
		}
		return ""
	}
	for _, content := range call.Content {
		if content.Content != nil {
			if job := find(content.Content.Text); job != "" {
				return job
			}
		}
	}
	return find(string(call.RawOutput))
}

// Finish ends the call that started job with the result that came after its
// turn; false when no call waits for it.
func (f *WaitFold) Finish(job, sessionID string, failed bool, text string) (agent.Event, bool) {
	f.mu.Lock()
	owner, ok := f.owners[job]
	if ok {
		f.ended(owner)
	}
	f.mu.Unlock()
	if !ok {
		return agent.Event{}, false
	}
	status := acp.ToolStatusCompleted
	if failed {
		status = acp.ToolStatusFailed
	}
	block := acp.TextBlock(text)
	return agent.Event{
		Type:      agent.EventToolCallUpdate,
		SessionID: sessionID,
		Data:      acp.ToolCallUpdate{ToolCallID: owner, Status: status, Content: []acp.ToolCallContent{{Type: "content", Content: &block}}},
	}, true
}

func (f *WaitFold) ended(owner string) {
	maps.DeleteFunc(f.owners, func(_, id string) bool { return id == owner })
}
