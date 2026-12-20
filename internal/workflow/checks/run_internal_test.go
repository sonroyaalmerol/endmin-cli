package checks

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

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
