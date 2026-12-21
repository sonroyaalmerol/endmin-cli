package projectcheck

import (
	"errors"
	"fmt"
	"strings"
)

// List shows the actual native targets, including the runner needed to
// disambiguate a workspace with several toolchains.
func List(root string) string {
	var lines []string
	for _, cmd := range Detect(root) {
		runner, kind, _ := strings.Cut(cmd.Name, "-")
		lines = append(lines, fmt.Sprintf("%s (runner=%s kind=%s): %s", cmd.Name, runner, kind, strings.Join(cmd.Argv, " ")))
	}
	if len(lines) == 0 {
		return "No native targets detected. Specify a supported runner or use the project's own command."
	}
	return strings.Join(lines, "\n")
}

// Request describes a native check without accepting executable names or flags.
type Request struct {
	Runner    string   `json:"runner,omitempty"`
	Kind      string   `json:"kind"`
	Packages  []string `json:"packages,omitempty"`
	Run       string   `json:"run,omitempty"`
	Race      bool     `json:"race,omitempty"`
	TimeoutMS int      `json:"timeoutMs,omitempty"`
	// Action stands in for kind: git_inspect names its mode action, and
	// models carry that name over.
	Action string `json:"action,omitempty"`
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
	if runner == "" && (kind == "vet" || kind == "fmt") {
		runner = "go"
	}
	if runner == "go" {
		return args.goArgv(root)
	}
	if runner != "" && (args.Race || len(args.Packages) > 0) {
		return nil, errors.New("packages and race require the Go runner")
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
			return nil, fmt.Errorf("multiple %s checks, select a runner:\n%s", kind, List(root))
		}
		selected = cmd.Argv
	}
	if selected == nil && runner == "pytest" && kind == "test" {
		selected = []string{"pytest"}
	}
	if selected == nil {
		return nil, fmt.Errorf("no matching %s check for runner %q. %s", kind, runner, List(root))
	}
	if selected[0] == "go" {
		return args.goArgv(root)
	}
	if args.Race || len(args.Packages) > 0 {
		return nil, errors.New("packages and race require the Go runner")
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
		return nil, fmt.Errorf("%s has no portable name filter. Omit run for the full suite or use the project's focused command", selected[0])
	}
}

func (args Request) goArgv(root string) ([]string, error) {
	packages := args.Packages
	if len(packages) == 0 {
		packages = []string{"./..."}
	}
	if args.Kind == "lint" && Golangci(root) {
		if !golangciFound() {
			return nil, errors.New("the project lints with golangci-lint, which is not installed: install it, or ask for kind vet to run go vet alone")
		}
		if args.Race {
			return nil, errors.New("race applies to build and test; golangci-lint has no race detector")
		}
		return append([]string{"golangci-lint", "run"}, packages...), nil
	}
	if args.Kind == "lint" {
		args.Kind = "vet"
	}
	for _, pkg := range packages {
		if strings.HasPrefix(strings.TrimSpace(pkg), "-") {
			return nil, errors.New("packages must be import paths or patterns, not flags")
		}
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
