package checks

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/scratch"
)

const (
	checkTempHelperGuard  = "ENDMIN_TEST_CHECKTMP_HELPER"
	checkTempHelperMarker = "child temporary directory="
	rerunRecordEnv        = "ENDMIN_TEST_RERUN_RECORD"
	rerunTestName         = "TestItem"
	rerunTestPackage      = "example.org/project"
)

func childTemp(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("GOTMPDIR")
	for _, name := range scratch.TempEnv {
		if got := os.Getenv(name); got != dir {
			t.Fatalf("%s = %q, want the same directory as GOTMPDIR %q", name, got, dir)
		}
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("stat of GOTMPDIR = %v, want a directory while the command runs", err)
	}
	return dir
}

func TestCheckTempHelper(t *testing.T) {
	if os.Getenv(checkTempHelperGuard) == "" {
		t.Skip("runs only as the child of another test")
	}
	fmt.Println(checkTempHelperMarker + childTemp(t))
}

func isolatedCheckTempRoot(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	for _, name := range []string{"XDG_CACHE_HOME", "HOME", "LocalAppData"} {
		t.Setenv(name, home)
	}
	for _, name := range []string{"TMPDIR", "TMP", "TEMP", "GOTMPDIR"} {
		t.Setenv(name, "")
	}
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(cacheDir, "endmin", "checktmp") + string(filepath.Separator)
}

func TestRerunHelper(t *testing.T) {
	record := os.Getenv(rerunRecordEnv)
	if record == "" {
		t.Skip("runs only as the child of another test")
	}
	if err := os.WriteFile(record, []byte(childTemp(t)), 0600); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("{\"Action\":\"pass\",\"Package\":%q,\"Test\":%q}\n", rerunTestPackage, rerunTestName)
}

func TestRerunGivesTheCommandTemporaryDirectoriesInTheUserCacheAndRemovesThem(t *testing.T) {
	under := isolatedCheckTempRoot(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(t.TempDir(), "checktmp")
	result := Result{Kind: CheckTest, Source: CheckSourceProject, Argv: []string{executable, "-test.run=^TestRerunHelper$", "--"}}
	env := append(os.Environ(), rerunRecordEnv+"="+record)
	if !rerunPasses(t.Context(), t.TempDir(), env, result, Failure{Pkg: rerunTestPackage, Name: rerunTestName}) {
		t.Fatal("rerunPasses = false, want true for a child that reports the test passed")
	}
	dir, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(dir), under) {
		t.Errorf("temporary directory = %q, want one under %q", dir, under)
	}
	if _, err := os.Stat(string(dir)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stat after rerunPasses = %v, want the directory removed", err)
	}
}

func TestRunCheckInAProcessThatTookATempStillGivesTheCommandDirectoriesInTheUserCache(t *testing.T) {
	under := isolatedCheckTempRoot(t)
	system := t.TempDir()
	for _, name := range scratch.TempEnv {
		t.Setenv(name, system)
	}
	t.Cleanup(func() { process.UseTemp("") })
	taken, err := scratch.TakeTemp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := taken.Close(); err != nil {
			t.Error(err)
		}
	})
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	check := Check{Name: "helper", Kind: CheckTest, Source: CheckSourceProject, Argv: []string{executable, "-test.run=^TestCheckTempHelper$"}}
	result := runCheck(t.Context(), t.TempDir(), check, Options{Env: append(os.Environ(), checkTempHelperGuard+"=1")})
	if !result.Passed || result.Error != "" {
		t.Fatalf("result = %+v, want the helper to pass", result)
	}
	_, after, found := strings.Cut(result.Stdout, checkTempHelperMarker)
	if !found {
		t.Fatalf("stdout = %q, want the helper to print its temporary directory", result.Stdout)
	}
	dir, _, _ := strings.Cut(after, "\n")
	if !strings.HasPrefix(dir, under) {
		t.Errorf("temporary directory = %q, want one under %q", dir, under)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stat after runCheck = %v, want the directory removed", err)
	}
}

func TestClippingKeepsLateFailure(t *testing.T) {
	r := Result{Tests: make([]TestResult, MaxCheckEntries+1)}
	r.Tests[MaxCheckEntries] = TestResult{Name: "last", Action: "fail"}
	clipResult(&r)
	if !r.Truncated || len(r.Tests) != MaxCheckEntries || r.Tests[0].Name != "last" {
		t.Fatal("lost late failure")
	}
}

func TestFlakyConfirmationNeedsTheSameTestToPass(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is unavailable")
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.org/project\n\ngo 1.22\n"), 0600); err != nil {
		t.Fatal(err)
	}
	source := `package project
import "testing"
func TestItem(t *testing.T) {
 t.Run("ok.1",func(t *testing.T){})
 t.Run("okX1",func(t *testing.T){t.Fatal("sibling should not run")})
 t.Run("skipped",func(t *testing.T){t.Skip()})
}
`
	if err := os.WriteFile(filepath.Join(root, "item_test.go"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	result := Result{Name: "go-test", Kind: CheckTest, Source: CheckSourceAuto, Argv: []string{"go", "test", "-json", "-count=1", "./...", "-coverprofile=stale.out"}}
	for _, tc := range []struct {
		pkg, name string
		want      bool
	}{
		{"example.org/project", "TestItem/ok.1", true},
		{"example.org/project", "TestItem/skipped", false},
		{"example.org/project", "TestItem/absent", false},
		{"other.org/project", "TestItem/ok.1", false},
	} {
		failure := Failure{Check: result.Name, Pkg: tc.pkg, Name: tc.name, Key: result.Name + "/" + tc.pkg + "/" + tc.name}
		if got := rerunPasses(t.Context(), root, append(os.Environ(), "GOWORK=off"), result, failure); got != tc.want {
			t.Errorf("%s: got %v", failure.Key, got)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "stale.out")); !os.IsNotExist(err) {
		t.Fatal("recreated coverage file")
	}
}

func TestRerunStaysWithinTheModule(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.org/project\n"), 0600); err != nil {
		t.Fatal(err)
	}
	result := Result{Source: CheckSourceAuto, Argv: []string{"go", "test", "./..."}}
	for pkg, want := range map[string]string{"pkg/sub": "./pkg/sub", "../outside": "./...", "...": "./...", "pkg/../../elsewhere": "./..."} {
		args := rerunArgs(root, result, Failure{Check: "go-test", Pkg: "example.org/project/" + pkg, Name: "TestItem"})
		if args[2] != want {
			t.Errorf("package %q: %v", pkg, args)
		}
	}
}
