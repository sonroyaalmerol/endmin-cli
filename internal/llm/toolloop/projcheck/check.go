// Package projcheck is the project_check tool: the native build, lint and test checks of a workspace and its nested projects.
package projcheck

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/scratch"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/tooldef"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/verify"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

const (
	NoTestsRanReport = "no tests ran, check the filter and test discovery"

	defaultCheckTimeout = 10 * time.Minute
	maxCheckTimeout     = 15 * time.Minute
)

var projectCheckDescription = prompt.New("toolloop/project_check", `Run a native project check. Use kind list for detected targets. Nested projects you changed are checked together with the root. Without root targets, kind test runs every nested suite. Set dir to a listed workspace-relative project directory and runner to disambiguate mixed projects. Use a python runner for unittest. Missing runners use the host installer when available. Use kind prepare with a runner to request it without running project code. For test, run filters names with go, cargo, pytest or node. Omit run for a full suite. Go also accepts packages, race, vet and read-only fmt. Set scope instead of packages and run to check only what your changes affect or what failed before, with go, cargo, pytest or node; a check narrowed this way is not the final one. Use the shell for unsupported flags and benchmarks.`)

type SlotKey struct{}

type Slot struct{ Result *projectcheck.Result }

type Workspace struct {
	Focus           *verify.Focus
	Root            string
	Env             []string
	Selector        projectcheck.Selector
	TouchedProjects func(context.Context) []projectcheck.Command
}

const goTestJSONFlag = "-json"

func checkResult(root, kind string, argv []string, run *process.RunResult) projectcheck.Result {
	checked := projectcheck.Result{
		Kind:     kind,
		Status:   projectcheck.StatusPassed,
		Complete: !verify.Interrupted(*run),
		Root:     root,
	}
	if projectcheck.IsGoTest(argv) {
		run.Stdout = checked.ReadGoTests(run.Stdout)
	} else if kind == projectcheck.KindTest {
		checked.ReadNativeTests(argv[0], run.Stdout+"\n"+run.Stderr)
	}
	switch {
	case kind == projectcheck.KindTest && verify.NoTests(argv[0], *run):
		checked.Status = projectcheck.StatusEmpty
	case run.Code != 0 || run.ContextErr != nil:
		checked.Status = projectcheck.StatusFailed
		checked.Diagnostics = projectcheck.ParseDiags(run.Stdout+"\n"+run.Stderr, root)
	case kind == projectcheck.KindTest && projectcheck.IsGoTest(argv) && checked.Passed == 0:
		checked.Status = projectcheck.StatusEmpty
	}
	return checked
}

