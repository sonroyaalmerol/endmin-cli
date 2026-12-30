package guidance

import (
	"errors"
	"os"
	"strings"
	"sync"
	"time"
)

const maxRootCacheEntries = 64

// A change this close to the reading may share its modification time with the
// next one, as clocks tick coarsely.
var sameTick = 100 * time.Millisecond

type rootKey struct {
	dir   string
	skip  string
	depth int
	only  string
}

type statSig struct {
	path    string
	size    int64
	modTime int64
	present bool
	isDir   bool
	recent  bool
}

type rootEntry struct {
	skills []Skill
	sigs   []statSig
}

var (
	rootCacheMu sync.Mutex
	rootCache   = map[rootKey]rootEntry{}
)

func keyOf(dir string, r root) rootKey {
	only := "n"
	if r.only != nil {
		only = "s" + strings.Join(r.only, "\x00")
	}
	return rootKey{dir: dir, skip: r.skip, depth: r.depth, only: only}
}

func statOf(path string) statSig {
	sig := statSig{path: path}
	info, err := os.Lstat(path)
	if err != nil {
		return sig
	}
	sig.present = true
	sig.size = info.Size()
	sig.modTime = info.ModTime().UnixNano()
	sig.isDir = info.IsDir()
	sig.recent = time.Since(info.ModTime()).Abs() < sameTick
	return sig
}

func (s statSig) matches() bool {
	if s.recent {
		return false
	}
	info, err := os.Lstat(s.path)
	if !s.present {
		return errors.Is(err, os.ErrNotExist)
	}
	return err == nil && info.Size() == s.size && info.ModTime().UnixNano() == s.modTime && info.IsDir() == s.isDir
}

func cachedRoot(dir string, r root) ([]Skill, bool) {
	rootCacheMu.Lock()
	entry, ok := rootCache[keyOf(dir, r)]
	rootCacheMu.Unlock()
	if !ok {
		return nil, false
	}
	for _, sig := range entry.sigs {
		if !sig.matches() {
			return nil, false
		}
	}
	return entry.skills, true
}

func storeRoot(dir string, r root, skills []Skill, sigs []statSig) {
	key := keyOf(dir, r)
	rootCacheMu.Lock()
	defer rootCacheMu.Unlock()
	if len(rootCache) >= maxRootCacheEntries {
		if _, exists := rootCache[key]; !exists {
			for k := range rootCache {
				delete(rootCache, k)
				break
			}
		}
	}
	rootCache[key] = rootEntry{skills: skills, sigs: sigs}
}
