package core

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

type runQueue struct {
	mu sync.Mutex

	items []queueItem
	wake  chan struct{}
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
	afterEnd   int
	active     *agent.Session
	lastStop   string
	sent       []string
	governance []string
	notice     string
	guardHits  int
	tools      int
	// steerMode and followMode are what the run chose for itself; empty
	// follows liveModes, the settings as they are now.
	steerMode  DeliveryMode
	followMode DeliveryMode
	liveModes  func() (steer, follow DeliveryMode)
	claimed    *queueItem
	// running is true from next to release: while the driver holds an item.
	running bool
	midTurn []string
}

// signal wakes a listener without blocking; a nil channel has none.
func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func itemClass(item queueItem) int {
	if item.governance {
		return 0
	}
	if item.steer {
		return 1
	}
	return 2
}

func isCommandText(text string) bool {
	_, _, ok := parseCommand(text)
	return ok
}

func (q *runQueue) push(item queueItem) bool {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return false
	}
	class := itemClass(item)
	index := len(q.items)
	for i, existing := range q.items {
		if itemClass(existing) > class {
			index = i
			break
		}
	}
	q.items = append(q.items, queueItem{})
	copy(q.items[index+1:], q.items[index:])
	q.items[index] = item
	q.mu.Unlock()
	signal(q.wake)
	if item.user && item.steer {
		signal(q.steered)
	}
	return item.user
}

func (q *runQueue) next() (queueItem, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return queueItem{}, false
	}
	item := q.items[0]
	q.items[0] = queueItem{}
	q.items = q.items[1:]
	if item.user && !item.governance && !isCommandText(item.text) {
		steer, follow := q.modesLocked()
		mode := follow
		if item.steer {
			mode = steer
		}
		if mode == DeliveryAll {
			texts := []string{item.text}
			for len(q.items) > 0 {
				following := q.items[0]
				if !following.user || following.governance || following.steer != item.steer || following.followUp != item.followUp || isCommandText(following.text) {
					break
				}
				q.items[0] = queueItem{}
				q.items = q.items[1:]
				texts = append(texts, following.text)
			}
			item.text = strings.Join(texts, "\n\n")
		}
	}
	claimed := item
	q.claimed = &claimed
	q.running = true
	return item, true
}

func (q *runQueue) close() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return false
	}
	q.closed = true
	q.items = nil
	return true
}

func (q *runQueue) abort() (*agent.Session, bool, []queueItem) {
	q.mu.Lock()
	defer q.mu.Unlock()
	removed := make([]queueItem, 0, len(q.items)+1)
	if q.claimed != nil && q.claimed.user {
		removed = append(removed, *q.claimed)
	}
	for _, item := range q.items {
		if item.user {
			removed = append(removed, item)
		}
	}
	q.items = nil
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

func (q *runQueue) activeState() (*agent.Session, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.active, q.prompting
}

func (q *runQueue) setActive(session *agent.Session) {
	q.mu.Lock()
	q.active = session
	q.mu.Unlock()
}

func (q *runQueue) beginPrompt(session *agent.Session) {
	q.mu.Lock()
	q.prompting = true
	q.active = session
	q.tools = 0
	q.idle = make(chan struct{})
	q.claimed = nil
	q.midTurn = nil
	q.mu.Unlock()
}

func (q *runQueue) countTool() {
	q.mu.Lock()
	if q.prompting {
		q.tools++
	}
	q.mu.Unlock()
}

func (q *runQueue) toolCount() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.tools
}

func (q *runQueue) endPrompt() {
	q.mu.Lock()
	if q.prompting {
		close(q.idle)
	}
	q.prompting = false
	q.active = nil
	q.mu.Unlock()
}

func (q *runQueue) idleState() (bool, chan struct{}) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.prompting, q.idle
}

func (q *runQueue) isIdle() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return !q.prompting
}

// busy says whether there is work in hand or waiting.
func (q *runQueue) busy() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.running || len(q.items) > 0
}

func (q *runQueue) pending() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items)
}

func (q *runQueue) release() {
	q.mu.Lock()
	q.claimed = nil
	q.running = false
	if !q.prompting {
		q.aborted = false
	}
	q.mu.Unlock()
}

func (q *runQueue) snapshot() Queue {
	q.mu.Lock()
	defer q.mu.Unlock()
	return queueFromItems(q.items)
}

