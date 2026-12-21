// Package spill keeps the whole of any text a model is shown only in part.
// Clip is the one way to shorten such text: it saves the whole, and the cut
// it leaves says how much is missing and where to read it.
package spill

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
)

// A Store keeps a whole text and returns the absolute path a model's read
// tool opens it at.
type Store interface {
	Keep(text string) (string, error)
	Holds(path string) bool
}

var current atomic.Pointer[Store]

// Use makes store the one every cut saves to.
func Use(store Store) {
	current.Store(&store)
}

func active() Store {
	if store := current.Load(); store != nil {
		return *store
	}
	return Dir(filepath.Join(os.TempDir(), fmt.Sprintf("endmin-spill-%d", os.Getuid())))
}

// Keep saves the whole of text for a model to read, and returns its path.
func Keep(text string) (string, error) {
	return active().Keep(text)
}

// Readable says whether path is a saved whole text, which read tools may open
// wherever it lies.
func Readable(path string) bool {
	return active().Holds(path)
}

const (
	// The start keeps six tenths of the room; the rest goes to the end so
	// trailing errors and summaries survive.
	headShare  = 6
	shareParts = 10
	// KeptNoteFmt and LostNoteFmt read in the cut; LostNoteFmt is the rare
	// case where the whole could not be saved.
	KeptNoteFmt = "\n[%d bytes cut here. The whole text, %d bytes, is saved at `%s`. Read it with read_file, paging with offset and limit, or search it with grep_search.]\n"
	LostNoteFmt = "\n[%d bytes cut here and could not be saved (%v). Narrow the command or query to see them.]\n"
)

// Clip shortens text to about limit bytes, keeping its start and end, and
// saves the whole so the note in the cut can name it.
func Clip(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	path, err := active().Keep(text)
	note := func(cut int) string {
		if err != nil {
			return fmt.Sprintf(LostNoteFmt, cut, err)
		}
		return fmt.Sprintf(KeptNoteFmt, cut, len(text), path)
	}
	longest := note(len(text))
	if limit <= len(longest) {
		if len(longest) < len(text) {
			return note(len(text))
		}
		return text
	}
	budget := limit - len(longest)
	head := runeFloor(text, budget*headShare/shareParts)
	tail := runeCeil(text, len(text)-(budget-head))
	return text[:head] + note(tail-head) + text[tail:]
}

func runeFloor(text string, i int) int {
	for i > 0 && i < len(text) && !utf8.RuneStart(text[i]) {
		i--
	}
	return i
}

func runeCeil(text string, i int) int {
	for i < len(text) && i > 0 && !utf8.RuneStart(text[i]) {
		i++
	}
	return i
}

// Dir is a Store of files in one folder, named by their content so a text cut
// again is saved once. Files older than a week go when the folder is first
// used.
type Dir string

// KeepFor is how long a saved text stays after it was last cut.
const KeepFor = 7 * 24 * time.Hour

var pruned atomic.Bool

func (d Dir) Keep(text string) (string, error) {
	root := string(d)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	if pruned.CompareAndSwap(false, true) {
		d.prune()
	}
	sum := sha256.Sum256([]byte(text))
	path := filepath.Join(root, hex.EncodeToString(sum[:8])+".txt")
	if _, err := os.Stat(path); err == nil {
		now := time.Now()
		return path, os.Chtimes(path, now, now)
	}
	tmp, err := os.CreateTemp(root, ".keep-*")
	if err != nil {
		return "", err
	}
	_, err = tmp.WriteString(text)
	err = errors.Join(err, tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return "", errors.Join(err, os.Remove(tmp.Name()))
	}
	return path, nil
}

func (d Dir) Holds(path string) bool {
	return filepath.IsAbs(path) && fspath.Within(fspath.ResolveLenient(string(d)), fspath.ResolveLenient(path))
}

func (d Dir) prune() {
	entries, err := os.ReadDir(string(d))
	if err != nil {
		return
	}
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || time.Since(info.ModTime()) <= KeepFor {
			continue
		}
		if err := os.Remove(filepath.Join(string(d), entry.Name())); err != nil {
			continue
		}
	}
}
