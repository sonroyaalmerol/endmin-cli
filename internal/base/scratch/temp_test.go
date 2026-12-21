//go:build unix

package scratch_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/scratch"
)

func TestTakeTempHoldsWhatTheProcessMakes(t *testing.T) {
	system := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, system)
	}
	t.Cleanup(func() { process.UseTemp("") })
	dir, err := scratch.TakeTemp()
	if err != nil {
		t.Fatal(err)
	}
	made, err := os.MkdirTemp("", "made-")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(made) != dir.Path() {
		t.Fatalf("made %s, want it in %s", made, dir.Path())
	}
	// A daemon started from a command of another does not nest in its directory.
	second, err := scratch.TakeTemp()
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(second.Path()) != filepath.Dir(dir.Path()) {
		t.Fatalf("nested: %s in %s", second.Path(), dir.Path())
	}
	if mapped, ok := second.Map(filepath.Join(system, "x")); !ok || mapped != filepath.Join(second.Path(), "x") {
		t.Fatalf("Map = %q, %v", mapped, ok)
	}
	if err := second.Tidy(time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, d := range []*scratch.Dir{second, dir} {
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(d.Path()); !os.IsNotExist(err) {
			t.Fatalf("%s stayed: %v", d.Path(), err)
		}
	}
}

func TestTakeTempRefusesADirectoryOthersCanReach(t *testing.T) {
	system := t.TempDir()
	t.Setenv("TMPDIR", system)
	dir, err := scratch.TakeTemp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { process.UseTemp("") })
	parent := filepath.Dir(dir.Path())
	if err := dir.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := scratch.TakeTemp(); err == nil {
		t.Fatal("took a directory that everyone can write to")
	}
}