func (q *runQueue) clearUser() Queue {
	q.mu.Lock()
	defer q.mu.Unlock()
	removed := make([]queueItem, 0, len(q.items))
	kept := make([]queueItem, 0, len(q.items))
	for _, item := range q.items {
		if item.user {
			removed = append(removed, item)
			continue
		}
		kept = append(kept, item)
	}
	q.items = kept
	return queueFromItems(removed)
}

func (q *runQueue) dropHarnessSteer() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.items = slices.DeleteFunc(q.items, func(item queueItem) bool { return item.steer && !item.user })
}

// takeSteer takes the steering that can reach the agent within its turn, as
// text. A message with images waits for a prompt, which can carry them.
func (q *runQueue) takeSteer(sessionID string) []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.prompting || q.active == nil || q.active.ID() != sessionID {
		return nil
	}
	index := 0
	for index < len(q.items) && q.items[index].governance {
		index++
	}
	if index >= len(q.items) {
		return nil
	}
	head := q.items[index]
	if !head.user || !head.steer || len(head.images) > 0 || isCommandText(head.text) {
		return nil
	}
	count := 1
	if steer, _ := q.modesLocked(); steer == DeliveryAll {
		count = 0
		for index+count < len(q.items) {
			item := q.items[index+count]
			if !item.user || !item.steer || len(item.images) > 0 || isCommandText(item.text) {
				break
			}
			count++
		}
	}
	popped := slices.Clone(q.items[index : index+count])
	q.items = append(q.items[:index], q.items[index+count:]...)
	texts := make([]string, 0, len(popped))
	for _, item := range popped {
		texts = append(texts, item.text)
	}
	q.midTurn = append(q.midTurn, texts...)
	return texts
}

// takeTyped takes every steering message queued for the agent's turn, as
// text: what a stage must hear before it ends. Follow-ups wait for the run.
func (q *runQueue) takeTyped(sessionID string) []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.prompting || q.active == nil || q.active.ID() != sessionID {
		return nil
	}
	var texts []string
	q.items = slices.DeleteFunc(q.items, func(item queueItem) bool {
		if !item.user || !item.steer || len(item.images) > 0 || isCommandText(item.text) {
			return false
		}
		texts = append(texts, item.text)
		return true
	})
	q.midTurn = append(q.midTurn, texts...)
	return texts
}

func (q *runQueue) midTurnTexts() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Clone(q.midTurn)
}

func (q *runQueue) setModes(steerMode, followMode DeliveryMode) {
	q.mu.Lock()
	q.steerMode = normalizeDeliveryMode(steerMode)
	q.followMode = normalizeDeliveryMode(followMode)
	q.mu.Unlock()
}

func (q *runQueue) setSteeringMode(mode DeliveryMode) {
	q.mu.Lock()
	q.steerMode = normalizeDeliveryMode(mode)
	q.mu.Unlock()
}

func (q *runQueue) setFollowUpMode(mode DeliveryMode) {
	q.mu.Lock()
	q.followMode = normalizeDeliveryMode(mode)
	q.mu.Unlock()
}

func (q *runQueue) modes() (DeliveryMode, DeliveryMode) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.modesLocked()
}

func (q *runQueue) modesLocked() (DeliveryMode, DeliveryMode) {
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

func (q *runQueue) hasPendingPrompt() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, item := range q.items {
		if item.command == "" {
			return true
		}
	}
	return false
}

func (q *runQueue) take(flag *bool) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	value := *flag
	*flag = false
	return value
}

func (q *runQueue) takeTerminate() bool {
	return q.take(&q.terminate)
}

func (q *runQueue) takeViolation() bool {
	return q.take(&q.violation)
}

func (q *runQueue) takeAborted() bool {
	return q.take(&q.aborted)
}

func (q *runQueue) setViolation() {
	q.mu.Lock()
	q.violation = true
	q.mu.Unlock()
}

func (q *runQueue) setTerminate() {
	q.mu.Lock()
	q.terminate = true
	q.afterEnd = 0
	q.mu.Unlock()
}

// pastEnd counts a call made in a turn that was told to end; it says
// whether the turn has ended at all, and how many such calls there were.
func (q *runQueue) pastEnd() (ended bool, calls int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.terminate {
		return false, 0
	}
	q.afterEnd++
	return true, q.afterEnd
}

