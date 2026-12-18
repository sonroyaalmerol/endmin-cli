// Package risk says how much is at stake in a question to the user, so that a
// limit can be kept when a model answers for them. Whoever asks sets the
// level, by fixed rules; no model judges it.
package risk

import (
	"context"
	"fmt"
	"strings"
)

// Level is how bad a wrong answer would be.
type Level int

const (
	// Low is a choice about how to work, which is easily made again.
	Low Level = iota + 1
	// Medium changes this machine or runs a project's own commands.
	Medium
	// High changes live systems, or what others see.
	High
	// Extreme may lose data or access for good, or opens this machine to anyone.
	Extreme
)

var names = map[Level]string{Low: "low", Medium: "medium", High: "high", Extreme: "extreme"}

// Names are the levels, lowest first.
func Names() []string { return []string{"low", "medium", "high", "extreme"} }

func (l Level) String() string { return names[l] }

// Covers says in words what a limit of l lets through.
func (l Level) Covers() string {
	parts := []string{
		"everyday choices about how to work",
		"installing programs, running the project's checks and trusting new hosts",
		"changing live systems, pushing and syncing",
		"deleting data, rebooting, cutting access, trusting changed host keys and making things public",
	}
	return strings.Join(parts[:max(min(int(l), len(parts)), 1)], "; ")
}

func Parse(name string) (Level, error) {
	for level, known := range names {
		if strings.EqualFold(strings.TrimSpace(name), known) {
			return level, nil
		}
	}
	return 0, fmt.Errorf("%q is not a risk level: use %s", name, strings.Join(Names(), ", "))
}

type key struct{}

// With marks the questions asked with ctx.
func With(ctx context.Context, level Level) context.Context {
	return context.WithValue(ctx, key{}, level)
}

// Of is the level of a question asked with ctx. One nobody marked counts as
// high.
func Of(ctx context.Context) Level {
	if level, ok := ctx.Value(key{}).(Level); ok {
		return level
	}
	return High
}
