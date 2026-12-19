// Package conversation keeps recent exchanges across workflow switches.
package conversation

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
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
	// RequestBudget and replyBudget bound one exchange in it.
	RequestBudget = 1 << 10
	replyBudget   = 2 << 10
	// keptExchanges is how many exchanges the host remembers at all.
	keptExchanges = 4
	carriedFmt    = "\n\n<earlier-conversation>\nThe user started this conversation in the %s workflow and moved it here. What was said there, oldest first; the facts in it are still true:\n%s</earlier-conversation>"
)

type exchange struct{ request, reply string }

// History is what was said in the session, across workflow switches.
type History struct {
	mu        sync.Mutex
	exchanges []exchange
	reply     []byte
}

// Asked starts the exchange of a turn.
func (c *History) Asked(request string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flush()
	if len(c.exchanges) == keptExchanges {
		c.exchanges = append(c.exchanges[:0], c.exchanges[1:]...)
	}
	c.exchanges = append(c.exchanges, exchange{request: base.ClipBytes(strings.TrimSpace(request), RequestBudget)})
}

// Said adds a piece of the model's answer.
func (c *History) Said(text string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.exchanges) > 0 && len(c.reply) < replyBudget {
		c.reply = append(c.reply, text...)
	}
}

// Answered ends the turn's exchange.
func (c *History) Answered() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flush()
}

func (c *History) flush() {
	if len(c.reply) == 0 || len(c.exchanges) == 0 {
		return
	}
	last := &c.exchanges[len(c.exchanges)-1]
	last.reply = strings.TrimSpace(base.ClipBytes(last.reply+string(c.reply), replyBudget))
	c.reply = c.reply[:0]
}

// Render is the conversation as the next session reads it, the newest
// exchanges kept when it is too long; empty when nothing was said.
func (c *History) Render() string {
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

func (c *History) Carry(title string) string {
	if text := c.Render(); text != "" {
		return fmt.Sprintf(carriedFmt, title, text)
	}
	return ""
}
