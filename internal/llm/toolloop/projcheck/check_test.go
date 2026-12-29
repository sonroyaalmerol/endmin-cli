package projcheck

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
)

const (
	echoArgsEnv     = "PROJCHECK_ECHO_ARGS"
	checkTmpPresent = "temporary directory present: "
	cargoJobsSeen   = "cargo jobs: "
)

func TestMain(m *testing.M) {
	if os.Getenv(echoArgsEnv) != "" {
		fmt.Println("ran with", strings.Join(os.Args[1:], " "))
		dirs := []string{os.Getenv("TMPDIR"), os.Getenv("TMP"), os.Getenv("TEMP"), os.Getenv("GOTMPDIR")}
		if _, err := os.Stat(dirs[0]); err == nil && len(slices.Compact(dirs)) == 1 {
			fmt.Println(checkTmpPresent + dirs[0])
		}
		fmt.Println(cargoJobsSeen + os.Getenv("CARGO_BUILD_JOBS"))
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func putEchoingProgramOnPath(t *testing.T, name string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), binary, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv(echoArgsEnv, "1")
}

func TestGoTestRunsWithBoundedParallelismAndJSONOutput(t *testing.T) {
	putEchoingProgramOnPath(t, projectcheck.RunnerGo)
	t.Setenv("GOFLAGS", "")
	dir := t.TempDir()
	report, err := Workspace{Root: dir}.runProjectCheck(context.Background(), projectcheck.Request{Runner: projectcheck.RunnerGo, Kind: projectcheck.KindTest}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if want := "ran with test -json -p=" + strconv.Itoa(projectcheck.ParallelJobs()) + " -count=1 ./..."; !strings.Contains(report, want) {
		t.Errorf("report = %q, want %q since go must get both flags", report, want)
	}
}

func TestCheckGetsTemporaryDirectoriesInTheUserCacheThatAreRemovedAfterwards(t *testing.T) {
	putEchoingProgramOnPath(t, projectcheck.RunnerGo)
	for _, name := range []string{"TMPDIR", "TMP", "TEMP", "GOTMPDIR"} {
		t.Setenv(name, "")
	}
	home := t.TempDir()
	for _, name := range []string{"XDG_CACHE_HOME", "HOME", "LocalAppData"} {
		t.Setenv(name, home)
	}
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	report, err := Workspace{Root: dir}.runProjectCheck(t.Context(), projectcheck.Request{Runner: projectcheck.RunnerGo, Kind: projectcheck.KindTest}, dir)
	if err != nil {
		t.Fatal(err)
	}
	_, after, found := strings.Cut(report, checkTmpPresent)
	if !found {
		t.Fatalf("report = %q, want go to see one existing directory in TMPDIR, TMP, TEMP and GOTMPDIR", report)
	}
	checkTmp, _, _ := strings.Cut(after, "\n")
	if under := filepath.Join(cacheDir, "endmin", "checktmp") + string(filepath.Separator); !strings.HasPrefix(checkTmp, under) {
		t.Errorf("temporary directory = %q, want one under %q since /tmp may be small", checkTmp, under)
	}
	if _, err := os.Stat(checkTmp); !os.IsNotExist(err) {
		t.Errorf("stat %q = %v, want not exist since the check removes its directory", checkTmp, err)
	}
}

func cargoTestReport(t *testing.T, jobs string) string {
	t.Helper()
	putEchoingProgramOnPath(t, projectcheck.RunnerCargo)
	t.Setenv("CARGO_BUILD_JOBS", jobs)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Cargo.toml"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	report, err := Workspace{Root: dir}.runProjectCheck(t.Context(), projectcheck.Request{Runner: projectcheck.RunnerCargo, Kind: projectcheck.KindTest}, dir)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func TestCargoTestRunsWithBoundedBuildJobs(t *testing.T) {
	report := cargoTestReport(t, "")
	if want := cargoJobsSeen + strconv.Itoa(projectcheck.ParallelJobs()); !strings.HasSuffix(report, want) {
		t.Errorf("report = %q, want %q since an unbounded cargo fills the temp space", report, want)
	}
}

func TestCargoTestKeepsExplicitBuildJobs(t *testing.T) {
	explicit := strconv.Itoa(projectcheck.ParallelJobs() + 1)
	report := cargoTestReport(t, explicit)
	if want := cargoJobsSeen + explicit; !strings.HasSuffix(report, want) {
		t.Errorf("report = %q, want %q since the caller chose the number of jobs", report, want)
	}
}

func TestPytestThatCollectsNothingIsEmpty(t *testing.T) {
	result := checkResult("/work", "test", []string{"pytest"}, &process.RunResult{Code: 5})
	if result.Status != projectcheck.StatusEmpty {
		t.Errorf("status = %s, want empty since pytest exit 5 means it collected no test", result.Status)
	}
}

func TestACheckWithDroppedOutputIsIncomplete(t *testing.T) {
	result := checkResult("/work", "build", []string{"go", "build"}, &process.RunResult{Dropped: true})
	if result.Complete {
		t.Error("a run with dropped output is complete, want incomplete")
	}
}

func TestFailureIndexIncludesTestAndLocation(t *testing.T) {
	result := checkResult("/work", "test", []string{"go", "test"}, &process.RunResult{Code: 1, Stdout: `{"Action":"run","Package":"calc","Test":"TestSum"}
{"Action":"output","Package":"calc","Test":"TestSum","Output":"calc_test.go:12: want 4\n"}
{"Action":"fail","Package":"calc","Test":"TestSum"}
`})
	if got := failureNote(result); got != "Failure index (1 tests, 1 diagnostics)\ntest \"calc\" \"TestSum\"\ncalc_test.go:12: want 4\n" {
		t.Fatalf("index %q", got)
	}
}
