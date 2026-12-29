package projectcheck

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestNativeResultsPreserveNamesAndOutcomes(t *testing.T) {
	for _, tc := range []struct{ runner, text, name string }{
		{"pytest", "x.py::test_ok PASSED [33%]\nx.py::test_sum[1] FAILED [66%]\nx.py::test_later SKIPPED [100%]\nFAILED x.py::test_sum[1]", "x.py::test_sum[1]"},
		{"node", "ok 1 - add\nnot ok 2 - subtract\nok 3 - wait # SKIP later", "subtract"},
		{"cargo", "test add ... ok\ntest calc::subtract ... FAILED\ntest pending ... ignored", "calc::subtract"},
		{"python3", "test_add (calc.Test) ... ok\ntest_sub (calc.Test) ... FAIL\ntest_later (calc.Test) ... skipped 'later'", "test_sub (calc.Test)"},
	} {
		var r Result
		r.ReadNativeTests(tc.runner, tc.text)
		if r.Passed != 1 || r.Skipped != 1 || r.Failed != 1 || len(r.FailedTests) != 1 || r.FailedTests[0].Name != tc.name {
			t.Errorf("%s: %+v", tc.runner, r)
		}
	}
}

func TestEmptySuiteNeedsATestThatRan(t *testing.T) {
	for name, tc := range map[string]struct {
		runner string
		code   int
		text   string
		want   bool
	}{
		"pytest without tests":       {"pytest", 5, "no tests ran in 0.01s", true},
		"pytest skipped":             {"pytest", 0, "===== 2 skipped, 1 xfailed in 0.01s =====", true},
		"pytest passed and skipped":  {"pytest", 0, "===== 1 passed, 2 skipped in 0.01s =====", false},
		"pytest prose":               {"pytest", 0, "warning: 3 skipped in 2 places\n1 passed in 0.01s", false},
		"unittest without tests":     {"python3", 5, "Ran 0 tests in 0.000s\n\nNO TESTS RAN", true},
		"unittest skipped":           {"python3", 0, "test_a (m.T.test_a) ... skipped 'later'\nRan 1 test in 0.000s\nOK (skipped=1)", true},
		"unittest failed":            {"python3", 1, "test_a (m.T.test_a) ... FAIL", false},
		"cargo doc tests only empty": {"cargo", 0, "running 1 test\ntest add ... ok\ntest result: ok. 1 passed; 0 failed;\nrunning 0 tests\ntest result: ok. 0 passed; 0 failed;", false},
		"cargo without tests":        {"cargo", 0, "running 0 tests\ntest result: ok. 0 passed; 0 failed;", true},
		"node without tests":         {"node", 0, "# tests 0\n# pass 0", true},
	} {
		if got := EmptySuite(tc.runner, tc.code, tc.text); got != tc.want {
			t.Errorf("%s: empty = %t, want %t", name, got, tc.want)
		}
	}
}

func TestGoTestRunsFourPackagesAtOnce(t *testing.T) {
	got := TestCommand([]string{"go", "test", "./..."})
	if want := []string{"go", "test", "-p=4", "./..."}; !slices.Equal(got, want) {
		t.Errorf("command = %q, want %q since an unbounded go test fills the temp space", got, want)
	}
}

func TestGoTestKeepsTheParallelismItWasGiven(t *testing.T) {
	for _, argv := range [][]string{
		{"go", "test", "-p", "2", "./..."},
		{"go", "test", "-p=2", "./..."},
		{"go", "test", "--p", "2", "./..."},
		{"go", "test", "--p=2", "./..."},
	} {
		if got := TestCommand(argv); !slices.Equal(got, argv) {
			t.Errorf("command = %q, want %q since the caller chose the parallelism", got, argv)
		}
	}
}

func TestGoTestBoundsParallelismWhenOnlyTheTestBinaryGetsAPFlag(t *testing.T) {
	got := TestCommand([]string{"go", "test", "./a", "--", "-p=2"})
	if want := []string{"go", "test", "-p=4", "./a", "--", "-p=2"}; !slices.Equal(got, want) {
		t.Errorf("command = %q, want %q since flags after -- do not reach go", got, want)
	}
}

func TestProjectsSkipWhatCannotBeRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every directory")
	}
	root := t.TempDir()
	for _, dir := range []string{"api", "locked"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "api", "pytest.ini"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(root, "locked"), 0); err != nil {
		t.Fatal(err)
	}
	got, err := Projects(root)
	if err != nil || len(got) != 1 || got[0].Dir != "api" {
		t.Fatalf("projects = %+v, %v", got, err)
	}
	if programs := Programs(root); !slices.Equal(programs, []string{"pytest"}) {
		t.Errorf("programs = %q, want the nested project's", programs)
	}
}
