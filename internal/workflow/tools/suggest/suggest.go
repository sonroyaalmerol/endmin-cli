// Package suggest points a model at a code tool that answers in one call what
// it is trying to piece together from repeated searches and reads.
package suggest

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/codegraph"
)

const (
	sameNameSearches = 3
	sameFileReads    = 4
	maxTracked       = 512

	symbolFmt  = "%d searches for %s so far. %s returns its declaration, and %s lists what calls it."
	outlineFmt = "%d separate reads of %s so far. %s lists its declarations with their lines, and %s with body true returns one of them."
)

var searchedName = regexp.MustCompile(`^(?:\\b|\^)*(?:(?:func|type|class|def)(?: |\\s\+))?([A-Za-z_][A-Za-z0-9_]{2,})(?:\\b|\\?\()*$`)

// Tracker follows the calls of one session or worker.
type Tracker struct {
	mu       sync.Mutex
	searches map[string]int
	reads    map[string]int
}

// After returns advice on the call that just succeeded, or nothing. offered
// says whether the model has a tool.
func (t *Tracker) After(tool string, args json.RawMessage, offered func(string) bool) string {
	switch tool {
	case toolloop.GrepSearchToolName:
		return t.searched(args, offered)
	case toolloop.ReadFileToolName:
		return t.read(args, offered)
	case toolloop.EditFileToolName, toolloop.WriteToolName:
		t.edited(tool, args)
	}
	return ""
}

func (t *Tracker) searched(args json.RawMessage, offered func(string) bool) string {
	var in struct {
		Pattern string `json:"pattern"`
	}
	if json.Unmarshal(args, &in) != nil {
		return ""
	}
	match := searchedName.FindStringSubmatch(in.Pattern)
	if match == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if count(&t.searches, match[1]) != sameNameSearches || !offered(codegraph.CodeDefinitionTool) || !offered(codegraph.CodeCallersTool) {
		return ""
	}
	return fmt.Sprintf(symbolFmt, sameNameSearches, match[1], codegraph.CodeDefinitionTool, codegraph.CodeCallersTool)
}

func (t *Tracker) read(args json.RawMessage, offered func(string) bool) string {
	var in struct {
		Path string `json:"path"`
	}
	if json.Unmarshal(args, &in) != nil || in.Path == "" {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if count(&t.reads, filepath.Clean(in.Path)) != sameFileReads || !offered(codegraph.GetSymbolsTool) || !offered(codegraph.CodeDefinitionTool) {
		return ""
	}
	return fmt.Sprintf(outlineFmt, sameFileReads, in.Path, codegraph.GetSymbolsTool, codegraph.CodeDefinitionTool)
}

// edited starts a file's count over, since reading it again is then needed.
func (t *Tracker) edited(tool string, args json.RawMessage) {
	paths := toolloop.EditPaths(args)
	var in struct {
		Path string `json:"path"`
	}
	if json.Unmarshal(args, &in) == nil {
		paths = append(paths, in.Path)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, path := range paths {
		delete(t.reads, filepath.Clean(strings.TrimSpace(path)))
	}
}

func count(seen *map[string]int, key string) int {
	if *seen == nil || len(*seen) >= maxTracked {
		*seen = make(map[string]int)
	}
	(*seen)[key]++
	return (*seen)[key]
}
