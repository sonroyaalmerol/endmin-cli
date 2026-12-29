package checks_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/checks"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
)

func TestNestedNativeChecks(t *testing.T) {
	root := t.TempDir()
	for name, body := range map[string]string{
		"apps/ui/package.json": "{}", "apps/ui/add.test.cjs": "require('node:test')('adds',()=>{})",
		"api/pytest.ini": "[pytest]\n", "api/test_sum.py": "def test_sum(): assert True\n",
		"node_modules/noise/package.json": `{"scripts":{"test":"echo no"}}`,
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		write(t, path, body)
	}
	list, err := checks.Detect(root)
	if err != nil || len(list) != 2 {
		t.Fatalf("detected %v: %v", list, err)
	}
	for _, c := range list {
		if _, err := exec.LookPath(c.Argv[0]); err != nil {
			continue
		}
		report := checks.Run(t.Context(), root, []checks.Check{c}, checks.Options{})
		if !report.Passed() || len(report.Results[0].Tests) != 1 || report.Results[0].Tests[0].Action != "pass" {
			t.Fatalf("%+v", report)
		}
	}
}

func TestNativeCheckRejectsOnlySkipped(t *testing.T) {
	if _, err := exec.LookPath("pytest"); err != nil {
		t.Skip("pytest unavailable")
	}
	dir := t.TempDir()
	write(t, filepath.Join(dir, "test_skip.py"), "import pytest\n@pytest.mark.skip\ndef test_skip(): pass\n")
	report := checks.Run(t.Context(), dir, []checks.Check{{Name: "pytest-test", Kind: checks.CheckTest, Argv: []string{"pytest"}}}, checks.Options{})
	if report.Passed() || !strings.Contains(report.Results[0].Error, "no tests") {
		t.Fatalf("skipped suite: %+v", report)
	}
}

func TestNestedCoverageNamesWorkspaceLines(t *testing.T) {
	for name, tc := range map[string]struct {
		argv       []string
		files      map[string]string
		source     string
		hit, miss  int
		coverageOf []string
	}{
		"node": {
			argv:   []string{"node", "--test"},
			source: "web/add.cjs", hit: 2, miss: 3,
			files: map[string]string{
				"web/add.cjs":      "module.exports = x => {\n  if (x < 0) {\n    return 0\n  }\n  return x + 1\n}\n",
				"web/add.test.cjs": "require('node:test')('sum',()=>{require('./add.cjs')(1)})\n",
			},
		},
		"pytest": {
			argv:       []string{"pytest"},
			coverageOf: []string{"-c", "import pytest_cov"},
			source:     "api/add.py", hit: 2, miss: 3,
			files: map[string]string{
				"api/add.py":      "def add(x):\n    if x < 0:\n        return 0\n    return x + 1\n",
				"api/test_add.py": "from add import add\ndef test_add(): assert add(1) == 2\n",
			},
		},
		"cargo": {
			argv:       []string{"cargo", "test"},
			coverageOf: []string{"-c", "import shutil, sys; sys.exit(not shutil.which('cargo-llvm-cov'))"},
			source:     "core/src/lib.rs", hit: 2, miss: 3,
			files: map[string]string{
				"core/Cargo.toml": "[package]\nname = \"core1\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
				"core/src/lib.rs": "pub fn add(x: i32) -> i32 {\n    if x < 0 {\n        return 0;\n    }\n    x + 1\n}\n",
				"core/tests/a.rs": "#[test]\nfn adds() { assert_eq!(core1::add(1), 2); }\n",
			},
		},
		"go": {
			argv:   []string{"go", "test", "-json", "-count=1", "./..."},
			source: "svc/add.go", hit: 4, miss: 5,
			files: map[string]string{
				"svc/go.mod":      "module example.com/svc\n\ngo 1.24\n",
				"svc/add.go":      "package svc\n\nfunc Add(x int) int {\n\tif x < 0 {\n\t\treturn 0\n\t}\n\treturn x + 1\n}\n",
				"svc/add_test.go": "package svc\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1) != 2 {\n\t\tt.Fatal()\n\t}\n}\n",
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := exec.LookPath(tc.argv[0]); err != nil {
				t.Skip(tc.argv[0] + " unavailable")
			}
			if tc.coverageOf != nil && exec.Command("python3", tc.coverageOf...).Run() != nil {
				t.Skip("no coverage plugin")
			}
			root := t.TempDir()
			for file, body := range tc.files {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(root, file)), 0700); err != nil {
					t.Fatal(err)
				}
				write(t, filepath.Join(root, file), body)
			}
			dir := filepath.Dir(tc.source)
			report := checks.Run(t.Context(), root, []checks.Check{{Dir: dir, Name: name, Kind: checks.CheckTest, Argv: tc.argv}}, checks.Options{Coverage: true})
			if !report.Passed() {
				t.Fatalf("report = %+v", report)
			}
			profile := checks.ConsumeCoverage(&report)
			diff := "+++ b/" + tc.source + "\n@@ -1,8 +1,8 @@\n"
			got := checks.DiffCoverage(profile, diff, &codegraph.Graph{Root: root})
			line := func(n int) string { return tc.source + ":" + string(rune('0'+n)) }
			if !slices.Contains(got.CoveredLines, line(tc.hit)) || !slices.Contains(got.UncoveredLines, line(tc.miss)) {
				t.Errorf("coverage = %+v from %q", got, profile)
			}
			if _, err := os.Stat(filepath.Join(root, dir, ".coverage")); err == nil {
				t.Error("coverage data was left in the project")
			}
		})
	}
}

