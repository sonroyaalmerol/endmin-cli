package coding

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/codecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const (
	rulesSentBackFmt = "The change breaks rules for code. Fix these, or say in the report why one stays, then submit again:\n%s"
	rulesOpenFmt     = "\n\nRules for code this pass still breaks; send back what its report does not explain:\n%s"
	rulesCheckFmt    = "\n\nRules for code the change of this run breaks:\n%s"
	rulesGateFmt     = "the change leaves work undone or drops errors; fix it, or name the file under ## " + deviationsHeading + " with the reason:\n%s"
)

// ruleBook knows how the project was before each run changed it.
type ruleBook struct {
	runner Runner

	mu   sync.Mutex
	runs map[string]*codecheck.Tracker
}

func newRuleBook(runner Runner) *ruleBook {
	return &ruleBook{runner: runner, runs: map[string]*codecheck.Tracker{}}
}

// track records the project at cwd as it is now.
func (b *ruleBook) track(ctx context.Context, cwd string) *codecheck.Tracker {
	return codecheck.Track(ctx, cwd, func(ctx context.Context, args ...string) (string, error) {
		result, err := b.runner.Run(ctx, "git", args, RunOpts{Cwd: cwd, Timeout: evidenceGitTimeout, MaxBuffer: evidenceTreeBuffer}, nil)
		if err != nil {
			return "", err
		}
		if result.Code != 0 {
			return "", errors.New(strings.TrimSpace(result.Stderr))
		}
		return result.Stdout, nil
	})
}

// begin returns the tracker of one pass, and keeps that of the first pass for
// the whole run.
func (b *ruleBook) begin(ctx context.Context, runID, cwd string) *codecheck.Tracker {
	pass := b.track(ctx, cwd)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.runs[runID] == nil {
		b.runs[runID] = pass
	}
	return pass
}

// findings are what the run as a whole breaks; none when no pass ran since
// the harness started.
func (b *ruleBook) findings(ctx context.Context, runID string) []codecheck.Finding {
	b.mu.Lock()
	run := b.runs[runID]
	b.mu.Unlock()
	return run.Findings(ctx)
}

// openRules lists findings under format; empty without any.
func openRules(format string, found []codecheck.Finding) string {
	if len(found) == 0 {
		return ""
	}
	return fmt.Sprintf(format, codecheck.List(found))
}

// reviewRules sends the first report back when the pass breaks rules. The
// second goes through: what stays is for the orchestrator to judge.
func reviewRules(ctx context.Context, pass *codecheck.Tracker) func() error {
	sent := false
	return func() error {
		if sent {
			return nil
		}
		text := openRules(rulesSentBackFmt, pass.Findings(ctx))
		if text == "" {
			return nil
		}
		sent = true
		return errors.New(text)
	}
}

// rulesGate holds back a finished Execute whose change leaves work undone or
// drops errors without a word about it.
func (e *Engine) rulesGate(ctx context.Context, marker spec.Marker, markdown string) []spec.Violation {
	explained := sectionBody(markdown, deviationsHeading)
	var open []codecheck.Finding
	for _, found := range e.impl.deps.rules.findings(ctx, marker.ID) {
		if found.Must() && !strings.Contains(explained, found.Path) {
			open = append(open, found)
		}
	}
	if len(open) == 0 {
		return nil
	}
	return []spec.Violation{{Code: ViolationEvidence, Detail: openRules(rulesGateFmt, open)}}
}
