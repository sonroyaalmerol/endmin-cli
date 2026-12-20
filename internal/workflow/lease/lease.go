// Package lease is something a workflow starts for a while, such as a
// database for its tests, together with how to stop it and when. The model
// says all of that once, when it starts it; the harness starts it, keeps
// it, and stops it itself once one of its conditions holds or the user
// stops it. A lease may also say when the run that holds it should stop it,
// which only that run's model can tell; the harness tells that model so,
// and its conditions still end the lease when the model never does.
package lease

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// The tools a session starts and stops leases with.
const (
	StartTool = "lease_start"
	StopTool  = "lease_stop"
)

// Kind is a kind of condition that ends a lease.
type Kind string

const (
	// RunEnds holds once the run named ends.
	RunEnds Kind = "run_ends"
	// Home holds once every workflow ended and home has the conversation.
	Home Kind = "home"
	// ConversationCloses holds once the conversation is closed.
	ConversationCloses Kind = "conversation_closes"
	// After holds once the minutes named have passed since the start.
	After Kind = "after"
)

// Kinds are the kinds a model may name, in the order a prompt lists them.
var Kinds = []Kind{RunEnds, Home, ConversationCloses, After}

// The runs a model may name in a RunEnds condition besides a run's id.
const (
	Self   = "self"
	Caller = "caller"
)

// Condition is one thing that ends a lease.
type Condition struct {
	Kind    Kind   `json:"kind"`
	Run     string `json:"run,omitempty"`
	Minutes int    `json:"minutes,omitempty"`
}

func (c Condition) String() string {
	switch c.Kind {
	case RunEnds:
		return "run " + c.Run + " ends"
	case Home:
		return "every workflow has ended"
	case ConversationCloses:
		return "the conversation closes"
	case After:
		return fmt.Sprintf("%d minutes have passed", c.Minutes)
	}
	return string(c.Kind)
}

// Spec is a lease as a model asks for it.
type Spec struct {
	What   string `json:"what"`
	Target string `json:"target,omitempty"`
	Start  string `json:"start"`
	// Ready is a command that exits 0 once what Start started is ready.
	Ready string `json:"ready,omitempty"`
	Stop  string `json:"stop"`
	// Gone is a command that exits 0 once what Stop stopped is gone.
	Gone  string      `json:"gone,omitempty"`
	Until []Condition `json:"until,omitempty"`
	// StopWhen is when the run holding the lease should stop it, in words,
	// for something only its model can judge, such as "once the
	// integration tests pass".
	StopWhen string `json:"stop_when,omitempty"`
}

// Lease is a lease the harness started and keeps.
type Lease struct {
	ID string `json:"id"`
	Spec
	// Workflow and Run started it.
	Workflow string `json:"workflow"`
	Run      string `json:"run,omitempty"`
	// Holder is the run it is for, told StopWhen; empty is home.
	Holder  string    `json:"holder,omitempty"`
	Started time.Time `json:"started"`
}

const (
	errWhat     = "what must say what is started and where"
	errStart    = "start must be the command that starts it"
	errStop     = "stop must be the command that stops it"
	errKindFmt  = "until: unknown kind %q: use one of %s"
	errRunFmt   = "until: run_ends needs run: %s, %s, or the id of a run in this conversation"
	errMinutes  = "until: after needs minutes, more than zero"
	errSameStop = "stop must differ from start"
)

// Check says what is wrong with s before anything runs.
func (s Spec) Check() error {
	switch {
	case strings.TrimSpace(s.What) == "":
		return errors.New(errWhat)
	case strings.TrimSpace(s.Start) == "":
		return errors.New(errStart)
	case strings.TrimSpace(s.Stop) == "":
		return errors.New(errStop)
	case strings.TrimSpace(s.Stop) == strings.TrimSpace(s.Start):
		return errors.New(errSameStop)
	}
	for _, c := range s.Until {
		switch c.Kind {
		case RunEnds:
			if strings.TrimSpace(c.Run) == "" {
				return fmt.Errorf(errRunFmt, Self, Caller)
			}
		case After:
			if c.Minutes <= 0 || int64(c.Minutes) > (1<<63-1)/int64(time.Minute) {
				return errors.New(errMinutes)
			}
		case Home, ConversationCloses:
		default:
			names := make([]string, len(Kinds))
			for i, k := range Kinds {
				names[i] = string(k)
			}
			return fmt.Errorf(errKindFmt, c.Kind, strings.Join(names, ", "))
		}
	}
	return nil
}

