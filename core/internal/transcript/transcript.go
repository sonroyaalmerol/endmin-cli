// Package transcript is the conversation as the daemon keeps it: what the
// user said, what home and each workflow answered, which workflows ran, which
// called which, and how each ended. A session on any provider, after a call,
// a failover or a restart, starts from it rather than from what one agent
// session happened to hold, and the workflows still open are read from it.
package transcript

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/changes"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/lease"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
)

// Kind is what an item records.
type Kind string

const (
	// Asked is the user writing to home.
	Asked Kind = "asked"
	// Answered is a reply, whole: home's, or that of the run it names.
	Answered Kind = "answered"
	// Steered is the user writing to a workflow while it ran.
	Steered Kind = "steered"
	// Started is a workflow starting, called by home or by the run in By.
	Started Kind = "started"
	// Ended is a workflow ending, with its report. One with no Started
	// before it is a call that could not start.
	Ended Kind = "ended"
	// Paused is a run pausing for a workflow it called, with what only its
	// workflow knows of the work so far.
	Paused Kind = "paused"
	// LeaseStarted and LeaseEnded bound a lease the harness kept.
	LeaseStarted Kind = "lease_started"
	LeaseEnded   Kind = "lease_ended"
)

// LeaseLeft is the outcome of a LeaseEnded item whose stop failed.
const LeaseLeft = "left"

// Item is one thing that happened in the conversation.
type Item struct {
	Kind     Kind   `json:"kind"`
	Text     string `json:"text,omitempty"`
	Workflow string `json:"workflow,omitempty"`
	Entry    string `json:"entry,omitempty"`
	RunID    string `json:"runId,omitempty"`
	Stage    string `json:"stage,omitempty"`
	Attempt  int    `json:"attempt,omitempty"`
	From     string `json:"from,omitempty"`
	// By is the run that called this one; empty is home.
	By      string `json:"by,omitempty"`
	Why     string `json:"why,omitempty"`
	Context string `json:"context,omitempty"`
	// Called is the workflow a Paused run called.
	Called string `json:"called,omitempty"`
	// Changed are the project's files an Ended run changed.
	Changed []string          `json:"changed,omitempty"`
	Args    json.RawMessage   `json:"args,omitempty"`
	Value   json.RawMessage   `json:"value,omitempty"`
	Checks  []adapter.Check   `json:"checks,omitempty"`
	Before  *changes.Snapshot `json:"before,omitempty"`
	// Lease is what a LeaseStarted or LeaseEnded item is about.
	Lease   *lease.Lease `json:"lease,omitempty"`
	Outcome string       `json:"outcome,omitempty"`
	Time    time.Time    `json:"time"`
}

// Log is the transcript of one conversation. Record is called with every
// finished item, so the host can keep it with the run's events.
type Log struct {
	mu    sync.Mutex
	items []Item
	reply []byte
	// replyRun is the run whose reply is open; empty is home.
	replyRun string
	Record   func(Item)
}

// Seed starts the log from items kept earlier, without recording them again.
func (l *Log) Seed(items []Item) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.items = append(l.items[:0], items...)
}

// Add appends a finished item, first closing home's reply if one is open.
func (l *Log) Add(item Item) {
	if item.Time.IsZero() {
		item.Time = time.Now()
	}
	l.mu.Lock()
	done := l.closeReply()
	l.items = append(l.items, item)
	record := l.Record
	l.mu.Unlock()
	if record == nil {
		return
	}
	if done != nil {
		record(*done)
	}
	record(item)
}

// Say adds a piece of the reply of run; empty is home.
func (l *Log) Say(run, text string) {
	l.mu.Lock()
	var done *Item
	if run != l.replyRun {
		done = l.closeReply()
		l.replyRun = run
	}
	l.reply = append(l.reply, text...)
	record := l.Record
	l.mu.Unlock()
	if done != nil && record != nil {
		record(*done)
	}
}

// EndReply closes the reply of the turn that ended.
func (l *Log) EndReply() {
	l.mu.Lock()
	done := l.closeReply()
	record := l.Record
	l.mu.Unlock()
	if done != nil && record != nil {
		record(*done)
	}
}

func (l *Log) closeReply() *Item {
	text := strings.TrimSpace(string(l.reply))
	l.reply = l.reply[:0]
	if text == "" {
		return nil
	}
	item := Item{Kind: Answered, RunID: l.replyRun, Text: text, Time: time.Now()}
	l.items = append(l.items, item)
	return &item
}

// Items is the log so far, the open reply left out.
func (l *Log) Items() []Item {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]Item(nil), l.items...)
}

// LastRun is the most recent run home called that ended, and how.
func (l *Log) LastRun() (Item, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, item := range slices.Backward(l.items) {
		if item.By != "" {
			continue
		}
		switch item.Kind {
		case Ended:
			return item, true
		case Started:
			return Item{}, false
		}
	}
	return Item{}, false
}

const (
	// Budget is how much of the transcript a new home session reads inline.
	// The newest items come whole; what is older is saved whole and shown cut
	// with the path to the rest.
	Budget = 96 << 10
	// olderShare is the part of the budget the older items get when they do
	// not all fit.
	olderShare = 4

	renderFmt = "<conversation>\nWhat was said and done in this conversation before this session, oldest first. It is the conversation you continue: answer the next message in its light, and pass a finished run as from when work builds on it.\n%s</conversation>"
)

