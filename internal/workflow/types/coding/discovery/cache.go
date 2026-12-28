// Package discovery is how read-only workers explore a source tree: the
// scout and its tools, the citations it may make, and the cache that reuses an
// answer while the tree and the files it came from stay as they were.
package discovery

import (
	"context"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/progress"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/changes"
)

const (
	maxEntries    = 128
	maxEntryBytes = 16 << 10
)

var (
	manifests = []string{"go.mod", "go.sum"}
	citedFile = regexp.MustCompile(`(?m)^([\w./-]+\.\w+)(?::|$)`)
)

type entry struct {
	revision string
	prints   map[string]string
	answer   string
}

type Cache struct {
	mu      sync.Mutex
	entries map[string]entry
	order   []string
}

func New() *Cache {
	return &Cache{entries: map[string]entry{}}
}

func (c *Cache) Tool(root string, tool toolloop.Tool) toolloop.Tool {
	run := tool.Run
	tool.Run = func(ctx context.Context, args json.RawMessage) (string, error) {
		return c.Do(ctx, root, tool.Name, args, func() (string, error) { return run(ctx, args) })
	}
	return tool
}

func (c *Cache) Do(ctx context.Context, root, tool string, args []byte, read func() (string, error)) (string, error) {
	if c == nil {
		return read()
	}
	revision, ok := revisionOf(ctx, root)
	if !ok {
		return read()
	}
	key := progress.Key(root, tool, string(args))
	c.mu.Lock()
	known, found := c.entries[key]
	c.mu.Unlock()
	if found && known.revision == revision && maps.Equal(known.prints, printsOf(root, slices.Collect(maps.Keys(known.prints)))) {
		return known.answer, nil
	}
	answer, err := read()
	if err != nil || len(answer) > maxEntryBytes {
		return answer, err
	}
	files := slices.Clone(manifests)
	for _, match := range citedFile.FindAllStringSubmatch(answer, -1) {
		files = append(files, match[1])
	}
	c.store(key, entry{revision: revision, prints: printsOf(root, files), answer: answer})
	return answer, nil
}

func (c *Cache) store(key string, e entry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, found := c.entries[key]; !found {
		if len(c.order) >= maxEntries {
			delete(c.entries, c.order[0])
			c.order = c.order[1:]
		}
		c.order = append(c.order, key)
	}
	c.entries[key] = e
}

func revisionOf(ctx context.Context, root string) (string, bool) {
	top, err := git.Open(root).Toplevel(ctx)
	if err != nil || top == "" {
		return "", false
	}
	tree, err := changes.Take(ctx, top)
	if err != nil {
		return "", false
	}
	parts := []string{tree.Head}
	for _, file := range slices.Sorted(maps.Keys(tree.Prints)) {
		parts = append(parts, file, tree.Prints[file])
	}
	return progress.Key(parts...), true
}

func printsOf(root string, files []string) map[string]string {
	prints := make(map[string]string, len(files))
	for _, file := range files {
		prints[file] = changes.Print(root, file)
	}
	return prints
}
