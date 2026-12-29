package contextbudget

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets/scan"
)

const (
	CompactedOutput = "[earlier tool output compacted]"
	CompactedTurns  = "[earlier turns compacted]"
	SaidEarlier     = "The user said earlier, oldest first:"

	failedLabel         = " (failed)"
	redactedFmt         = "[secret removed: %s]"
	lostImagesFmt       = "[images removed and not recoverable: %d]"
	conversationSource  = "the earlier conversation"
	recentTurns         = 4
	minCompactBytes     = 512
	failureExcerptBytes = 1 << 10
	sourceBytes         = 160
	saidBytes           = 160
	minSaidBytes        = 48
	maxSaidBytes        = 4 << 10
	saidMark            = "- "
	clipSteps           = 64

	roleSystem    = "system"
	roleUser      = "user"
	roleAssistant = "assistant"
	roleTool      = "tool"
)

type Policy struct {
	Source         func(call llm.ToolCall) string
	Screen         func(source, text string) string
	KeepStaleReads bool
}

func (p Policy) Compact(messages []llm.Message, target int) []llm.Message {
	c := p.begin(messages, target)
	if c.fits() {
		return messages
	}
	c.maskOldOutput()
	c.dropWork(func(t turn) bool { return t.old && !t.failed })
	c.maskOutput(c.recent, c.newest, routineOutput)
	c.maskOutput(c.recent, c.newest, relevantOutput)
	c.maskOutput(c.recent, c.newest, unsolvedFailure)
	c.dropWork(func(t turn) bool { return t.old })
	c.dropWork(func(t turn) bool { return t.start != c.newest })
	c.dropExcessUserMessages()
	return p.clipLargest(c.withoutDropped(), target)
}

func (p Policy) MaskOldOutput(messages []llm.Message, target int) []llm.Message {
	c := p.begin(messages, target)
	c.maskOldOutput()
	return c.messages
}

func (p Policy) sourceOf(call llm.ToolCall) string {
	if p.Source != nil {
		return p.Source(call)
	}
	return call.Name
}

func (p Policy) saveAndClip(source, text string, limit int) string {
	return spill.Clip(p.screen(source, text), limit)
}

func (p Policy) screen(source, text string) string {
	if p.Screen != nil {
		text = p.Screen(source, text)
	}
	found := scan.Scan(source, text)
	if len(found) == 0 {
		return text
	}
	var out base.TextBuffer
	copied := 0
	for _, secret := range found {
		out.Add(text[copied:secret.Start])
		out.Addf(redactedFmt, secret.Name)
		copied = secret.End
	}
	out.Add(text[copied:])
	return out.String()
}

func lostImages(label string, images int) string {
	if images == 0 {
		return label
	}
	return label + "\n" + fmt.Sprintf(lostImagesFmt, images)
}

type outputKind int

const (
	routineOutput outputKind = iota
	relevantOutput
	unsolvedFailure
)

type turnKind int

const (
	pinned turnKind = iota
	userMessage
	compactedNote
	work
)

type turn struct {
	kind       turnKind
	start, end int
	old        bool
	failed     bool
	dropped    bool
}

type compaction struct {
	policy   Policy
	active   map[string]bool
	task     string
	original []llm.Message
	messages []llm.Message
	copied   bool
	calls    map[string]llm.ToolCall
	unsolved map[int]bool
	turns    []turn
	carried  []string
	recent   int
	newest   int
	size     int
	target   int
}

func (p Policy) begin(messages []llm.Message, target int) *compaction {
	c := &compaction{policy: p, original: messages, messages: messages, size: MessageBytes(messages), target: target}
	if c.fits() {
		return c
	}
	c.calls = make(map[string]llm.ToolCall)
	for _, message := range messages {
		for _, call := range message.ToolCalls {
			c.calls[call.ID] = call
		}
	}
	c.unsolved = unsolvedFailures(messages, c.calls)
	c.recent = recentTurnStart(messages, recentTurns)
	c.newest = recentTurnStart(messages, 1)
	c.active = map[string]bool{}
	c.prioritize()
	c.turns = c.splitTurns()
	for _, t := range c.turns {
		if t.kind == compactedNote {
			c.carried = append(c.carried, saidIn(messages[t.start].Content)...)
		}
	}
	return c
}

func (c *compaction) fits() bool {
	return c.size <= c.target
}

func unsolvedFailures(messages []llm.Message, calls map[string]llm.ToolCall) map[int]bool {
	type attempt struct{ name, arguments string }
	repeated := make(map[attempt]bool)
	unsolved := make(map[int]bool)
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role != roleTool {
			continue
		}
		call := calls[messages[i].ToolCallID]
		this := attempt{call.Name, call.Arguments}
		if messages[i].Failed && !repeated[this] {
			unsolved[i] = true
		}
		repeated[this] = true
	}
	return unsolved
}

func recentTurnStart(messages []llm.Message, turns int) int {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role != roleAssistant {
			continue
		}
		if turns--; turns == 0 {
			return i
		}
	}
	return 0
}

