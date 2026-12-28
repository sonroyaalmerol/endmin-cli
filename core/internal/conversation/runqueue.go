package conversation

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
)

// NewRunQueue holds a run's messages in delivery order. isCommand tells the
// commands, which are never merged; live reads the modes the run left unset.
func NewRunQueue(isCommand func(string) bool, steer, follow DeliveryMode, live func() (DeliveryMode, DeliveryMode)) *RunQueue {
	idle := make(chan struct{})
	close(idle)
	return &RunQueue{wake: make(chan struct{}, 1), steered: make(chan struct{}, 1), idle: idle, steerMode: steer, followMode: follow, liveModes: live, isCommand: isCommand}
}

func (q *RunQueue) Wake() <-chan struct{} { return q.wake }

func (q *RunQueue) Steered() <-chan struct{} { return q.steered }

type RunQueue struct {
	mu sync.Mutex

	items      []Item
	groupTool  string
	groupLimit int
	waiting    map[string]bool
	wake       chan struct{}
	// steered signals a user steer message, so a bridge call waiting on a
	// job can hand it to an agent that cannot pull steering itself.
	steered   chan struct{}
	prompting bool
	idle      chan struct{}
	closed    bool
	aborted   bool
	terminate bool
	violation bool
	// afterEnd counts the calls made after the turn was told to end.
	afterEnd     int
	active       *agent.Session
	lastStop     string
	sent         []string
	governance   []string
	notice       string
	guardNotices map[string]bool
	tools        int
	// steerMode and followMode are what the run chose for itself; empty
	// follows liveModes, the settings as they are now.
	steerMode  DeliveryMode
	followMode DeliveryMode
	liveModes  func() (steer, follow DeliveryMode)
	claimed    *Item
	// running is true from next to release: while the driver holds an item.
	running   bool
	midTurn   []string
	isCommand func(string) bool
}

// signal wakes a listener without blocking; a nil channel has none.
func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func itemClass(item Item) int {
	if item.Governance {
		return 0
	}
	if item.Steer {
		return 1
	}
	return 2
}

func (q *RunQueue) Push(item Item) bool {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return false
	}
	delete(q.waiting, item.Job)
	class := itemClass(item)
	index := len(q.items)
	for i, existing := range q.items {
		if itemClass(existing) > class {
			index = i
			break
		}
	}
	q.items = append(q.items, Item{})
	copy(q.items[index+1:], q.items[index:])
	q.items[index] = item
	q.mu.Unlock()
	signal(q.wake)
	if item.User && item.Steer {
		signal(q.steered)
	}
	return item.User
}

func (q *RunQueue) GroupJobs(tool string, ids []string, limit int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.groupTool, q.groupLimit = tool, limit
	q.waiting = nil
	if len(ids) == 0 {
		return
	}
	q.waiting = make(map[string]bool, len(ids))
	for _, id := range ids {
		q.waiting[id] = true
	}
	for _, item := range q.items {
		delete(q.waiting, item.Job)
	}
}

func (q *RunQueue) grouped(item Item) bool {
	return q.groupTool != "" && item.Job != "" && item.JobTool == q.groupTool && !item.JobFailed
}

func (q *RunQueue) Next() (Item, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	index := 0
	for index < len(q.items) && len(q.waiting) > 0 && q.grouped(q.items[index]) {
		index++
	}
	if index == len(q.items) {
		return Item{}, false
	}
	item := q.items[index]
	if index == 0 {
		q.items[0] = Item{}
		q.items = q.items[1:]
	} else {
		q.items = slices.Delete(q.items, index, index+1)
	}
	if q.grouped(item) && len(q.items) > 0 {
		texts := []string{item.Text}
		size := len(item.Text)
		for len(q.items) > 0 && q.grouped(q.items[0]) && size+2+len(q.items[0].Text) <= q.groupLimit {
			texts = append(texts, q.items[0].Text)
			size += 2 + len(q.items[0].Text)
			item.Images = append(item.Images, q.items[0].Images...)
			q.items[0] = Item{}
			q.items = q.items[1:]
		}
		item.Text = strings.Join(texts, "\n\n")
	}
	if item.User && !item.Governance && !q.isCommand(item.Text) {
		steer, follow := q.modesLocked()
		mode := follow
		if item.Steer {
			mode = steer
		}
		if mode == DeliveryAll {
			texts := []string{item.Text}
			for len(q.items) > 0 {
				following := q.items[0]
				if !following.User || following.Governance || following.Steer != item.Steer || following.FollowUp != item.FollowUp || q.isCommand(following.Text) {
					break
				}
				q.items[0] = Item{}
				q.items = q.items[1:]
				texts = append(texts, following.Text)
			}
			item.Text = strings.Join(texts, "\n\n")
		}
	}
	claimed := item
	q.claimed = &claimed
	q.running = true
	return item, true
}

func (q *RunQueue) Close() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return false
	}
	q.closed = true
	q.items = nil
	return true
}

