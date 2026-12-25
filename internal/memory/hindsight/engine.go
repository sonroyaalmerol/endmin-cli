package hindsight

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// Verdict is what one Check tells the caller before a tool call runs.
type Verdict struct {
	Notes  []string
	Refuse bool
}

// entry is one recent tool call in a session ring.
type entry struct {
	tool    string
	arg     string // normalized main argument, for matching history entries
	rawArg  string // main argument as called, for the hint text
	sig     string
	failed  bool
	count   int
	fixUsed bool // already mined into a fix lesson
}

type history struct {
	entries []entry
	// pending holds the rule IDs Check matched for a tool, consumed by that
	// call's Observe so help and retire counts follow the runtime outcome.
	pending map[string][]string
	noted   map[string]bool
}

// Engine checks tool calls against the learned rules and learns new ones from
// their outcomes. It serializes access to the store.
type Engine struct {
	mu       sync.Mutex
	store    *Store
	sessions map[string]*history
	now      func() time.Time
	lastErr  error
}

// Open loads the rules of one repository under the agent directory.
func Open(agentDir, repoID string) (*Engine, error) {
	store, err := Load(Path(agentDir, repoID))
	if err != nil {
		return nil, err
	}
	e := &Engine{store: store, sessions: map[string]*history{}, now: time.Now}
	e.store.now = func() time.Time { return e.now() }
	return e, nil
}

// Check matches a tool call against the enabled rules and returns at most one
// note, plus a refusal when the winning rule asks for it.
func (e *Engine) Check(session, tool string, args json.RawMessage) Verdict {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.store.Reload(); err != nil {
		// A broken or unreadable file keeps the rules already in memory.
		e.fail(err)
	}
	arg := argumentSignature(MainArg(tool, args))
	hist := e.session(session)
	hist.pending[tool] = nil
	var best *Rule
	for i := range e.store.rules {
		r := &e.store.rules[i]
		if !r.Enabled || r.Tool != tool || !e.store.match(r, arg) {
			continue
		}
		r.Hits++
		hist.pending[tool] = append(hist.pending[tool], r.ID)
		if best == nil || r.Seen > best.Seen || r.Seen == best.Seen && r.UpdatedAt.After(best.UpdatedAt) {
			best = r
		}
	}
	if best == nil {
		return Verdict{}
	}
	if best.Action != ActionRefuse {
		if hist.noted[best.ID] {
			return Verdict{}
		}
		if hist.noted == nil {
			hist.noted = make(map[string]bool)
		}
		hist.noted[best.ID] = true
	}
	note := "hindsight " + best.ID
	if best.Hint != "" {
		note += ": " + base.Head(best.Hint, maxNoteBytes)
	}
	return Verdict{Notes: []string{base.Head(note, maxNoteBytes)}, Refuse: best.Action == ActionRefuse}
}

// Observe records the outcome of a tool call and returns any warning notes the
// call just earned: a repeated identical failure or nothing.
func (e *Engine) Observe(session, tool string, args json.RawMessage, result string, failed bool) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	hist := e.session(session)
	dirty := false
	for _, id := range hist.pending[tool] {
		r := e.store.rule(id)
		if r == nil {
			continue
		}
		if !failed {
			r.Helped++
		}
		if r.Enabled && retired(r) && !r.UserSet {
			r.Enabled = false
			dirty = true
		}
	}
	delete(hist.pending, tool)

	raw := MainArg(tool, args)
	rawErr := ""
	if failed {
		rawErr = errorText(result)
	}
	if !Clean(raw) || failed && !Clean(rawErr) {
		e.saveIf(dirty)
		return nil
	}

	sig := ""
	if failed {
		sig = ErrorLine(result)
	}
	head := hist.push(entry{tool: tool, arg: argumentSignature(raw), rawArg: raw, sig: sig, failed: failed})
	var notes []string
	if failed && head.count >= repeatK {
		notes = append(notes, fmt.Sprintf("this call failed %d times with the same error (%s); change approach instead of retrying", head.count, sig))
		if head.count == repeatK {
			dirty = e.record(Rule{
				Tool:       tool,
				ArgPattern: ArgPattern(raw),
				Signature:  sig,
				Hint:       base.Head("same call failed repeatedly: "+sig, maxNoteBytes),
				Source:     SourceRepeat,
			}) || dirty
		}
	}
	if !failed {
		dirty = e.mineFix(hist, tool, raw) || dirty
	}
	e.saveIf(dirty)
	return notes
}

