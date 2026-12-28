// Package checks detects project checks and compares their results across changes.
package checks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
)

type (
	TestResult = projectcheck.TestResult
	Frame      = projectcheck.Frame
	Diag       = projectcheck.Diagnostic
)

type Kind string
type Source string

const (
	defaultTimeoutMS = int(DefaultCheckTimeout / time.Millisecond)
	compileTimeoutMS = int(5 * time.Minute / time.Millisecond)
	CheckBuild       = "build"
	CheckTest        = "test"
	CheckLint        = "lint"
	CheckTrace       = "trace"

	CheckSourceAuto    = "auto"
	CheckSourceProject = "project"

	CheckOverrideRel = ".endmin/checks.json"
	MaxChecks        = 32
	maxNameLength    = 80
)

var ErrCheckOverride = errors.New("checks: invalid project check override")

type Check struct {
	Dir       string   `json:"dir,omitempty"`
	Name      string   `json:"name"`
	Argv      []string `json:"argv"`
	Kind      Kind     `json:"kind"`
	TimeoutMS int      `json:"timeoutMs,omitempty"`
	Source    Source   `json:"source,omitempty"`
}

type overrideEntry struct {
	Name      string   `json:"name"`
	Argv      []string `json:"argv"`
	Kind      string   `json:"kind"`
	TimeoutMS int      `json:"timeoutMs"`
}

var overrideKinds = []Kind{CheckBuild, CheckTest, CheckLint, CheckTrace}

func Detect(root string) ([]Check, error) {
	if list, ok, err := loadOverride(root); ok || err != nil {
		return list, err
	}
	commands := projectcheck.Detect(root)
	if len(commands) == 0 {
		nested, err := projectcheck.Projects(root)
		if err != nil {
			return nil, err
		}
		commands = nested
	}
	return fromCommands(commands[:min(len(commands), MaxChecks)]), nil
}

func fromCommands(commands []projectcheck.Command) []Check {
	list := make([]Check, 0, len(commands))
	for _, cmd := range commands {
		timeout := defaultTimeoutMS
		switch cmd.Name {
		case "go-build", "go-vet", "go-lint":
			timeout = compileTimeoutMS
		case "go-test":
			cmd.Argv = slices.Insert(cmd.Argv, 2, "-json")
		}
		if cmd.Dir != "" {
			cmd.Name = cmd.Dir + "/" + cmd.Name
		}
		list = append(list, Check{Dir: cmd.Dir, Name: cmd.Name, Kind: Kind(cmd.Kind), Argv: cmd.Argv, Source: CheckSourceAuto, TimeoutMS: timeout})
	}
	return list
}

// Required are the checks a change has to pass: those of the root, and those of
// each nested project the change touches. Without checks at the root, every
// nested project counts.
func Required(ctx context.Context, root string) ([]Check, error) {
	list, err := Detect(root)
	if HasProject(list) || errors.Is(err, ErrCheckOverride) {
		return list, err
	}
	nested := err != nil || slices.ContainsFunc(list, func(check Check) bool { return check.Dir != "" })
	if err == nil && nested && len(list) < MaxChecks {
		return list, nil
	}
	touched := fromCommands(TouchedProjects(ctx, root))
	if nested {
		if len(touched) > 0 {
			return touched, nil
		}
		return list, err
	}
	return append(list, touched...), nil
}

// TouchedProjects are the checks of the nested projects with uncommitted
// changes. Outside Git nothing tells what changed, so every project counts.
func TouchedProjects(ctx context.Context, root string) []projectcheck.Command {
	files, _, err := changedFiles(ctx, root)
	if err == nil {
		return projectcheck.Touched(root, files)
	}
	projects, err := projectcheck.Projects(root)
	if err != nil {
		return nil
	}
	return slices.DeleteFunc(projects, func(cmd projectcheck.Command) bool { return cmd.Dir == "" })
}

