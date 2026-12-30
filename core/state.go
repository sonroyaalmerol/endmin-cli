package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/away"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/conversation"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/requests"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/runs"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/telemetry"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/git/snapshots"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/classifier"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	otelmetrics "github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics/otel"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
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
	activity.Leases = len(h.leases.Held())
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

type uiAnswer struct {
	value string
	ok    bool
	// byModel says the model chose it while the user was away.
	byModel bool
}

// closeStores closes the stores the host opened itself.
func (h *Host) closeStores() error {
	var err error
	if h.mem != nil && h.memOwned {
		err = h.mem.Close()
	}
	if h.metricsOpened {
		err = errors.Join(err, h.metricsStore.Close())
	}
	return err
}

// openMetrics gives the host the collector its model, tool and cache records
// go to, creating one backed by the host's own run store when the caller
// supplies none. A caller-provided collector stays owned by the caller.
func (h *Host) openMetrics() {
	if h.opts.Metrics != nil {
		h.metrics = h.opts.Metrics
		return
	}
	h.metricsStore = workflow.New(h.opts.AgentDir, nil)
	h.metricsOpened = true
	h.metrics = metrics.NewCollector(metrics.WithPricing(h.opts.Pricing), metrics.WithRunWriter(h.metricsStore))
}

// Metrics returns the collector that records token, cost and runtime telemetry.
func (h *Host) Metrics() *metrics.Collector {
	if h == nil {
		return nil
	}
	return h.metrics
}

func (h *Host) recorder() metrics.Recorder {
	return otelmetrics.WrapRecorder(h.metrics, h.tracerProvider)
}

func (h *Host) openMemory(ctx context.Context) error {
	h.repeats = h.newRepeats(ctx)
	if h.opts.Memory != nil {
		// A caller-provided store stays owned by the caller: the host must not
		// close a handle it did not open.
		h.mem = h.opts.Memory
		h.memRepo = h.mem.Repo()
		return nil
	}
	identity, err := memory.ResolveRepoID(ctx, h.opts.Cwd)
	if err != nil {
		h.log.Warn("workflow: resolve the repository identity; repo memory is unavailable", "error", err)
	} else {
		h.memRepo = identity
	}
	store, err := memory.Open(ctx, h.opts.AgentDir, h.memRepo)
	if err != nil {
		h.log.Warn("workflow: open persistent memory; memory tools are unavailable this session", "error", err)
		return nil
	}
	store.SetEmbedder(h.opts.Embedder)
	h.mem = store
	h.memOwned = true
	return nil
}

// memoryStore is the host's persistent memory, or nil when it could not open.
func (h *Host) memoryStore() *memory.Store {
	return h.mem
}

type uiNotify struct {
	Level   string `json:"level"`
	Message string `json:"message"`
}

type uiStatus struct {
	Key  string `json:"key"`
	Text string `json:"text"`
}

type uiWidget = runs.Widget

type uiRequest struct {
	RequestID string   `json:"requestId"`
	Kind      string   `json:"kind"`
	Title     string   `json:"title"`
	Options   []string `json:"options,omitempty"`
	Content   string   `json:"content,omitempty"`
	// Other lets the user type an answer instead of picking an option.
	Other bool `json:"other,omitempty"`
	// Cursor is the option a select starts on; empty is the first.
	Cursor string `json:"cursor,omitempty"`
	// Sensitive is set for a question that shows a secret: a frontend shows
	// it, and keeps nothing of it once it is answered.
	Sensitive bool `json:"sensitive,omitempty"`
}

func (h *Host) Notify(level, message string) {
	h.emit(EventUINotify, h.SessionID(), uiNotify{Level: level, Message: message})
}

func (h *Host) SetStatus(key, text string) {
	h.emit(EventUIStatus, h.SessionID(), uiStatus{Key: key, Text: text})
}

func (h *Host) SetWidget(key string, lines []string) {
	h.emit(EventUIWidget, h.SessionID(), uiWidget{Key: key, Lines: append([]string(nil), lines...)})
}

