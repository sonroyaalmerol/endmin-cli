package projectcheck

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// List shows the actual native targets, including the runner needed to
// disambiguate a workspace with several toolchains.
func List(root string) string {
	var lines []string
	projects, err := Projects(root)
	if err != nil {
		return err.Error()
	}
	for _, cmd := range projects {
		runner, kind, _ := strings.Cut(cmd.Name, "-")
		where := ""
		if cmd.Dir != "" {
			where = fmt.Sprintf(" dir=%q", cmd.Dir)
		}
		if kind == KindTest {
			switch runner {
			case RunnerGo:
				where += " language=Go focus=run,packages supports=race,fmt"
			case RunnerCargo:
				where += " language=Rust focus=run"
			case RunnerPytest:
				where += " language=Python focus=run"
			case RunnerNode:
				where += " language=JavaScript focus=run"
			}
		}
		lines = append(lines, fmt.Sprintf("%s (runner=%s kind=%s%s): %s", cmd.Name, runner, kind, where, strings.Join(cmd.Argv, " ")))
	}
	if len(lines) == 0 {
		return "No native targets detected. Specify a supported runner or use the project's own command."
	}
	return strings.Join(lines, "\n")
}

const (
	checkForRunner = "check for runner"
	selectARunner  = "select a runner"
	needsGoRunner  = "require the Go runner"
	noNameFilter   = "has no portable name filter"
)

var errNeedsGoRunner = errors.New("packages and race " + needsGoRunner)

func IsWrongRunner(message string) bool {
	return slices.ContainsFunc([]string{checkForRunner, selectARunner, needsGoRunner, noNameFilter}, func(refusal string) bool {
		return strings.Contains(message, refusal)
	})
}

const (
	RunnerGo     = "go"
	RunnerCargo  = "cargo"
	RunnerNode   = "node"
	RunnerPytest = "pytest"
)

type Scope string

const (
	ScopeImpacted         Scope = "impacted"
	ScopePreviouslyFailed Scope = "previously_failed"
	ScopeChangedPackages  Scope = "changed_packages"
)

var scopes = []Scope{ScopeImpacted, ScopePreviouslyFailed, ScopeChangedPackages}

type Selection struct {
	Packages []string
	Run      string
	// Tests are the files or names a runner other than Go takes.
	Tests    []string
	Fallback string
}

func (s Selection) Narrows() bool {
	return len(s.Packages) > 0 || s.Run != "" || len(s.Tests) > 0
}

// takesTests says the command accepts the tests to run after its own arguments.
func takesTests(argv []string) bool {
	switch argv[0] {
	case RunnerPytest:
		return len(argv) == 1
	case RunnerNode, RunnerCargo:
		return len(argv) == 2 && strings.TrimPrefix(argv[1], "--") == KindTest
	}
	return false
}

func withTests(argv, tests []string) []string {
	argv = slices.Clone(argv)
	if len(tests) > 0 && argv[0] == RunnerCargo {
		argv = append(argv, "--")
	}
	return append(argv, tests...)
}

type Selector func(ctx context.Context, req Request) (Selection, error)

// Request describes a native check without accepting executable names or flags.
type Request struct {
	Dir       string   `json:"dir,omitempty"`
	Runner    string   `json:"runner,omitempty"`
	Kind      string   `json:"kind"`
	Packages  []string `json:"packages,omitempty"`
	Run       string   `json:"run,omitempty"`
	Race      bool     `json:"race,omitempty"`
	TimeoutMS int      `json:"timeoutMs,omitempty"`
	// Action stands in for kind: git_inspect names its mode action, and
	// models carry that name over.
	Action string `json:"action,omitempty"`
	Scope  Scope  `json:"scope,omitempty"`
}

func (args Request) Select(ctx context.Context, root string, selector Selector) ([]string, Selection, error) {
	argv, err := args.Argv(root)
	if err != nil || args.Scope == "" {
		return argv, Selection{}, err
	}
	if !slices.Contains(scopes, args.Scope) {
		return nil, Selection{}, fmt.Errorf("unknown scope %q: use one of %v", args.Scope, scopes)
	}
	if len(args.Packages) > 0 || args.Run != "" {
		return nil, Selection{}, errors.New("scope selects the packages and tests: omit packages and run")
	}
	var selection Selection
	switch {
	case !takesGoPackages(argv) && !takesTests(argv):
		selection.Fallback = argv[0] + " takes no selection of tests"
	case selector == nil:
		selection.Fallback = "this session has no impact analysis"
	default:
		request := args
		if takesTests(argv) {
			request.Runner = argv[0]
		} else {
			request.Runner = RunnerGo
		}
		if selection, err = selector(ctx, request); err != nil {
			if ctx.Err() != nil {
				return nil, Selection{}, ctx.Err()
			}
			selection = Selection{Fallback: "the selection failed: " + err.Error()}
		}
	}
	if !selection.Narrows() && selection.Fallback == "" {
		selection.Fallback = "the selection named no target"
	}
	if takesTests(argv) {
		return withTests(argv, selection.Tests), selection, nil
	}
	args.Packages, args.Run = selection.Packages, selection.Run
	argv, err = args.Argv(root)
	return argv, selection, err
}

