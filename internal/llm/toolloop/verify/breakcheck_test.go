package verify

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
)

const (
	seenFileEnv = "VERIFY_SEEN_FILE"
	argsSeen    = "args: "
	tmpSeen     = "temporary directory present: "
	jobsSeen    = "cargo jobs: "
)

func TestMain(m *testing.M) {
	if path := os.Getenv(seenFileEnv); path != "" {
		os.Exit(recordRun(path))
	}
	os.Exit(m.Run())
}

func recordRun(path string) int {
	seen := argsSeen + strings.Join(os.Args[1:], " ") + "\n" + jobsSeen + os.Getenv("CARGO_BUILD_JOBS") + "\n"
	dirs := []string{os.Getenv("TMPDIR"), os.Getenv("TMP"), os.Getenv("TEMP"), os.Getenv("GOTMPDIR")}
	if _, err := os.Stat(dirs[0]); err == nil && len(slices.Compact(dirs)) == 1 {
		seen += tmpSeen + dirs[0] + "\n"
	}
	if err := os.WriteFile(path, []byte(seen), 0o600); err != nil {
		fmt.Println(err)
		return 1
	}
	return 0
}

func seenByBreakCheck(t *testing.T, runner, manifest string) map[string]string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	program := runner
	if runtime.GOOS == "windows" {
		program += ".exe"
	}
	bin, root := t.TempDir(), t.TempDir()
	source := filepath.Join(root, "calc.txt")
	for path, body := range map[string][]byte{
		filepath.Join(bin, program):   binary,
		filepath.Join(root, manifest): []byte("module calc\n"),
		source:                        []byte("a + b"),
	} {
		if err := os.WriteFile(path, body, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	record := filepath.Join(t.TempDir(), "seen")
	t.Setenv("PATH", bin)
	t.Setenv(seenFileEnv, record)
	tool := BreakCheckTool(Workspace{
		Root:    root,
		Mounted: func(string) bool { return false },
		Resolve: func(context.Context, string) (string, error) { return source, nil },
	})
	args, err := json.Marshal(breakCheckArgs{Runner: runner, Path: "calc.txt", Old: "a + b", New: "a - b"})
	if err != nil {
		t.Fatal(err)
	}
	out, err := tool.Run(t.Context(), args)
	if err != nil || !strings.HasPrefix(out, "NOT caught") {
		t.Fatalf("break_check = %q, %v; want both runs of the fake %s to pass", out, err, runner)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for line := range strings.Lines(string(data)) {
		for _, prefix := range []string{argsSeen, tmpSeen, jobsSeen} {
			if value, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), prefix); ok {
				seen[prefix] = value
			}
		}
	}
	return seen
}

func TestBreakCheckGivesTestsATemporaryDirectoryInTheUserCacheThatIsRemovedAfterwards(t *testing.T) {
	// Before the variables are gone: without them Windows gives a relative path.
	home := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP", "GOTMPDIR"} {
		t.Setenv(name, "")
	}
	for _, name := range []string{"XDG_CACHE_HOME", "HOME", "LocalAppData"} {
		t.Setenv(name, home)
	}
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	checkTmp := seenByBreakCheck(t, projectcheck.RunnerGo, "go.mod")[tmpSeen]
	if under := filepath.Join(cacheDir, "endmin", "checktmp") + string(filepath.Separator); !strings.HasPrefix(checkTmp, under) {
		t.Fatalf("temporary directory = %q, want one existing directory under %q in all four variables", checkTmp, under)
	}
	if _, err := os.Stat(checkTmp); !os.IsNotExist(err) {
		t.Errorf("stat %q = %v, want not exist since break_check removes its directory", checkTmp, err)
	}
}

func TestBreakCheckRunsGoTestsWithBoundedParallelism(t *testing.T) {
	t.Setenv("GOFLAGS", "")
	got := seenByBreakCheck(t, projectcheck.RunnerGo, "go.mod")[argsSeen]
	if want := "test -p=" + strconv.Itoa(projectcheck.ParallelJobs()) + " "; !strings.HasPrefix(got, want) {
		t.Errorf("go arguments = %q, want the prefix %q since an unbounded go test fills the temp space", got, want)
	}
}

func TestBreakCheckRunsCargoTestsWithBoundedBuildJobs(t *testing.T) {
	t.Setenv("CARGO_BUILD_JOBS", "")
	got := seenByBreakCheck(t, projectcheck.RunnerCargo, "Cargo.toml")[jobsSeen]
	if want := strconv.Itoa(projectcheck.ParallelJobs()); got != want {
		t.Errorf("CARGO_BUILD_JOBS = %q, want %q since an unbounded cargo fills the temp space", got, want)
	}
}
