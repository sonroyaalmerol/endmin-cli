package toolloop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
)

const GoBreakCheckToolName = "go_break_check"

type goBreakCheckArgs struct {
	Path      string   `json:"path"`
	Old       string   `json:"old"`
	New       string   `json:"new"`
	Run       string   `json:"run"`
	Packages  []string `json:"packages,omitempty"`
	Race      bool     `json:"race,omitempty"`
	TimeoutMS int      `json:"timeoutMs,omitempty"`
}

// goBreakCheckTool proves a test guards a line in one call: it applies a
// temporary edit, runs only the named tests, restores the file byte for byte
// and reports whether the tests caught the break. Done by hand that is an
// edit, a test run and a reverting edit, each a model turn.
func goBreakCheckTool(w workspace) Tool {
	return Tool{
		Name:        GoBreakCheckToolName,
		Description: "Prove a test guards a line: replace old with new in path (old must occur exactly once), run go test -run run on packages (default ./...), then restore the file exactly. Reports caught (the tests failed, with the failing lines), NOT caught (they still passed), not checked (run matched no test) or inconclusive (the break did not compile or timed out). Use it after writing a test, once per line the test guards.",
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["path","old","new","run"],"properties":{"path":{"type":"string"},"old":{"type":"string"},"new":{"type":"string"},"run":{"type":"string"},"packages":{"type":"array","items":{"type":"string"}},"race":{"type":"boolean"},"timeoutMs":{"type":"integer","minimum":1}}}`),
		Run: func(ctx context.Context, raw json.RawMessage) (out string, err error) {
			var args goBreakCheckArgs
			if err := DecodeArgs(raw, &args); err != nil {
				return "", err
			}
			if strings.TrimSpace(args.Run) == "" {
				return "", errors.New("run is required: name the test that should catch the break")
			}
			if args.Old == "" || args.Old == args.New {
				return "", errors.New("old must be nonempty and differ from new")
			}
			if _, _, ok := w.mountKey(args.Path); ok {
				return "", fmt.Errorf("%w: %s", ErrMountReadOnly, args.Path)
			}
			argv, err := goCheckArgv(goCheckArgs{Kind: "test", Packages: args.Packages, Run: args.Run, Race: args.Race})
			if err != nil {
				return "", err
			}
			resolved, err := w.resolve(args.Path, true)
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
			if err := os.WriteFile(resolved, broken, info.Mode().Perm()); err != nil {
				return "", err
			}
			restored := false
			restore := func() error {
				if restored {
					return nil
				}
				restored = true
				if err := os.WriteFile(resolved, original, info.Mode().Perm()); err != nil {
					return err
				}
				if now, err := os.ReadFile(resolved); err != nil || !bytes.Equal(now, original) {
					return fmt.Errorf("the restored file differs from the original (%v)", err)
				}
				return nil
			}
			// A panic or an early return must not leave the break in the tree.
			defer func() {
				if restoreErr := restore(); restoreErr != nil {
					out, err = "", errors.Join(err, fmt.Errorf("the break was NOT undone: %s still holds it: %w", args.Path, restoreErr))
				}
			}()
			timeout := defaultBashTimeout
			if args.TimeoutMS > 0 {
				timeout = min(time.Duration(args.TimeoutMS)*time.Millisecond, maxBashTimeout)
			}
			result, runErr := process.RunCommand(ctx, w.root, argv, w.env, timeout, maxToolTextBytes)
			if err := restore(); err != nil {
				return "", fmt.Errorf("the break was NOT undone: %s still holds it (%w); undo it with edit_file, old %q and new %q", args.Path, err, args.New, args.Old)
			}
			if runErr != nil {
				return "", runErr
			}
			return breakVerdict(strings.Join(argv, " "), args.Run, result), nil
		},
	}
}

var errNoBreak = errors.New("the old string does not occur")

// applyBreak replaces the single occurrence of old in data, matching on the
// LF form as edit_file does and keeping a CRLF file CRLF.
func applyBreak(data []byte, old, replacement, path string) ([]byte, error) {
	crlf := hasCRLF(data)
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

func breakVerdict(command, run string, result process.RunResult) string {
	const restored = " The file is restored."
	report := goCheckReport(command, result)
	switch {
	case result.Code == 0 && result.ContextErr == nil && noTestRan(result.Stdout):
		return fmt.Sprintf("not checked: no test matched run %q, so nothing ran against the break.%s", run, restored)
	case result.Code == 0 && result.ContextErr == nil:
		return fmt.Sprintf("NOT caught: %q still passes with the break, so it does not guard this line.%s", run, restored)
	case strings.Contains(result.Stdout, "--- FAIL"):
		return "caught: the break made the tests fail." + restored + "\n" + report
	}
	return "inconclusive: the tests reached no verdict with the break (it did not compile, or the run timed out), so it says nothing about the test." + restored + "\n" + report
}
