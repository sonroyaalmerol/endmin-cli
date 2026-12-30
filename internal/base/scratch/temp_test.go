//go:build unix

package scratch_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/scratch"
)

func TestTakeTempHoldsWhatTheProcessMakes(t *testing.T) {
	system, err := os.MkdirTemp("/tmp", "endmin-test-")
	must.OK(t, err)
	t.Cleanup(func() { os.RemoveAll(system) })
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, system)
	}
	t.Cleanup(func() { process.UseTemp("") })
	dir, err := scratch.TakeTemp()
	must.OK(t, err)
	made, err := os.MkdirTemp("", "made-")
	must.OK(t, err)
	if filepath.Dir(made) != dir.Path() {
		t.Fatalf("made %s, want it in %s", made, dir.Path())
	}
	// A daemon started from a command of another does not nest in its directory.
	second, err := scratch.TakeTemp()
	must.OK(t, err)
	if filepath.Dir(second.Path()) != filepath.Dir(dir.Path()) {
		t.Fatalf("nested: %s in %s", second.Path(), dir.Path())
	}
	if mapped, ok := second.Map(filepath.Join(system, "x")); !ok || mapped != filepath.Join(second.Path(), "x") {
		t.Fatalf("Map = %q, %v", mapped, ok)
	}
	must.OK(t, second.Tidy(time.Now()))
	for _, d := range []*scratch.Dir{second, dir} {
		must.OK(t, d.Close())
		if _, err := os.Stat(d.Path()); !os.IsNotExist(err) {
			t.Fatalf("%s stayed: %v", d.Path(), err)
		}
	}
}

func TestTakeTempTightensADirectoryItOwns(t *testing.T) {
	system, err := os.MkdirTemp("/tmp", "endmin-test-")
	must.OK(t, err)
	t.Cleanup(func() { os.RemoveAll(system) })
	t.Setenv("TMPDIR", system)
	t.Cleanup(func() { process.UseTemp("") })
	dir, err := scratch.TakeTemp()
	must.OK(t, err)
	parent := filepath.Dir(dir.Path())
	must.OK(t, dir.Close())
	must.OK(t, os.Chmod(parent, 0o777))
	second, err := scratch.TakeTemp()
	if err != nil {
		t.Fatalf("refused an owned directory at mode 777: %v", err)
	}
	must.OK(t, second.Close())
	info, err := os.Stat(parent)
	must.OK(t, err)
	if mode := info.Mode().Perm(); mode != 0o700 {
		t.Fatalf("mode = %o, want 700", mode)
	}
}

func TestTakeTempRefusesASymlink(t *testing.T) {
	system, err := os.MkdirTemp("/tmp", "endmin-test-")
	must.OK(t, err)
	t.Cleanup(func() { os.RemoveAll(system) })
	t.Setenv("TMPDIR", system)
	t.Cleanup(func() { process.UseTemp("") })
	dir, err := scratch.TakeTemp()
	must.OK(t, err)
	parent := filepath.Dir(dir.Path())
	must.OK(t, dir.Close())
	must.OK(t, os.Remove(parent))
	target, err := os.MkdirTemp(system, "target-")
	must.OK(t, err)
	must.OK(t, os.Symlink(target, parent))
	if _, err := scratch.TakeTemp(); err == nil {
		t.Fatal("took a scratch parent that is a symlink")
	}
}
