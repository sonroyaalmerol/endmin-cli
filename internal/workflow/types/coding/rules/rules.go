package rules

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/edit/codecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

const (
	sentBackFmt = "The change breaks rules for code. Fix these, or say in the report why one stays, then submit again:\n%s"
	OpenFmt     = "\n\nRules for code this pass still breaks; send back what its report does not explain:\n%s"
	CheckFmt    = "\n\nRules for code the change of this run breaks:\n%s"
)

type RuleBook struct {
	runner adapter.Runner

	mu   sync.Mutex
	runs map[string]*codecheck.Tracker
}

func New(runner adapter.Runner) *RuleBook {
	return &RuleBook{runner: runner, runs: map[string]*codecheck.Tracker{}}
}

func (b *RuleBook) Track(ctx context.Context, cwd string) *codecheck.Tracker {
	return codecheck.Track(ctx, cwd)
}

func (b *RuleBook) Begin(ctx context.Context, runID, cwd string, said ...string) *codecheck.Tracker {
	pass := b.Track(ctx, cwd)
	pass.Hear(said...)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.runs[runID] == nil {
		b.runs[runID] = pass
	}
	b.runs[runID].Hear(said...)
	return pass
}

func (b *RuleBook) Findings(ctx context.Context, runID string) []codecheck.Finding {
	b.mu.Lock()
	run := b.runs[runID]
	b.mu.Unlock()
	return run.Findings(ctx)
}

func Open(format string, found []codecheck.Finding) string {
	if len(found) == 0 {
		return ""
	}
	return fmt.Sprintf(format, codecheck.List(found))
}

func Review(ctx context.Context, pass *codecheck.Tracker) func() error {
	sent := false
	return func() error {
		if sent {
			return nil
		}
		text := Open(sentBackFmt, pass.Findings(ctx))
		if text == "" {
			return nil
		}
		sent = true
		return errors.New(text)
	}
}