func TestCoverageFlagsTheRunnerRefusesStillRunTheTests(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake pytest is a shell script")
	}
	bin, root := t.TempDir(), t.TempDir()
	program := filepath.Join(bin, "pytest")
	write(t, program, "#!/bin/sh\ncase \"$*\" in *--cov*) echo 'unrecognized arguments: --cov' >&2; exit 4;; esac\necho 'test_a.py::test_a PASSED [100%]'\n")
	if err := os.Chmod(program, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	report := checks.Run(t.Context(), root, []checks.Check{{Name: "pytest-test", Kind: checks.CheckTest, Argv: []string{"pytest"}}}, checks.Options{Coverage: true})
	if result := report.Results[0]; !result.Passed || result.Coverage != "" || len(result.Tests) != 1 || slices.Contains(result.Argv, "--cov") {
		t.Fatalf("result = %+v", result)
	}
}

func TestNestedDiagnosticsNameWorkspaceFiles(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh unavailable")
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "web"), 0700); err != nil {
		t.Fatal(err)
	}
	report := checks.Run(t.Context(), root, []checks.Check{{Dir: "web", Name: "lint", Kind: checks.CheckLint, Argv: []string{"sh", "-c", "echo 'src/a.ts:3:1: unused'; exit 1"}}}, checks.Options{})
	if diags := report.Results[0].Diags; len(diags) != 1 || diags[0].File != "web/src/a.ts" {
		t.Fatalf("diagnostics = %+v", diags)
	}
}

func nativeRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range map[string]string{
		"go.mod":               "module m\n\ngo 1.24\n",
		"a.go":                 "package m\n",
		"web/package.json":     "{}",
		"web/lib/add.mjs":      "export const add = x => x + 1\n",
		"web/lib/index.mjs":    "export * from './add.mjs'\n",
		"web/lib/alone.mjs":    "export const alone = 1\n",
		"web/sum.test.mjs":     "import test from 'node:test'\nimport { add } from './lib/index.mjs'\ntest('sum', () => { add(1) })\n",
		"web/other.test.mjs":   "import test from 'node:test'\ntest('other', () => {})\n",
		"api/pytest.ini":       "[pytest]\n",
		"api/pkg/__init__.py":  "",
		"api/pkg/add.py":       "def add(x): return x + 1\n",
		"api/pkg/total.py":     "from . import (\n    add,\n)\ndef total(x): return add.add(x)\n",
		"api/conftest.py":      "",
		"api/test_total.py":    "from pkg.total import total\ndef test_total(): assert total(1) == 2\n",
		"api/test_other.py":    "def test_other(): pass\n",
		"core/Cargo.toml":      "[package]\nname = \"core1\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
		"core/.gitignore":      "target\nCargo.lock\n",
		"core/src/lib.rs":      "pub mod add;\npub fn other() -> i32 { 1 }\n#[cfg(test)]\nmod tests {\n    #[test]\n    fn stays_out() { assert_eq!(super::other(), 1); }\n}\n",
		"core/src/add.rs":      "pub fn add(x: i32) -> i32 { x + 1 }\n",
		"core/tests/adding.rs": "#[test]\nfn adds_one() { assert_eq!(core1::add::add(1), 2); }\n",
	} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		write(t, path, body)
	}
	testkit.InitGit(t, root)
	testkit.GitCommitAll(t, root, "fixture")
	return root
}