func Tool(w Workspace) tooldef.Tool {
	return tooldef.Tool{
		ToolSpec: llm.ToolSpec{
			Name:        guard.ProjectCheck,
			Description: projectCheckDescription.Text(),
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["kind"],"properties":{"kind":{"type":"string","enum":["list","prepare","build","lint","test","typecheck","vet","fmt"]},"dir":{"type":"string","minLength":1},"runner":{"type":"string","enum":["go","cargo","npm","make","task","pytest","node","python","python3"]},"packages":{"type":"array","items":{"type":"string"}},"run":{"type":"string"},"race":{"type":"boolean"},"scope":{"type":"string","enum":["impacted","previously_failed","changed_packages"]},"timeoutMs":{"type":"integer","minimum":1}}}`),
		},
		Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args projectcheck.Request
			if err := tooldef.DecodeArgs(raw, &args); err != nil {
				return "", err
			}
			args.Kind = cmp.Or(args.Kind, args.Action)
			dir, err := projectcheck.Directory(w.Root, args.Dir)
			if err != nil {
				return "", err
			}
			if args.Kind == "list" {
				return projectcheck.List(dir), nil
			}
			if args.Kind == "prepare" {
				switch args.Runner {
				case "go", "cargo", "npm", "make", "task", "pytest", "node", "python", "python3":
					if err := base.EnsureProgram(ctx, args.Runner); err != nil {
						return "", err
					}
					return args.Runner + " is available", nil
				default:
					return "", errors.New("prepare requires a supported runner")
				}
			}
			if dir == w.Root && args.Kind != projectcheck.KindFmt && args.Run == "" && len(args.Packages) == 0 && args.Scope == "" {
				return w.fullCheck(ctx, args)
			}
			return w.runProjectCheck(ctx, args, dir)
		},
	}
}

func (w Workspace) fullCheck(ctx context.Context, args projectcheck.Request) (string, error) {
	var requests []projectcheck.Request
	switch {
	case len(projectcheck.Detect(w.Root)) > 0:
		var touched []projectcheck.Command
		if w.TouchedProjects != nil {
			touched = w.TouchedProjects(ctx)
		}
		if len(touched) == 0 {
			return w.runProjectCheck(ctx, args, w.Root)
		}
		requests = append([]projectcheck.Request{args}, projectcheck.OfKind(touched, args.Kind)...)
	case args.Runner == "" && args.Kind == projectcheck.KindTest && !args.Race:
		projects, err := projectcheck.Projects(w.Root)
		if err != nil {
			return "", err
		}
		requests = projectcheck.OfKind(slices.DeleteFunc(projects, func(cmd projectcheck.Command) bool { return cmd.Kind != projectcheck.KindTest }), args.Kind)
	default:
		return w.runProjectCheck(ctx, args, w.Root)
	}
	if len(requests) == 0 {
		return "", errors.New("no matching test check for runner in the workspace")
	}
	return w.checkEach(ctx, args, requests)
}

func (w Workspace) checkEach(ctx context.Context, args projectcheck.Request, requests []projectcheck.Request) (string, error) {
	var report base.TextBuffer
	combined := projectcheck.Result{Kind: args.Kind, Status: projectcheck.StatusPassed, Complete: true, Root: w.Root}
	for _, request := range requests {
		request.TimeoutMS = args.TimeoutMS
		dir, err := projectcheck.Directory(w.Root, request.Dir)
		if err != nil {
			return "", err
		}
		project := request.Dir
		request.Dir = ""
		var slot Slot
		text, err := w.runProjectCheck(context.WithValue(ctx, SlotKey{}, &slot), request, dir)
		if ctx.Err() != nil || project == "" && err != nil {
			return "", cmp.Or(err, ctx.Err())
		}
		if err != nil {
			text, slot.Result = "could not run: "+err.Error(), &projectcheck.Result{Status: projectcheck.StatusFailed}
		}
		one := slot.Result
		if one == nil {
			return "", errors.New("missing project check result")
		}
		report.Addf("%s: %s\n", cmp.Or(project, "."), text)
		combined.Passed += one.Passed
		combined.Failed += one.Failed
		combined.Skipped += one.Skipped
		combined.Complete = combined.Complete && one.Complete
		if combined.Status != projectcheck.StatusFailed && one.Status != projectcheck.StatusPassed {
			combined.Status = one.Status
		}
		for i := range one.FailedTests {
			one.FailedTests[i].Dir = project
		}
		left := projectcheck.MaxCheckEntries - len(combined.FailedTests)
		combined.FailedTests = append(combined.FailedTests, one.FailedTests[:min(len(one.FailedTests), left)]...)
	}
	if slot, ok := ctx.Value(SlotKey{}).(*Slot); ok {
		slot.Result = &combined
	}
	return report.String(), nil
}

func (w Workspace) runProjectCheck(ctx context.Context, args projectcheck.Request, dir string) (out string, err error) {
	argv, selection, err := args.Select(ctx, dir, w.Selector)
	if err != nil {
		return "", err
	}
	timeout := defaultCheckTimeout
	if args.TimeoutMS > 0 {
		timeout = min(time.Duration(args.TimeoutMS)*time.Millisecond, maxCheckTimeout)
	}
	command := strings.Join(argv, " ")
	runArgv := argv
	if args.Kind == projectcheck.KindTest {
		runArgv = projectcheck.TestCommand(argv, w.Env)
	}
	if projectcheck.IsGoTest(argv) {
		runArgv = slices.Insert(slices.Clone(runArgv), 2, goTestJSONFlag)
	}
	env, checkTmp, tempErr := scratch.CheckTemp(w.Env)
	if tempErr != nil {
		slog.Warn("projcheck: make a temporary directory", "error", tempErr)
	}
	defer base.JoinErr(&err, checkTmp.Close)
	env = projectcheck.CommandEnv(runArgv, env)
	result, err := process.RunCommand(ctx, dir, runArgv, env, timeout, tooldef.MaxCaptureBytes)
	if err != nil {
		if argv[0] == projectcheck.GolangciLint && errors.Is(err, exec.ErrNotFound) {
			err = fmt.Errorf("%w; kind vet runs go vet, which finds less", err)
		}
		return "", err
	}
	checked := checkResult(dir, args.Kind, argv, &result)
	checked.Scope, checked.Focused, checked.Fallback = args.Scope, selection.Narrows() || (args.Dir != "" && dir != w.Root), selection.Fallback
	for i := range checked.FailedTests {
		checked.FailedTests[i].Dir = args.Dir
	}
	if args.Kind == projectcheck.KindTest && checked.Complete && checked.Status == projectcheck.StatusPassed {
		w.Focus.Remember(dir, args.Run, argv[0])
	}
	note := scopeNote(checked) + failureNote(checked)
	capped := tooldef.CappedNote(args.TimeoutMS, maxCheckTimeout, result.ContextErr)
	if slot, ok := ctx.Value(SlotKey{}).(*Slot); ok {
		slot.Result = &checked
	}
	switch {
	case args.Kind == projectcheck.KindTest && result.Dropped, checked.Status == projectcheck.StatusPassed && !checked.Complete:
		return note + command + ": incomplete output, narrow the selection\n" + verify.CommandReport(result) + capped, nil
	case checked.Status == projectcheck.StatusEmpty:
		return note + command + ": " + NoTestsRanReport, nil
	}
	return note + verify.CheckReport(command, result) + capped, nil
}

func scopeNote(checked projectcheck.Result) string {
	var note string
	if checked.Fallback != "" {
		note = fmt.Sprintf("scope %s fell back: %s\n", checked.Scope, checked.Fallback)
	}
	if checked.Focused {
		note += "focused check: run the check without scope before you submit. Omit dir for the full workspace\n"
	}
	return note
}

func failureNote(result projectcheck.Result) string {
	if result.Status != projectcheck.StatusFailed || len(result.FailedTests)+len(result.Diagnostics) == 0 {
		return ""
	}
	const maxEntries = 8
	var out base.TextBuffer
	out.Addf("Failure index (%d tests, %d diagnostics)\n", result.Failed, len(result.Diagnostics))
	for _, test := range result.FailedTests[:min(len(result.FailedTests), maxEntries)] {
		out.Addf("test %q %q\n", test.Package, test.Name)
	}
	for _, d := range result.Diagnostics[:min(len(result.Diagnostics), maxEntries)] {
		out.Addf("%s:%d: %s\n", d.File, d.Line, base.ClipBytes(d.Msg, 240))
	}
	return out.String()
}
