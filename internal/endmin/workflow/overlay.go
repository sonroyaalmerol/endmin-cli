package workflow

import (
	"encoding/json"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"io/fs"
	"sort"
	"strconv"
	"strings"
	"time"
)

type KnowledgeOverlay struct {
	DB *base.DB
}

func NewKnowledgeOverlay(db *base.DB) KnowledgeOverlay {
	return KnowledgeOverlay{DB: db}
}

func (o KnowledgeOverlay) Synthesize(rel string) ([]byte, bool) {
	if o.DB == nil {
		return nil, false
	}
	runID, kind, name, ok := knowledgePath(rel)
	if !ok {
		return nil, false
	}
	switch kind {
	case "index":
		return o.renderIndex(runID)
	case "entities":
		return o.renderEntity(runID, name)
	case "chunks":
		ordinal, err := strconv.Atoi(name)
		if err != nil {
			return nil, false
		}
		return o.renderChunk(runID, ordinal)
	}
	return nil, false
}

func (o KnowledgeOverlay) List(dir string) []fs.DirEntry {
	if o.DB == nil {
		return nil
	}
	rest, ok := strings.CutPrefix(dir, "runs/")
	if !ok || rest == "" {
		return nil
	}
	runID, sub, found := strings.Cut(rest, "/")
	if !found {
		sub = ""
	}
	if runID == "" {
		return nil
	}
	switch sub {
	case "":
		if o.hasKnowledge(runID) {
			return []fs.DirEntry{entry{name: "knowledge", dir: true}}
		}
	case "knowledge":
		return o.knowledgeEntries(runID)
	case "knowledge/entities":
		return o.entityEntries(runID)
	case "knowledge/chunks":
		return o.chunkEntries(runID)
	}
	return nil
}

func knowledgePath(rel string) (runID, kind, name string, ok bool) {
	rest, found := strings.CutPrefix(rel, "runs/")
	if !found {
		return "", "", "", false
	}
	runID, rest, found = strings.Cut(rest, "/")
	if !found || runID == "" {
		return "", "", "", false
	}
	switch {
	case rest == "knowledge/index.md":
		return runID, "index", "", true
	case strings.HasPrefix(rest, "knowledge/entities/") && strings.HasSuffix(rest, ".md"):
		name = strings.TrimSuffix(strings.TrimPrefix(rest, "knowledge/entities/"), ".md")
		if name == "" || strings.Contains(name, "/") {
			return "", "", "", false
		}
		return runID, "entities", name, true
	case strings.HasPrefix(rest, "knowledge/chunks/") && strings.HasSuffix(rest, ".md"):
		name = strings.TrimSuffix(strings.TrimPrefix(rest, "knowledge/chunks/"), ".md")
		if name == "" || strings.Contains(name, "/") {
			return "", "", "", false
		}
		return runID, "chunks", name, true
	}
	return "", "", "", false
}

func (o KnowledgeOverlay) hasKnowledge(runID string) bool {
	chunks, err := o.chunks(runID)
	return err == nil && len(chunks) > 0
}

func (o KnowledgeOverlay) knowledgeEntries(runID string) []fs.DirEntry {
	chunks, entities, err := o.counts(runID)
	if err != nil || chunks == 0 {
		return nil
	}
	entries := []fs.DirEntry{entry{name: "index.md", size: int64(chunks)}}
	if entities > 0 {
		entries = append(entries, entry{name: "entities", dir: true})
	}
	entries = append(entries, entry{name: "chunks", dir: true})
	return entries
}

func (o KnowledgeOverlay) entityEntries(runID string) []fs.DirEntry {
	entities, err := o.entities(runID)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(entities))
	for key := range entities {
		names = append(names, slug(key)+".md")
	}
	sort.Strings(names)
	return entriesFor(names)
}

