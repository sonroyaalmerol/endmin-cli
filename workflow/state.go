package workflow

import (
	"fmt"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
)

type runQueue struct {
	mu sync.Mutex

	items      []queueItem
	wake       chan struct{}
	prompting  bool
	idle       chan struct{}
	closed     bool
	aborted    bool
	terminate  bool
	violation  bool
	active     *agent.Session
	lastStop   string
	sent       []string
	governance []string
	notice     string
	guardHits  int
	tools      int
}

func (q *runQueue) push(item queueItem) {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return
	}
	if !item.governance && !item.steer {
		q.items = append(q.items, item)
	} else {
		q.items = append([]queueItem{item}, q.items...)
	}
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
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

func (q *runQueue) abort() (*agent.Session, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.items = nil
	if !q.prompting {
		return q.active, false
	}
	q.aborted = true
	return q.active, true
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

func (q *runQueue) pending() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items)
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
	q.mu.Unlock()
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
	entries []endmin.Entry
	stage   int
	live    bool
	mode    string
	model   string
	effort  string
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

func (s *sessionState) state() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := State{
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

func (s *sessionState) entriesCopy() []endmin.Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.entries)
}

func (s *sessionState) appendEntry(entry endmin.Entry) {
	s.mu.Lock()
	s.entries = append(s.entries, entry)
	s.mu.Unlock()
}

func (s *sessionState) store(entries []endmin.Entry, stage int, live bool) {
	s.mu.Lock()
	s.entries = slices.Clone(entries)
	s.stage = stage
	s.live = live
	s.mode = modeForStage(stage, live)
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
	return s.effort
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
	return s.model, s.effort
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

func (s *sessionState) strict() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.live && s.stage < endmin.StageExecute
}

func (s *sessionState) forbids(kind string) bool {
	s.mu.Lock()
	live := s.live
	stage := s.stage
	s.mu.Unlock()
	if !live || stage >= endmin.StageExecute {
		return false
	}
	return writeKind(kind)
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