func takesGoPackages(argv []string) bool {
	return argv[0] == "go" || argv[0] == "gofmt" || argv[0] == GolangciLint
}

// Argv selects one check without evaluating model-supplied shell text.
func (args Request) Argv(root string) ([]string, error) {
	if args.Kind == "" {
		args.Kind = args.Action
	}
	runner, kind, run := args.Runner, args.Kind, strings.TrimSpace(args.Run)
	if run != "" && kind != "test" {
		return nil, fmt.Errorf("run only applies to tests")
	}
	goOptions := args.Race || len(args.Packages) > 0
	if runner == "" && (kind == "vet" || kind == "fmt" || goOptions && exists(filepath.Join(root, "go.mod"))) {
		runner = "go"
	}
	if runner == "go" {
		return args.goArgv(root)
	}
	if goOptions {
		return nil, errNeedsGoRunner
	}
	if (runner == "python" || runner == "python3") && kind == KindTest {
		argv := unittestArgv(runner)
		if run != "" {
			argv = append(argv, "-k", run)
		}
		return argv, nil
	}
	if runner == "node" && kind == "test" {
		argv := []string{"node", "--test"}
		if run != "" {
			argv = append(argv, "--test-name-pattern="+run)
		}
		return argv, nil
	}
	var selected []string
	for _, cmd := range Detect(root) {
		if runner != "" && runner != cmd.Argv[0] {
			continue
		}
		// npm typecheck is grouped with builds in workflow summaries, but a
		// focused request must run the specific script the caller selected.
		if cmd.Name != cmd.Argv[0]+"-"+kind && !(kind == "lint" && cmd.Name == "go-vet") {
			continue
		}
		if selected != nil {
			return nil, fmt.Errorf("multiple %s checks, "+selectARunner+":\n%s", kind, List(root))
		}
		selected = cmd.Argv
	}
	if selected == nil && runner == "pytest" && kind == "test" {
		selected = []string{"pytest"}
	}
	if selected == nil {
		return nil, fmt.Errorf("no matching %s "+checkForRunner+" %q. %s", kind, runner, List(root))
	}
	if selected[0] == "node" || selected[0] == "python3" || selected[0] == "python" {
		args.Runner = selected[0]
		return args.Argv(root)
	}
	if selected[0] == "go" {
		return args.goArgv(root)
	}
	if run == "" {
		return selected, nil
	}
	switch selected[0] {
	case "pytest":
		return append(selected, "-k="+run), nil
	case "cargo":
		if strings.HasPrefix(run, "-") {
			return nil, fmt.Errorf("expected a test name, got a flag")
		}
		return append(selected, run), nil
	default:
		return nil, fmt.Errorf("%s "+noNameFilter+". Omit run for the full suite or use the project's focused command", selected[0])
	}
}

func (args Request) goArgv(root string) ([]string, error) {
	packages := args.Packages
	if len(packages) == 0 {
		packages = []string{"./..."}
	}
	for _, pkg := range packages {
		if strings.HasPrefix(strings.TrimSpace(pkg), "-") {
			return nil, errors.New("packages must be import paths or patterns, not flags")
		}
	}
	if args.Kind == "lint" && Golangci(root) {
		if args.Race {
			return nil, errors.New("race applies to build and test; golangci-lint has no race detector")
		}
		return append([]string{GolangciLint, "run"}, packages...), nil
	}
	if args.Kind == "lint" {
		args.Kind = "vet"
	}
	var argv []string
	switch args.Kind {
	case "build", "vet":
		argv = []string{"go", args.Kind}
	case "test":
		argv = []string{"go", "test", "-count=1"}
		if run := strings.TrimSpace(args.Run); run != "" {
			argv = append(argv, "-run", run)
		}
	case "fmt":
		if args.Race {
			return nil, errors.New("race applies to build and test; gofmt has no race detector")
		}
		// gofmt takes directories and walks them, so a ./... pattern names
		// the directory it starts from.
		argv = []string{"gofmt", "-l", "-d"}
		for _, pkg := range packages {
			dir := strings.TrimSuffix(strings.TrimSpace(pkg), "/...")
			if dir == "" {
				dir = "."
			}
			argv = append(argv, dir)
		}
		return argv, nil
	default:
		return nil, fmt.Errorf("unknown kind %q: use build, vet, test or fmt", args.Kind)
	}
	if args.Race {
		if args.Kind == "vet" {
			return nil, errors.New("race applies to build and test; go vet has no race detector")
		}
		argv = append(argv, "-race")
	}
	return append(argv, packages...), nil
}
