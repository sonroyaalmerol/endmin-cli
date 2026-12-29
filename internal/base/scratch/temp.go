package scratch

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
)

// keepLeft is how long what a command left in its temporary directory stays.
const keepLeft = 24 * time.Hour

var errNotPrivate = errors.New("scratch: another user can reach the directory")

var TempEnv = []string{"TMPDIR", "TMP", "TEMP"}

const goTempPrefix = "GOTMPDIR="

// tempName is the directory in the system's temporary directory that holds one
// directory for each process that called TakeTemp.
func tempName() string { return fmt.Sprintf("endmin-%d", max(os.Getuid(), 0)) }

// systemTemp is the temporary directory outside of the ones TakeTemp makes,
// also in a process that another one with such a directory started.
func systemTemp() string {
	dir := filepath.Clean(os.TempDir())
	for at := dir; ; at = filepath.Dir(at) {
		if filepath.Base(at) == tempName() {
			return filepath.Dir(at)
		}
		if at == filepath.Dir(at) {
			return dir
		}
	}
}

// TakeTemp gives this process and every command it runs temporary directories
// of their own, so that nothing they leave outlives the process: closing the
// directory removes it all, and after a crash the next process does.
func TakeTemp() (*Dir, error) {
	parent := filepath.Join(systemTemp(), tempName())
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(parent)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%w: %s", errNotPrivate, parent)
	}
	if err := restrict(parent, info); err != nil {
		return nil, err
	}
	dir, err := New(parent)
	if err != nil {
		return nil, err
	}
	for _, name := range TempEnv {
		if err := os.Setenv(name, dir.Path()); err != nil {
			return nil, errors.Join(err, dir.Close())
		}
	}
	process.UseTemp(dir.Path())
	return dir, nil
}

func GoTemp(env []string) ([]string, *Dir, error) {
	base := env
	if base == nil {
		base = os.Environ()
	}
	for _, entry := range slices.Backward(base) {
		if value, found := strings.CutPrefix(entry, goTempPrefix); found {
			if value != "" {
				return env, nil, nil
			}
			break
		}
	}
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return env, nil, err
	}
	dir, err := New(filepath.Join(cacheDir, "endmin", "gotmp"))
	if err != nil {
		return env, nil, err
	}
	return append(slices.Clone(base), goTempPrefix+dir.Path()), dir, nil
}

// Tidy removes what commands left more than a day ago. It also marks the
// directory as used, as the system may clear its temporary directory of what
// is old.
func (d *Dir) Tidy(now time.Time) error {
	if d == nil {
		return nil
	}
	return errors.Join(os.Chtimes(d.path, now, now), os.Chtimes(filepath.Join(d.path, ownerLockName), now, now), process.TidyTemp(now.Add(-keepLeft)))
}
