package verify

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/scratch"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/tooldef"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

const BreakCheckToolName = "break_check"

var breakCheckDescription = prompt.New("toolloop/break_check", `Prove a test guards a line. Run a clean baseline, replace old once with new in path, rerun the same test and restore the file byte for byte. Select dir and runner as in {{tool "project_check"}}. Use run for a focused test or omit it for the full suite. Reports caught only for recognizable test failures. Timeouts and build failures are inconclusive.`)

type Focus struct {
	mu                  sync.Mutex
	dir, filter, runner string
}

func (f *Focus) Remember(dir, filter, runner string) {
	if f == nil || filter == "" {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dir, f.filter, f.runner = dir, filter, runner
}

func (f *Focus) runnerFor(dir, filter string) string {
	if f == nil || filter == "" {
		return ""
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dir == dir && f.filter == filter {
		for _, cmd := range projectcheck.Detect(dir) {
			if cmd.Kind == projectcheck.KindTest && cmd.Argv[0] == f.runner {
				return f.runner
			}
		}
	}
	return ""
}

// languageRunner is the test runner of path's language, for a project that also
// offers others, such as a Makefile around go test.
func languageRunner(dir, path string) string {
	runner := map[string]string{".go": projectcheck.RunnerGo, ".rs": projectcheck.RunnerCargo}[filepath.Ext(path)]
	for _, cmd := range projectcheck.Detect(dir) {
		if runner != "" && cmd.Kind == projectcheck.KindTest && cmd.Argv[0] == runner {
			return runner
		}
	}
	return ""
}

type Workspace struct {
	Focus      *Focus
	Root       string
	Env        []string
	Mounted    func(path string) bool
	Resolve    func(ctx context.Context, path string) (string, error)
	OnMutation func(MutationResult)
}

type breakCheckArgs struct {
	Dir       string   `json:"dir,omitempty"`
	Runner    string   `json:"runner,omitempty"`
	Path      string   `json:"path"`
	Old       string   `json:"old"`
	New       string   `json:"new"`
	Run       string   `json:"run"`
	Packages  []string `json:"packages,omitempty"`
	Race      bool     `json:"race,omitempty"`
	TimeoutMS int      `json:"timeoutMs,omitempty"`
}

type MutationOutcome string

const (
	MutationNotRun       MutationOutcome = "not run"
	MutationPassed       MutationOutcome = "passed"
	MutationFailed       MutationOutcome = "failed"
	MutationNoTests      MutationOutcome = "matched no test"
	MutationInconclusive MutationOutcome = "inconclusive"
)

type Restoration string

const (
	RestorationNotNeeded Restoration = "no break applied"
	RestorationDone      Restoration = "restored"
	RestorationFailed    Restoration = "restore failed"
)

type MutationResult struct {
	Path        string          `json:"path"`
	Old         string          `json:"old"`
	New         string          `json:"new"`
	Test        string          `json:"test"`
	Baseline    MutationOutcome `json:"baseline"`
	Mutated     MutationOutcome `json:"mutated"`
	Restoration Restoration     `json:"restoration"`
	Final       MutationOutcome `json:"final"`
}

// BreakCheckTool proves a test guards a line in one call: it applies a
// temporary edit, runs only the named tests, restores the file byte for byte
// and reports whether the tests caught the break. Done by hand that is an
// edit, a test run and a reverting edit, each a model turn.
func BreakCheckTool(w Workspace) tooldef.Tool {
	return tooldef.Tool{
		Name:        BreakCheckToolName,
		Description: breakCheckDescription.Text(),
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["path","old","new"],"properties":{"dir":{"type":"string","minLength":1},"runner":{"type":"string","enum":["go","cargo","npm","make","task","pytest","node","python","python3"]},"path":{"type":"string"},"old":{"type":"string"},"new":{"type":"string"},"run":{"type":"string"},"packages":{"type":"array","items":{"type":"string"}},"race":{"type":"boolean"},"timeoutMs":{"type":"integer","minimum":1}}}`),
		Run: func(ctx context.Context, raw json.RawMessage) (out string, err error) {
			var args breakCheckArgs
			if err := tooldef.DecodeArgs(raw, &args); err != nil {
				return "", err
			}
			if args.Old == "" || args.Old == args.New {
				return "", errors.New("old must be nonempty and differ from new")
			}
			if w.Mounted(args.Path) {
				return "", fmt.Errorf("%w: %s", tooldef.ErrMountReadOnly, args.Path)
			}
			dir, err := projectcheck.Directory(w.Root, args.Dir)
			if err != nil {
				return "", err
			}
			if args.Runner == "" && len(args.Packages) == 0 && !args.Race {
				args.Runner = cmp.Or(w.Focus.runnerFor(dir, args.Run), languageRunner(dir, args.Path))
			}
			argv, err := (projectcheck.Request{Runner: args.Runner, Kind: "test", Packages: args.Packages, Run: args.Run, Race: args.Race}).Argv(dir)
			if err != nil {
				return "", err
			}
			resolved, err := w.Resolve(ctx, args.Path)
			if err != nil {
				return "", err
			}
			original, err := os.ReadFile(resolved)
			if err != nil {
				return "", err
			}
			info, err := os.Stat(resolved)
			if err != nil {
				return "", err
			}
			broken, err := applyBreak(original, args.Old, args.New, args.Path)
			if errors.Is(err, errNoBreak) {
				if result, stale := edit.From(ctx).Edit(resolved, args.Path, strings.ReplaceAll(string(original), "\r\n", "\n"), args.Old, args.New); stale == nil {
					broken, err = []byte(result.Text), nil
				} else if !errors.Is(stale, edit.ErrUnknown) {
					err = stale
				}
			}
			if err != nil {
				return "", err
			}
			timeout := tooldef.DefaultCommandTimeout
			if args.TimeoutMS > 0 {
				timeout = min(time.Duration(args.TimeoutMS)*time.Millisecond, tooldef.MaxCommandTimeout)
			}
			runArgv := projectcheck.TestCommand(argv, w.Env)
			// Python can reuse bytecode for a same-size edit in the same second.
			// Isolate both runs from existing caches and leave no mutated bytecode.
			env := w.Env
			if argv[0] == "pytest" || argv[0] == "python" || argv[0] == "python3" {
				cache, cacheErr := os.MkdirTemp("", "endmin-break-*")
				if cacheErr != nil {
					return "", cacheErr
				}
				defer func() { err = errors.Join(err, os.RemoveAll(cache)) }()
				if env == nil {
					env = os.Environ()
				}
				env = append(env[:len(env):len(env)], "PYTHONDONTWRITEBYTECODE=1", "PYTHONPYCACHEPREFIX="+cache)
			}
			env, checkTmp, tempErr := scratch.CheckTemp(env)
			if tempErr != nil {
				slog.Warn("verify: make a temporary directory", "error", tempErr)
			}
			defer base.JoinErr(&err, checkTmp.Close)
			env = projectcheck.CommandEnv(runArgv, env)
			baseline, err := process.RunCommand(ctx, dir, runArgv, env, timeout, tooldef.MaxCaptureBytes)
			if err != nil {
				return "", err
			}
			mutation := MutationResult{Path: args.Path, Old: args.Old, New: args.New, Test: strings.Join(argv, " "), Baseline: testOutcome(argv[0], baseline), Mutated: MutationNotRun, Restoration: RestorationNotNeeded, Final: MutationNotRun}
			if w.OnMutation != nil {
				defer func() { w.OnMutation(mutation) }()
			}
			if NoTests(argv[0], baseline) {
				return "not checked: no test matched before the break. The file is unchanged.", nil
			}
			if baseline.Code != 0 || baseline.ContextErr != nil || baseline.Dropped {
				return "inconclusive: baseline failed or was incomplete. No break applied.\n" + CommandReport(baseline), nil
			}
			if now, err := os.ReadFile(resolved); err != nil || !bytes.Equal(now, original) {
				return "", errors.New("the source changed during the baseline, no break applied")
			}
			restored := false
			restore := func() error {
				if restored {
					return nil
				}
				restored = true
				mutation.Restoration = RestorationFailed
				if err := os.WriteFile(resolved, original, info.Mode().Perm()); err != nil {
					return err
				}
				if now, err := os.ReadFile(resolved); err != nil || !bytes.Equal(now, original) {
					return fmt.Errorf("the restored file differs from the original (%v)", err)
				}
				mutation.Restoration = RestorationDone
				return nil
			}
			// A panic or an early return must not leave the break in the tree.
			defer func() {
				if restoreErr := restore(); restoreErr != nil {
					out, err = "", errors.Join(err, fmt.Errorf("the break was NOT undone: %s still holds it: %w", args.Path, restoreErr))
				}
			}()
			if err := os.WriteFile(resolved, broken, info.Mode().Perm()); err != nil {
				return "", err
			}
			result, runErr := process.RunCommand(ctx, dir, runArgv, env, timeout, tooldef.MaxCaptureBytes)
			mutation.Mutated = MutationInconclusive
			if runErr == nil {
				mutation.Mutated = testOutcome(argv[0], result)
			}
			if err := restore(); err != nil {
				return "", fmt.Errorf("the break was NOT undone: %s still holds it (%w); undo it with edit_file, old %q and new %q", args.Path, err, args.New, args.Old)
			}
			if runErr != nil {
				return "", runErr
			}
			verdict := breakVerdict(argv, args.Run, result)
			if w.OnMutation == nil {
				return verdict, nil
			}
			final, err := process.RunCommand(ctx, dir, runArgv, env, timeout, tooldef.MaxCaptureBytes)
			if err != nil {
				mutation.Final = MutationInconclusive
				return "", err
			}
			if mutation.Final = testOutcome(argv[0], final); mutation.Final != MutationPassed {
				verdict += "\nThe rerun on the restored file did not pass:\n" + CommandReport(final)
			}
			return verdict, nil
		},
	}
}

var errNoBreak = metrics.Because(metrics.RefusedNoMatch, errors.New(tooldef.OldStringAbsent))

// applyBreak replaces the single occurrence of old in data, matching on the
// LF form as edit_file does and keeping a CRLF file CRLF.
func applyBreak(data []byte, old, replacement, path string) ([]byte, error) {
	crlf := edit.UsesCRLF(borrow.View(data))
	content := strings.ReplaceAll(string(data), "\r\n", "\n")
	old = strings.ReplaceAll(old, "\r\n", "\n")
	replacement = strings.ReplaceAll(replacement, "\r\n", "\n")
	switch count := strings.Count(content, old); count {
	case 1:
	case 0:
		return nil, fmt.Errorf("%w in %s", errNoBreak, path)
	default:
		return nil, fmt.Errorf("the old string occurs %d times in %s; add context so it names one place", count, path)
	}
	out := strings.Replace(content, old, replacement, 1)
	if crlf {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	return []byte(out), nil
}

func breakVerdict(argv []string, run string, result process.RunResult) string {
	const restored = " The file is restored."
	report := CheckReport(strings.Join(argv, " "), result)
	if Interrupted(result) {
		return "inconclusive: the test run was interrupted or truncated." + restored + "\n" + report
	}
	switch testOutcome(argv[0], result) {
	case MutationNoTests:
		return fmt.Sprintf("not checked: no test matched run %q, so nothing ran against the break.%s", run, restored)
	case MutationPassed:
		return fmt.Sprintf("NOT caught: %q still passes with the break, so it does not guard this line.%s", run, restored)
	case MutationFailed:
		return "caught: the break made the tests fail." + restored + "\n" + report
	}
	return "inconclusive: the tests reached no verdict with the break (it did not compile, or the run timed out), so it says nothing about the test." + restored + "\n" + report
}

func Interrupted(result process.RunResult) bool {
	return result.ContextErr != nil || result.TimedOut || result.Dropped
}

func testOutcome(runner string, result process.RunResult) MutationOutcome {
	switch {
	case Interrupted(result):
		return MutationInconclusive
	case NoTests(runner, result):
		return MutationNoTests
	case result.Code == 0:
		return MutationPassed
	case testFailure(result.Stdout + "\n" + result.Stderr):
		return MutationFailed
	}
	return MutationInconclusive
}

// A successful runner exit alone does not establish that a test ran.
func NoTests(runner string, result process.RunResult) bool {
	if result.ContextErr != nil || result.Dropped {
		return false
	}
	if runner == "go" {
		return result.Code == 0 && (NoTestRan(result.Stdout) || strings.Contains(result.Stdout, "[no test files]") && !strings.Contains(result.Stdout, "ok\t") && !strings.Contains(result.Stdout, "ok "))
	}
	return projectcheck.EmptySuite(runner, result.Code, result.Stdout+"\n"+result.Stderr)
}

func testFailure(output string) bool {
	for line := range strings.Lines(output) {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "FAIL: test"), strings.HasPrefix(line, "--- FAIL:"), strings.HasPrefix(line, "test result: FAILED."), strings.HasPrefix(line, "FAILED ") && strings.Contains(line, "::"), strings.HasPrefix(line, "FAIL ") && strings.Contains(line, ".test."), strings.Contains(line, "ERR_ASSERTION"):
			return true
		}
	}
	return false
}