func (q *runQueue) setLastStop(reason string) {
	q.mu.Lock()
	q.lastStop = reason
	q.mu.Unlock()
}

func (q *runQueue) lastStopValue() string {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.lastStop == "" {
		return "stop"
	}
	return q.lastStop
}

func (q *runQueue) recordSent(text string) {
	q.mu.Lock()
	q.sent = append(q.sent, text)
	q.mu.Unlock()
}

func (q *runQueue) guardBlocked(notice string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.guardHits++
	if q.guardHits > maxGuardNotices {
		return true
	}
	q.notice = notice
	return false
}

func (q *runQueue) reviewGuard(violation bool) {
	q.mu.Lock()
	if !violation {
		q.guardHits = 0
		q.notice = ""
	}
	q.mu.Unlock()
}

func (q *runQueue) takeNotice() string {
	q.mu.Lock()
	defer q.mu.Unlock()
	notice := q.notice
	q.notice = ""
	if notice != "" {
		q.governance = append(q.governance, notice)
	}
	return notice
}

type sessionState struct {
	mu sync.Mutex

	current *agent.Session
	runtime *hostRuntime
	// entries are never changed in place, only replaced or appended to: what
	// customEntries hands out is shared, not copied. gen counts their
	// changes, and marker is the stage marker decoded at markerGen.
	entries   []spec.Entry
	gen       uint64
	marker    spec.Marker
	hasMarker bool
	markerGen uint64
	stage     int
	live      bool
	mode      string
	model     string
	// effort is the level the run chose for itself; empty follows
	// effortNow, the default in the settings as it is now.
	effort    string
	effortNow func() string
	// pool is the primary pool the open session was started from; a turn that
	// finds the pool changed in the settings moves the session onto it.
	pool    []string
	pin     string
	kickoff string
	pending string
	first   string
}

func (s *sessionState) snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	snapshot := Snapshot{
		Entries: slices.Clone(s.entries),
		Stage:   s.stage,
		Live:    s.live,
		Model:   s.model,
		Effort:  s.effort,
	}
	if s.current != nil {
		snapshot.SessionID = s.current.ID()
	}
	return snapshot
}

func (s *sessionState) state() HostState {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := HostState{
		Stage:  s.stage,
		Live:   s.live,
		Mode:   s.mode,
		Model:  s.model,
		Effort: s.effort,
	}
	if s.current != nil {
		state.SessionID = s.current.ID()
	}
	state.StageName = stageLabel(s.stage, s.live)
	return state
}

func (s *sessionState) id() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current == nil {
		return ""
	}
	return s.current.ID()
}

func (s *sessionState) currentSession() (*agent.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current == nil {
		return nil, ErrSessionAbsent
	}
	return s.current, nil
}

func (s *sessionState) entriesCopy() []spec.Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.entries)
}

func (s *sessionState) appendEntry(entry spec.Entry) {
	s.mu.Lock()
	s.entries = append(s.entries, entry)
	s.gen++
	s.mu.Unlock()
}

// customEntries are the data of the entries of one type, shared: they are
// never changed in place.
func (s *sessionState) customEntries(customType string) []json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []json.RawMessage
	for _, entry := range s.entries {
		if entry.Type == customType {
			out = append(out, entry.Data)
		}
	}
	return out
}

// stageMarker is the session's stage marker, decoded once per change of the
// entries.
func (s *sessionState) stageMarker() (spec.Marker, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.markerGen != s.gen+1 {
		var markers []json.RawMessage
		for _, entry := range s.entries {
			if entry.Type == workflow.MarkerType {
				markers = append(markers, entry.Data)
			}
		}
		s.marker, s.hasMarker = workflow.MarkerOf(markers)
		s.markerGen = s.gen + 1
	}
	return s.marker, s.hasMarker
}

func (s *sessionState) store(entries []spec.Entry, stage int, live bool) {
	s.mu.Lock()
	s.entries = slices.Clone(entries)
	s.gen++
	s.stage = stage
	s.live = live
	s.mode = ModeDefault
	s.mu.Unlock()
}

func (s *sessionState) swap(session *agent.Session, runtime *hostRuntime) *agent.Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.current
	s.current = session
	s.runtime = runtime
	if session != nil {
		if models := session.Models(); models != nil && models.CurrentModelID != "" {
			s.model = models.CurrentModelID
		}
		s.mode = session.Mode()
	}
	return previous
}

