package checks

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const (
	KindBuild = "build"
	KindTest  = "test"
	KindLint  = "lint"
	KindTrace = "trace"

	SourceAuto    = "auto"
	SourceProject = "project"

	OverrideRel   = ".endmin/checks.json"
	MaxChecks     = 32
	maxNameLength = 80
)

var ErrOverride = errors.New("checks: invalid project check override")

type Check struct {
	Name      string   `json:"name"`
	Argv      []string `json:"argv"`
	Kind      string   `json:"kind"`
	TimeoutMS int      `json:"timeoutMs,omitempty"`
	Source    string   `json:"source,omitempty"`
}

type overrideEntry struct {
	Name      string   `json:"name"`
	Argv      []string `json:"argv"`
	Kind      string   `json:"kind"`
	TimeoutMS int      `json:"timeoutMs"`
}

var (
	makeTargetRe  = regexp.MustCompile(`^([A-Za-z0-9_.-]+)\s*:`)
	taskTargetRe  = regexp.MustCompile(`^\s{2}([A-Za-z0-9_.-]+)\s*:`)
	overrideKinds = []string{KindBuild, KindTest, KindLint, KindTrace}
)

func Detect(root string) []Check {
	list, err := DetectWithError(root)
	if err != nil {
		return nil
	}
	return list
}

func DetectWithError(root string) ([]Check, error) {
	if list, ok, err := loadOverride(root); ok || err != nil {
		return list, err
	}
	var list []Check
	add := func(check Check) {
		if len(list) >= MaxChecks {
			return
		}
		check.Source = SourceAuto
		list = append(list, check)
	}
	if exists(filepath.Join(root, "go.mod")) {
		add(Check{Name: "go-build", Argv: []string{"go", "build", "./..."}, Kind: KindBuild, TimeoutMS: 300000})
		add(Check{Name: "go-vet", Argv: []string{"go", "vet", "./..."}, Kind: KindLint, TimeoutMS: 300000})
		add(Check{Name: "go-test", Argv: []string{"go", "test", "-json", "-count=1", "./..."}, Kind: KindTest, TimeoutMS: 600000})
	}
	for _, check := range packageChecks(root) {
		add(check)
	}
	if exists(filepath.Join(root, "Cargo.toml")) {
		add(Check{Name: "cargo-build", Argv: []string{"cargo", "build"}, Kind: KindBuild, TimeoutMS: 600000})
		add(Check{Name: "cargo-test", Argv: []string{"cargo", "test"}, Kind: KindTest, TimeoutMS: 600000})
	}
	for _, check := range makeChecks(filepath.Join(root, "Makefile")) {
		add(check)
	}
	for _, check := range taskChecks(filepath.Join(root, "Taskfile.yml")) {
		add(check)
	}
	return list, nil
}

func packageChecks(root string) []Check {
	data, err := os.ReadFile(filepath.Join(root, "package.json"))
	if err != nil {
		return nil
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(data, &pkg); err != nil {
		return nil
	}
	kinds := map[string]string{KindBuild: KindBuild, KindTest: KindTest, KindLint: KindLint, "typecheck": KindBuild}
	var out []Check
	for _, script := range []string{KindBuild, KindTest, KindLint, "typecheck"} {
		if strings.TrimSpace(pkg.Scripts[script]) == "" {
			continue
		}
		out = append(out, Check{Name: "npm-" + script, Argv: []string{"npm", "run", script}, Kind: kinds[script], TimeoutMS: 600000})
	}
	return out
}

func makeChecks(path string) []Check {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []Check
	for _, line := range strings.Split(string(data), "\n") {
		match := makeTargetRe.FindStringSubmatch(line)
		if len(match) != 2 {
			continue
		}
		switch match[1] {
		case KindBuild, KindTest, KindLint:
			out = append(out, Check{Name: "make-" + match[1], Argv: []string{"make", match[1]}, Kind: match[1], TimeoutMS: 600000})
		}
	}
	return out
}

func taskChecks(path string) []Check {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []Check
	for _, line := range strings.Split(string(data), "\n") {
		match := taskTargetRe.FindStringSubmatch(line)
		if len(match) != 2 {
			continue
		}
		switch match[1] {
		case KindBuild, KindTest, KindLint:
			out = append(out, Check{Name: "task-" + match[1], Argv: []string{"task", match[1]}, Kind: match[1], TimeoutMS: 600000})
		}
	}
	return out
}

func loadOverride(root string) ([]Check, bool, error) {
	path := filepath.Join(root, OverrideRel)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, true, fmt.Errorf("%w: %v", ErrOverride, err)
	}
	var entries []overrideEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, true, fmt.Errorf("%w: %v", ErrOverride, err)
	}
	if len(entries) == 0 || len(entries) > MaxChecks {
		return nil, true, fmt.Errorf("%w: want 1 to %d checks", ErrOverride, MaxChecks)
	}
	list := make([]Check, 0, len(entries))
	names := make(map[string]bool, len(entries))
	for _, entry := range entries {
		name := strings.TrimSpace(entry.Name)
		if name == "" || len(name) > maxNameLength {
			return nil, true, fmt.Errorf("%w: a check needs a name of at most %d characters", ErrOverride, maxNameLength)
		}
		if names[name] {
			return nil, true, fmt.Errorf("%w: duplicate check name %q", ErrOverride, name)
		}
		names[name] = true
		if len(entry.Argv) == 0 || strings.TrimSpace(entry.Argv[0]) == "" {
			return nil, true, fmt.Errorf("%w: %s needs an argv with a command", ErrOverride, name)
		}
		kind := strings.TrimSpace(entry.Kind)
		if kind == "" {
			kind = KindBuild
		}
		if !slices.Contains(overrideKinds, kind) {
			return nil, true, fmt.Errorf("%w: %s has an unknown kind %q", ErrOverride, name, entry.Kind)
		}
		timeout := entry.TimeoutMS
		if timeout < 0 {
			timeout = 0
		}
		list = append(list, Check{Name: name, Argv: slices.Clone(entry.Argv), Kind: kind, TimeoutMS: timeout, Source: SourceProject})
	}
	return list, true, nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func Select(list []Check, names []string) ([]Check, error) {
	if len(names) == 0 {
		return list, nil
	}
	wanted := make(map[string]bool, len(names))
	for _, name := range names {
		wanted[strings.TrimSpace(name)] = true
	}
	var out []Check
	for _, check := range list {
		if wanted[check.Name] {
			out = append(out, check)
			delete(wanted, check.Name)
		}
	}
	if len(wanted) > 0 {
		missing := make([]string, 0, len(wanted))
		for name := range wanted {
			missing = append(missing, name)
		}
		slices.Sort(missing)
		return nil, fmt.Errorf("%w: %s", ErrUnknownCheck, strings.Join(missing, ", "))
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
	return slices.ContainsFunc(list, func(check Check) bool { return check.Source == SourceProject })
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