func change(t *testing.T, root, file string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(file))
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	write(t, path, string(data)+"\n")
}

func TestARootCheckBringsTheNestedProjectsTheChangeTouches(t *testing.T) {
	root := nativeRepo(t)
	required := func() []string {
		t.Helper()
		list, err := checks.Required(t.Context(), root)
		if err != nil {
			t.Fatal(err)
		}
		return checks.Names(list)
	}
	rootChecks := []string{"go-build", "go-vet", "go-test"}
	if got := required(); !slices.Equal(got, rootChecks) {
		t.Errorf("checks without a change = %q, want only the root's", got)
	}
	change(t, root, "web/lib/add.mjs")
	write(t, filepath.Join(root, "api", "new.py"), "x = 1\n")
	if got, want := required(), append(rootChecks, "api/pytest-test", "web/node-test"); !slices.Equal(got, want) {
		t.Errorf("checks = %q, want %q", got, want)
	}
	list, err := checks.Required(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := checks.Named(root, list, []string{"core/cargo-test"}); err != nil || len(got) != 1 || got[0].Dir != "core" {
		t.Errorf("Named = %+v, %v, want the check of an untouched project", got, err)
	}
	if _, err := checks.Named(root, list, []string{"nope"}); !errors.Is(err, checks.ErrUnknownCheck) {
		t.Errorf("Named(nope) = %v, want ErrUnknownCheck", err)
	}
}

func TestImpactedTestsOfOtherToolchains(t *testing.T) {
	for name, tc := range map[string]struct {
		dir, runner, file string
		want              []string
		fallback          string
	}{
		"node through a re-export":    {"web", "node", "web/lib/add.mjs", []string{"sum.test.mjs"}, ""},
		"node test itself":            {"web", "node", "web/other.test.mjs", []string{"other.test.mjs"}, ""},
		"node without a test":         {"web", "node", "web/lib/alone.mjs", nil, "no test reaches"},
		"node settings":               {"web", "node", "web/package.json", nil, "unknown"},
		"pytest through a package":    {"api", "pytest", "api/pkg/add.py", []string{"test_total.py"}, ""},
		"pytest package initializer":  {"api", "pytest", "api/pkg/__init__.py", []string{"test_total.py"}, ""},
		"pytest fixtures":             {"api", "pytest", "api/conftest.py", nil, "unknown"},
		"cargo through a macro":       {"core", "cargo", "core/src/add.rs", []string{"adds_one"}, ""},
		"a change in another project": {"api", "pytest", "web/lib/add.mjs", nil, "no file has changed"},
	} {
		t.Run(name, func(t *testing.T) {
			root := nativeRepo(t)
			change(t, root, tc.file)
			got, err := checks.Focus{Root: root}.Select(t.Context(), projectcheck.Request{Dir: tc.dir, Runner: tc.runner, Kind: projectcheck.KindTest, Scope: projectcheck.ScopeImpacted})
			if err != nil || !slices.Equal(got.Tests, tc.want) || !strings.Contains(got.Fallback, tc.fallback) || tc.fallback == "" && got.Fallback != "" {
				t.Errorf("selection = %+v, %v, want %q and fallback %q", got, err, tc.want, tc.fallback)
			}
		})
	}
}

func TestImpactedNestedChecksRunOnlyTheirReachedTests(t *testing.T) {
	root := nativeRepo(t)
	for _, file := range []string{"web/lib/add.mjs", "api/pkg/add.py", "core/src/add.rs"} {
		change(t, root, file)
	}
	list, err := checks.Required(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	list = slices.DeleteFunc(list, func(check checks.Check) bool { return check.Kind != checks.CheckTest || check.Dir == "" })
	want := map[string]string{"web/node-test": "sum", "api/pytest-test": "test_total.py::test_total", "core/cargo-test": "adds_one"}
	if len(list) != len(want) {
		t.Fatalf("checks = %q", checks.Names(list))
	}
	for _, check := range (checks.Focus{Root: root}).Impacted(t.Context(), nil, "", list) {
		t.Run(check.Name, func(t *testing.T) {
			if _, err := exec.LookPath(check.Argv[0]); err != nil {
				t.Skip(check.Argv[0] + " unavailable")
			}
			report := checks.Run(t.Context(), root, []checks.Check{check}, checks.Options{})
			if tests := report.Results[0].Tests; !report.Passed() || len(tests) != 1 || tests[0].Name != want[check.Name] {
				t.Errorf("%q ran %+v: %+v, want only %s", check.Argv, tests, report.Results[0], want[check.Name])
			}
		})
	}
}

func previouslyFailedNative(t *testing.T, runner string, count, nameBytes int) projectcheck.Selection {
	t.Helper()
	failed := failures(runner, "", count, nameBytes)
	focus := checks.Focus{Failed: func() []projectcheck.TestID { return failed }}
	got, err := focus.Select(t.Context(), projectcheck.Request{Runner: runner, Kind: projectcheck.KindTest, Scope: projectcheck.ScopePreviouslyFailed})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestMorePreviousNodeFailuresThanTheLimitRunTheWholeSuite(t *testing.T) {
	got := previouslyFailedNative(t, projectcheck.RunnerNode, checks.MaxCheckEntries+1, 0)
	if got.Narrows() || !strings.Contains(got.Fallback, "too many tests") {
		t.Errorf("%d test arguments, fallback = %q, want the whole suite since there are too many names", len(got.Tests), got.Fallback)
	}
}

func TestPreviousFailuresPastTheArgumentLimitRunTheWholeSuite(t *testing.T) {
	if longNameCount >= checks.MaxCheckEntries {
		t.Fatalf("count = %d, want fewer than the %d entry limit", longNameCount, checks.MaxCheckEntries)
	}
	for _, runner := range []string{projectcheck.RunnerNode, projectcheck.RunnerPytest, projectcheck.RunnerCargo} {
		t.Run(runner, func(t *testing.T) {
			got := previouslyFailedNative(t, runner, longNameCount, longNameBytes)
			if got.Narrows() || !strings.Contains(got.Fallback, "too many tests") {
				t.Errorf("%d test arguments, fallback = %q, want the whole suite since the names are too long", len(got.Tests), got.Fallback)
			}
		})
	}
}

func TestPreviouslyFailedTestsStayWithTheirProjectAndRunner(t *testing.T) {
	failed := []projectcheck.TestID{
		{Package: "m/a", Name: "TestA"},
		{Dir: "web", Runner: "node", Name: "adds (one)"},
		{Dir: "api", Runner: "pytest", Name: "test_a.py::test_a"},
		{Dir: "other", Runner: "pytest", Name: "test_b.py::test_b"},
	}
	focus := checks.Focus{Failed: func() []projectcheck.TestID { return failed }}
	for name, tc := range map[string]struct {
		req   projectcheck.Request
		tests []string
		run   string
	}{
		"node":   {projectcheck.Request{Dir: "web", Runner: "node"}, []string{`--test-name-pattern=^(adds \(one\))$`}, ""},
		"pytest": {projectcheck.Request{Dir: "api", Runner: "pytest"}, []string{"test_a.py::test_a"}, ""},
		"go":     {projectcheck.Request{Runner: "go"}, nil, "^(TestA)$"},
	} {
		tc.req.Kind, tc.req.Scope = projectcheck.KindTest, projectcheck.ScopePreviouslyFailed
		got, err := focus.Select(t.Context(), tc.req)
		if err != nil || !slices.Equal(got.Tests, tc.tests) || got.Run != tc.run {
			t.Errorf("%s: selection = %+v, %v", name, got, err)
		}
	}
}