// WorkerActivity streams one live step of a worker run to the UI.
func (h *Host) WorkerActivity(activity worker.Activity) {
	h.vitals.Worker(activity)
	h.emit(EventWorkerActivity, h.SessionID(), activity)
}

func (h *Host) HasUI() bool {
	return h.opts.HasUI
}

func (h *Host) Select(ctx context.Context, title string, options []string) (string, bool) {
	return h.selectAt(ctx, title, options, "")
}

// selectAt is Select starting on the option cursor, so a list asked again
// after a pick stays where the user was.
func (h *Host) selectAt(ctx context.Context, title string, options []string, cursor string) (string, bool) {
	if !h.opts.HasUI {
		return "", false
	}
	answer, ok := h.requestUI(ctx, uiSelect, func(id string) uiRequest {
		return uiRequest{RequestID: id, Kind: uiSelect, Title: title, Options: append([]string(nil), options...), Cursor: cursor, Sensitive: ctx.Value(aboutSecret{}) != nil}
	})
	if !ok {
		return "", false
	}
	return answer.value, answer.ok
}

func (h *Host) Editor(ctx context.Context, title, content string) {
	if !h.opts.HasUI {
		return
	}
	h.requestUI(ctx, "editor", func(id string) uiRequest {
		return uiRequest{RequestID: id, Kind: "editor", Title: title, Content: content}
	})
}

func (h *Host) requestUI(ctx context.Context, kind string, build func(id string) uiRequest) (uiAnswer, bool) {
	defer base.Waiting(ctx)()
	timer := time.NewTimer(h.opts.UITimeout)
	defer timer.Stop()
	for {
		if ctx.Err() != nil {
			return uiAnswer{}, false
		}
		if h.answersItself(ctx) {
			answer, ok := h.answerForUser(ctx, build(""))
			if ok || h.Away() || ctx.Err() != nil {
				return answer, ok
			}
			// The user came back before the model chose: they answer.
			continue
		}
		var leaves <-chan struct{}
		if ctx.Value(forUser{}) == nil {
			leaves = h.begins()
		}
		waiter := make(chan uiAnswer, 1)
		id := h.ui.add(waiter)
		start := time.Now()
		h.emit(EventUIRequest, h.SessionID(), build(id))
		waited := func() {
			if h.metrics != nil {
				h.recorder().RecordEvent(h.metricsCtx(ctx), metrics.HarnessEvent{Kind: metrics.EventUserWait, Subject: kind, Duration: time.Since(start)})
			}
		}
		select {
		case <-leaves:
			waited()
			h.dropUI(id)
			answer, ok := h.answerForUser(ctx, build(id))
			if ok || h.Away() || ctx.Err() != nil {
				return answer, ok
			}
		case answer := <-waiter:
			waited()
			h.vitals.Sign()
			h.forgetUI(id)
			return answer, true
		case <-timer.C:
			waited()
			h.dropUI(id)
			return uiAnswer{}, false
		case <-ctx.Done():
			waited()
			h.dropUI(id)
			return uiAnswer{}, false
		}
	}
}

// uiResolved says a question needs no answer any more.
type uiResolved struct {
	RequestID string `json:"requestId"`
}

// dropUI takes a question off the screen that nobody answered.
func (h *Host) dropUI(id string) {
	h.forgetUI(id)
	h.emit(EventUIResolved, h.SessionID(), uiResolved{RequestID: id})
}

func (h *Host) forgetUI(id string) {
	h.ui.forget(id)
}

func (h *Host) answerForUser(ctx context.Context, request uiRequest) (uiAnswer, bool) {
	asked := away.Asked{Title: request.Title, AboutSecret: ctx.Value(aboutSecret{}) != nil, NeedsSecret: request.Kind == uiSecret}
	if request.Kind == uiSelect {
		asked.Options = request.Options
	}
	value, ok := h.away.Answer(ctx, asked)
	return uiAnswer{value: value, ok: ok, byModel: ok}, ok
}

type gitHost struct{ *Host }

func (g gitHost) Recorded(ctx context.Context) *snapshots.Workspace { return g.changes.Recorded(ctx) }

func (g gitHost) AskOpen(show func()) { g.changes.AskOpen(show) }