// Stack is the runs still open, as they started, the one called first
// first. A run ending closes the runs it called that were left open.
func (l *Log) Stack() []Item {
	var open []Item
	for _, item := range l.Items() {
		switch item.Kind {
		case Started:
			open = append(open, item)
		case Ended:
			if i := slices.IndexFunc(open, func(o Item) bool { return o.RunID == item.RunID }); i >= 0 {
				open = open[:i]
			}
		}
	}
	return open
}

// Render is the transcript as a new home session reads it; empty when nothing
// happened yet. The replies and pauses of workflows are theirs, not home's.
func (l *Log) Render() string {
	var parts []string
	for _, item := range l.Items() {
		if item.RunID != "" && (item.Kind == Answered || item.Kind == Paused) {
			continue
		}
		parts = append(parts, render(item))
	}
	if len(parts) == 0 {
		return ""
	}
	return fmt.Sprintf(renderFmt, fit(parts))
}

const renderRunFmt = "<run-so-far>\nWhat happened in this run before this session, oldest first: its brief, what the user told it, what you said, the workflows you called and how they ended. Carry the work on from where it stopped.\n%s</run-so-far>"

// RenderRun is the part of the transcript that is run's own, as a session
// that carries the run on reads it; empty when there is none.
func (l *Log) RenderRun(run string) string {
	if run == "" {
		return ""
	}
	var parts []string
	for _, item := range l.Items() {
		mine := item.RunID == run && item.Kind != Ended || item.By == run && (item.Kind == Started || item.Kind == Ended)
		if mine {
			parts = append(parts, renderFor(item, run))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return fmt.Sprintf(renderRunFmt, fit(parts))
}

// fit keeps the newest parts whole within the budget, and the older ones cut
// with the path to the whole.
func fit(parts []string) string {
	newest := len(parts)
	size := 0
	for newest > 0 && size+len(parts[newest-1]) <= Budget-Budget/olderShare {
		newest--
		size += len(parts[newest])
	}
	text := strings.Join(parts[newest:], "")
	if newest > 0 {
		text = spill.Clip(strings.Join(parts[:newest], ""), Budget/olderShare) + text
	}
	return text
}

func render(item Item) string {
	return renderFor(item, "")
}

// renderFor is item as the run self reads it; empty self is home.
func renderFor(item Item, self string) string {
	if (item.Kind == LeaseStarted || item.Kind == LeaseEnded) && item.Lease == nil {
		return ""
	}
	switch item.Kind {
	case Asked:
		return "User: " + item.Text + "\n"
	case Answered:
		return "You: " + item.Text + "\n"
	case Steered:
		if item.RunID == self {
			return "User: " + item.Text + "\n"
		}
		return fmt.Sprintf("User, to the %s workflow while it ran: %s\n", item.Workflow, item.Text)
	case Started:
		if item.RunID == self {
			return briefOf(item)
		}
		head := fmt.Sprintf("[The %s workflow started run %s", item.Workflow, item.RunID)
		switch {
		case item.By == self:
			if self != "" {
				head = fmt.Sprintf("[You called the %s workflow, run %s", item.Workflow, item.RunID)
			}
		default:
			head += ", called by run " + item.By
		}
		if item.Entry != "" {
			head += " at " + item.Entry
		}
		if item.From != "" {
			head += ", building on run " + item.From
		}
		if item.Why != "" {
			head += ", because: " + item.Why
		}
		return head + ". Task:\n" + item.Text + "\n]\n"
	case Ended:
		if item.RunID == "" {
			return fmt.Sprintf("[The %s workflow could not start: %s]\n", item.Workflow, item.Text)
		}
		if len(item.Value) > 0 {
			item.Text += "\nReturn value: " + string(item.Value)
		}
		for _, check := range item.Checks {
			item.Text += fmt.Sprintf("\nCheck %s passed=%t %s", check.Command, check.Passed, check.Evidence)
		}
		return fmt.Sprintf("[Run %s of the %s workflow ended: %s. Its report:\n%s\n]\n", item.RunID, item.Workflow, item.Outcome, item.Text)
	case Paused:
		if item.Text == "" {
			return ""
		}
		return "[You paused to call another workflow. What you had done:\n" + item.Text + "\n]\n"
	case LeaseStarted:
		return "[The harness started lease " + item.Lease.Told() + "]\n"
	case LeaseEnded:
		if item.Outcome == LeaseLeft {
			return fmt.Sprintf("[Lease %s, %s, could not be stopped and may still be up: %s To stop it: %s]\n", item.Lease.ID, item.Lease.What, item.Text, item.Lease.Stop)
		}
		return fmt.Sprintf("[The harness stopped lease %s, %s: %s]\n", item.Lease.ID, item.Lease.What, item.Text)
	}
	return ""
}

func briefOf(item Item) string {
	text := "[Your brief"
	if item.Entry != "" {
		text += ", starting at " + item.Entry
	}
	text += ":\n" + item.Text
	if item.Context != "" {
		text += "\n\nWhat the caller settled:\n" + item.Context
	}
	return text + "\n]\n"
}