// Holder is the run a lease started by self is for: the run that called
// self when one did, else self.
func Holder(self, caller string, called bool) string {
	if called {
		return caller
	}
	return self
}

// Resolve names the runs self and caller stand for: self is the run that
// starts the lease, caller the run that called it. Home ends no run, so a
// condition on it holds when the conversation closes. With no condition, or
// with StopWhen, which a model may never act on, the lease also ends with
// the run it is for; closing the conversation ends every lease.
func (s Spec) Resolve(self, caller string, called bool) Spec {
	until := s.Until
	if len(until) == 0 || strings.TrimSpace(s.StopWhen) != "" {
		run := Self
		if called {
			run = Caller
		}
		until = append(slices.Clone(until), Condition{Kind: RunEnds, Run: run})
	}
	out := make([]Condition, 0, len(until))
	for _, c := range until {
		if c.Kind == RunEnds {
			c.Run = strings.TrimSpace(c.Run)
			switch c.Run {
			case Self:
				c.Run = self
			case Caller:
				c.Run = caller
			}
			if c.Run == "" {
				c = Condition{Kind: ConversationCloses}
			}
		}
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	s.Until = out
	if strings.TrimSpace(s.Target) == "" {
		s.Target = "local"
	}
	return s
}

// Event is something that happened that may end leases.
type Event struct {
	Kind Kind
	// Run is the run that ended, for RunEnds.
	Run string
	Now time.Time
}

// EndsOn says whether ev ends l, and by which condition.
func (l Lease) EndsOn(ev Event) (Condition, bool) {
	for _, c := range l.Until {
		if c.Kind != ev.Kind {
			continue
		}
		switch c.Kind {
		case RunEnds:
			if c.Run == ev.Run {
				return c, true
			}
		case After:
			if !ev.Now.Before(l.Started.Add(time.Duration(c.Minutes) * time.Minute)) {
				return c, true
			}
		default:
			return c, true
		}
	}
	return Condition{}, false
}

// Deadline is when an After condition ends l, the earliest when it has
// several.
func (l Lease) Deadline() (time.Time, bool) {
	var at time.Time
	for _, c := range l.Until {
		if c.Kind != After {
			continue
		}
		t := l.Started.Add(time.Duration(c.Minutes) * time.Minute)
		if at.IsZero() || t.Before(at) {
			at = t
		}
	}
	return at, !at.IsZero()
}

// Ends is l's conditions as a user reads them.
func (l Lease) Ends() string {
	parts := make([]string, len(l.Until))
	for i, c := range l.Until {
		parts[i] = c.String()
	}
	return strings.Join(parts, ", or ")
}

// Told is what the run holding l reads of it: what it is, how and when to
// stop it, and what stops it otherwise.
func (l Lease) Told() string {
	text := fmt.Sprintf(toldFmt, l.ID, l.What, l.Target)
	if when := strings.TrimSpace(l.StopWhen); when != "" {
		text += fmt.Sprintf(toldWhenFmt, StopTool, when)
	}
	return text + fmt.Sprintf(toldEndsFmt, l.Ends())
}

const (
	toldFmt     = "%s: %s, on %s."
	toldWhenFmt = " Stop it with %s %s."
	toldEndsFmt = " The harness stops it once %s."
)

// Holds says whether l ends with run, so the run holds it.
func (l Lease) Holds(run string) bool {
	return run != "" && slices.ContainsFunc(l.Until, func(c Condition) bool { return c.Kind == RunEnds && c.Run == run })
}

// Host starts, keeps and stops the leases of a conversation.
type Host interface {
	// Start asks the user, starts what spec says and keeps it as a lease.
	Start(ctx context.Context, spec Spec) (Lease, error)
	// Stop stops a lease now.
	Stop(ctx context.Context, id string) (Lease, error)
	// Held is every lease kept now.
	Held() []Lease
}
