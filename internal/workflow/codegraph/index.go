package codegraph

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/git"
)

const (
	maxCacheEntries  = 2
	walkSignatureCap = 4000
)

type graphCacheEntry struct {
	key   string
	sig   string
	graph *Graph
}

var (
	buildMu  sync.Mutex
	cacheMu  sync.Mutex
	cacheLRU []*graphCacheEntry
)

func cacheKey(root string, opts Options) string {
	return root + "|" + strconv.FormatBool(opts.Precise)
}

func cachedGraph(key, sig string) *Graph {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	for _, entry := range cacheLRU {
		if entry.key != key {
			continue
		}
		if entry.sig != sig || entry.graph == nil {
			return nil
		}
		return entry.graph
	}
	return nil
}

func Cached(root string, opts Options) *Graph {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil
	}
	key := cacheKey(abs, opts)
	cacheMu.Lock()
	defer cacheMu.Unlock()
	for _, entry := range cacheLRU {
		if entry.key == key {
			return entry.graph
		}
	}
	return nil
}

func storeGraph(key, sig string, graph *Graph) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	entry := &graphCacheEntry{key: key, sig: sig, graph: graph}
	kept := cacheLRU[:0]
	for _, existing := range cacheLRU {
		if existing.key != key {
			kept = append(kept, existing)
		}
	}
	cacheLRU = append([]*graphCacheEntry{entry}, kept...)
	if len(cacheLRU) > maxCacheEntries {
		cacheLRU = cacheLRU[:maxCacheEntries]
	}
}

func Revision(ctx context.Context, root string, env []string, counts func(name string) bool) string {
	g := git.Open(root, git.WithEnv(env))
	head, err := g.Head(ctx)
	if err != nil {
		return "walk:" + walkSignature(root, counts)
	}
	top, err := g.Toplevel(ctx)
	if err != nil {
		return "walk:" + walkSignature(root, counts)
	}
	entries, err := g.Status(ctx)
	if err != nil {
		entries = nil
	}
	var fingerprint []byte
	var paths []string
	for _, entry := range entries {
		fingerprint = fmt.Appendf(fingerprint, "%c%c %s\x00", entry.X, entry.Y, entry.Path)
		paths = append(paths, entry.Path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		abs := filepath.Join(top, path)
		info, err := os.Stat(abs)
		if err != nil {
			continue
		}
		fingerprint = append(fingerprint, fmt.Sprintf("\x00%s\x00%d\x00%d", path, info.Size(), info.ModTime().UnixNano())...)
	}
	sum := sha256.Sum256(fingerprint)
	return head + ":" + hex.EncodeToString(sum[:])
}

func walkSignature(root string, counts func(name string) bool) string {
	var fingerprint []byte
	count := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.IsDir() {
			if path != root && skipWalkDir(entry.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if !counts(entry.Name()) {
			return nil
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return nil
		}
		fingerprint = append(fingerprint, fmt.Sprintf("\x00%s\x00%d\x00%d", filepath.ToSlash(rel), info.Size(), info.ModTime().UnixNano())...)
		count++
		if count >= walkSignatureCap {
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return "unreadable"
	}
	sum := sha256.Sum256(fingerprint)
	return hex.EncodeToString(sum[:])
}