func (c *compaction) splitTurns() []turn {
	firstUser, lastUser := -1, -1
	for i := range c.messages {
		if isUserMessage(c.messages[i]) {
			if firstUser < 0 {
				firstUser = i
			}
			lastUser = i
		}
	}
	turns := make([]turn, 0, len(c.messages))
	for i := 0; i < len(c.messages); {
		t := turn{kind: work, start: i, end: turnEnd(c.messages, i)}
		switch message := c.messages[i]; {
		case message.Role == roleSystem, i == firstUser, i == lastUser:
			t.kind = pinned
		case isUserMessage(message):
			t.kind = userMessage
		case message.Role == roleUser:
			t.kind = compactedNote
		}
		t.old = t.end <= c.recent
		for j := t.start; j < t.end; j++ {
			t.failed = t.failed || c.unsolved[j]
		}
		turns = append(turns, t)
		i = t.end
	}
	return turns
}

func isUserMessage(message llm.Message) bool {
	return message.Role == roleUser && !strings.HasPrefix(message.Content, CompactedTurns)
}

func turnEnd(messages []llm.Message, start int) int {
	asked := messages[start].ToolCalls
	end := start + 1
	for end < len(messages) && messages[end].Role == roleTool && slices.ContainsFunc(asked, func(call llm.ToolCall) bool {
		return call.ID == messages[end].ToolCallID
	}) {
		end++
	}
	return end
}

func (c *compaction) maskOldOutput() {
	c.maskOutput(0, c.recent, routineOutput)
	c.maskOutput(0, c.recent, relevantOutput)
	c.maskOutput(0, c.recent, unsolvedFailure)
}

func (c *compaction) maskOutput(from, to int, kind outputKind) {
	for i := from; i < to && !c.fits(); i++ {
		message := c.messages[i]
		if message.Role != roleTool || c.outputKind(i) != kind || strings.HasPrefix(message.Content, CompactedOutput) {
			continue
		}
		if len(message.Images) == 0 && len(message.Content) <= minCompactBytes {
			continue
		}
		before := len(message.Images)*llm.ImagePromptBytes + len(message.Content)
		message.Content, message.Images = c.digest(message, kind), nil
		if len(message.Content) >= before {
			continue
		}
		if !c.copied {
			c.messages = slices.Clone(c.original)
			c.copied = true
		}
		c.messages[i] = message
		c.size -= before - len(message.Content)
	}
}

func (c *compaction) outputKind(i int) outputKind {
	if c.unsolved[i] {
		return unsolvedFailure
	}
	if c.relevant(i) {
		return relevantOutput
	}
	return routineOutput
}

func (c *compaction) digest(message llm.Message, kind outputKind) string {
	source := conversationSource
	label := CompactedOutput
	if call, ok := c.calls[message.ToolCallID]; ok {
		source = c.policy.sourceOf(call)
		label += " " + base.ClipBytes(source, sourceBytes)
	}
	if message.Failed {
		label += failedLabel
	}
	excerpt := 0
	if kind == unsolvedFailure {
		excerpt = failureExcerptBytes
	}
	return lostImages(label, len(message.Images)) + "\n" + strings.TrimSpace(c.policy.saveAndClip(source, message.Content, excerpt))
}

func (c *compaction) dropWork(expendable func(turn) bool) {
	for i := range c.turns {
		if c.fits() {
			return
		}
		if t := c.turns[i]; t.kind == work && !t.dropped && t.start != c.newest && expendable(t) {
			c.drop(i)
		}
	}
}

func (c *compaction) dropExcessUserMessages() {
	clippable := 0
	for i, t := range c.turns {
		if t.kind == userMessage {
			clippable += c.clippableBytes(i)
		}
	}
	for i := 0; i < len(c.turns) && !c.fits() && clippable > c.target/2; i++ {
		if c.turns[i].kind == userMessage {
			clippable -= c.clippableBytes(i)
			c.drop(i)
		}
	}
}

func (c *compaction) clippableBytes(i int) int {
	return min(MessageBytes(c.messages[c.turns[i].start:c.turns[i].end]), minCompactBytes)
}

func (c *compaction) drop(i int) {
	before := c.noteReserve()
	c.turns[i].dropped = true
	c.size += c.noteReserve() - before - MessageBytes(c.messages[c.turns[i].start:c.turns[i].end])
}

func (c *compaction) noteReserve() int {
	dropped, said := false, len(c.carried) > 0
	for _, t := range c.turns {
		dropped = dropped || t.dropped
		said = said || t.dropped && t.kind == userMessage
	}
	switch {
	case !dropped:
		return c.noteBytes()
	case said:
		return minCompactBytes + c.saidBudget()
	}
	return minCompactBytes
}

func (c *compaction) saidBudget() int { return min(c.target/8, maxSaidBytes) }

