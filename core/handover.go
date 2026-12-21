package core

import (
	"fmt"
	"slices"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/runs"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

// A session that takes over from one that was lost gets the record of what
// that one did. A new session starts with a cold prompt cache, so a short
// record goes into its system prompt, where it is cached from the first turn
// on, and a long one waits in a file until the model reads what it needs or
// the user chooses to send it whole.
const (
	// handoverInline is the longest record sent without asking, in bytes.
	handoverInline = 64 << 10
	bytesPerToken  = 4
)

var (
	handoverWhole = prompt.New("core/handoverWhole", "Your session before this one was lost, and this one carries its work on. Here is the whole record of what it was sent, what it said, the tools it called and what they returned, oldest first. Carry on from where it stopped; do not redo what it did.")
	handoverFile  = prompt.New("core/handoverFile", "Your session before this one was lost, and this one carries its work on. The whole record of what it was sent, what it said, the tools it called and what they returned, oldest first, is about {{.Tokens}} tokens, too long to send unasked. It is saved at `{{.Path}}`. Before you redo any of its work, read the parts you need with {{tool \"read_file\"}}, paging with offset and limit, or search it with {{tool \"grep_search\"}}.", "Tokens", "Path")
	handoverSent  = prompt.New("core/handoverSent", "The user chose to send you the whole record of the session before this one, which you had as a file until now. Here it is, oldest first.")
)

const (
	handoverSendQuestion = "The model session before this one was lost, so a new one carries its work on. The old session's record (what it was sent, said, called and got back) is about %d tokens. The new session has it as a file and reads what it needs.\n\n%s\n\nSend the whole record to the model now?"
	handoverSendNo       = "No, let it read what it needs"
	handoverSendYes      = "Yes, send all of it"
)

// handover is the line of sessions the current one carries on, and the line
// the next one opened will, when the current one was lost.
type handover struct {
	mu      sync.Mutex
	carries []string
	next    []string
}

// lost marks that the next session opened carries on previous, and whatever
// previous carried on.
func (h *Host) lost(previous string) {
	if previous == "" {
		return
	}
	h.handover.mu.Lock()
	defer h.handover.mu.Unlock()
	h.handover.next = append(slices.Clone(h.handover.carries), previous)
}

// handoverFor is what a session opening now is told of the sessions it
// carries on, and the question to ask once it is open.
func (h *Host) handoverFor() (prompt.Text, func()) {
	h.handover.mu.Lock()
	from := h.handover.next
	h.handover.mu.Unlock()
	if len(from) == 0 || h.opts.Replay == nil {
		return prompt.Text{}, nil
	}
	record := runs.SessionRecord(h.opts.Replay(), from...)
	if record == "" {
		return prompt.Text{}, nil
	}
	if len(record) <= handoverInline {
		return prompt.Join(handoverWhole.Text(), prompt.Content(record)), nil
	}
	path, err := spill.Keep(record)
	if err != nil {
		h.log.Warn("workflow: keep a lost session's record", "error", err)
		return prompt.Join(handoverWhole.Text(), prompt.Content(spill.Clip(record, handoverInline))), nil
	}
	tokens := len(record) / bytesPerToken
	return handoverFile.With(map[string]any{"Tokens": tokens, "Path": path}), func() { h.offerRecord(record, tokens) }
}

// handedOver settles the line once a session opened: it carries on what it
// was told of, and one that was told nothing starts a line of its own.
func (h *Host) handedOver(offer func()) {
	h.handover.mu.Lock()
	h.handover.carries = h.handover.next
	h.handover.next = nil
	h.handover.mu.Unlock()
	if offer != nil {
		h.spawn(offer)
	}
}

// offerRecord asks the user whether the model gets a long record whole. A
// question nobody answers, as while the user is away, leaves it a file.
func (h *Host) offerRecord(record string, tokens int) {
	ctx := risk.With(h.driverCtx, risk.High)
	question := fmt.Sprintf(handoverSendQuestion, tokens, h.uncachedCost(tokens))
	answer, ok := h.Select(ctx, question, []string{handoverSendNo, handoverSendYes})
	if !ok || answer != handoverSendYes {
		return
	}
	h.tellModel(prompt.Join(handoverSent.Text(), prompt.Content(record)).String())
}

// uncachedCost says what sending tokens to a session with a cold cache costs
// on the model in front, and what later turns pay for them.
func (h *Host) uncachedCost(tokens int) string {
	provider, model := h.model()
	if h.opts.Pricing == nil || model == "" {
		return "Its price is unknown for this model. A new session's cache is empty, so the record goes uncached at first."
	}
	info, ok := h.opts.Pricing.Info(provider, model)
	if !ok || info.CostIn == 0 {
		return "Its price is unknown for this model. A new session's cache is empty, so the record goes uncached at first."
	}
	first := float64(tokens) * max(info.CacheWrite, info.CostIn) / 1e6
	if info.CacheRead == 0 {
		return fmt.Sprintf("This model has no prompt cache, so it costs about $%.2f with every turn from now on.", float64(tokens)*info.CostIn/1e6)
	}
	return fmt.Sprintf("A new session's cache is empty, so it costs about $%.2f once, uncached, and about $%.2f a turn after that, from the cache.", first, float64(tokens)*info.CacheRead/1e6)
}
