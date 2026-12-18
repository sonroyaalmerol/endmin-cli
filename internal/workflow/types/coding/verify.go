package coding

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/codecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance/principles"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

const (
	// VerifySetting turns off the review that verifies a finished Execute
	// before its handoff is accepted.
	VerifySetting = "workflow.verify"
	// MaxVerifyReturns is how often verification may send a run back to
	// Execute; the verdict after the last return is recorded, not enforced.
	MaxVerifyReturns = 3

	verifyContextBytes = 6 << 10
	verifyDiffBytes    = 192 << 10
	verificationHead   = "## Verification"
)

// verifier asks a reviewer, in a session of its own, whether a finished change
// holds. It returns the reviewer's outcome and report.
type verifier func(ctx context.Context, runID, prompt string, in VerifyInput, onUpdate adapter.Update) (spec.Outcome, string, error)

func (e *Engine) verifies() bool {
	return e.cfg.Setting == nil || e.cfg.Setting(VerifySetting) != "false"
}

// verifyHandoff has an independent reviewer verify a done Execute handoff
// before it is saved. A refusal is the text that sends the run back to
// Execute; otherwise markdown is the handoff to save, with what verification
// could not settle added under its own heading.
func (e *Engine) verifyHandoff(ctx context.Context, marker spec.Marker, outcome workflow.Outcome, markdown string, onUpdate adapter.Update) (refusal, saved string, err error) {
	if marker.Stage != workflow.StageExecute || outcome != workflow.OutcomeDone || !e.verifies() || !e.inRepository(ctx) {
		return "", markdown, nil
	}
	diff, err := e.runDiff(ctx, marker.ID)
	if err != nil {
		e.host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyVerifySkippedFmt, err))
		return "", withVerification(markdown, fmt.Sprintf(VerifySkippedFmt, err)), nil
	}
	if diff == "" {
		return "", markdown, nil
	}
	verdict, report, err := e.verify(ctx, marker.ID, e.verifyPrompt(marker.ID)+e.principleCandidates(ctx, marker.ID), VerifyInput{Handoff: markdown, Diff: diff}, onUpdate)
	if err != nil {
		if ctx.Err() != nil {
			return "", "", err
		}
		e.host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyVerifySkippedFmt, err))
		return "", withVerification(markdown, fmt.Sprintf(VerifySkippedFmt, err)), nil
	}
	report = strings.TrimSpace(report)
	switch verdict {
	case spec.OutcomeApprove:
		e.host.Notify(spec.LevelInfo, NotifyVerified)
		return "", markdown, nil
	case spec.OutcomeChanges:
		returns := 0
		if _, err := e.store.UpdateState(marker.ID, func(st *workflow.State) {
			if st.VerifyReturns < MaxVerifyReturns {
				st.VerifyReturns++
				returns = st.VerifyReturns
			}
		}); err != nil {
			return "", "", err
		}
		if returns == 0 {
			e.host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyVerifyUnresolvedFmt, MaxVerifyReturns))
			return "", withVerification(markdown, fmt.Sprintf(VerifyUnresolvedFmt, MaxVerifyReturns, report)), nil
		}
		e.host.Notify(spec.LevelInfo, fmt.Sprintf(NotifyVerifyReturnFmt, returns, MaxVerifyReturns))
		refusal := fmt.Sprintf(VerifyReturnFmt, returns, MaxVerifyReturns, report)
		if returns >= premiseReturns {
			refusal += fmt.Sprintf(VerifyPremiseFmt, strings.TrimSpace(principles.Text(principles.AttackPremise).String()))
		}
		return refusal, "", nil
	}
	e.host.Notify(spec.LevelWarning, fmt.Sprintf(NotifyVerifySkippedFmt, VerifyNoVerdict))
	return "", withVerification(markdown, fmt.Sprintf(VerifySkippedFmt, VerifyNoVerdict+"\n\n"+report)), nil
}

// premiseReturns is how many returns from verification mean that as many
// fixes failed the same gate, which is when the premise they share is
// suspect.
const premiseReturns = 2

// principleCandidates are the places of the run's change that a fixed check
// found may break a principle, with the text of each principle they name, for
// the reviewer to judge; empty without any.
func (e *Engine) principleCandidates(ctx context.Context, runID string) string {
	var found []codecheck.Finding
	var named []string
	for _, f := range e.impl.deps.rules.findings(ctx, runID) {
		if name := f.Principle(); name != "" {
			found = append(found, f)
			if !slices.Contains(named, name) {
				named = append(named, name)
			}
		}
	}
	if len(found) == 0 {
		return ""
	}
	texts := make([]string, len(named))
	for i, name := range named {
		texts[i] = strings.TrimSpace(principles.Text(name).String())
	}
	return fmt.Sprintf(VerifyPrinciplesFmt, codecheck.List(found), strings.Join(texts, "\n\n"))
}

