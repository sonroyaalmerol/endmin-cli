package process

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process/memory"
)

// slotPrefix names the temporary directories of commands.
const slotPrefix = "t"

// slots hands out the temporary directories of commands. A free one is used
// again, as the Go tool keeps a test's result only while TMPDIR stays the same.
var slots struct {
	mu   sync.Mutex
	root string
	busy []bool
	kept string
}

// UseTemp gives every command a temporary directory within root; an empty root
// leaves commands with the one of this process.
func UseTemp(root string) {
	slots.mu.Lock()
	defer slots.mu.Unlock()
	slots.root, slots.busy = root, nil
}

func KeepTempWithin(parent string) {
	slots.mu.Lock()
	defer slots.mu.Unlock()
	slots.kept = parent
}

// Temp is the temporary directory of one command.
type Temp struct {
	path  string
	root  string
	slot  int
	found map[string]struct{}
}

// NewTemp takes a temporary directory and names it in env.
func NewTemp(env []string) ([]string, *Temp, error) {
	named, _ := memory.LookupEnv(env, "TMPDIR")
	slots.mu.Lock()
	root := slots.root
	if root == "" || filepath.Dir(named) == slots.kept {
		slots.mu.Unlock()
		return env, nil, nil
	}
	slot := 0
	for slot < len(slots.busy) && slots.busy[slot] {
		slot++
	}
	if slot == len(slots.busy) {
		slots.busy = append(slots.busy, false)
	}
	slots.busy[slot] = true
	slots.mu.Unlock()

	t := &Temp{path: filepath.Join(root, slotPrefix+strconv.Itoa(slot)), root: root, slot: slot}
	entries, err := os.ReadDir(t.path)
	if errors.Is(err, fs.ErrNotExist) {
		err = os.MkdirAll(t.path, 0o700)
	}
	if err != nil {
		t.free()
		return nil, nil, err
	}
	if len(entries) > 0 {
		t.found = make(map[string]struct{}, len(entries))
		for _, entry := range entries {
			t.found[entry.Name()] = struct{}{}
		}
	}
	if env == nil {
		env = os.Environ()
	}
	return append(env[:len(env):len(env)], "TMPDIR="+t.path, "TMP="+t.path, "TEMP="+t.path), t, nil
}

func (t *Temp) free() {
	slots.mu.Lock()
	defer slots.mu.Unlock()
	if slots.root == t.root {
		slots.busy[t.slot] = false
	}
}

// Close gives the directory back. A command that was stopped had no chance to
// clean up, so what it made goes; what one leaves by itself stays for a day,
// as the next command may read it.
func (t *Temp) Close(stopped bool) error {
	if t == nil {
		return nil
	}
	defer t.free()
	if !stopped {
		return nil
	}
	entries, err := os.ReadDir(t.path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	var errs []error
	for _, entry := range entries {
		if _, before := t.found[entry.Name()]; !before {
			errs = append(errs, fileio.RemoveAll(filepath.Join(t.path, entry.Name())))
		}
	}
	return errors.Join(errs...)
}

// TidyTemp removes what commands left in their temporary directories before
// the given time, except in those of commands that still run.
func TidyTemp(before time.Time) error {
	slots.mu.Lock()
	defer slots.mu.Unlock()
	var errs []error
	for slot, busy := range slots.busy {
		if busy {
			continue
		}
		dir := filepath.Join(slots.root, slotPrefix+strconv.Itoa(slot))
		entries, err := os.ReadDir(dir)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, err)
			}
			continue
		}
		for _, entry := range entries {
			if info, err := entry.Info(); err == nil && info.ModTime().Before(before) {
				errs = append(errs, fileio.RemoveAll(filepath.Join(dir, entry.Name())))
			}
		}
	}
	return errors.Join(errs...)
}
