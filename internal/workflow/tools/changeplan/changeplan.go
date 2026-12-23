// Package changeplan is the one way a workflow changes live systems: the
// model proposes a plan of steps, each with the command that makes the
// change, a command that checks it worked and, where one exists, a command
// that undoes it; the user sees the whole plan and then approves each step
// before it runs, or the rest of the plan at once; and the harness,
// not the model, runs it step by step, checks each step, stops at the
// first failure and offers to roll back what it did. Every command and
// its result go to an audit log. The model cannot skip a check or carry on
// past a failure, so applying a plan is deterministic.
package changeplan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/backups"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// Name is the tool's name.
const Name = "change_plan"

const (
	maxSteps    = 25
	stepTimeout = 10 * time.Minute

	optionStepByStep = "Approve each step as it comes"
	optionApply      = "Apply every step"
	optionApplyOne   = "Apply it"
	optionReject     = "Don't apply it"
	optionRunStep    = "Run this step"
	optionRunRest    = "Run this and the remaining steps"
	optionStop       = "Stop here"
	optionRollback   = "Roll back"
	optionLeave      = "Leave things as they are"

	phaseApproved        = "approved"
	phaseRun             = "run"
	phaseCheck           = "check"
	phaseRollback        = "rollback"
	phaseStopped         = "stopped"
	phaseKept            = "kept"
	phaseBefore          = "before"
	phaseRollbackDecline = "rollback-declined"
	phaseStarted         = "started"

	auditOutputLines = 10
	interruptedText  = "interrupted before it finished; check the live state before going on"
)

// Approval is how often the user is asked while a plan applies.
type Approval int

const (
	// ApproveEachStep, the default, shows the plan and then asks before
	// every step; the user can approve the remaining steps at any point.
	ApproveEachStep Approval = iota
	// ApprovePlan asks once, for the whole plan.
	ApprovePlan
)

// Approver asks the user to choose; the host's UI is one.
type Approver = remote.Approver

// Deps are what applying a plan needs.
type Deps struct {
	Exec     *remote.Executor
	Approver Approver
	// AuditDir receives one JSON-lines log per day; empty disables it.
	AuditDir string
	Now      func() time.Time
	// Consulted, when set, says whether the manual of a program was read
	// on a target; a plan that runs a program whose manual was not read
	// there is refused before the user sees it.
	Consulted func(target remote.Target, dialect remote.Dialect, program string) bool
	// Gate, when set, may refuse a plan before the user sees it, such as
	// WorkerGate for plans a worker model proposes.
	Gate func(Plan) error
	// Approval is how often the user is asked; ApproveEachStep by default.
	Approval Approval
	// Keeper backs up the files of each step before it runs; nil keeps none.
	Keeper *backups.Keeper
	// Systems are what steps can name as their target besides hosts.
	Systems map[string]System
	// Applied hears the report of each plan the user approved.
	Applied func(report string)
}

// System is something that steps change with requests of its own instead of
// commands, such as the API of a cloud.
type System interface {
	// Check says what is wrong with a step before anyone sees the plan.
	Check(ctx context.Context, step Step) error
	// Risk says how risky a request is, and why.
	Risk(request string) (risk.Level, string)
	// Run sends a request. ran is what the step's run returned, for a check
	// or rollback that needs something of it, such as a new ID.
	Run(ctx context.Context, request, ran string) (remote.Result, error)
	// Before is what a request is about to change, for the audit log; empty
	// when there is nothing yet.
	Before(ctx context.Context, request string) string
}

// Step is one change.
type Step struct {
	Target        string `json:"target"`
	Why           string `json:"why"`
	Run           string `json:"run"`
	Check         string `json:"check"`
	Rollback      string `json:"rollback"`
	backupPreview string
}

// Plan is what the model proposes.
type Plan struct {
	Title string `json:"title"`
	Steps []Step `json:"steps"`

	systems map[string]System
}

// system is what step i changes when that is no host.
func (p Plan) system(i int) System { return p.systems[strings.TrimSpace(p.Steps[i].Target)] }