// Named picks checks by name among those a change requires, then among those of
// every project.
func Named(root string, required []Check, names []string) ([]Check, error) {
	picked, err := Select(required, names)
	if err == nil || HasProject(required) {
		return picked, err
	}
	projects, listErr := projectcheck.Projects(root)
	if listErr != nil {
		return nil, errors.Join(err, listErr)
	}
	return Select(fromCommands(projects), names)
}

func loadOverride(root string) ([]Check, bool, error) {
	path := filepath.Join(root, CheckOverrideRel)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, true, fmt.Errorf("%w: %v", ErrCheckOverride, err)
	}
	var entries []overrideEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, true, fmt.Errorf("%w: %v", ErrCheckOverride, err)
	}
	if len(entries) == 0 || len(entries) > MaxChecks {
		return nil, true, fmt.Errorf("%w: want 1 to %d checks", ErrCheckOverride, MaxChecks)
	}
	list := make([]Check, 0, len(entries))
	names := make(map[string]bool, len(entries))
	for _, entry := range entries {
		name := strings.TrimSpace(entry.Name)
		if name == "" || len(name) > maxNameLength {
			return nil, true, fmt.Errorf("%w: a check needs a name of at most %d characters", ErrCheckOverride, maxNameLength)
		}
		if names[name] {
			return nil, true, fmt.Errorf("%w: duplicate check name %q", ErrCheckOverride, name)
		}
		names[name] = true
		if len(entry.Argv) == 0 || strings.TrimSpace(entry.Argv[0]) == "" {
			return nil, true, fmt.Errorf("%w: %s needs an argv with a command", ErrCheckOverride, name)
		}
		kind := Kind(strings.TrimSpace(entry.Kind))
		if kind == "" {
			kind = CheckBuild
		}
		if !slices.Contains(overrideKinds, kind) {
			return nil, true, fmt.Errorf("%w: %s has an unknown kind %q", ErrCheckOverride, name, entry.Kind)
		}
		timeout := max(entry.TimeoutMS, 0)
		list = append(list, Check{Name: name, Argv: entry.Argv, Kind: kind, TimeoutMS: timeout, Source: CheckSourceProject})
	}
	return list, true, nil
}

// Select picks checks by name. A name no check has may also be a kind
// (build, test, lint) or the last part of names like go-vet, so a model's
// "build" or "vet" runs what it means.
func Select(list []Check, names []string) ([]Check, error) {
	if len(names) == 0 {
		return list, nil
	}
	picked := make([]bool, len(list))
	var missing []string
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if i := slices.IndexFunc(list, func(c Check) bool { return c.Name == name }); i >= 0 {
			picked[i] = true
			continue
		}
		found := false
		for i, check := range list {
			if check.Kind == Kind(name) || strings.HasSuffix(check.Name, "-"+name) {
				picked[i] = true
				found = true
			}
		}
		if !found && !slices.Contains(missing, name) {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return nil, fmt.Errorf("%w: %s", ErrUnknownCheck, strings.Join(missing, ", "))
	}
	var out []Check
	for i, check := range list {
		if picked[i] {
			out = append(out, check)
		}
	}
	return out, nil
}

var ErrUnknownCheck = errors.New("checks: unknown check name")

func Names(list []Check) []string {
	names := make([]string, 0, len(list))
	for _, check := range list {
		names = append(names, check.Name)
	}
	return names
}

func HasProject(list []Check) bool {
	return slices.ContainsFunc(list, func(check Check) bool { return check.Source == CheckSourceProject })
}

func Describe(list []Check) string {
	if len(list) == 0 {
		return "No build, test or lint checks were detected here."
	}
	lines := make([]string, 0, len(list))
	for _, check := range list {
		lines = append(lines, fmt.Sprintf("%s [%s] %s", check.Name, check.Kind, strings.Join(check.Argv, " ")))
	}
	return strings.Join(lines, "\n")
}
