package coding

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/memories"
)

// The memory tools as this workflow names them.
const (
	ToolMemoryRead  = memories.ReadName
	ToolMemoryWrite = memories.WriteName
)

// workerMemoryBlock renders the read-only worker memory slice for a delegated
// pass: the curated repository instructions, the rules matching the paths it was
// handed and the repo topic index. A nil store yields "", so a worker simply gets
// no block.
func workerMemoryBlock(store *memory.Store, paths []string) string {
	if store == nil {
		return ""
	}
	// The renderer already enforces BudgetWorker: Render is capped per mode.
	block, _ := store.RenderFor(paths, memory.ModeWorker)
	return block
}

// memoryBlock renders the slice for this discovery pass.
func (w *DiscoverWorker) memoryBlock(paths []string) string {
	return workerMemoryBlock(w.deps.Memory, paths)
}

// implementerTools is the tool set of one implementation pass: the code graph
// subset, plus a read-only memory tool when a store is open. An implementer never
// gets memory_write, so a delegated pass cannot curate persistent memory.
func implementerTools(cwd string, store *memory.Store, env []string) []llm.Tool {
	tools := implementerCodeTools(cwd, env)
	if store != nil {
		// The implementer can read the rules that apply to the files it changes.
		tools = append(tools, memories.WorkerRead(store))
	}
	return tools
}

// handoffSummary is what the journal keeps of a finished run: the start of its
// handoff, as a consolidation has nothing else to learn from.
func handoffSummary(markdown string) string {
	return clipRunes(strings.TrimSpace(markdown), memoryJournalSummaryBytes)
}

// handoffPaths collects the files under root that a handoff names, so
// consolidation can attach an observation to the topics it concerns. Every record
// is capped, so one long handoff cannot crowd the journal cap.
func handoffPaths(root, markdown string) []string {
	out := make([]string, 0, memoryJournalPathLimit)
	seen := make(map[string]bool, memoryJournalPathLimit)
	for _, field := range strings.Fields(markdown) {
		token, _, _ := strings.Cut(strings.Trim(field, "`'\",.;:()[]*"), ":")
		if token == "" || len(token) > 240 || seen[token] || !filepath.IsLocal(token) {
			continue
		}
		if info, err := os.Stat(filepath.Join(root, filepath.FromSlash(token))); err != nil || info.IsDir() {
			continue
		}
		seen[token] = true
		out = append(out, token)
		if len(out) >= memoryJournalPathLimit {
			break
		}
	}
	return out
}

const (
	// memoryJournalSummaryBytes bounds what one handoff adds to the journal.
	memoryJournalSummaryBytes = 1600
	// memoryJournalPathLimit bounds the paths one journal entry records.
	memoryJournalPathLimit = 16
)

// clipRunes keeps at most limit bytes of text, cutting on a rune boundary.
func clipRunes(text string, limit int) string {
	if limit <= 0 || len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && text[cut]&0xC0 == 0x80 {
		cut--
	}
	return text[:cut]
}