func (q *RunQueue) Abort() (*agent.Session, bool, []Item) {
	q.mu.Lock()
	defer q.mu.Unlock()
	removed := make([]Item, 0, len(q.items)+1)
	if q.claimed != nil && q.claimed.User {
		removed = append(removed, *q.claimed)
	}
	for _, item := range q.items {
		if item.User {
			removed = append(removed, item)
		}
	}
	q.items = nil
	q.waiting = nil
	prompting := q.prompting
	hadClaim := q.claimed != nil
	if prompting || hadClaim {
		q.aborted = true
	}
	q.claimed = nil
	if !prompting {
		return q.active, false, removed
	}
	return q.active, true, removed
}

func (q *RunQueue) ActiveState() (*agent.Session, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.active, q.prompting
}

func (q *RunQueue) SetActive(session *agent.Session) {
	q.mu.Lock()
	q.active = session
	q.mu.Unlock()
}

func (q *RunQueue) BeginPrompt(session *agent.Session) {
	q.mu.Lock()
	q.prompting = true
	q.active = session
	q.tools = 0
	q.idle = make(chan struct{})
	q.claimed = nil
	q.midTurn = nil
	q.mu.Unlock()
}

func (q *RunQueue) CountTool() {
	q.mu.Lock()
	if q.prompting {
		q.tools++
	}
	q.mu.Unlock()
}

func (q *RunQueue) ToolCount() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.tools
}

func (q *RunQueue) EndPrompt() {
	q.mu.Lock()
	if q.prompting {
		close(q.idle)
	}
	q.prompting = false
	q.active = nil
	q.mu.Unlock()
}

func (q *RunQueue) IdleState() (bool, chan struct{}) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.prompting, q.idle
}

func (q *RunQueue) IsIdle() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return !q.prompting
}

// Busy says whether there is work in hand or waiting.
func (q *RunQueue) Busy() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.running || len(q.items) > 0
}

func (q *RunQueue) Pending() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items)
}

func (q *RunQueue) Release() {
	q.mu.Lock()
	q.claimed = nil
	q.running = false
	if !q.prompting {
		q.aborted = false
	}
	q.mu.Unlock()
}

func (q *RunQueue) Snapshot() Queue {
	q.mu.Lock()
	defer q.mu.Unlock()
	return QueueOf(q.items)
}

func (q *RunQueue) ClearUser() Queue {
	q.mu.Lock()
	defer q.mu.Unlock()
	removed := make([]Item, 0, len(q.items))
	kept := make([]Item, 0, len(q.items))
	for _, item := range q.items {
		if item.User {
			removed = append(removed, item)
			continue
		}
		kept = append(kept, item)
	}
	q.items = kept
	return QueueOf(removed)
}

// TakeJob takes the queued result of a background job, for the agent that
// asks for it within its turn.
func (q *RunQueue) TakeJob(job string) (Item, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	index := slices.IndexFunc(q.items, func(item Item) bool { return job != "" && item.Job == job })
	if index < 0 {
		return Item{}, false
	}
	item := q.items[index]
	q.items = slices.Delete(q.items, index, index+1)
	return item, true
}

// JobResults are the queued results of background jobs.
func (q *RunQueue) JobResults() []Item {
	q.mu.Lock()
	defer q.mu.Unlock()
	var items []Item
	for _, item := range q.items {
		if item.Job != "" {
			items = append(items, item)
		}
	}
	return items
}

func (q *RunQueue) DropHarnessSteer() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.items = slices.DeleteFunc(q.items, func(item Item) bool { return item.Steer && !item.User })
}

// TakeSteer takes the steering that can reach the agent within its turn, as
// text. A message with images waits for a prompt, which can carry them.
func (q *RunQueue) TakeSteer(sessionID string) []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.prompting || q.active == nil || q.active.ID() != sessionID {
		return nil
	}
	index := 0
	for index < len(q.items) && q.items[index].Governance {
		index++
	}
	if index >= len(q.items) {
		return nil
	}
	head := q.items[index]
	if !head.User || !head.Steer || len(head.Images) > 0 || q.isCommand(head.Text) {
		return nil
	}
	count := 1
	if steer, _ := q.modesLocked(); steer == DeliveryAll {
		count = 0
		for index+count < len(q.items) {
			item := q.items[index+count]
			if !item.User || !item.Steer || len(item.Images) > 0 || q.isCommand(item.Text) {
				break
			}
			count++
		}
	}
	popped := slices.Clone(q.items[index : index+count])
	q.items = append(q.items[:index], q.items[index+count:]...)
	texts := make([]string, 0, len(popped))
	for _, item := range popped {
		texts = append(texts, item.Text)
	}
	q.midTurn = append(q.midTurn, texts...)
	return texts
}

// TakeTyped takes every steering message queued for the agent's turn, as
// text: what a stage must hear before it ends. Follow-ups wait for the run.
func (q *RunQueue) TakeTyped(sessionID string) []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.prompting || q.active == nil || q.active.ID() != sessionID {
		return nil
	}
	var texts []string
	q.items = slices.DeleteFunc(q.items, func(item Item) bool {
		if !item.User || !item.Steer || len(item.Images) > 0 || q.isCommand(item.Text) {
			return false
		}
		texts = append(texts, item.Text)
		return true
	})
	q.midTurn = append(q.midTurn, texts...)
	return texts
}

