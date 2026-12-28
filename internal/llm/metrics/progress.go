package metrics

import (
	"hash/maphash"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const (
	ClassRead    = "read"
	ClassSearch  = "search"
	ClassEdit    = "edit"
	ClassCheck   = "check"
	ClassExecute = "execute"
	ClassOther   = "other"
)

const (
	RepeatDuplicate = "duplicate"
	RepeatRecovery  = "recovery"

	PhaseBeforeEdit = "before_edit"
	PhaseAfterEdit  = "after_edit"

	VerificationFresh     = "fresh"
	VerificationStale     = "stale"
	VerificationUnchecked = "unchecked"
)

const (
	maxTrackedUnits = 32
	maxSeenCalls    = 1024
)

func ToolClass(name string) string {
	switch name {
	case "read", "read_file", "ls", "get_symbols", "code_definition", "mem_artifact_read":
		return ClassRead
	case "grep", "grep_search", "glob_files", "find", "code_symbols", "code_callers", "code_callees", "code_references", "code_implementations", "code_dependency":
		return ClassSearch
	case "edit", "edit_file", "write", "apply_patch", "code_rename":
		return ClassEdit
	case "project_check":
		return ClassCheck
	case "run_program", "bash":
		return ClassExecute
	}
	return ClassOther
}

var inputSeed = maphash.MakeSeed()

func InputDigest(args string) uint64 { return maphash.String(inputSeed, args) }

func InputDigestBytes(args []byte) uint64 { return maphash.Bytes(inputSeed, args) }

type unitKey struct{ run, session string }

func unitKeyOf(scope CallScope) unitKey {
	if scope.RunID != "" {
		return unitKey{run: scope.RunID}
	}
	return unitKey{session: scope.SessionID}
}

type conversationKey struct {
	run, session, stage, role string
	worker                    uint64
}

func conversationOf(scope CallScope) conversationKey {
	if scope.Worker != 0 {
		return conversationKey{worker: scope.Worker}
	}
	if scope.SessionID != "" {
		return conversationKey{session: scope.SessionID}
	}
	return conversationKey{run: scope.RunID, stage: scope.Stage, role: scope.Role}
}

type seenCall struct {
	conversation conversationKey
	tool         string
	input        uint64
}

type unitProgress struct {
	lines       map[uint64]lineOwner
	started     time.Time
	edited      bool
	checked     bool
	unverified  bool
	recovered   bool
	costUSD     float64
	seen        map[seenCall]int
	compactions map[conversationKey]int
}

func (c *Collector) track(scope CallScope, now time.Time, update func(*unitProgress)) {
	unit := unitKeyOf(scope)
	if unit == (unitKey{}) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	progress := c.units[unit]
	if progress == nil {
		if len(c.units) >= maxTrackedUnits {
			clear(c.units)
		}
		progress = &unitProgress{started: now, seen: map[seenCall]int{}, compactions: map[conversationKey]int{}}
		c.units[unit] = progress
	}
	update(progress)
}

func (p *unitProgress) noteTool(scope CallScope, now time.Time, r *ToolRecord) {
	class := ToolClass(r.Name)
	succeeded := r.Status == ToolOK || r.Status == ""
	discovery := class == ClassRead || class == ClassSearch
	if discovery {
		r.Phase = PhaseBeforeEdit
		if p.edited {
			r.Phase = PhaseAfterEdit
		}
	}
	if !succeeded {
		return
	}
	p.measureOverlap(conversationOf(scope), r)
	if r.Verifies {
		p.noteCheck()
	}
	switch {
	case discovery && r.Input != 0:
		r.Repeat = p.noteSeen(seenCall{conversation: conversationOf(scope), tool: r.Name, input: r.Input})
	case class == ClassEdit:
		if !p.edited {
			r.FirstEdit, r.SinceStart = true, now.Sub(p.started)
		}
		p.edited, p.unverified = true, true
		clear(p.seen)
	case class == ClassExecute:
		clear(p.seen)
	}
}

func (p *unitProgress) noteSeen(call seenCall) string {
	generation := p.compactions[call.conversation]
	earlier, seen := p.seen[call]
	if !seen && len(p.seen) >= maxSeenCalls {
		clear(p.seen)
	}
	p.seen[call] = generation
	switch {
	case !seen:
		return ""
	case earlier != generation:
		return RepeatRecovery
	default:
		return RepeatDuplicate
	}
}

func (p *unitProgress) noteCheck() {
	p.checked, p.unverified = true, false
}

func (p *unitProgress) noteEvent(r *HarnessEvent) {
	switch r.Kind {
	case EventCheck:
		if r.Subject == CheckPassed {
			p.noteCheck()
		}
	case EventVerdict:
		p.recovered = p.recovered || r.Subject == string(spec.VerdictRecover)
	case EventHandoffAccepted:
		p.recovered = p.recovered || r.Subject == string(spec.OutcomeBlocked)
		r.Verification = p.verification()
	case EventRunFinished:
		r.Recovered, r.CostUSD = p.recovered, p.costUSD
	}
}

func (p *unitProgress) verification() string {
	switch {
	case !p.edited:
		return ""
	case !p.unverified:
		return VerificationFresh
	case p.checked:
		return VerificationStale
	default:
		return VerificationUnchecked
	}
}

func (c *Collector) forget(scope CallScope) {
	c.mu.Lock()
	delete(c.units, unitKeyOf(scope))
	c.mu.Unlock()
}
