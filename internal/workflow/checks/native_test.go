package checks_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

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
