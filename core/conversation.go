package core

import (
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

// A workflow switch starts a new agent session, which would know nothing of
// what was said before it. The host keeps what the user asked and what the
// model answered, so the new session starts with the conversation it
// continues. The new session reads it with every turn, so only the last few
// exchanges go, each cut short, and no model is asked to summarize them: the
// model's answers already are the summary of its work.

const (
	// conversationBudget bounds the carried conversation; older exchanges go
	// first.
	conversationBudget = 6 << 10
	// requestBudget and replyBudget bound one exchange in it.
	requestBudget = 1 << 10
	replyBudget   = 2 << 10
	// keptExchanges is how many exchanges the host remembers at all.
	keptExchanges = 4
	carriedFmt    = "\n\n<earlier-conversation>\nThe user started this conversation in the %s workflow and moved it here. What was said there, oldest first; the facts in it are still true:\n%s</earlier-conversation>"
)

type exchange struct{ request, reply string }

// conversation is what was said in the session, across workflow switches.
type conversation struct {
	mu        sync.Mutex
	exchanges []exchange
	reply     []byte
}

// asked starts the exchange of a turn.
func (c *conversation) asked(request string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flush()
	if len(c.exchanges) == keptExchanges {
		c.exchanges = append(c.exchanges[:0], c.exchanges[1:]...)
	}
	c.exchanges = append(c.exchanges, exchange{request: clipBytes(strings.TrimSpace(request), requestBudget)})
}

// said adds a piece of the model's answer.
func (c *conversation) said(text string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.exchanges) > 0 && len(c.reply) < replyBudget {
		c.reply = append(c.reply, text...)
	}
}

// answered ends the turn's exchange.
func (c *conversation) answered() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flush()
}

func (c *conversation) flush() {
	if len(c.reply) == 0 || len(c.exchanges) == 0 {
		return
	}
	last := &c.exchanges[len(c.exchanges)-1]
	last.reply = strings.TrimSpace(clipBytes(last.reply+string(c.reply), replyBudget))
	c.reply = c.reply[:0]
}

// render is the conversation as the next session reads it, the newest
// exchanges kept when it is too long; empty when nothing was said.
func (c *conversation) render() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flush()
	var parts []string
	size := 0
	for i := len(c.exchanges) - 1; i >= 0; i-- {
		e := c.exchanges[i]
		part := "User: " + e.request + "\n"
		if e.reply != "" {
			part += "Assistant: " + e.reply + "\n"
		}
		if size+len(part) > conversationBudget {
			break
		}
		size += len(part)
		parts = append(parts, part)
	}
	slices.Reverse(parts)
	return strings.Join(parts, "")
}

// clipBytes keeps at most size bytes of text, on a rune boundary.
func clipBytes(text string, size int) string {
	if len(text) <= size {
		return text
	}
	for size > 0 && !utf8.RuneStart(text[size]) {
		size--
	}
	return text[:size] + "…"
}

// carriedText is the conversation the session started with after a workflow
// switch; empty before the first one.
// carriedFor is what a new session hears of the workflow before a switch. A
// stage session starts from its own task and handoffs, which already hold
// what the run needs, so it hears nothing of it.
func (h *Host) carriedFor(staged bool) string {
	if staged {
		return ""
	}
	return h.carriedText()
}

func (h *Host) carriedText() string {
	if carried := h.carried.Load(); carried != nil {
		return *carried
	}
	return ""
}
