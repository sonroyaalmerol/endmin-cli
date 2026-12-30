// Package repeat tells a model that it is making a call that already failed or
// found nothing, so that it changes its approach instead of going in circles.
package repeat

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
)

// Guard follows the calls of sessions, each by its own name. A nil Guard
// warns of nothing.
type Guard struct {
	// WorkspaceRevision names the state of the project's files: a search that
	// found nothing is worth another try once they changed.
	WorkspaceRevision func() string

	mu       sync.Mutex
	sessions map[string]*history
}

type failure struct {
	tool  string
	arg   string
	sig   string
	count int
}

type history struct {
	seen []observation
	last failure
}

// Observe notes how a call ended and returns what to tell the model of it.
func (g *Guard) Observe(session, tool string, args json.RawMessage, result string, failed bool) []string {
	if g == nil {
		return nil
	}
	latest := outcome{tool: tool, result: result, failed: failed}
	kind := latest.transient()
	revision := ""
	if kind != noTransient && kind != unchangedRead && g.WorkspaceRevision != nil {
		revision = g.WorkspaceRevision()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	hist := g.session(session)
	notes := hist.warn(latest, kind, revision, args)
	if !failed {
		hist.last = failure{}
		return notes
	}
	raw := mainArg(args)
	if !clean(raw) || !clean(errorText(result)) {
		return notes
	}
	next := failure{tool: tool, arg: argumentSignature(raw), sig: errorLine(result), count: 1}
	if last := hist.last; last.tool == next.tool && last.arg == next.arg && last.sig == next.sig {
		next.count += last.count
	}
	hist.last = next
	if next.count >= repeatedFailures {
		notes = append(notes, fmt.Sprintf("this call failed %d times with the same error (%s); change approach instead of retrying", next.count, next.sig))
	}
	return notes
}

// Forget drops what the guard remembers of a session that ended.
func (g *Guard) Forget(session string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.sessions, session)
}

func (g *Guard) session(id string) *history {
	if g.sessions == nil {
		g.sessions = map[string]*history{}
	}
	h := g.sessions[id]
	if h == nil {
		h = &history{}
		g.sessions[id] = h
	}
	return h
}

// Block is how the model reads notes, after the result they belong to.
func Block(notes []string) string {
	return "<harness-note>\n" + strings.Join(notes, "\n") + "\n</harness-note>"
}