func saidIn(note string) []string {
	_, list, _ := strings.Cut(note, "\n"+SaidEarlier+"\n")
	var said []string
	for line := range strings.SplitSeq(list, "\n") {
		text, ok := strings.CutPrefix(line, saidMark)
		if !ok {
			break
		}
		said = append(said, text)
	}
	return said
}

func (c *compaction) said() string {
	lines := slices.Clone(c.carried)
	for _, t := range c.turns {
		if t.dropped && t.kind == userMessage {
			lines = append(lines, base.OneLine(base.ClipBytes(c.policy.screen(conversationSource, c.messages[t.start].Content), saidBytes)))
		}
	}
	room := c.saidBudget() - len(SaidEarlier) - 2
	if len(lines) > 0 {
		width := max(minSaidBytes, room/len(lines)-len(saidMark)-len("…\n"))
		for i := range lines {
			lines[i] = base.ClipBytes(lines[i], width)
		}
	}
	first := len(lines)
	for first > 0 && room >= len(lines[first-1])+len(saidMark)+1 {
		first--
		room -= len(lines[first]) + len(saidMark) + 1
	}
	if first == len(lines) {
		return ""
	}
	return SaidEarlier + "\n" + saidMark + strings.Join(lines[first:], "\n"+saidMark) + "\n"
}

func (c *compaction) noteBytes() int {
	total := 0
	for _, t := range c.turns {
		if t.kind == compactedNote {
			total += MessageBytes(c.messages[t.start:t.end])
		}
	}
	return total
}

func (c *compaction) withoutDropped() []llm.Message {
	if !slices.ContainsFunc(c.turns, func(t turn) bool { return t.dropped }) {
		return c.messages
	}
	var transcript base.TextBuffer
	images := 0
	kept := make([]llm.Message, 0, len(c.messages)+1)
	note := -1
	for _, t := range c.turns {
		if !t.dropped && t.kind != compactedNote {
			kept = append(kept, c.messages[t.start:t.end]...)
			continue
		}
		if note < 0 {
			note = len(kept)
			kept = append(kept, llm.Message{Role: roleUser})
		}
		for _, message := range c.original[t.start:t.end] {
			images += len(message.Images)
		}
		for _, message := range c.messages[t.start:t.end] {
			writeTranscript(&transcript, message)
		}
	}
	kept[note].Content = lostImages(CompactedTurns, images) + "\n" + c.said() + strings.TrimSpace(c.policy.saveAndClip(conversationSource, transcript.String(), 0))
	return kept
}

func writeTranscript(out *base.TextBuffer, message llm.Message) {
	out.Add(message.Role, ": ", lostImages(message.Content, len(message.Images)), "\n")
	for _, call := range message.ToolCalls {
		out.Add("call ", call.Name, " ", call.Arguments, "\n")
	}
}

type blob struct {
	message, call int
	size          int
}

const messageContent = -1

func (p Policy) clipLargest(messages []llm.Message, target int) []llm.Message {
	out := messages
	size := MessageBytes(out)
	for range clipSteps {
		excess := size - target
		if excess <= 0 {
			return out
		}
		largest := largestBlob(out)
		if largest.size <= minCompactBytes {
			return out
		}
		if largest.size <= excess {
			excess = largest.size / 2
		}
		next, saved := p.clipBlob(out, largest, largest.size-excess)
		if saved <= 0 {
			return out
		}
		out = next
		size -= saved
	}
	return out
}

func largestBlob(messages []llm.Message) blob {
	var largest, user blob
	for i, message := range messages {
		switch message.Role {
		case roleSystem:
			continue
		case roleUser:
			if len(message.Content) > user.size {
				user = blob{message: i, call: messageContent, size: len(message.Content)}
			}
			continue
		}
		if len(message.Content) > largest.size {
			largest = blob{message: i, call: messageContent, size: len(message.Content)}
		}
		for j, call := range message.ToolCalls {
			if len(call.Arguments) > largest.size {
				largest = blob{message: i, call: j, size: len(call.Arguments)}
			}
		}
	}
	if largest.size <= minCompactBytes {
		return user
	}
	return largest
}

func (p Policy) clipBlob(messages []llm.Message, b blob, limit int) ([]llm.Message, int) {
	message := messages[b.message]
	if b.call == messageContent {
		clipped := p.saveAndClip(conversationSource, message.Content, limit)
		saved := len(message.Content) - len(clipped)
		if saved <= 0 {
			return messages, 0
		}
		out := slices.Clone(messages)
		out[b.message].Content = clipped
		return out, saved
	}
	call := message.ToolCalls[b.call]
	clipped := p.clipArguments(p.sourceOf(call), call.Arguments, limit)
	saved := len(call.Arguments) - len(clipped)
	if saved <= 0 {
		return messages, 0
	}
	out := slices.Clone(messages)
	out[b.message].ToolCalls = slices.Clone(message.ToolCalls)
	out[b.message].ToolCalls[b.call].Arguments = clipped
	return out, saved
}