// Rules returns a copy of the stored rules, most recently updated first.
func (e *Engine) Rules() []Rule {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.store.Reload(); err != nil {
		e.fail(err)
	}
	return e.store.Rules()
}

// Set enables, disables or changes the action of a rule and saves the store.
func (e *Engine) Set(id string, enabled bool, action string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.store.Reload(); err != nil {
		e.fail(err)
	}
	if err := e.store.Set(id, enabled, action); err != nil {
		return err
	}
	return e.save()
}

// Delete removes a rule and saves the store.
func (e *Engine) Delete(id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.store.Reload(); err != nil {
		e.fail(err)
	}
	if err := e.store.Delete(id); err != nil {
		return err
	}
	return e.save()
}

// TakeErr returns and clears the last error a background save or reload hit,
// so the host can log it without Check and Observe growing an error result.
func (e *Engine) TakeErr() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	err := e.lastErr
	e.lastErr = nil
	return err
}

func (e *Engine) session(id string) *history {
	if e.sessions == nil {
		e.sessions = map[string]*history{}
	}
	h := e.sessions[id]
	if h == nil {
		h = &history{pending: map[string][]string{}}
		e.sessions[id] = h
	}
	return h
}

func (h *history) push(next entry) *entry {
	if n := len(h.entries); n > 0 {
		last := &h.entries[n-1]
		if last.tool == next.tool && last.arg == next.arg && last.sig == next.sig && last.failed == next.failed {
			last.count++
			last.rawArg = next.rawArg
			return last
		}
	}
	next.count = 1
	h.entries = append(h.entries, next)
	if len(h.entries) > ringSize {
		h.entries = h.entries[len(h.entries)-ringSize:]
	}
	return &h.entries[len(h.entries)-1]
}

// record folds a candidate lesson into the store and enables it once it has
// been seen promoteN times, unless the user edited it or it was retired. It
// reports whether the store changed enough to need a save.
func (e *Engine) record(cand Rule) bool {
	if cand.ID == "" {
		cand.ID = RuleID(cand.Tool, cand.ArgPattern, cand.Signature)
	}
	existing := e.store.rule(cand.ID)
	created := existing == nil
	prevHint := ""
	if existing != nil {
		prevHint = existing.Hint
	}
	if existing != nil && cand.Source == SourceRepeat && existing.Hint != "" {
		// A later repeat says less than the fix that worked, so keep the hint.
		cand.Hint = ""
	}
	stored := e.store.Upsert(cand)
	current := e.store.rule(stored.ID)
	if current == nil {
		return created
	}
	hintChanged := !created && current.Hint != prevHint
	if !current.Enabled && !current.UserSet && current.Seen >= promoteN && !retired(current) {
		current.Enabled = true
		return true
	}
	return created || hintChanged
}

// mineFix turns a success within fixWindow calls of an earlier failure on the
// same tool with another argument into a fix lesson.
func (e *Engine) mineFix(h *history, tool, raw string) bool {
	last := len(h.entries) - 1
	arg := h.entries[last].arg
	for i := last - 1; i >= 0 && i >= last-fixWindow; i-- {
		prev := &h.entries[i]
		if prev.fixUsed || !prev.failed || prev.tool != tool || prev.arg == arg || !sharedToken(prev.rawArg, raw) {
			continue
		}
		prev.fixUsed = true
		return e.record(Rule{
			Tool:       tool,
			ArgPattern: ArgPattern(prev.rawArg),
			Signature:  prev.sig,
			Hint:       base.Head(fmt.Sprintf("earlier `%s` failed with `%s`; instead this worked: `%s`", prev.rawArg, prev.sig, raw), maxNoteBytes),
			Source:     SourceFix,
		})
	}
	return false
}

func sharedToken(a, b string) bool {
	tokens := make(map[string]bool)
	for token := range strings.FieldsSeq(a) {
		tokens[token] = true
	}
	for token := range strings.FieldsSeq(b) {
		if tokens[token] {
			return true
		}
	}
	return false
}

func retired(r *Rule) bool {
	return r.Hits >= retireHits && r.Helped == 0
}

func (e *Engine) fail(err error) {
	if err != nil {
		e.lastErr = err
	}
}

func (e *Engine) save() error {
	if err := e.store.Save(); err != nil {
		e.fail(err)
		return err
	}
	return nil
}

func (e *Engine) saveIf(dirty bool) {
	if !dirty {
		return
	}
	if err := e.save(); err != nil {
		e.fail(err)
	}
}