func (o KnowledgeOverlay) chunkEntries(runID string) []fs.DirEntry {
	chunks, err := o.chunks(runID)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(chunks))
	for _, chunk := range chunks {
		names = append(names, strconv.Itoa(chunk.Ordinal)+".md")
	}
	return entriesFor(names)
}

func entriesFor(names []string) []fs.DirEntry {
	entries := make([]fs.DirEntry, len(names))
	for i, name := range names {
		entries[i] = entry{name: name}
	}
	return entries
}

func (o KnowledgeOverlay) renderIndex(runID string) ([]byte, bool) {
	chunks, entities, err := o.counts(runID)
	if err != nil || chunks == 0 {
		return nil, false
	}
	grouped := make(map[string][]KnowledgeEntity)
	err = o.DB.View(func(tx *base.Tx) error {
		return tx.Scan(KnowledgeEntityBucket, runID+"/", func(key string, value []byte) error {
			var entity KnowledgeEntity
			if err := json.Unmarshal(value, &entity); err != nil {
				return nil
			}
			grouped[entity.Kind] = append(grouped[entity.Kind], entity)
			return nil
		})
	})
	if err != nil {
		return nil, false
	}
	lines := []string{"# Knowledge map", "", fmt.Sprintf("Chunks: %d. Entities: %d.", chunks, entities)}
	kinds := make([]string, 0, len(grouped))
	for kind := range grouped {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	for _, kind := range kinds {
		lines = append(lines, "", "## "+kind, "")
		items := grouped[kind]
		sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
		for _, entity := range items {
			key := entity.Key()
			lines = append(lines, fmt.Sprintf("- [%s](entities/%s.md) — %d mentions", key, slug(key), entity.Count))
		}
	}
	return []byte(strings.Join(lines, "\n") + "\n"), true
}

func (o KnowledgeOverlay) renderEntity(runID, name string) ([]byte, bool) {
	entities, err := o.entities(runID)
	if err != nil {
		return nil, false
	}
	var found KnowledgeEntity
	ok := false
	for key, entity := range entities {
		if slug(key) == name {
			found, ok = entity, true
			break
		}
	}
	if !ok {
		return nil, false
	}
	key := found.Key()
	chunks, err := o.chunks(runID)
	if err != nil {
		return nil, false
	}
	byOrdinal := make(map[int]KnowledgeChunk, len(chunks))
	for _, chunk := range chunks {
		byOrdinal[chunk.Ordinal] = chunk
	}
	var cited []int
	var related []string
	err = o.DB.View(func(tx *base.Tx) error {
		return tx.Scan(KnowledgeEdgeBucket, runID+"/", func(_ string, value []byte) error {
			var edge KnowledgeEdge
			if err := json.Unmarshal(value, &edge); err != nil {
				return nil
			}
			switch edge.Kind {
			case KnowledgeKindMention:
				if edge.To != key {
					return nil
				}
				ordinal, err := strconv.Atoi(strings.TrimPrefix(edge.From, "chunk:"))
				if err == nil {
					cited = append(cited, ordinal)
				}
			case KnowledgeKindRelated, KnowledgeKindSymbol:
				switch {
				case edge.From == key:
					related = append(related, edge.To)
				case edge.To == key:
					related = append(related, edge.From)
				}
			}
			return nil
		})
	})
	if err != nil {
		return nil, false
	}
	sort.Ints(cited)
	sort.Strings(related)
	seen := make(map[string]bool, len(related))
	lines := []string{fmt.Sprintf("# %s", key), "", fmt.Sprintf("Mentions: %d.", found.Count), "", "## Chunks", ""}
	for _, ordinal := range cited {
		chunk, ok := byOrdinal[ordinal]
		if !ok {
			continue
		}
		lines = append(lines, fmt.Sprintf("- [chunks/%d.md](chunks/%d.md) — %s (%s)", ordinal, ordinal, chunk.Heading, chunk.File))
	}
	if len(related) > 0 {
		lines = append(lines, "", "## Related", "")
		for _, other := range related {
			if seen[other] || other == key {
				continue
			}
			seen[other] = true
			lines = append(lines, fmt.Sprintf("- [%s](%s.md)", other, slug(other)))
		}
	}
	return []byte(strings.Join(lines, "\n") + "\n"), true
}

func (o KnowledgeOverlay) renderChunk(runID string, ordinal int) ([]byte, bool) {
	var raw []byte
	var found bool
	if err := o.DB.View(func(tx *base.Tx) error {
		raw, found = tx.Get(KnowledgeChunkBucket, chunkKey(runID, ordinal))
		return nil
	}); err != nil || !found {
		return nil, false
	}
	var chunk KnowledgeChunk
	if err := json.Unmarshal(raw, &chunk); err != nil {
		return nil, false
	}
	lines := []string{fmt.Sprintf("# Chunk %d", chunk.Ordinal), "", fmt.Sprintf("Source: %s", chunk.File)}
	if chunk.Heading != "" {
		lines = append(lines, fmt.Sprintf("Heading: %s", chunk.Heading))
	}
	lines = append(lines, "", chunk.Text)
	return []byte(strings.Join(lines, "\n") + "\n"), true
}

func (o KnowledgeOverlay) chunks(runID string) ([]KnowledgeChunk, error) {
	var chunks []KnowledgeChunk
	err := o.DB.View(func(tx *base.Tx) error {
		return tx.Scan(KnowledgeChunkBucket, runID+"/", func(_ string, value []byte) error {
			var chunk KnowledgeChunk
			if err := json.Unmarshal(value, &chunk); err != nil {
				return nil
			}
			chunks = append(chunks, chunk)
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(chunks, func(i, j int) bool { return chunks[i].Ordinal < chunks[j].Ordinal })
	return chunks, nil
}

func (o KnowledgeOverlay) entities(runID string) (map[string]KnowledgeEntity, error) {
	out := make(map[string]KnowledgeEntity)
	err := o.DB.View(func(tx *base.Tx) error {
		return tx.Scan(KnowledgeEntityBucket, runID+"/", func(_ string, value []byte) error {
			var entity KnowledgeEntity
			if err := json.Unmarshal(value, &entity); err != nil {
				return nil
			}
			out[entity.Key()] = entity
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (o KnowledgeOverlay) counts(runID string) (int, int, error) {
	var chunks, entities int
	err := o.DB.View(func(tx *base.Tx) error {
		if err := tx.Scan(KnowledgeChunkBucket, runID+"/", func(_ string, _ []byte) error {
			chunks++
			return nil
		}); err != nil {
			return err
		}
		return tx.Scan(KnowledgeEntityBucket, runID+"/", func(_ string, _ []byte) error {
			entities++
			return nil
		})
	})
	if err != nil {
		return 0, 0, err
	}
	return chunks, entities, nil
}

func slug(key string) string {
	var out []byte
	dash := false
	for _, r := range strings.ToLower(key) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			out = append(out, byte(r))
			dash = false
		default:
			if !dash && len(out) > 0 {
				out = append(out, '-')
				dash = true
			}
		}
	}
	return strings.TrimSuffix(string(out), "-")
}

type entry struct {
	name string
	size int64
	dir  bool
}

func (e entry) Name() string { return e.name }

func (e entry) IsDir() bool { return e.dir }

func (e entry) Type() fs.FileMode {
	if e.dir {
		return fs.ModeDir
	}
	return 0
}

func (e entry) Info() (fs.FileInfo, error) {
	return entryInfo{e}, nil
}

type entryInfo struct {
	entry
}

func (e entryInfo) Size() int64        { return e.entry.size }
func (e entryInfo) Mode() fs.FileMode  { return e.entry.Type() }
func (e entryInfo) ModTime() time.Time { return time.Time{} }
func (e entryInfo) Sys() any           { return nil }
