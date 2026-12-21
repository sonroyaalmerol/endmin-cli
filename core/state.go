package core

import (
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/telemetry"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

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
	// pool is the lead pool the open session was started from; a turn that
	// finds the pool changed in the settings moves the session onto it.
	pool []string
	pin  string
	// seats are the model and pin of each session that is not in front,
	// home's or a workflow's, by its type.
	seats   map[string]seat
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
			s.takeModelLocked(models.CurrentModelID)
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

// effortLocked is the run's own level, else the one the model's pool entry
// names, else the default.
func (s *sessionState) effortLocked() string {
	if s.effort != "" {
		return s.effort
	}
	if _, effort := splitEntry(s.model); effort != "" {
		return effort
	}
	if s.effortNow != nil {
		return s.effortNow()
	}
	return ""
}

// splitEntry splits a pool entry into the model an agent reports for it and
// the effort it names: zai/glm-5.4:high, or an agy effort variant such as
// gemini-4-neon-high.
func splitEntry(model string) (base, effort string) {
	if base, effort := spec.SplitEffort(model); effort != "" {
		return base, effort
	}
	if spec.IsAntigravity(model) {
		return spec.SplitAgyEffort(model)
	}
	return model, ""
}

// ownEffort is the level the run set itself, if any.
func (s *sessionState) ownEffort() string {
	s.mu.Lock()
	defer s.mu.Unlock()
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
	// A new choice supersedes a switch queued for the next turn.
	if s.pending != "" && s.current != nil {
		s.model = s.current.Model()
		s.pending = ""
	}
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
	s.takeModelLocked(id)
	return previous, previous != s.model
}

// takeModelLocked takes id as the model the agent runs, keeping the entry the
// run chose when id is that entry without its effort.
func (s *sessionState) takeModelLocked(id string) {
	if s.model == id {
		return
	}
	if base, _ := splitEntry(s.model); base != id {
		s.model = id
	}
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

type Activity struct {
	Busy           bool        `json:"busy"`
	WaitingForUser bool        `json:"waitingForUser,omitempty"`
	Doing          string      `json:"doing,omitempty"`
	LastSign       time.Time   `json:"lastSign,omitzero"`
	Usage          Usage       `json:"usage"`
	Cache          Cache       `json:"cache"`
	Models         ModelStatus `json:"models"`
	Workflow       string      `json:"workflow,omitempty"`
	Stage          string      `json:"stage,omitempty"`
	// Stack is home and the workflows called on top of it, the one in
	// front last; empty while home is alone.
	Stack []StackFrame `json:"stack,omitempty"`
	// Leases is how many leases the harness keeps.
	Leases int `json:"leases,omitempty"`
}

func (a Activity) Quiet(now time.Time) time.Duration {
	if !a.Busy || a.WaitingForUser || a.LastSign.IsZero() {
		return 0
	}
	return max(now.Sub(a.LastSign), 0)
}

func (h *Host) Activity() Activity {
	job := h.jobs.Pending()
	activity := Activity{Busy: h.queue.Busy() || job != nil, LastSign: h.vitals.LastSign()}
	activity.Models = h.modelStatus()
	activity.Workflow = h.driver.TypeName()
	activity.Stage = stageLabel(h.sess.stageInfo())
	if frames := h.stackFrames(); len(frames) > 1 {
		activity.Stack = frames
	}
	activity.Leases = len(h.heldLeases())
	activity.Usage, activity.Cache = h.meter.Status(activity.Busy, time.Now())
	activity.Usage.Window = h.contextWindow(activity.Models.Current)
	if !activity.Busy {
		return activity
	}
	activity.WaitingForUser = h.ui.waiting()
	if job != nil {
		activity.Doing = h.vitals.Doing()
		if activity.Doing == "" {
			activity.Doing = job.Tool
			if text, at := job.Status(); text != "" {
				activity.Doing += " · " + text
				if at.After(activity.LastSign) {
					activity.LastSign = at
				}
			}
		}
	}
	return activity
}

// Busy is Activity().Busy without the rest, for who asks on every event.
func (h *Host) Busy() bool { return h.queue.Busy() || h.jobs.Pending() != nil }

func (h *Host) WorkerAlive() { h.vitals.Sign() }

func (r *Run) Activity() Activity {
	activity := r.host.Activity()
	if at := r.runtimeSigns.LastSign(); at.After(activity.LastSign) {
		activity.LastSign = at
	}
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed {
		activity.Busy = false
	}
	return activity
}

func (r *Run) Busy() bool {
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	return !closed && r.host.Busy()
}

const EventSessionStatus agent.EventType = "session_status"

type Usage = telemetry.Usage
type Cache = telemetry.Cache

const statusEvery = 500 * time.Millisecond

type statusSender struct {
	mu      sync.Mutex
	pending *time.Timer
	cold    *time.Timer
	last    time.Time
	closed  bool
}

func (h *Host) statusChanged() {
	s := &h.status
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.pending != nil {
		return
	}
	wait := max(statusEvery-time.Since(s.last), 0)
	s.pending = time.AfterFunc(wait, func() { h.spawn(h.sendStatus) })
}

func (h *Host) sendStatus() {
	s := &h.status
	s.mu.Lock()
	s.pending = nil
	s.last = time.Now()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return
	}
	h.emit(EventSessionStatus, h.SessionID(), h.Activity())
	if expiry := h.meter.Expiry(); expiry.After(time.Now()) {
		s.mu.Lock()
		if !s.closed {
			if s.cold != nil {
				s.cold.Stop()
			}
			s.cold = time.AfterFunc(time.Until(expiry)+time.Second, h.statusChanged)
		}
		s.mu.Unlock()
	}
}

func (h *Host) stopStatus() {
	s := &h.status
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for _, timer := range []*time.Timer{s.pending, s.cold} {
		if timer != nil {
			timer.Stop()
		}
	}
}

// seat is the model a session in front ran on and the one pinned for it.
type seat struct{ model, pin string }

// moveSeat keeps the model and pin of from's session and takes up to's: the
// one it had before, or none, so its own pool leads.
func (s *sessionState) moveSeat(from, to string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seats == nil {
		s.seats = map[string]seat{}
	}
	s.seats[from] = seat{model: s.model, pin: s.pin}
	next := s.seats[to]
	delete(s.seats, to)
	s.model, s.pin, s.pool, s.first = next.model, next.pin, nil, ""
}

func (s *sessionState) forgetSeat(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.seats, name)
}
