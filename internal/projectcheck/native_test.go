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
	limitMachine(t, 16, 0)
	got := TestCommand([]string{"go", "test", "./..."}, []string{"GOENV=off"})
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
		if got := TestCommand(argv, []string{"GOENV=off"}); !slices.Equal(got, argv) {
			t.Errorf("command = %q, want %q since the caller chose the parallelism", got, argv)
		}
	}
}

func TestGoTestBoundsParallelismWhenOnlyTheTestBinaryGetsAPFlag(t *testing.T) {
	limitMachine(t, 16, 0)
	got := TestCommand([]string{"go", "test", "./a", "--", "-p=2"}, []string{"GOENV=off"})
	if want := []string{"go", "test", "-p=4", "./a", "--", "-p=2"}; !slices.Equal(got, want) {
		t.Errorf("command = %q, want %q since flags after -- do not reach go", got, want)
	}
}

func TestGoTestLeavesParallelismToGOFLAGS(t *testing.T) {
	argv := []string{"go", "test", "./..."}
	if got := TestCommand(argv, []string{"GOFLAGS=-p=2"}); !slices.Equal(got, argv) {
		t.Errorf("command = %q, want %q since a -p here would override GOFLAGS", got, argv)
	}
}

func TestGoTestLeavesParallelismToTheGOFLAGSOfTheProcess(t *testing.T) {
	t.Setenv("GOFLAGS", "-p=2")
	argv := []string{"go", "test", "./..."}
	if got := TestCommand(argv, nil); !slices.Equal(got, argv) {
		t.Errorf("command = %q, want %q since go inherits -p=2", got, argv)
	}
}

func TestGoTestRunsNoMorePackagesThanTheMemoryAllows(t *testing.T) {
	limitMachine(t, 16, 2)
	got := TestCommand([]string{"go", "test", "./..."}, []string{"GOENV=off"})
	if want := []string{"go", "test", "-p=2", "./..."}; !slices.Equal(got, want) {
		t.Errorf("command = %q, want %q since the memory allows only 2 jobs", got, want)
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

func limitMachine(t *testing.T, cpus, memoryJobs int) {
	t.Helper()
	originalCPUs, originalMemory := cpuCount, memoryJobLimit
	t.Cleanup(func() { cpuCount, memoryJobLimit = originalCPUs, originalMemory })
	cpuCount = func() int { return cpus }
	memoryJobLimit = func() int { return memoryJobs }
}

func TestCargoGetsNoMoreBuildJobsThanTheMachineHasCPUs(t *testing.T) {
	limitMachine(t, 2, 0)
	want := []string{"CARGO_BUILD_JOBS=2"}
	if got := CommandEnv([]string{"cargo", "test"}, []string{}); !slices.Equal(got, want) {
		t.Errorf("env = %q, want %q since the machine has only 2 CPUs", got, want)
	}
}

func TestCargoGetsNoMoreBuildJobsThanTheMemoryAllows(t *testing.T) {
	limitMachine(t, 16, 2)
	want := []string{"CARGO_BUILD_JOBS=2"}
	if got := CommandEnv([]string{"cargo", "test"}, []string{}); !slices.Equal(got, want) {
		t.Errorf("env = %q, want %q since the memory allows only 2 jobs", got, want)
	}
}

func TestCargoGetsFourBuildJobsWhenTheMemoryAllowsMore(t *testing.T) {
	limitMachine(t, 16, 8)
	want := []string{"CARGO_BUILD_JOBS=4"}
	if got := CommandEnv([]string{"cargo", "test"}, []string{}); !slices.Equal(got, want) {
		t.Errorf("env = %q, want %q since checks run at most 4 jobs", got, want)
	}
}

func TestCargoGetsFourBuildJobsWhenNoneAreSet(t *testing.T) {
	limitMachine(t, 16, 0)
	for _, tc := range []struct{ argv, env []string }{
		{[]string{"cargo", "test"}, []string{"A=1"}},
		{[]string{"cargo", "build"}, []string{"A=1"}},
		{[]string{"cargo", "build"}, []string{"CARGO_BUILD_JOBS=", "A=1"}},
		{[]string{"cargo", "build"}, []string{"CARGO_BUILD_JOBS=2", "CARGO_BUILD_JOBS="}},
		{[]string{"cargo", "test", "--", "-j", "2"}, []string{"A=1"}},
	} {
		want := append(slices.Clone(tc.env), "CARGO_BUILD_JOBS=4")
		if got := CommandEnv(tc.argv, tc.env); !slices.Equal(got, want) {
			t.Errorf("env of %q with %q = %q, want %q since nothing bounds cargo's jobs", tc.argv, tc.env, got, want)
		}
	}
}

func TestCargoGetsBuildJobsOnTopOfTheProcessEnvironment(t *testing.T) {
	limitMachine(t, 16, 0)
	t.Setenv("CARGO_BUILD_JOBS", "")
	want := append(os.Environ(), "CARGO_BUILD_JOBS=4")
	if got := CommandEnv([]string{"cargo", "test"}, nil); !slices.Equal(got, want) {
		t.Errorf("env = %q, want the process environment and CARGO_BUILD_JOBS=4", got)
	}
}

func TestCargoKeepsTheBuildJobsOfTheProcessEnvironment(t *testing.T) {
	t.Setenv("CARGO_BUILD_JOBS", "9")
	if got := CommandEnv([]string{"cargo", "test"}, nil); got != nil {
		t.Errorf("env = %q, want nil so that the command inherits the 9 jobs it was given", got)
	}
}

func TestCommandsWithTheirOwnBoundKeepTheirEnvironment(t *testing.T) {
	for _, tc := range []struct{ argv, env []string }{
		{[]string{"cargo", "test"}, []string{"CARGO_BUILD_JOBS=2"}},
		{[]string{"cargo", "test", "-j", "2"}, []string{"A=1"}},
		{[]string{"cargo", "test", "-j2"}, []string{"A=1"}},
		{[]string{"cargo", "test", "--jobs", "2"}, []string{"A=1"}},
		{[]string{"cargo", "test", "--jobs=2"}, []string{"A=1"}},
		{[]string{"go", "test"}, []string{"A=1"}},
		{[]string{"pytest"}, []string{"A=1"}},
		{[]string{"node", "--test"}, []string{"A=1"}},
	} {
		if got := CommandEnv(tc.argv, tc.env); !slices.Equal(got, tc.env) {
			t.Errorf("env of %q = %q, want %q unchanged", tc.argv, got, tc.env)
		}
	}
}