func (g gitHost) Note(text string) { g.addNote(text) }

func (g gitHost) Queue(do func(ctx context.Context) error) {
	g.enqueue(conversation.Item{Do: do})
}

func (h *Host) requestGitInit() {
	h.spawn(func() {
		if !h.changes.BeginAsk() {
			return
		}
		defer h.changes.EndAsk()
		err := requests.GitInit(askUser(h.driverCtx), gitHost{h})
		switch {
		case err == nil || h.driverCtx.Err() != nil:
		case errors.Is(err, snapshots.ErrRepository):
			h.Notify(LevelInfo, requests.GitInitAlready)
		case errors.Is(err, snapshots.ErrNotScanned):
			h.Notify(LevelWarning, requests.GitInitLarge)
		default:
			h.emitError(h.SessionID(), "/"+CmdGitInit+": "+err.Error())
		}
	})
}

func (h *Host) requestSecrets() {
	if !h.HasUI() {
		h.emitError(h.SessionID(), "/"+CmdSecrets+" needs someone to answer")
		return
	}
	if !h.reviewing.CompareAndSwap(false, true) {
		return
	}
	if !h.spawn(func() {
		defer h.reviewing.Store(false)
		h.vault.Review(askUser(h.driverCtx))
	}) {
		h.reviewing.Store(false)
	}
}

type operator struct{ *Host }

func (o operator) Select(ctx context.Context, title string, options []string) (string, bool) {
	return o.Host.Select(context.WithValue(ctx, aboutSecret{}, true), title, options)
}

func (o operator) AskSecret(ctx context.Context, title string) (string, bool) {
	answer, ok := o.requestUI(ctx, uiSecret, func(id string) uiRequest {
		return uiRequest{RequestID: id, Kind: uiSecret, Title: title}
	})
	return answer.value, ok && answer.ok
}

func (o operator) ClassifySecrets(ctx context.Context, cases []secrets.Case) ([]secrets.Ruling, error) {
	return requests.ClassifySecrets(ctx, classifier.NewScopeChecker(o.opts.Models, o.Host), cases)
}

func (o operator) Go(fn func(ctx context.Context)) bool {
	return o.spawn(func() { fn(o.driverCtx) })
}

func newVault(h *Host) *secrets.Keeper {
	return requests.NewVault(operator{h}, h.opts.AgentDir, h.log, h.models().Providers, h.opts.Secrets)
}

func (h *Host) asksForSecrets(ctx context.Context, text string) bool {
	return requests.AsksForSecrets(ctx, classifier.NewScopeChecker(h.models(), h), text)
}

func (h *Host) keepSecretsOutOfChat(reply string) {
	if len(conversation.SecretAsks(reply)) == 0 {
		return
	}
	h.spawn(func() {
		if h.asksForSecrets(h.driverCtx, reply) {
			h.enqueue(conversation.Item{Text: requests.SecretsInChat, Governance: true})
		}
	})
}

type undoAdapter struct{ h *Host }

func (a undoAdapter) Cwd() string { return a.h.opts.Cwd }

func (a undoAdapter) AgentDir() string { return a.h.opts.AgentDir }

func (a undoAdapter) Env() []string { return a.h.opts.Env }

func (a undoAdapter) WorkDirs() []string { return a.h.workDirs() }

func (a undoAdapter) Log() *slog.Logger { return a.h.log }

func (a undoAdapter) Spawn(fn func()) bool { return a.h.spawn(fn) }

func (a undoAdapter) ToolKnown(name string) bool { return a.h.toolKnown(name) }

func (a undoAdapter) DriverChanged(ctx context.Context, tool string, args json.RawMessage, changed []string) ([]string, string) {
	input, err := decodeInput(args)
	if err != nil {
		input = nil
	}
	return a.h.driver.Changed(ctx, adapter.ToolCallEvent{ToolName: workspaceCanonical(tool), Input: input}, changed)
}

func (a undoAdapter) Notify(level, message string) { a.h.Notify(level, message) }

func (a undoAdapter) SessionID() string { return a.h.SessionID() }