// reviewHandoff is the engine's verifier: the review worker, on the Reviewer
// models, over the run's diff and the evidence the code graph gives.
func (e *Engine) reviewHandoff(ctx context.Context, runID, prompt string, in VerifyInput, onUpdate adapter.Update) (spec.Outcome, string, error) {
	res, err := e.discover.Execute(ctx, DiscoverParams{
		Prompt:   prompt,
		Stage:    string(spec.Reviewer.Spec().Stage),
		RunID:    runID,
		Evidence: e.reviewEvidenceFor(ctx, runID),
		Verify:   &in,
	}, onUpdate)
	if err != nil {
		return "", "", err
	}
	if res.IsError {
		return "", "", errors.New(strings.TrimSpace(res.Text))
	}
	outcome, _ := res.Details["outcome"].(spec.Outcome)
	return outcome, res.Text, nil
}

// verifyPrompt is the reviewer's task: the run's task and the plan Execute
// worked from, which is Research's handoff when the run skipped Plan.
func (e *Engine) verifyPrompt(runID string) string {
	read := func(path string) string {
		data, err := e.store.ReadFile(path)
		if err != nil {
			return ""
		}
		return base.Head(strings.TrimSpace(string(data)), verifyContextBytes)
	}
	task := read(filepath.Join(e.store.RunDir(runID), "task.md"))
	plan := read(e.store.ArtifactPath(runID, workflow.StagePlan))
	if plan == "" {
		plan = read(e.store.ArtifactPath(runID, workflow.StageResearch))
	}
	return fmt.Sprintf(VerifyTaskFmt, task, plan)
}

// runDiff is every change the run made against HEAD, files it created
// included, which a plain diff leaves out while they are untracked.
func (e *Engine) runDiff(ctx context.Context, runID string) (string, error) {
	files, err := e.ownFiles(ctx, runID)
	if err != nil || len(files) == 0 {
		return "", err
	}
	cwd := e.host.Cwd()
	g := git.Open(cwd, git.WithEnv(e.cfg.Env))
	untracked, err := g.Untracked(ctx, files...)
	if err != nil {
		return "", err
	}
	isNew := make(map[string]bool, len(untracked))
	for _, file := range untracked {
		isNew[file] = true
	}
	var tracked []string
	for _, file := range files {
		if !isNew[file] {
			tracked = append(tracked, file)
		}
	}
	var diff string
	if len(tracked) > 0 {
		if diff, err = g.Diff(ctx, git.DiffOptions{From: "HEAD", Paths: tracked}); err != nil {
			return "", err
		}
	}
	for _, file := range untracked {
		data, err := os.ReadFile(filepath.Join(cwd, filepath.FromSlash(file)))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		diff += newFileDiff(file, data)
	}
	if len(diff) > verifyDiffBytes {
		return base.Head(diff, verifyDiffBytes) + "\n" + VerifyDiffCut, nil
	}
	return diff, nil
}

// newFileDiff is a created file as a diff from nothing, in the form
// DiffCitations reads, so the reviewer can cite its lines.
func newFileDiff(file string, data []byte) string {
	head := fmt.Sprintf("diff --git a/%s b/%s\nnew file mode 100644\n--- /dev/null\n+++ b/%s\n", file, file, file)
	if bytes.IndexByte(data, 0) >= 0 {
		return head + "Binary file\n"
	}
	text := strings.TrimSuffix(string(data), "\n")
	if text == "" {
		return head
	}
	lines := strings.Split(text, "\n")
	return head + fmt.Sprintf("@@ -0,0 +1,%d @@\n+", len(lines)) + strings.Join(lines, "\n+") + "\n"
}

// withVerification adds what verification left open to a handoff, in the room
// the handoff limit leaves.
func withVerification(markdown, text string) string {
	markdown = strings.TrimSpace(markdown)
	room := workflow.HandoffBytes - len(markdown) - len(verificationHead) - 4
	if room <= 0 {
		return markdown
	}
	return markdown + "\n\n" + verificationHead + "\n" + base.Head(nested(strings.TrimSpace(text)), room)
}

// nested puts the top headings of a report under the section it is added to,
// so the handoff keeps its own sections.
func nested(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if rest, ok := strings.CutPrefix(line, "## "); ok {
			lines[i] = "### " + rest
		} else if rest, ok := strings.CutPrefix(line, "# "); ok {
			lines[i] = "### " + rest
		}
	}
	return strings.Join(lines, "\n")
}
