// Package change is the one way a workflow changes live systems.
package change

import (
	"cmp"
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

const (
	stepTimeout = 10 * time.Minute

	optionApply    = "Apply it"
	optionReject   = "Don't apply it"
	optionRun      = "Run it"
	optionStop     = "Stop here"
	optionRollback = "Roll back"
	optionLeave    = "Leave things as they are"

	phaseApproved        = "approved"
	phaseRun             = "run"
	phaseCheck           = "check"
	phaseRollback        = "rollback"
	phaseStopped         = "stopped"
	phaseKept            = "kept"
	phaseBefore          = "before"
	phaseRollbackDecline = "rollback-declined"
	phaseStarted         = "started"

	auditOutputLines    = 10
	rollbackOutputLines = 3
	failedOutputLines   = 40
	interruptedText     = "interrupted before it finished; check the live state before going on"
)

// Approver asks the user to choose; the host's UI is one.
type Approver = remote.Approver

type Deps struct {
	Exec     *remote.Executor
	Approver Approver
	// AuditDir receives one JSON-lines log per day; empty disables it.
	AuditDir  string
	Now       func() time.Time
	Consulted func(target remote.Target, dialect remote.Dialect, program string) bool
	Gate      func(Change) error
	Keeper    *backups.Keeper
	Systems   map[string]System
	Applied   func(report string)
}

type System interface {
	Check(ctx context.Context, change Change) error
	// Risk says how risky a request is, and why.
	Risk(request string) (risk.Level, string)
	Run(ctx context.Context, request, ran string) (remote.Result, error)
	// Before is what a request is about to change, for the audit log; empty
	// when there is nothing yet.
	Before(ctx context.Context, request string) string
}

type Change struct {
	Target       string
	Why          string
	Command      string
	Check        string
	Rollback     string
	Timeout      time.Duration
	MaxLines     int
	AfterFailure bool

	system System
}

type Applier struct {
	deps     Deps
	order    *order
	auditErr error
}

type order struct {
	sync.Mutex
	held  string
	retry attempt
}

type attempt struct{ target, command string }

func (c Change) attempt() attempt {
	return attempt{strings.TrimSpace(c.Target), c.Command}
}

func New(deps Deps) *Applier {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	return &Applier{deps: deps, order: &order{}}
}

func (a *Applier) Gated(gate func(Change) error) *Applier {
	deps := a.deps
	deps.Gate = gate
	return &Applier{deps: deps, order: a.order}
}

type outcome struct {
	ran      bool
	ok       bool
	phase    string // run or check, where it failed
	result   remote.Result
	err      error
	rollback string // how its rollback went, if it was rolled back
	output   string
	kept     backups.Kept
}

func (a *Applier) HoldBack(c Change) {
	a.order.Lock()
	defer a.order.Unlock()
	a.holdBack(c)
}

func (a *Applier) holdBack(c Change) {
	if a.order.held != "" && !c.AfterFailure {
		return
	}
	a.order.held = fmt.Sprintf("%q was not applied", cmp.Or(c.Why, c.Command))
	a.order.retry = c.attempt()
}

func (a *Applier) Apply(ctx context.Context, c Change, update adapter.Update) (adapter.ToolResult, error) {
	a.order.Lock()
	defer a.order.Unlock()
	if a.order.held != "" && !c.AfterFailure && c.attempt() != a.order.retry {
		return toolkit.Fail("Not run, and the user was not asked: the change %s. Check the live state, then send this change again with after_failure true if it is still right.", a.order.held), nil
	}
	a.auditErr = nil
	if update == nil {
		update = func(string) {}
	}
	c.system = a.deps.Systems[strings.TrimSpace(c.Target)]
	update("Checking the change and its target")
	target, preview, err := a.validate(ctx, c)
	if err != nil {
		a.holdBack(c)
		return toolkit.Fail("Not run, and the user was not asked: %v", err), nil
	}
	if a.deps.Approver == nil || !a.deps.Approver.HasUI() {
		return toolkit.Fail("A change needs a person to approve it, and this session has none."), nil
	}
	options := []string{optionApply, optionReject, risk.Safer}
	update("Waiting for approval")
	asking := risk.With(ctx, Level(c))
	choice, ok := a.deps.Approver.Select(asking, describe(c, target, preview), options)
	if ok && choice == risk.Safer {
		a.holdBack(c)
		a.audit(c, false, "safer way wanted", "", remote.Result{}, nil)
		return toolkit.Text("Nothing was changed. " + risk.SaferWay), nil
	}
	if !ok || choice != optionApply {
		a.holdBack(c)
		a.audit(c, false, "rejected", "", remote.Result{}, nil)
		return toolkit.Text("The user did not approve the change; nothing was changed. Ask what they want different."), nil
	}
	a.audit(c, false, phaseApproved, "", remote.Result{}, nil)
	progress := func(action string) {
		update(fmt.Sprintf("%s · %s · %s", target, action, base.OneLine(c.Why)))
	}
	o := outcome{}
	note := ""
	kept, verdict := a.keep(ctx, asking, c, target, progress)
	switch {
	case ctx.Err() != nil:
		note = "Cancelled before the command ran; nothing was changed."
	case verdict != risk.Approved:
		a.holdBack(c)
		note = "The user stopped the change before it ran; nothing was changed."
		if told := verdict.Told(""); told != "" {
			note += "\n" + told
		}
	default:
		o = a.runChange(ctx, c, target, progress)
		o.kept = kept
		switch {
		case o.ok:
		case ctx.Err() != nil:
			note = "Stopped: the session was cancelled; nothing was rolled back."
		default:
			note = a.offerRollback(ctx, c, target, &o, update)
		}
	}
	if o.ran {
		a.order.held, a.order.retry = "", attempt{}
		if !o.ok {
			a.order.held = fmt.Sprintf("%q failed", c.Why)
		}
	}
	if a.auditErr != nil {
		note = strings.TrimSpace(note + "\nThe audit log could not be written: " + a.auditErr.Error())
	}
	text := report(c, target, o, note)
	if a.deps.Applied != nil {
		a.deps.Applied(text)
	}
	return adapter.ToolResult{Text: text, IsError: o.ran && !o.ok}, nil
}

func (a *Applier) validate(ctx context.Context, c Change) (remote.Target, string, error) {
	var none remote.Target
	if a.deps.Gate != nil {
		if err := a.deps.Gate(c); err != nil {
			return none, "", err
		}
	}
	if strings.TrimSpace(c.Why) == "" || strings.TrimSpace(c.Command) == "" || strings.TrimSpace(c.Check) == "" {
		return none, "", errors.New("a change needs why, command and check")
	}
	target, err := remote.ParseTarget(c.Target)
	if err != nil {
		return none, "", err
	}
	if c.system != nil {
		return target, "", c.system.Check(ctx, c)
	}
	profile, err := a.deps.Exec.Profile(ctx, target)
	if err != nil {
		return none, "", err
	}
	preview := ""
	if a.deps.Keeper != nil {
		preview = previewBackup(profile.Dialect, c.Command)
	}
	if a.deps.Consulted == nil {
		return target, preview, nil
	}
	var where shell.Where
	if target.Host == "" {
		where.Root = a.deps.Exec.LocalDir
	}
	var unread []string
	for _, command := range []string{c.Command, c.Check, c.Rollback} {
		for _, program := range shell.RequiredManuals(shell.Dialect(profile.Dialect), command, where) {
			entry := program + " on " + target.String()
			if !a.deps.Consulted(target, profile.Dialect, program) && !slices.Contains(unread, entry) {
				unread = append(unread, entry)
			}
		}
	}
	if len(unread) > 0 {
		return none, "", fmt.Errorf("read the manual of %s with ops_manual first, and check every flag the change uses against it", strings.Join(unread, ", "))
	}
	return target, preview, nil
}

func (a *Applier) keep(ctx, asking context.Context, c Change, target remote.Target, progress func(string)) (backups.Kept, risk.Verdict) {
	if a.deps.Keeper == nil || c.system != nil {
		return backups.Kept{}, risk.Approved
	}
	progress("Preparing backup")
	profile, err := a.deps.Exec.Profile(ctx, target)
	kept := backups.Kept{Target: target}
	if err == nil {
		kept, err = a.deps.Keeper.Keep(ctx, target, profile.Dialect, c.Command, c.Why, func(read string) { progress("Backing up · " + read) })
	}
	if err == nil {
		if kept.HasRollbackFiles() || len(kept.Unknown) > 0 {
			a.audit(c, true, phaseKept, kept.String(), remote.Result{}, nil)
		}
		return kept, risk.Approved
	}
	a.audit(c, true, phaseKept, "", remote.Result{}, err)
	if ctx.Err() != nil {
		return kept, risk.Refused
	}
	progress("Backup failed · waiting for approval")
	question := fmt.Sprintf("The files that %q changes could not be backed up first: %v\nRun it anyway, without a way back?", c.Why, err)
	verdict := risk.Ask(asking, a.deps.Approver, risk.Of(asking), question, optionRun, optionStop)
	if verdict != risk.Approved {
		a.audit(c, true, phaseStopped, "", remote.Result{}, nil)
	}
	return kept, verdict
}

func (a *Applier) runChange(ctx context.Context, c Change, target remote.Target, progress func(string)) outcome {
	o := outcome{ran: true}
	if c.system != nil {
		a.audit(c, true, phaseBefore, c.Command, remote.Result{Stdout: c.system.Before(ctx, c.Command)}, nil)
	}
	for _, phase := range []struct{ name, action, command string }{{phaseRun, "Running", c.Command}, {phaseCheck, "Checking", c.Check}} {
		progress(phase.action)
		if ctx.Err() != nil {
			o.phase, o.err = phase.name, ctx.Err()
			return o
		}
		a.audit(c, true, phaseStarted, "", remote.Result{}, nil)
		result, err := a.run(ctx, c, target, phase.command, o.output)
		if ctx.Err() != nil && (err != nil || !result.OK()) {
			err = fmt.Errorf("%s: %w", interruptedText, ctx.Err())
		}
		a.audit(c, true, phase.name, phase.command, result, err)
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

func (a *Applier) run(ctx context.Context, c Change, target remote.Target, command, ran string) (remote.Result, error) {
	timeout := cmp.Or(c.Timeout, stepTimeout)
	if c.system != nil {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		return c.system.Run(ctx, command, ran)
	}
	return a.deps.Exec.Run(ctx, target, command, timeout)
}

func (a *Applier) offerRollback(ctx context.Context, c Change, target remote.Target, o *outcome, update adapter.Update) string {
	how := displayCommand(c.Rollback)
	if how == "" {
		if a.deps.Keeper == nil || !o.kept.HasRollbackFiles() {
			return "There is no rollback or backup; nothing was undone."
		}
		how = "put back the files as they were: " + o.kept.String()
	}
	question := fmt.Sprintf("%q failed its %s: %s\nRoll it back?\n\n   %s", c.Why, o.phase, firstLine(*o), how)
	update("Failed · waiting for rollback decision")
	choice, ok := a.deps.Approver.Select(risk.With(ctx, risk.High), question, []string{optionRollback, optionLeave})
	if ctx.Err() != nil {
		return "Cancelled before rollback. Verify the affected systems before resuming."
	}
	if !ok || choice != optionRollback {
		a.audit(c, true, phaseRollbackDecline, "", remote.Result{}, nil)
		return "The user chose not to roll back; the change is still in place."
	}
	update(fmt.Sprintf("Rolling back · %s", target))
	const incomplete = "Rollback incomplete. Verify the affected systems before retrying."
	const complete = "Rolled back at the user's request."
	if strings.TrimSpace(c.Rollback) == "" {
		err := a.deps.Keeper.Restore(ctx, o.kept)
		a.audit(c, true, phaseRollback, "restore "+o.kept.String(), remote.Result{}, err)
		if err != nil {
			o.rollback = "putting the files back failed: " + err.Error()
			return incomplete
		}
		o.rollback = "files put back from the backup"
		return complete
	}
	result, err := a.run(ctx, c, target, c.Rollback, o.output)
	a.audit(c, true, phaseRollback, c.Rollback, result, err)
	switch {
	case err != nil:
		o.rollback = "rollback failed: " + err.Error()
	case !result.OK():
		o.rollback = fmt.Sprintf("rollback failed, exit %d: %s", result.Code, lastLines(result, rollbackOutputLines))
	default:
		o.rollback = "rolled back"
		return complete
	}
	return incomplete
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

func describe(c Change, target remote.Target, preview string) string {
	rollback := "none"
	if strings.TrimSpace(c.Rollback) != "" {
		rollback = displayCommand(c.Rollback)
	}
	return fmt.Sprintf("Make this change? %s, on %s\n\n   command:  %s\n   check:    %s\n   rollback: %s",
		c.Why, target, displayCommand(c.Command), displayCommand(c.Check)+preview, rollback)
}

func report(c Change, target remote.Target, o outcome, note string) string {
	var b base.TextBuffer
	status := "was not run"
	switch {
	case o.ok:
		status = "was applied and passed its check"
	case o.ran:
		status = "FAILED at " + o.phase
	}
	if o.rollback != "" {
		status += ", " + o.rollback
	}
	if kept := o.kept.String(); kept != "" {
		status += " (" + kept + ")"
	}
	b.Addf("%q on %s %s.\n", c.Why, target, status)
	switch {
	case o.ran && !o.ok && o.err != nil:
		b.Addf("\nThe %s command could not run: %v\n", o.phase, o.err)
	case o.ran && !o.ok:
		b.Addf("\nThe %s command exited %d:\n%s\n", o.phase, o.result.Code, toolkit.Compact(strings.TrimSpace(o.result.Stdout+"\n"+o.result.Stderr), cmp.Or(c.MaxLines, failedOutputLines)))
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
	Change  string    `json:"plan"`
	Step    int       `json:"step,omitempty"`
	Phase   string    `json:"phase"`
	Target  string    `json:"target,omitempty"`
	Command string    `json:"command,omitempty"`
	Code    *int      `json:"code,omitempty"`
	Error   string    `json:"error,omitempty"`
	Output  string    `json:"output,omitempty"`
}

func (a *Applier) audit(c Change, atStep bool, phase, command string, result remote.Result, err error) {
	if a.deps.AuditDir == "" {
		return
	}
	record := auditRecord{Time: a.deps.Now().UTC(), Change: c.Why, Phase: phase, Command: command}
	if atStep {
		record.Step = 1
		if target, err := remote.ParseTarget(c.Target); err == nil {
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

func AuditHistory(dir string, maxChanges int) string {
	if dir == "" || maxChanges <= 0 {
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
	var changes []auditedChange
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
				pending[record.Change] = append(pending[record.Change], record)
				continue
			}
			records := pending[record.Change]
			delete(pending, record.Change)
			slices.Reverse(records)
			changes = append(changes, auditedChange{why: record.Change, approved: record.Time, records: records})
			if len(changes) == maxChanges {
				break
			}
		}
		if len(changes) == maxChanges {
			break
		}
	}
	reports := make([]string, len(changes))
	for i, change := range changes {
		reports[i] = change.report()
	}
	return strings.Join(reports, "\n\n")
}

type auditedChange struct {
	why      string
	approved time.Time
	records  []auditRecord
}

func (p auditedChange) report() string {
	var b base.TextBuffer
	b.Addf("Change %q approved at %s (from the audit log, shared across Ops sessions).\n", p.why, p.approved.Format(time.RFC3339))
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