func (a undoAdapter) LastRequest() (string, string, bool) {
	req := a.h.lastRequest.Load()
	if req == nil {
		return "", "", false
	}
	return req.id, req.text, true
}

func (a undoAdapter) HasUI() bool { return a.h.HasUI() }

func (a undoAdapter) Select(ctx context.Context, title string, options []string) (string, bool) {
	return a.h.Select(ctx, title, options)
}

func (a undoAdapter) Busy() bool { return a.h.queue.Busy() || a.h.jobs.Pending() != nil }

func (a undoAdapter) Editor(ctx context.Context, title, content string) {
	a.h.Editor(ctx, title, content)
}

func (a undoAdapter) Enqueue(fn func(context.Context) error) {
	a.h.enqueue(conversation.Item{Do: fn})
}

func (a undoAdapter) AddNote(text string) { a.h.addNote(text) }

func (a undoAdapter) EmitError(sessionID, message string) { a.h.emitError(sessionID, message) }

func (a undoAdapter) UserContext() context.Context { return askUser(a.h.driverCtx) }

func (h *Host) addNote(text string) { h.away.AddNote(text) }

func (h *Host) takeNotes() string { return h.away.TakeNotes() }

type awayAdapter struct{ h *Host }

func (a awayAdapter) Notify(level, message string) { a.h.Notify(level, message) }

func (a awayAdapter) SetStatus(key, text string) { a.h.SetStatus(key, text) }

func (a awayAdapter) Select(ctx context.Context, title string, options []string) (string, bool) {
	return a.h.Select(ctx, title, options)
}

func (a awayAdapter) Complete(ctx context.Context, req spec.CompleteRequest) (spec.CompleteResponse, error) {
	return a.h.Complete(ctx, req)
}

func (a awayAdapter) Cwd() string { return a.h.Cwd() }

func (a awayAdapter) Conversation() string { return a.h.stack.log.Render() }

func (a awayAdapter) LastRequest() (string, bool) {
	if asked := a.h.lastRequest.Load(); asked != nil {
		return asked.text, true
	}
	return "", false
}

func (a awayAdapter) Models() []string { return a.h.leadList() }

func (a awayAdapter) CurrentModel() string { return a.h.Current().ModelKey() }

func (a awayAdapter) Idle() bool { return a.h.queue.IsIdle() }

func (a awayAdapter) Spawn(fn func(ctx context.Context)) {
	a.h.spawn(func() { fn(a.h.driverCtx) })
}

func (a awayAdapter) RespondPermission(requestID, option string) {
	for _, hr := range a.h.runtimes.All() {
		if rt := hr.runtime(); rt != nil && rt.RespondPermission(requestID, option) == nil {
			return
		}
	}
}

func (a awayAdapter) Nudge(text string) {
	a.h.enqueue(conversation.Item{Text: text, Governance: true})
}

func (h *Host) Away() bool {
	return h.away.On()
}

func (h *Host) begins() <-chan struct{} {
	return h.away.Begins()
}

type (
	forUser     struct{}
	aboutSecret struct{}
)

func askUser(ctx context.Context) context.Context { return context.WithValue(ctx, forUser{}, true) }

func (h *Host) answersItself(ctx context.Context) bool {
	return ctx.Value(forUser{}) == nil && h.Away()
}

func (h *Host) requestAway(args string) {
	next, err := away.Parse(args, away.Command{On: h.Away(), Limit: h.awayRisk()})
	if err != nil {
		h.Notify(LevelWarning, away.Usage)
		return
	}
	h.away.Switch(next.On, next.Limit)
}

func (h *Host) awayRisk() risk.Level {
	if h.opts.AwayRisk != nil {
		if level, err := risk.Parse(h.opts.AwayRisk()); err == nil {
			return level
		}
	}
	return risk.High
}

// restoreAway puts a session back in the mode it was in. The user knows it, so
// only the status says it.
func (h *Host) restoreAway(args string) {
	if next, err := away.Parse(args, away.Command{Limit: h.awayRisk()}); err == nil && next.On {
		h.away.Restore(next.Limit)
	}
}