func (q *RunQueue) MidTurnTexts() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Clone(q.midTurn)
}

func (q *RunQueue) SetModes(steerMode, followMode DeliveryMode) {
	q.mu.Lock()
	q.steerMode = normalizeDeliveryMode(steerMode)
	q.followMode = normalizeDeliveryMode(followMode)
	q.mu.Unlock()
}

func (q *RunQueue) SetSteeringMode(mode DeliveryMode) {
	q.mu.Lock()
	q.steerMode = normalizeDeliveryMode(mode)
	q.mu.Unlock()
}

func (q *RunQueue) SetFollowUpMode(mode DeliveryMode) {
	q.mu.Lock()
	q.followMode = normalizeDeliveryMode(mode)
	q.mu.Unlock()
}

func (q *RunQueue) Modes() (DeliveryMode, DeliveryMode) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.modesLocked()
}

func (q *RunQueue) modesLocked() (DeliveryMode, DeliveryMode) {
	steer, follow := q.steerMode, q.followMode
	if (steer == "" || follow == "") && q.liveModes != nil {
		liveSteer, liveFollow := q.liveModes()
		if steer == "" {
			steer = liveSteer
		}
		if follow == "" {
			follow = liveFollow
		}
	}
	return normalizeDeliveryMode(steer), normalizeDeliveryMode(follow)
}

func (q *RunQueue) HasPendingPrompt() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, item := range q.items {
		if item.Command == "" {
			return true
		}
	}
	return false
}

func (q *RunQueue) take(flag *bool) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	value := *flag
	*flag = false
	return value
}

func (q *RunQueue) TakeTerminate() bool {
	return q.take(&q.terminate)
}

func (q *RunQueue) TakeViolation() bool {
	return q.take(&q.violation)
}

func (q *RunQueue) TakeAborted() bool {
	return q.take(&q.aborted)
}

func (q *RunQueue) SetViolation() {
	q.mu.Lock()
	q.violation = true
	q.mu.Unlock()
}

func (q *RunQueue) SetTerminate() {
	q.mu.Lock()
	q.terminate = true
	q.afterEnd = 0
	q.mu.Unlock()
}

// PastEnd counts a call made in a turn that was told to end; it says
// whether the turn has ended at all, and how many such calls there were.
func (q *RunQueue) PastEnd() (ended bool, calls int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.terminate {
		return false, 0
	}
	q.afterEnd++
	return true, q.afterEnd
}

func (q *RunQueue) SetLastStop(reason string) {
	q.mu.Lock()
	q.lastStop = reason
	q.mu.Unlock()
}

func (q *RunQueue) LastStopValue() string {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.lastStop == "" {
		return "stop"
	}
	return q.lastStop
}

func (q *RunQueue) RecordSent(text string) {
	q.mu.Lock()
	q.sent = append(q.sent, text)
	q.mu.Unlock()
}

func (q *RunQueue) GuardBlocked(notice string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.guardNotices[notice] {
		return true
	}
	if q.guardNotices == nil {
		q.guardNotices = map[string]bool{}
	}
	q.guardNotices[notice] = true
	q.notice = notice
	return false
}

func (q *RunQueue) ReviewGuard(violation bool) {
	q.mu.Lock()
	if !violation {
		q.guardNotices = nil
		q.notice = ""
	}
	q.mu.Unlock()
}

func (q *RunQueue) TakeNotice() string {
	q.mu.Lock()
	defer q.mu.Unlock()
	notice := q.notice
	q.notice = ""
	if notice != "" {
		q.governance = append(q.governance, notice)
	}
	return notice
}

type Item struct {
	// Do is work that has to wait until no turn runs.
	Do func(context.Context) error
	// Route is a typed prompt to check against the other workflow types
	// before it is delivered as deliverAs.
	Route bool
	// Start is the session's first message.
	Start bool
	// SwitchTo names a workflow type the user already agreed to switch to,
	// ending any run; text, when set, is the request to carry over.
	SwitchTo   string
	DeliverAs  string
	Command    string
	Args       string
	Text       string
	Steer      bool
	Governance bool
	Resume     bool
	User       bool
	FollowUp   bool
	// Shown is what the user typed, when text is what it became, such as
	// the prompt of a skill they ran.
	Shown string
	// Images go with text.
	Images []llm.Image
	// Job is the background job whose result the item carries, and JobTool
	// the tool that ran it.
	Job       string
	JobTool   string
	JobFailed bool
}

// QueueOf is what the user queued among items, as the composer shows it.
func QueueOf(items []Item) Queue {
	queue := Queue{Steering: []string{}, FollowUp: []string{}}
	for _, item := range items {
		if !item.User {
			continue
		}
		if item.Steer {
			queue.Steering = append(queue.Steering, item.Text)
			continue
		}
		queue.FollowUp = append(queue.FollowUp, item.Text)
	}
	return queue
}

// Aborted says whether the turn in hand was aborted and not yet resumed.
func (q *RunQueue) Aborted() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.aborted
}

func (q *RunQueue) Sent() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Clone(q.sent)
}

func (q *RunQueue) Notices() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Clone(q.governance)
}