func (s *sessionState) runtimeOf() *hostRuntime {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runtime
}

func (s *sessionState) setPendingSwitch(id string) {
	s.mu.Lock()
	s.pending = id
	s.mu.Unlock()
}

func (s *sessionState) takePendingSwitch() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.pending
	s.pending = ""
	return id
}

func (s *sessionState) setForceFirst(id string) {
	s.mu.Lock()
	s.first = id
	s.mu.Unlock()
}

func (s *sessionState) takeForceFirst() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.first
	s.first = ""
	return id
}

func (s *sessionState) setKickoff(text string) {
	s.mu.Lock()
	s.kickoff = text
	s.mu.Unlock()
}

func (s *sessionState) kickoffText() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.kickoff
}

func (s *sessionState) desiredModel() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.model
}

func (s *sessionState) desiredEffort() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.effortLocked()
}

func (s *sessionState) modelStatus() ModelStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return ModelStatus{Current: s.model, Pinned: s.pin, Effort: s.effortLocked(), EffortSet: s.effort != ""}
}

func (s *sessionState) effortLocked() string {
	if s.effort == "" && s.effortNow != nil {
		return s.effortNow()
	}
	return s.effort
}

func (s *sessionState) setPool(list []string) {
	s.mu.Lock()
	s.pool = slices.Clone(list)
	s.mu.Unlock()
}

// poolChanged reports whether list differs from the pool the session started
// from, and takes list as the pool from now on.
func (s *sessionState) poolChanged(list []string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pool == nil || slices.Equal(s.pool, list) {
		s.pool = slices.Clone(list)
		return false
	}
	s.pool = slices.Clone(list)
	return true
}

// poolDiffers says whether list differs from the pool the session started
// from, leaving that pool as it is.
func (s *sessionState) poolDiffers(list []string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pool != nil && !slices.Equal(s.pool, list)
}

func (s *sessionState) pinModel() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pin
}

func (s *sessionState) setPin(id string) {
	s.mu.Lock()
	s.pin = id
	s.mu.Unlock()
}

func (s *sessionState) stageInfo() (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stage, s.live
}

func (s *sessionState) settings() (string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.model, s.effortLocked()
}

func (s *sessionState) setModel(id string) *agent.Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.model = id
	return s.current
}

func (s *sessionState) setEffort(level string) *agent.Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.effort = level
	return s.current
}

func (s *sessionState) updateModel(id string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.model
	s.model = id
	return previous, previous != id
}

type toolState struct {
	mu sync.Mutex

	known  []string
	active []string
}

func (t *toolState) all() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.known...)
}

func (t *toolState) enabled() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.active...)
}

// setSets replaces both the known and the enabled tools, as a workflow type
// switch does.
func (t *toolState) setSets(known, active []string) {
	t.mu.Lock()
	t.known = append([]string(nil), known...)
	t.active = append([]string(nil), active...)
	t.mu.Unlock()
}

func (t *toolState) setEnabled(names []string) {
	t.mu.Lock()
	t.active = append([]string(nil), names...)
	t.mu.Unlock()
}

func (t *toolState) isEnabled(name string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Contains(t.active, name)
}

func (t *toolState) isKnown(name string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Contains(t.known, name)
}

type uiWaiters struct {
	seq  atomic.Uint64
	mu   sync.Mutex
	wait map[string]chan uiAnswer
}

func (u *uiWaiters) add(waiter chan uiAnswer) string {
	id := fmt.Sprintf("ui-%d", u.seq.Add(1))
	u.mu.Lock()
	u.wait[id] = waiter
	u.mu.Unlock()
	return id
}

func (u *uiWaiters) take(id string) chan uiAnswer {
	u.mu.Lock()
	defer u.mu.Unlock()
	waiter := u.wait[id]
	delete(u.wait, id)
	return waiter
}

// waiting says whether a question is open.
func (u *uiWaiters) waiting() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.wait) > 0
}

func (u *uiWaiters) forget(id string) {
	u.mu.Lock()
	delete(u.wait, id)
	u.mu.Unlock()
}

type permSeen struct {
	mu      sync.Mutex
	callIDs map[string]struct{}
}

func (p *permSeen) mark(callID string) {
	p.mu.Lock()
	p.callIDs[callID] = struct{}{}
	p.mu.Unlock()
}

func (p *permSeen) has(callID string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.callIDs[callID]
	return ok
}
