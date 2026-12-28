// Package projectcheck discovers the native build and test commands shared
// by workspace tools and the coding workflow.
package projectcheck

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/programs"
)

const (
	nodeTest   = "node-test"
	npmTest    = "npm-test"
	pytestTest = "pytest-test"
)

type Command struct {
	Dir  string
	Name string
	Kind string
	Argv []string
}

func hasPytestConfig(root string) bool {
	data, err := os.ReadFile(filepath.Join(root, "pyproject.toml"))
	return err == nil && strings.Contains(string(data), "[tool.pytest")
}

var (
	makeTargetRe = regexp.MustCompile(`^([A-Za-z0-9_.-]+)\s*:(?:[^=:]|$)`)
	taskTargetRe = regexp.MustCompile(`^\s{2}([A-Za-z0-9_.-]+)\s*:(?:\s|$)`)
)

// Detect returns only built-in commands. Project-supplied argv goes through
// the separate workflow approval path.
func Detect(root string) []Command {
	var list []Command
	add := func(check Command) {
		if slices.ContainsFunc(list, func(c Command) bool { return c.Name == check.Name }) {
			return
		}

		list = append(list, check)
	}
	if exists(filepath.Join(root, "go.mod")) {
		add(Command{Name: "go-build", Argv: []string{"go", "build", "./..."}, Kind: "build"})
		add(Command{Name: "go-vet", Argv: []string{"go", "vet", "./..."}, Kind: "lint"})
		if Golangci(root) && programs.Locate(GolangciLint) {
			add(Command{Name: "go-lint", Argv: []string{GolangciLint, "run", "./..."}, Kind: "lint"})
		}
		add(Command{Name: "go-test", Argv: []string{"go", "test", "-count=1", "./..."}, Kind: "test"})
	}
	scripts := packageChecks(root)
	if !slices.ContainsFunc(scripts, func(c Command) bool { return c.Kind == KindTest }) && hasTests(root, "*.test.js", "*.test.cjs", "*.test.mjs") {
		add(Command{Name: nodeTest, Kind: KindTest, Argv: []string{"node", "--test"}})
	}
	for _, check := range scripts {
		add(check)
	}
	if exists(filepath.Join(root, "pytest.ini")) || exists(filepath.Join(root, "conftest.py")) || exists(filepath.Join(root, "tests", "conftest.py")) || hasPytestConfig(root) {
		add(Command{Name: pytestTest, Argv: []string{"pytest"}, Kind: "test"})
	} else if hasTests(root, "test_*.py", "*_test.py") {
		if python := unittestRunner(root); python != "" {
			add(Command{Name: python + "-test", Argv: unittestArgv(python), Kind: KindTest})
		} else {
			add(Command{Name: pytestTest, Argv: []string{"pytest"}, Kind: KindTest})
		}
	}
	if exists(filepath.Join(root, "Cargo.toml")) {
		add(Command{Name: "cargo-build", Argv: []string{"cargo", "build"}, Kind: "build"})
		add(Command{Name: "cargo-test", Argv: []string{"cargo", "test"}, Kind: "test"})
	}
	for _, check := range targetChecks(filepath.Join(root, "Makefile"), "make", makeTargetRe) {
		add(check)
	}
	for _, check := range targetChecks(filepath.Join(root, "Taskfile.yml"), "task", taskTargetRe) {
		add(check)
	}
	return list
}

func unittestArgv(python string) []string {
	return []string{python, "-m", "unittest", "discover", "-v"}
}

// unittestRunner is the Python that can run the tests in root when pytest is
// missing: all of them have to be unittest files that its discovery finds.
func unittestRunner(root string) string {
	if programs.Locate("pytest") || hasTestsIn(root, []string{"test", "tests"}, "test_*.py", "*_test.py") || hasTestsIn(root, []string{""}, "*_test.py") {
		return ""
	}
	files, err := filepath.Glob(filepath.Join(root, "test_*.py"))
	if err != nil {
		return ""
	}
	for _, file := range files {
		source, err := os.ReadFile(file)
		if err != nil || !bytes.Contains(source, []byte("unittest")) || bytes.Contains(source, []byte("pytest")) {
			return ""
		}
	}
	for _, python := range []string{"python3", "python"} {
		if programs.Locate(python) {
			return python
		}
	}
	return ""
}

// Programs are what the project's checks run, installed or not.
func Programs(root string) []string {
	var names []string
	commands := Detect(root)
	if len(commands) == 0 {
		if nested, err := Projects(root); err == nil {
			commands = nested
		}
	}
	for _, cmd := range commands {
		if !slices.Contains(names, cmd.Argv[0]) {
			names = append(names, cmd.Argv[0])
		}
	}
	if exists(filepath.Join(root, "go.mod")) && Golangci(root) && !slices.Contains(names, GolangciLint) {
		names = append(names, GolangciLint)
	}
	return names
}

func packageChecks(root string) []Command {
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
	kinds := map[string]string{"build": "build", "test": "test", "lint": "lint", "typecheck": "build"}
	var out []Command
	for _, script := range []string{"build", "test", "lint", "typecheck"} {
		if strings.TrimSpace(pkg.Scripts[script]) == "" {
			continue
		}
		out = append(out, Command{Name: "npm-" + script, Argv: []string{"npm", "run", script}, Kind: kinds[script]})
	}
	return out
}

func targetChecks(path, runner string, target *regexp.Regexp) []Command {
	contents, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []Command
	for line := range strings.SplitSeq(string(contents), "\n") {
		match := target.FindStringSubmatch(line)
		if len(match) != 2 {
			continue
		}
		kind := match[1]
		switch kind {
		case "build", "test", "lint":
			out = append(out, Command{Name: runner + "-" + match[1], Argv: []string{runner, match[1]}, Kind: kind})
		}
	}
	return out
}

// GolangciLint is the linter Golangci looks for.
const GolangciLint = "golangci-lint"

var golangciConfigs = []string{".golangci.yml", ".golangci.yaml", ".golangci.toml", ".golangci.json"}

// Golangci says the project lints Go with golangci-lint: go vet alone would
// pass what its linters reject.
func Golangci(root string) bool {
	return slices.ContainsFunc(golangciConfigs, func(name string) bool { return exists(filepath.Join(root, name)) })
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
