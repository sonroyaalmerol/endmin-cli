// Package transcript is the conversation as home keeps it: what the user
// said, what home answered, and which workflows ran and how they ended. The
// daemon owns it, so a home session on any provider, after a run, a failover
// or a restart, starts from all of it rather than from what one agent
// session happened to hold.
package transcript

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
)

// Kind is what an item records.
type Kind string

const (
	// Asked is the user writing to home.
	Asked Kind = "asked"
	// Answered is home's reply to it, whole.
	Answered Kind = "answered"
	// Steered is the user writing to a workflow while it ran.
	Steered Kind = "steered"
	// Started is a workflow starting.
	Started Kind = "started"
	// Ended is a workflow ending, with its report.
	Ended Kind = "ended"
)

// Item is one thing that happened in the conversation.
type Item struct {
	Kind     Kind      `json:"kind"`
	Text     string    `json:"text,omitempty"`
	Workflow string    `json:"workflow,omitempty"`
	Entry    string    `json:"entry,omitempty"`
	RunID    string    `json:"runId,omitempty"`
	From     string    `json:"from,omitempty"`
	Outcome  string    `json:"outcome,omitempty"`
	Time     time.Time `json:"time"`
}

// Log is the transcript of one conversation. Record is called with every
// finished item, so the host can keep it with the run's events.
type Log struct {
	mu     sync.Mutex
	items  []Item
	reply  []byte
	Record func(Item)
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

// Say adds a piece of home's reply.
func (l *Log) Say(text string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reply = append(l.reply, text...)
}

// EndReply closes home's reply of the turn that ended.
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
	item := Item{Kind: Answered, Text: text, Time: time.Now()}
	l.items = append(l.items, item)
	return &item
}

// Items is the log so far, home's open reply left out.
func (l *Log) Items() []Item {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]Item(nil), l.items...)
}

// LastRun is the most recent workflow run that ended, and how.
func (l *Log) LastRun() (Item, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, item := range slices.Backward(l.items) {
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

// Render is the transcript as a new home session reads it; empty when nothing
// happened yet.
func (l *Log) Render() string {
	items := l.Items()
	if len(items) == 0 {
		return ""
	}
	parts := make([]string, len(items))
	for i, item := range items {
		parts[i] = render(item)
	}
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
	return fmt.Sprintf(renderFmt, text)
}

func render(item Item) string {
	switch item.Kind {
	case Asked:
		return "User: " + item.Text + "\n"
	case Answered:
		return "You: " + item.Text + "\n"
	case Steered:
		return fmt.Sprintf("User, to the %s workflow while it ran: %s\n", item.Workflow, item.Text)
	case Started:
		head := fmt.Sprintf("[The %s workflow started run %s", item.Workflow, item.RunID)
		if item.Entry != "" {
			head += " at " + item.Entry
		}
		if item.From != "" {
			head += ", building on run " + item.From
		}
		return head + ". Task:\n" + item.Text + "\n]\n"
	case Ended:
		return fmt.Sprintf("[Run %s of the %s workflow ended: %s. Its report:\n%s\n]\n", item.RunID, item.Workflow, item.Outcome, item.Text)
	}
	return ""
}
