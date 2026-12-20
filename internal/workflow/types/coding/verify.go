package coding

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/codecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/prosecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance/principles"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/frontend"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/design"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/evidence"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/rules"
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
	for _, f := range e.impl.deps.rules.Findings(ctx, runID) {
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
	if err != nil {
		return "", err
	}
	return e.filesDiff(ctx, files)
}

// filesDiff is the change of files against HEAD, created files included,
// fitted to the review budget.
func (e *Engine) filesDiff(ctx context.Context, files []string) (string, error) {
	if len(files) == 0 {
		return "", nil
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
	return FitDiff(diff, verifyDiffBytes), nil
}

// FitDiff cuts a diff to about limit bytes, sharing the room among its files so
// each one still shows its header and the start of its change.
func FitDiff(diff string, limit int) string {
	if len(diff) <= limit {
		return diff
	}
	var sections []string
	for rest := diff; rest != ""; {
		next := strings.Index(rest[1:], "\ndiff --git ")
		if next < 0 {
			sections = append(sections, rest)
			break
		}
		sections = append(sections, rest[:next+2])
		rest = rest[next+2:]
	}
	sizes := make([]int, len(sections))
	for i, section := range sections {
		sizes[i] = len(section)
	}
	share := fairShare(sizes, limit)
	var out strings.Builder
	out.Grow(limit + len(sections)*len(VerifyDiffCutFmt))
	for _, section := range sections {
		if len(section) <= share {
			out.WriteString(section)
			continue
		}
		kept := base.Head(section, share)
		out.WriteString(kept)
		if !strings.HasSuffix(kept, "\n") {
			out.WriteByte('\n')
		}
		fmt.Fprintf(&out, VerifyDiffCutFmt, len(section)-len(kept))
	}
	return out.String()
}

// fairShare is the most any one size may keep so that all of them fit in
// limit, small ones whole and the rest cut to the same length.
func fairShare(sizes []int, limit int) int {
	sorted := slices.Sorted(slices.Values(sizes))
	room := limit
	for i, size := range sorted {
		even := room / (len(sorted) - i)
		if size > even {
			return max(even, 1)
		}
		room -= size
	}
	return limit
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

const rulesGateFmt = "the change breaks rules for code that are no matter of taste: work left undone, dropped errors, comments, or the user's instructions written into the project; fix it, or name the file under ## " + evidence.DeviationsHeading + " with the reason:\n%s"

func (e *Engine) rulesGate(ctx context.Context, marker spec.Marker, markdown string) []spec.Violation {
	explained := evidence.SectionBody(markdown, evidence.DeviationsHeading)
	var open []codecheck.Finding
	for _, found := range e.impl.deps.rules.Findings(ctx, marker.ID) {
		if found.Must() && !strings.Contains(explained, found.Path) {
			open = append(open, found)
		}
	}
	if len(open) == 0 {
		return nil
	}
	return []spec.Violation{{Code: ViolationEvidence, Detail: rules.Open(rulesGateFmt, open)}}
}

type CheckStartedData = evidence.CheckStartedData

type CheckFinishedData = evidence.CheckFinishedData

type EvidenceReportData = evidence.EvidenceReportData

type ReviewLoop = evidence.ReviewLoop

const (
	EventCheckStarted  = evidence.EventCheckStarted
	EventCheckFinished = evidence.EventCheckFinished
	EventEvidence      = evidence.EventEvidence

	ReviewChangeLimit = evidence.ReviewChangeLimit
	HandoffLimit      = evidence.HandoffLimit
	ViolationEvidence = evidence.ViolationEvidence

	ErrCheckScope          = evidence.ErrCheckScope
	ErrProjectChecksDenied = evidence.ErrProjectChecksDenied
	ErrChecksDisabled      = evidence.ErrChecksDisabled
	ErrPreExecuteChecks    = evidence.ErrPreExecuteChecks
	ErrEvidenceStale       = evidence.ErrEvidenceStale
	ErrEvidencePartial     = evidence.ErrEvidencePartial
	ErrEvidenceDeviations  = evidence.ErrEvidenceDeviations
	ErrEvidenceOverride    = evidence.ErrEvidenceOverride
)

func NewReviewLoop() *ReviewLoop {
	return evidence.NewReviewLoop()
}

func AppendReviewEvidence(task, text string) string {
	return evidence.AppendReviewEvidence(task, text)
}

func ReviewDiff(ctx context.Context, runner adapter.Runner, cwd string, paths []string) (string, error) {
	if len(paths) == 0 || len(paths) > evidence.ReviewMaxPaths || slices.ContainsFunc(paths, func(path string) bool { return !SourcePath(path) }) {
		return "", errors.New(ErrReviewPaths)
	}
	return evidence.ReviewDiff(ctx, cwd, paths)
}

func ReadChangeNote(store workflow.Store, path string) (string, error) {
	return evidence.ReadChangeNote(store, path)
}

func (e *Engine) workflowCheck(ctx context.Context, raw json.RawMessage) (adapter.ToolResult, error) {
	return e.evidence.WorkflowCheck(ctx, raw)
}

func (e *Engine) workflowEvidence(ctx context.Context, raw json.RawMessage) (adapter.ToolResult, error) {
	return e.evidence.WorkflowEvidence(ctx, raw)
}

func (e *Engine) reviewEvidenceFor(ctx context.Context, runID string) string {
	return e.evidence.ReviewEvidenceFor(ctx, runID)
}

func (e *Engine) evidenceGateEnabled() bool {
	return e.evidence.GateEnabled()
}

func (e *Engine) evidenceGateMode() string {
	return e.evidence.GateMode()
}

func (e *Engine) evidenceGate(ctx context.Context, marker spec.Marker, markdown string) ([]spec.Violation, error) {
	return e.evidence.Gate(ctx, marker, markdown)
}

const ViolationFrontend = spec.ViolationCode("frontend")

func (e *Engine) frontendProject(marker spec.Marker) (frontend.Project, string) {
	task, err := e.store.ReadFile(filepath.Join(e.store.RunDir(marker.ID), "task.md"))
	if err != nil {
		return frontend.Project{}, ""
	}
	cwd, err := e.runCwd(marker.ID)
	if err != nil || strings.TrimSpace(cwd) == "" {
		return frontend.Project{}, ""
	}
	return frontend.Scan(strings.TrimSpace(cwd)), string(task)
}

func (e *Engine) frontendAdvice(marker spec.Marker) []string {
	if marker.Stage == workflow.StageExecute {
		e.look.Seen()
	}
	project, task := e.frontendProject(marker)
	var advice []string
	for _, text := range []string{project.Guidance(task), design.Guidance(task)} {
		if text != "" {
			advice = append(advice, text)
		}
	}
	return advice
}

func (e *Engine) frontendGate(marker spec.Marker, outcome workflow.Outcome, markdown string) []spec.Violation {
	switch {
	case marker.Stage == workflow.StageResearch && outcome == workflow.OutcomeFast:
		if project, task := e.frontendProject(marker); project.Fresh(task) {
			return []spec.Violation{{Code: ViolationFrontend, Detail: "New UI or a redesign is not a fast change: its component library has to be designed and planned first. Use outcome advance."}}
		}
	case marker.Stage == workflow.StagePlan && outcome == workflow.OutcomeAdvance:
		if !e.firstAsk(marker.ID) {
			return nil
		}
		project, task := e.frontendProject(marker)
		if !project.Fresh(task) {
			return nil
		}
		missing := project.Unplanned(markdown)
		if len(missing) == 0 {
			return nil
		}
		return []spec.Violation{{Code: ViolationFrontend, Detail: "The plan does not say what happens with these components: " + strings.Join(missing, ", ") +
			". New UI starts with its component library: name each one in the step that builds it, as provided by a library or component that exists, or as not needed with a reason particular to this project."}}
	case marker.Stage == workflow.StageExecute && outcome == workflow.OutcomeDone:
		if err := e.look.Check(); err != nil {
			return []spec.Violation{{Code: ViolationFrontend, Detail: "Check the rendered UI in the browser: " + strings.ReplaceAll(err.Error(), "\n", "; ") + "."}}
		}
	}
	return nil
}

func (e *Engine) firstAsk(runID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.plansChecked == nil {
		e.plansChecked = map[string]bool{}
	}
	first := !e.plansChecked[runID]
	e.plansChecked[runID] = true
	return first
}

const (
	UnslopSetting = prosecheck.Setting

	unslopDoneFmt     = "Unslop rewrote %d passages of the run's documents and %d commit messages."
	unslopLeftFmt     = "Unslop left %d findings in the run's prose:\n%s"
	unslopErrorFmt    = "Unslop could not finish the rewrite, so some prose has only the fixes that need no judgement: %v"
	unslopAttribution = "the rewrite of a commit message named a model or tool"
)

func (e *Engine) unslops() bool {
	return e.cfg.Setting == nil || e.cfg.Setting(UnslopSetting) != "false"
}

func (e *Engine) rewriter() prosecheck.Rewrite {
	if e.cfg.Rewrite == nil {
		return nil
	}
	return e.cfg.Rewrite.Rewrite
}

func (e *Engine) unslop(ctx context.Context, commits []commit) []commit {
	if !e.unslops() {
		return commits
	}
	var errs []error
	var left []prosecheck.Finding
	passages := 0
	for _, c := range commits {
		for _, path := range c.files {
			r, err := e.reviseFile(ctx, path)
			errs = append(errs, err)
			passages += r.Rewritten
			left = append(left, r.Left...)
		}
	}
	messages := make([]string, len(commits))
	for i, c := range commits {
		messages[i] = c.message
	}
	revised, r, err := prosecheck.ReviseMessages(ctx, messages, e.rewriter())
	errs = append(errs, err)
	left = append(left, r.Left...)
	for i := range commits {
		if attribution.MatchString(revised[i]) && !attribution.MatchString(commits[i].message) {
			errs = append(errs, errors.New(unslopAttribution))
			r.Rewritten--
			continue
		}
		commits[i].message = revised[i]
	}
	if passages+r.Rewritten > 0 {
		e.host.Notify(spec.LevelInfo, fmt.Sprintf(unslopDoneFmt, passages, r.Rewritten))
	}
	if err := errors.Join(errs...); err != nil {
		e.host.Notify(spec.LevelWarning, fmt.Sprintf(unslopErrorFmt, err))
	} else if len(left) > 0 {
		e.host.Notify(spec.LevelInfo, fmt.Sprintf(unslopLeftFmt, len(left), prosecheck.List(left)))
	}
	return commits
}

func (e *Engine) reviseFile(ctx context.Context, path string) (prosecheck.Revision, error) {
	if !prosecheck.Prose(path) {
		return prosecheck.Revision{}, nil
	}
	cwd := e.host.Cwd()
	full := filepath.Join(cwd, filepath.FromSlash(path))
	info, err := os.Stat(full)
	if err != nil || !info.Mode().IsRegular() {
		return prosecheck.Revision{}, nil
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return prosecheck.Revision{}, err
	}
	before, err := git.Open(cwd, git.WithEnv(e.cfg.Env)).FileAt(ctx, "HEAD", path)
	if err != nil {
		before = nil
	}
	r, err := prosecheck.ReviseFile(ctx, path, string(before), string(data), e.rewriter())
	text := r.Text
	if strings.Contains(string(data), "\r\n") {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	if text != string(data) {
		err = errors.Join(err, fileio.WriteAtomic(full, []byte(text), info.Mode().Perm()))
	}
	return r, err
}
