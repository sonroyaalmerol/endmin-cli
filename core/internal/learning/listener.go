// Package learning collects requests that may guide future sessions.
package learning

import (
	"regexp"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

const (
	heardBytes    = 4 << 10 // of one message
	heardMessages = 8       // of one turn
)

var (
	// cues are how people say that something is meant to last, also within a
	// task.
	cues = regexp.MustCompile(`(?i)\b(always|never|from now on|in (the )?future|going forward|every time|by default|prefer|remember|don'?t|do not|stop \w+ing|make sure|should(n'?t)?|must(n'?t)?|i (want|like|hate|expect|need)|we (use|never|always)|instead|rather|too \w+|looks?|feels?|better|like (this|that|before))\b`)
	// passing is a question, or a task that says nothing beside it.
	passing = regexp.MustCompile(`(?is)^\W*((ok(ay)?|yes|yeah|now|then|and|also|please|can you|could you|let'?s)\b\W*)*((what|why|how|when|where|who|which|is|are|does|do|did|can|could|will|was|were)\b|(add|apply|build|bump|change|check|clean|continue|create|debug|delete|deploy|do it|explain|find|finish|fix|go (on|ahead)|implement|install|investigate|list|look|make|merge|move|open|proceed|push|read|redo|refactor|release|remove|rename|restart|retry|revert|review|run|search|show|ssh|start|stop|tell|test|try|undo|update|upgrade|write)\b)`)
)

// MayLast is the rule that finds what may be worth remembering: all but plain
// questions and tasks. It finds too much, which the models strike out.
func MayLast(text string) bool { return cues.MatchString(text) || !passing.MatchString(text) }

// Listener keeps what the user said in the turn.
type Listener struct {
	mu    sync.Mutex
	heard []string
	busy  bool
}

func (l *Listener) Hear(text string) {
	text = strings.TrimSpace(text)
	// A command is for the harness, and a word or two hold no rule.
	if len(text) < 12 || strings.HasPrefix(text, "/") {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.heard) < heardMessages {
		l.heard = append(l.heard, base.ClipBytes(text, heardBytes))
	}
}

// take returns what was heard, for one caller at a time; none while another
// works.
func (l *Listener) Take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.busy || len(l.heard) == 0 {
		return nil
	}
	heard := l.heard
	l.heard, l.busy = nil, true
	return heard
}

func (l *Listener) Done() {
	l.mu.Lock()
	l.busy = false
	l.mu.Unlock()
}