// Tool is the change_plan tool.
func Tool(deps Deps) toolkit.Tool {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	a := &applier{deps: deps}
	return toolkit.Tool{
		Spec: adapter.ToolSpec{
			Name:        Name,
			Label:       "Apply a change plan",
			Description: description.Text().String(),
			Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["title","steps"],"properties":{` +
				`"title":{"type":"string","description":"What the plan achieves, in one line"},` +
				`"steps":{"type":"array","minItems":1,"maxItems":25,"items":{"type":"object","additionalProperties":false,"required":["why","run","check"],"properties":{` +
				`"target":{"type":"string","description":"local, an ssh host, or cloudflare for its API; default local"},` +
				`"why":{"type":"string","description":"Why this step, in a few words"},` +
				`"run":{"type":"string","description":"The command that makes the change"},` +
				`"check":{"type":"string","description":"A read-only command that exits 0 only if the change worked"},` +
				`"rollback":{"type":"string","description":"The command that undoes the step; omit only when nothing can"}}}}}}`),
		},
		Run: func(ctx context.Context, params json.RawMessage, update adapter.Update) (adapter.ToolResult, error) {
			var plan Plan
			if err := toolkit.Decode(params, &plan); err != nil {
				return toolkit.Fail("%v", err), nil
			}
			plan.systems = deps.Systems
			if update == nil {
				update = func(string) {}
			}
			return a.apply(ctx, plan, update)
		},
	}
}

type applier struct {
	deps     Deps
	mu       sync.Mutex // one plan at a time
	auditErr error      // the first audit write that failed in this plan
}

// outcome is what happened to one step.
type outcome struct {
	step     int
	ran      bool
	ok       bool
	phase    string // run or check, where it failed
	result   remote.Result
	err      error
	rollback string // how its rollback went, if it was rolled back
	output   string // what its run returned
	kept     backups.Kept
}

func (a *applier) apply(ctx context.Context, plan Plan, update adapter.Update) (adapter.ToolResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.auditErr = nil
	update("Checking plan and targets")
	targets, err := a.validate(ctx, plan)
	if err != nil {
		return toolkit.Fail("The plan was not shown to the user: %v", err), nil
	}
	if a.deps.Approver == nil || !a.deps.Approver.HasUI() {
		return toolkit.Fail("Applying a plan needs a person to approve it, and this session has none."), nil
	}
	options := []string{optionStepByStep, optionApply, optionReject, risk.Safer}
	if a.deps.Approval == ApprovePlan || len(plan.Steps) == 1 {
		// Approving a one-step plan already approves its only step.
		options = []string{optionApply, optionReject, risk.Safer}
	}
	if len(plan.Steps) == 1 {
		options[0] = optionApplyOne
	}
	update("Waiting for plan approval")
	asking := risk.With(ctx, Level(plan))
	choice, ok := a.deps.Approver.Select(asking, describe(plan, targets), options)
	if ok && choice == risk.Safer {
		a.audit(plan, -1, "safer way wanted", "", remote.Result{}, nil)
		return toolkit.Text("Nothing was changed. " + risk.SaferWay), nil
	}
	if !ok || choice == optionReject || !slices.Contains(options, choice) {
		a.audit(plan, -1, "rejected", "", remote.Result{}, nil)
		return toolkit.Text("The user did not approve the plan; nothing was changed. Ask what they want different."), nil
	}
	a.audit(plan, -1, phaseApproved, "", remote.Result{}, nil)
	askEach := choice == optionStepByStep

	var done []outcome
	stoppedAt, stopped := -1, risk.Refused
	for i, step := range plan.Steps {
		phase := func(action string) {
			update(fmt.Sprintf("Step %d of %d · %s · %s · %s", i+1, len(plan.Steps), targets[i], action, base.OneLine(step.Why)))
		}
		if ctx.Err() != nil {
			stoppedAt = i
			break
		}
		if askEach {
			phase("Waiting for approval")
			choice, ok := a.deps.Approver.Select(asking, describeStep(plan, i, targets[i]), []string{optionRunStep, optionRunRest, optionStop, risk.Safer})
			if !ok || choice != optionRunStep && choice != optionRunRest {
				a.audit(plan, i, phaseStopped, "", remote.Result{}, nil)
				stoppedAt = i
				if ok && choice == risk.Safer {
					stopped = risk.SaferWanted
				}
				break
			}
			askEach = choice == optionRunStep
		}
		kept, verdict := a.keep(ctx, asking, plan, i, targets[i], phase)
		if verdict != risk.Approved || ctx.Err() != nil {
			stoppedAt, stopped = i, verdict
			break
		}
		o := a.runStep(ctx, plan, i, targets[i], phase)
		o.kept = kept
		done = append(done, o)
		if !o.ok {
			break
		}
	}
	failed := outcome{ok: true}
	if len(done) > 0 {
		failed = done[len(done)-1]
	}
	note := ""
	switch {
	case stoppedAt >= 0 && ctx.Err() != nil:
		note = fmt.Sprintf("Cancelled before step %d. Earlier changes remain in place. Verify them before resuming.", stoppedAt+1)
	case stoppedAt >= 0:
		note = fmt.Sprintf("The user stopped the plan before step %d; the steps after it did not run and nothing was rolled back.", stoppedAt+1)
		if told := stopped.Told(""); told != "" {
			note += "\n" + told
		}
	case failed.ok:
	case ctx.Err() != nil:
		note = "Stopped: the session was cancelled; nothing was rolled back."
	default:
		note = a.offerRollback(ctx, plan, targets, done, update)
	}
	if a.auditErr != nil {
		note = strings.TrimSpace(note + "\nThe audit log could not be written: " + a.auditErr.Error())
	}
	text := report(plan, done, note)
	if a.deps.Applied != nil {
		a.deps.Applied(text)
	}
	return adapter.ToolResult{Text: text, IsError: !failed.ok}, nil
}

// validate checks the plan's shape and profiles its targets, so a plan
// with an unreachable target never reaches the user.
func (a *applier) validate(ctx context.Context, plan Plan) ([]remote.Target, error) {
	if strings.TrimSpace(plan.Title) == "" {
		return nil, errors.New("give the plan a title")
	}
	if len(plan.Steps) == 0 || len(plan.Steps) > maxSteps {
		return nil, fmt.Errorf("a plan has 1 to %d steps", maxSteps)
	}
	if a.deps.Gate != nil {
		if err := a.deps.Gate(plan); err != nil {
			return nil, err
		}
	}
	var unread []string
	targets := make([]remote.Target, len(plan.Steps))
	for i, step := range plan.Steps {
		if strings.TrimSpace(step.Run) == "" || strings.TrimSpace(step.Check) == "" {
			return nil, fmt.Errorf("step %d needs both run and check", i+1)
		}
		target, err := remote.ParseTarget(step.Target)
		if err != nil {
			return nil, fmt.Errorf("step %d: %w", i+1, err)
		}
		if system := plan.system(i); system != nil {
			if err := system.Check(ctx, step); err != nil {
				return nil, fmt.Errorf("step %d: %w", i+1, err)
			}
			targets[i] = target
			continue
		}
		profile, err := a.deps.Exec.Profile(ctx, target)
		if err != nil {
			return nil, fmt.Errorf("step %d: %w", i+1, err)
		}
		targets[i] = target
		if a.deps.Keeper != nil {
			plan.Steps[i].backupPreview = previewBackup(profile.Dialect, step.Run)
		}
		if a.deps.Consulted == nil {
			continue
		}
		var where shell.Where
		if target.Host == "" {
			where.Root = a.deps.Exec.LocalDir
		}
		for _, command := range []string{step.Run, step.Check, step.Rollback} {
			for _, program := range shell.RequiredManuals(shell.Dialect(profile.Dialect), command, where) {
				entry := program + " on " + target.String()
				if !a.deps.Consulted(target, profile.Dialect, program) && !slices.Contains(unread, entry) {
					unread = append(unread, entry)
				}
			}
		}
	}
	if len(unread) > 0 {
		return nil, fmt.Errorf("read the manual of %s with ops_manual first, and check every flag the plan uses against it", strings.Join(unread, ", "))
	}
	return targets, nil
}

// keep backs up what step i is about to change. When that fails, the user
// decides whether the step runs without it.
func (a *applier) keep(ctx, asking context.Context, plan Plan, i int, target remote.Target, progress func(string)) (backups.Kept, risk.Verdict) {
	if a.deps.Keeper == nil || plan.system(i) != nil {
		return backups.Kept{}, risk.Approved
	}
	step := plan.Steps[i]
	progress("Preparing backup")
	profile, err := a.deps.Exec.Profile(ctx, target)
	kept := backups.Kept{Target: target}
	if err == nil {
		kept, err = a.deps.Keeper.Keep(ctx, target, profile.Dialect, step.Run, fmt.Sprintf("%s, step %d", plan.Title, i+1), func(read string) { progress("Backing up · " + read) })
	}
	if err == nil {
		if kept.HasRollbackFiles() || len(kept.Unknown) > 0 {
			a.audit(plan, i, phaseKept, kept.String(), remote.Result{}, nil)
		}
		return kept, risk.Approved
	}
	a.audit(plan, i, phaseKept, "", remote.Result{}, err)
	if ctx.Err() != nil {
		return kept, risk.Refused
	}
	progress("Backup failed · waiting for approval")
	question := fmt.Sprintf("The files that step %d (%s) changes could not be backed up first: %v\nRun it anyway, without a way back?", i+1, step.Why, err)
	verdict := risk.Ask(asking, a.deps.Approver, risk.Of(asking), question, optionRunStep, optionStop)
	if verdict != risk.Approved {
		a.audit(plan, i, phaseStopped, "", remote.Result{}, nil)
	}
	return kept, verdict
}

func (a *applier) runStep(ctx context.Context, plan Plan, i int, target remote.Target, progress func(string)) outcome {
	step := plan.Steps[i]
	o := outcome{step: i, ran: true}
	if system := plan.system(i); system != nil {
		a.audit(plan, i, phaseBefore, step.Run, remote.Result{Stdout: system.Before(ctx, step.Run)}, nil)
	}
	for _, phase := range []struct{ name, command string }{{phaseRun, step.Run}, {phaseCheck, step.Check}} {
		if phase.name == phaseRun {
			progress("Running")
		} else {
			progress("Checking")
		}
		if ctx.Err() != nil {
			o.phase, o.err = phase.name, ctx.Err()
			return o
		}
		a.audit(plan, i, phaseStarted, "", remote.Result{}, nil)
		result, err := a.run(ctx, plan, i, target, phase.command, o.output)
		if ctx.Err() != nil && (err != nil || !result.OK()) {
			err = fmt.Errorf("%s: %w", interruptedText, ctx.Err())
		}
		a.audit(plan, i, phase.name, phase.command, result, err)
		if phase.name == phaseRun {
			o.output = result.Stdout
		}
		o.phase, o.result, o.err = phase.name, result, err
		if err != nil || !result.OK() {
			return o
		}
	}
	o.ok = true
	return o
}

// run runs a command or request of step i on what the step changes.
func (a *applier) run(ctx context.Context, plan Plan, i int, target remote.Target, command, ran string) (remote.Result, error) {
	if system := plan.system(i); system != nil {
		ctx, cancel := context.WithTimeout(ctx, stepTimeout)
		defer cancel()
		return system.Run(ctx, command, ran)
	}
	return a.deps.Exec.Run(ctx, target, command, stepTimeout)
}

// offerRollback asks whether to undo the steps that ran, newest first, and
// does so; it returns what to tell the model.
func (a *applier) offerRollback(ctx context.Context, plan Plan, targets []remote.Target, done []outcome, update adapter.Update) string {
	var undoable []int
	for i := len(done) - 1; i >= 0; i-- {
		if strings.TrimSpace(plan.Steps[done[i].step].Rollback) != "" || a.deps.Keeper != nil && done[i].kept.HasRollbackFiles() {
			undoable = append(undoable, i)
		}
	}
	if len(undoable) == 0 {
		return "No step that ran has a rollback or a backup; nothing was undone."
	}
	failed := done[len(done)-1]
	commands := ""
	for _, i := range undoable {
		how := displayCommand(plan.Steps[done[i].step].Rollback)
		if how == "" {
			how = "put back the files as they were: " + done[i].kept.String()
		}
		commands += fmt.Sprintf("\n   step %d: %s", done[i].step+1, how)
	}
	question := fmt.Sprintf("Step %d (%s) failed its %s: %s\nRoll back the %d step(s) that ran, newest first?%s",
		failed.step+1, plan.Steps[failed.step].Why, failed.phase, firstLine(failed), len(undoable), commands)
	update(fmt.Sprintf("Step %d failed · waiting for rollback decision", failed.step+1))
	choice, ok := a.deps.Approver.Select(risk.With(ctx, risk.High), question, []string{optionRollback, optionLeave})
	if ctx.Err() != nil {
		return "Cancelled before rollback. Verify the affected systems before resuming."
	}
	if !ok || choice != optionRollback {
		a.audit(plan, failed.step, phaseRollbackDecline, "", remote.Result{}, nil)
		return "The user chose not to roll back; the steps that ran are still in place."
	}
	incomplete := false
	for _, i := range undoable {
		if ctx.Err() != nil {
			return "Rollback interrupted. Verify each step before resuming."
		}
		update(fmt.Sprintf("Rolling back step %d · %s", done[i].step+1, targets[done[i].step]))
		step := plan.Steps[done[i].step]
		if strings.TrimSpace(step.Rollback) == "" {
			err := a.deps.Keeper.Restore(ctx, done[i].kept)
			a.audit(plan, done[i].step, phaseRollback, "restore "+done[i].kept.String(), remote.Result{}, err)
			done[i].rollback = "files put back from the backup"
			if err != nil {
				incomplete = true
				done[i].rollback = "putting the files back failed: " + err.Error()
			}
			continue
		}
		result, err := a.run(ctx, plan, done[i].step, targets[done[i].step], step.Rollback, done[i].output)
		a.audit(plan, done[i].step, phaseRollback, step.Rollback, result, err)
		incomplete = incomplete || err != nil || !result.OK()
		switch {
		case err != nil:
			done[i].rollback = "rollback failed: " + err.Error()
		case !result.OK():
			done[i].rollback = fmt.Sprintf("rollback failed, exit %d: %s", result.Code, lastLines(result, 3))
		default:
			done[i].rollback = "rolled back"
		}
	}
	if incomplete {
		return "Rollback incomplete. Verify the affected systems before retrying."
	}
	return "Rolled back at the user's request."
}

// Keep shell line boundaries visible, including commands after comments.
func displayCommand(command string) string {
	return strings.ReplaceAll(strings.TrimSpace(strings.ReplaceAll(command, "\r\n", "\n")), "\n", "\n             ")
}

// Preview uses the same path analysis as Keep without opening a connection.
func previewBackup(dialect remote.Dialect, command string) string {
	changes, unknown, err := shell.Changes(shell.Dialect(dialect), command, shell.Where{})
	const label = "\n   backup:   "
	if err != nil {
		return label + "cannot determine affected paths"
	}
	var paths []string
	for _, change := range changes {
		path := change.Path
		if change.Own {
			path += " (folders: mode and owner only)"
		} else {
			path += " (includes folder contents)"
		}
		paths = append(paths, path)
	}
	if len(unknown) > 0 {
		paths = append(paths, "some paths cannot be determined in advance")
	}
	if len(paths) == 0 {
		return label + "no file paths identified"
	}
	return label + strings.Join(paths, ", ")
}

// describe is the plan as the user approves it.
func describe(plan Plan, targets []remote.Target) string {
	var b base.TextBuffer
	b.Addf("Apply this plan? %s\n", plan.Title)
	for i, step := range plan.Steps {
		b.Addf("\n%d. %s, on %s\n   run:      %s\n   check:    %s\n", i+1, step.Why, targets[i], displayCommand(step.Run), displayCommand(step.Check)+step.backupPreview)
		if strings.TrimSpace(step.Rollback) == "" {
			b.Add("   rollback: none\n")
		} else {
			b.Addf("   rollback: %s\n", displayCommand(step.Rollback))
		}
	}
	return b.String()
}

// describeStep is one step as the user approves it.
func describeStep(plan Plan, i int, target remote.Target) string {
	step := plan.Steps[i]
	rollback := "none"
	if strings.TrimSpace(step.Rollback) != "" {
		rollback = displayCommand(step.Rollback)
	}
	return fmt.Sprintf("Run step %d of %d of %q? %s, on %s\n\n   run:      %s\n   check:    %s\n   rollback: %s",
		i+1, len(plan.Steps), plan.Title, step.Why, target, displayCommand(step.Run), displayCommand(step.Check)+step.backupPreview, rollback)
}

// report is what the model reads: one line per step, and the output of the
// command that failed.
func report(plan Plan, done []outcome, note string) string {
	var b base.TextBuffer
	applied := 0
	for _, o := range done {
		if o.ok {
			applied++
		}
	}
	b.Addf("Applied %d of %d steps of %q.\n", applied, len(plan.Steps), plan.Title)
	for _, o := range done {
		status := "ok"
		if !o.ok {
			status = "FAILED at " + o.phase
		}
		if o.rollback != "" {
			status += ", " + o.rollback
		}
		if kept := o.kept.String(); kept != "" {
			status += " (" + kept + ")"
		}
		b.Addf("%d. %s: %s\n", o.step+1, plan.Steps[o.step].Why, status)
	}
	for i := len(done); i < len(plan.Steps); i++ {
		b.Addf("%d. %s: not run\n", i+1, plan.Steps[i].Why)
	}
	if n := len(done); n > 0 && !done[n-1].ok {
		last := done[n-1]
		if last.err != nil {
			b.Addf("\nThe %s command could not run: %v\n", last.phase, last.err)
		} else {
			b.Addf("\nThe %s command exited %d:\n%s\n", last.phase, last.result.Code, toolkit.Compact(strings.TrimSpace(last.result.Stdout+"\n"+last.result.Stderr), 40))
		}
	}
	if note != "" {
		b.Add("\n" + note)
	}
	return strings.TrimRight(b.String(), "\n")
}

// auditRecord is one line of the audit log. Commands hold placeholders and
// output is redacted, so the log has no secret values.
type auditRecord struct {
	Time    time.Time `json:"time"`
	Plan    string    `json:"plan"`
	Step    int       `json:"step,omitempty"`
	Phase   string    `json:"phase"`
	Target  string    `json:"target,omitempty"`
	Command string    `json:"command,omitempty"`
	Code    *int      `json:"code,omitempty"`
	Error   string    `json:"error,omitempty"`
	Output  string    `json:"output,omitempty"`
}

func (a *applier) audit(plan Plan, step int, phase, command string, result remote.Result, err error) {
	if a.deps.AuditDir == "" {
		return
	}
	record := auditRecord{Time: a.deps.Now().UTC(), Plan: plan.Title, Phase: phase, Command: command}
	if step >= 0 {
		record.Step = step + 1
		// validate parsed every target before anything ran.
		if target, err := remote.ParseTarget(plan.Steps[step].Target); err == nil {
			record.Target = target.String()
		}
	}
	if command != "" {
		code := result.Code
		record.Code = &code
		record.Output = toolkit.Compact(strings.TrimSpace(result.Stdout+"\n"+result.Stderr), 60)
	}
	if err != nil {
		record.Error = err.Error()
	}
	if err := appendRecord(a.deps.AuditDir, record); err != nil && a.auditErr == nil {
		a.auditErr = err
	}
}

// appendRecord adds record to the day's audit log.
func appendRecord(dir string, record auditRecord) error {
	line, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, record.Time.Format("2006-01-02")+".jsonl")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(append(line, '\n'))
	return errors.Join(writeErr, file.Close())
}

func AuditHistory(dir string, maxPlans int) string {
	if dir == "" || maxPlans <= 0 {
		return ""
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var files []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".jsonl") {
			files = append(files, entry.Name())
		}
	}
	slices.Sort(files)
	slices.Reverse(files)
	var plans []auditPlan
	pending := map[string][]auditRecord{}
	for _, name := range files {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		lines := strings.Split(string(raw), "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			var record auditRecord
			if strings.TrimSpace(lines[i]) == "" || json.Unmarshal([]byte(lines[i]), &record) != nil {
				continue
			}
			if record.Phase != phaseApproved {
				pending[record.Plan] = append(pending[record.Plan], record)
				continue
			}
			records := pending[record.Plan]
			delete(pending, record.Plan)
			slices.Reverse(records)
			plans = append(plans, auditPlan{title: record.Plan, approved: record.Time, records: records})
			if len(plans) == maxPlans {
				break
			}
		}
		if len(plans) == maxPlans {
			break
		}
	}
	reports := make([]string, len(plans))
	for i, plan := range plans {
		reports[i] = plan.report()
	}
	return strings.Join(reports, "\n\n")
}

type auditPlan struct {
	title    string
	approved time.Time
	records  []auditRecord
}

func (p auditPlan) report() string {
	var b base.TextBuffer
	b.Addf("Change plan %q approved at %s (from the audit log, shared across Ops sessions).\n", p.title, p.approved.Format(time.RFC3339))
	byStep := map[int][]auditRecord{}
	for _, record := range p.records {
		if record.Step > 0 {
			byStep[record.Step] = append(byStep[record.Step], record)
		}
	}
	steps := slices.Sorted(maps.Keys(byStep))
	if len(steps) == 0 {
		b.Add("No steps were recorded.\n")
	}
	var failed []auditRecord
	for _, step := range steps {
		target := remote.Local
		before, started, ran, checked, stopped, runFailed := false, false, false, false, false, false
		var statuses []string
		for _, record := range byStep[step] {
			if record.Target != "" {
				target = record.Target
			}
			switch record.Phase {
			case phaseBefore:
				before = true
			case phaseStarted:
				started = true
			case phaseRun, phaseCheck, phaseRollback:
				ran = ran || record.Phase == phaseRun
				checked = checked || record.Phase == phaseCheck
				ok := record.Error == "" && (record.Code == nil || *record.Code == 0)
				status := record.Phase + " ok"
				if record.Error != "" {
					status = record.Phase + " error: " + record.Error
				} else if !ok {
					status = fmt.Sprintf("%s exit %d", record.Phase, *record.Code)
				}
				statuses = append(statuses, status)
				if !ok && record.Phase != phaseRollback {
					failed = append(failed, record)
					runFailed = runFailed || record.Phase == phaseRun
				}
			case phaseKept:
				if record.Error != "" {
					statuses = append(statuses, "backup error: "+record.Error)
				} else if record.Command != "" {
					statuses = append(statuses, record.Command)
				}
			case phaseStopped:
				stopped = true
				statuses = append(statuses, phaseStopped)
			case phaseRollbackDecline:
				statuses = append(statuses, "rollback declined")
			}
		}
		if !stopped {
			switch {
			case !ran && started:
				statuses = append(statuses, interruptedText)
			case !ran && (before || len(statuses) > 0):
				statuses = append(statuses, "run not recorded")
			case !ran:
				statuses = append(statuses, "not run")
			case !checked && !runFailed:
				statuses = append(statuses, "check not recorded")
			}
		}
		b.Addf("%d. %s: %s\n", step, target, strings.Join(statuses, ", "))
	}
	for _, record := range failed {
		if record.Error != "" {
			b.Addf("\nThe %s command could not run: %s\n", record.Phase, record.Error)
			continue
		}
		output := toolkit.Compact(strings.TrimSpace(record.Output), auditOutputLines)
		if output == "" {
			b.Addf("\nThe %s command exited %d.\n", record.Phase, *record.Code)
			continue
		}
		b.Addf("\nThe %s command exited %d:\n%s\n", record.Phase, *record.Code, output)
	}
	return strings.TrimRight(b.String(), "\n")
}

// firstLine summarises an outcome; unlike base.FirstLine it does not cut
// text.
func firstLine(o outcome) string {
	if o.err != nil {
		return o.err.Error()
	}
	return fmt.Sprintf("exit %d, %s", o.result.Code, lastLines(o.result, 1))
}

func lastLines(result remote.Result, n int) string {
	text := strings.TrimSpace(result.Stderr)
	if text == "" {
		text = strings.TrimSpace(result.Stdout)
	}
	if text == "" {
		return "no output"
	}
	lines := strings.Split(text, "\n")
	return strings.Join(lines[max(len(lines)-n, 0):], " / ")
}
