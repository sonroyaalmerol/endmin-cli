package projcheck

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
)

const (
	echoArgsEnv  = "PROJCHECK_ECHO_ARGS"
	goTmpPresent = "build directory present: "
)

func TestMain(m *testing.M) {
	if os.Getenv(echoArgsEnv) != "" {
		fmt.Println("ran with", strings.Join(os.Args[1:], " "))
		if _, err := os.Stat(os.Getenv("GOTMPDIR")); err == nil {
			fmt.Println(goTmpPresent + os.Getenv("GOTMPDIR"))
		}
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func putEchoingGoOnPath(t *testing.T) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	name := "go"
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
	putEchoingGoOnPath(t)
	dir := t.TempDir()
	report, err := Workspace{Root: dir}.runProjectCheck(context.Background(), projectcheck.Request{Runner: projectcheck.RunnerGo, Kind: projectcheck.KindTest}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if want := "ran with test -json -p=4 -count=1 ./..."; !strings.Contains(report, want) {
		t.Errorf("report = %q, want %q since go must get both flags", report, want)
	}
}

func TestGoTestGetsAGOTMPDIRInTheUserCacheThatIsRemovedAfterwards(t *testing.T) {
	putEchoingGoOnPath(t)
	t.Setenv("GOTMPDIR", "")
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
	_, after, found := strings.Cut(report, goTmpPresent)
	if !found {
		t.Fatalf("report = %q, want go to see an existing GOTMPDIR", report)
	}
	goTmp, _, _ := strings.Cut(after, "\n")
	if !strings.HasPrefix(goTmp, cacheDir+string(filepath.Separator)) {
		t.Errorf("GOTMPDIR = %q, want a directory under %q since /tmp may be small", goTmp, cacheDir)
	}
	if _, err := os.Stat(goTmp); !os.IsNotExist(err) {
		t.Errorf("stat %q = %v, want not exist since the check removes its build directory", goTmp, err)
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
