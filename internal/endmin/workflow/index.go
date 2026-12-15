package workflow

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"
)

const (
	KnowledgeChunkBucket  = "kchunk"
	KnowledgeEntityBucket = "kentity"
	KnowledgeEdgeBucket   = "kedge"
	KnowledgeVectorBucket = "kvec"

	KnowledgeKindMention = "mention"
	KnowledgeKindRelated = "related"
	KnowledgeKindSymbol  = "symbol"
)

type KnowledgeDoc struct {
	Stage    string
	File     string
	Markdown string
}

type KnowledgeStats struct {
	Chunks   int `json:"chunks"`
	Entities int `json:"entities"`
}

type KnowledgeEdge struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Kind   string `json:"kind"`
	Weight int    `json:"weight"`
}

type runMeta struct {
	Cwd      string `json:"cwd"`
	Embedder string `json:"embedder"`
}

type KnowledgeIndexer struct {
	db *base.DB
}

func NewKnowledgeIndexer(db *base.DB) *KnowledgeIndexer {
	return &KnowledgeIndexer{db: db}
}

func (x *KnowledgeIndexer) Index(ctx context.Context, runID, cwd string, docs []KnowledgeDoc) (KnowledgeStats, error) {
	if x == nil || x.db == nil {
		return KnowledgeStats{}, ErrKnowledgeNoStore
	}
	var chunks []KnowledgeChunk
	for _, doc := range docs {
		for _, chunk := range chunkMarkdown(doc.File, doc.Stage, doc.Markdown) {
			chunk.Run = runID
			chunk.Ordinal = len(chunks) + 1
			chunks = append(chunks, chunk)
		}
	}
	entities := make(map[string]*KnowledgeEntity)
	edges := make(map[string]*KnowledgeEdge)
	texts := make([]string, len(chunks))
	for i, chunk := range chunks {
		text := strings.TrimSpace(chunk.Heading + "\n" + chunk.Text)
		texts[i] = text
		found := extractEntities(text)
		keys := make([]string, 0, len(found))
		for key, count := range found {
			kind, name, ok := strings.Cut(key, ":")
			if !ok {
				continue
			}
			entity, seen := entities[key]
			if !seen {
				entity = &KnowledgeEntity{Kind: kind, Name: name}
				entities[key] = entity
			}
			entity.Count += count
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range keys {
			addEdge(edges, KnowledgeEdge{From: chunkRef(chunk.Ordinal), To: key, Kind: KnowledgeKindMention, Weight: found[key]})
		}
		for i := 0; i < len(keys); i++ {
			for j := i + 1; j < len(keys); j++ {
				addEdge(edges, KnowledgeEdge{From: keys[i], To: keys[j], Kind: KnowledgeKindRelated, Weight: 1})
			}
		}
		var files, syms []string
		for _, key := range keys {
			switch {
			case strings.HasPrefix(key, KnowledgeKindFile+":"):
				files = append(files, key)
			case strings.HasPrefix(key, KnowledgeKindSym+":"):
				syms = append(syms, key)
			}
		}
		for _, file := range files {
			for _, sym := range syms {
				addEdge(edges, KnowledgeEdge{From: file, To: sym, Kind: KnowledgeKindSymbol, Weight: 1})
			}
		}
	}
	stats := KnowledgeStats{Chunks: len(chunks), Entities: len(entities)}
	err := x.db.Update(func(tx *base.Tx) error {
		prior, hadPrior := runMetaOf(tx, runID)
		for _, bucket := range []string{KnowledgeChunkBucket, KnowledgeEntityBucket, KnowledgeEdgeBucket, KnowledgeVectorBucket} {
			if err := clearRun(tx, bucket, runID); err != nil {
				return err
			}
		}
		contribution := newCorpus()
		contribution.add(texts)
		if err := putJSON(tx, KnowledgeVectorBucket, contributionKey(runID), contribution); err != nil {
			return err
		}
		if err := putJSON(tx, KnowledgeVectorBucket, metaKey(runID), runMeta{Cwd: cwd, Embedder: embedderID}); err != nil {
			return err
		}
		if hadPrior && prior.Cwd != "" && prior.Cwd != cwd {
			if err := writeCorpus(tx, prior.Cwd); err != nil {
				return err
			}
		}
		project := newCorpus()
		if cwd != "" {
			var err error
			project, err = recomputeCorpus(tx, cwd)
			if err != nil {
				return err
			}
			if err := putJSON(tx, KnowledgeVectorBucket, corpusKey(cwd), project); err != nil {
				return err
			}
		}
		embedder := KnowledgeHashedTFIDF{Corpus: project}
		vectors, err := embedder.Embed(ctx, texts)
		if err != nil {
			return err
		}
		for i, chunk := range chunks {
			if err := putJSON(tx, KnowledgeChunkBucket, chunkKey(runID, chunk.Ordinal), chunk); err != nil {
				return err
			}
			if err := tx.Put(KnowledgeVectorBucket, vectorKey(runID, chunk.Ordinal), encodeVector(embedder.ID(), vectors[i])); err != nil {
				return err
			}
		}
		for key, entity := range entities {
			if err := putJSON(tx, KnowledgeEntityBucket, runID+"/"+key, entity); err != nil {
				return err
			}
		}
		edgeKeys := make([]string, 0, len(edges))
		for key := range edges {
			edgeKeys = append(edgeKeys, key)
		}
		slices.Sort(edgeKeys)
		for _, key := range edgeKeys {
			if err := putJSON(tx, KnowledgeEdgeBucket, runID+"/"+key, edges[key]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return KnowledgeStats{}, err
	}
	return stats, nil
}

func addEdge(edges map[string]*KnowledgeEdge, next KnowledgeEdge) {
	key := next.Kind + "/" + next.From + "\x00" + next.To
	if existing, ok := edges[key]; ok {
		existing.Weight += next.Weight
		return
	}
	edges[key] = &next
}

func clearRun(tx *base.Tx, bucket, runID string) error {
	var stale []string
	if err := tx.Scan(bucket, runID+"/", func(key string, _ []byte) error {
		stale = append(stale, key)
		return nil
	}); err != nil {
		return err
	}
	for _, key := range stale {
		if err := tx.Delete(bucket, key); err != nil {
			return err
		}
	}
	return nil
}

func putJSON(tx *base.Tx, bucket, key string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return tx.Put(bucket, key, data)
}

func chunkRef(ordinal int) string {
	return fmt.Sprintf("chunk:%d", ordinal)
}

func chunkKey(runID string, ordinal int) string {
	return fmt.Sprintf("%s/%06d", runID, ordinal)
}

func vectorKey(runID string, ordinal int) string {
	return fmt.Sprintf("%s/vec/%06d", runID, ordinal)
}

func metaKey(runID string) string {
	return "run/" + runID
}

func contributionKey(runID string) string {
	return "df/" + runID
}

func runMetaOf(tx *base.Tx, runID string) (runMeta, bool) {
	raw, ok := tx.Get(KnowledgeVectorBucket, metaKey(runID))
	if !ok {
		return runMeta{}, false
	}
	var meta runMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return runMeta{}, false
	}
	return meta, true
}

func recomputeCorpus(tx *base.Tx, cwd string) (corpus, error) {
	project := newCorpus()
	err := tx.Scan(KnowledgeVectorBucket, "run/", func(key string, value []byte) error {
		var meta runMeta
		if err := json.Unmarshal(value, &meta); err != nil {
			return nil
		}
		if meta.Cwd != cwd {
			return nil
		}
		raw, ok := tx.Get(KnowledgeVectorBucket, contributionKey(strings.TrimPrefix(key, "run/")))
		if !ok {
			return nil
		}
		var contribution corpus
		if err := json.Unmarshal(raw, &contribution); err != nil {
			return nil
		}
		project.merge(contribution)
		return nil
	})
	if err != nil {
		return corpus{}, err
	}
	return project, nil
}

func writeCorpus(tx *base.Tx, cwd string) error {
	project, err := recomputeCorpus(tx, cwd)
	if err != nil {
		return err
	}
	return putJSON(tx, KnowledgeVectorBucket, corpusKey(cwd), project)
}

func corpusKey(cwd string) string {
	sum := sha256.Sum256([]byte(cwd))
	return "idf/" + hex.EncodeToString(sum[:8])
}

func loadCorpus(tx *base.Tx, cwd string) corpus {
	project := newCorpus()
	if cwd == "" {
		return project
	}
	raw, ok := tx.Get(KnowledgeVectorBucket, corpusKey(cwd))
	if !ok {
		return project
	}
	var stored corpus
	if err := json.Unmarshal(raw, &stored); err != nil {
		return project
	}
	if len(stored.DF) == embedDims {
		project = stored
	}
	return project
}

const (
	chunkTarget = 800
	headingMax  = 3
)

type KnowledgeChunk struct {
	Run     string `json:"run"`
	Stage   string `json:"stage"`
	File    string `json:"file"`
	Heading string `json:"heading"`
	Ordinal int    `json:"ordinal"`
	Text    string `json:"text"`
}

func chunkMarkdown(file, stage, markdown string) []KnowledgeChunk {
	lines := strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n")
	var chunks []KnowledgeChunk
	var crumbs [headingMax]string
	var body []string
	flush := func() {
		heading := breadcrumb(crumbs)
		for _, piece := range splitBody(body, chunkTarget) {
			chunks = append(chunks, KnowledgeChunk{Stage: stage, File: file, Heading: heading, Text: piece})
		}
		body = nil
	}
	for _, line := range lines {
		if level, text, ok := headingLine(line); ok {
			flush()
			crumbs[level-1] = text
			for i := level; i < len(crumbs); i++ {
				crumbs[i] = ""
			}
			continue
		}
		body = append(body, line)
	}
	flush()
	return chunks
}

func headingLine(line string) (int, string, bool) {
	trimmed := strings.TrimSpace(line)
	level := 0
	for level < len(trimmed) && trimmed[level] == '#' {
		level++
	}
	if level == 0 || level > headingMax {
		return 0, "", false
	}
	if len(trimmed) > level && trimmed[level] != ' ' && trimmed[level] != '\t' {
		return 0, "", false
	}
	return level, strings.TrimSpace(trimmed[level:]), true
}

func breadcrumb(crumbs [headingMax]string) string {
	parts := make([]string, 0, len(crumbs))
	for _, crumb := range crumbs {
		if crumb != "" {
			parts = append(parts, crumb)
		}
	}
	return strings.Join(parts, " > ")
}

func splitBody(body []string, target int) []string {
	lines := trimBlankLines(body)
	if len(lines) == 0 {
		return nil
	}
	var out []string
	var cur []string
	size := 0
	flush := func() {
		if len(cur) == 0 {
			return
		}
		out = append(out, strings.Join(trimBlankLines(cur), "\n"))
		cur = nil
		size = 0
	}
	for _, line := range lines {
		next := len(line) + 1
		if len(cur) > 0 && size+next > target && (isBullet(line) || size >= target) {
			flush()
		}
		if len(cur) == 0 && strings.TrimSpace(line) == "" {
			continue
		}
		cur = append(cur, line)
		size += next
	}
	flush()
	return out
}

func isBullet(line string) bool {
	trimmed := strings.TrimSpace(line)
	if len(trimmed) < 2 {
		return false
	}
	switch trimmed[0] {
	case '-', '*', '+':
		return trimmed[1] == ' '
	}
	digits := 0
	for digits < len(trimmed) && trimmed[digits] >= '0' && trimmed[digits] <= '9' {
		digits++
	}
	return digits > 0 && digits+1 < len(trimmed) && trimmed[digits] == '.' && trimmed[digits+1] == ' '
}

func trimBlankLines(lines []string) []string {
	start := 0
	for start < len(lines) && strings.TrimSpace(lines[start]) == "" {
		start++
	}
	end := len(lines)
	for end > start && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	return lines[start:end]
}

const (
	embedDims  = 512
	embedderID = "hashed-tfidf-512:v1"
)

var (
	ErrKnowledgeCorruptVector = errors.New("knowledge: corrupt vector")
	ErrKnowledgeNoStore       = errors.New("knowledge: missing store")
)

type corpus struct {
	Docs int   `json:"docs"`
	DF   []int `json:"df"`
}

type KnowledgeHashedTFIDF struct {
	Corpus corpus
}

func (h KnowledgeHashedTFIDF) ID() string {
	return embedderID
}

func (h KnowledgeHashedTFIDF) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	idf := h.idf()
	out := make([][]float32, len(texts))
	for i, text := range texts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		out[i] = embedText(text, idf)
	}
	return out, nil
}

func (h KnowledgeHashedTFIDF) idf() []float64 {
	out := make([]float64, embedDims)
	for dim := range out {
		df := 0
		if dim < len(h.Corpus.DF) {
			df = h.Corpus.DF[dim]
		}
		out[dim] = math.Log(float64(1+h.Corpus.Docs)/float64(1+df)) + 1
	}
	return out
}

func newCorpus() corpus {
	return corpus{DF: make([]int, embedDims)}
}

func (c *corpus) add(texts []string) {
	if c.DF == nil {
		c.DF = make([]int, embedDims)
	}
	c.Docs += len(texts)
	for _, text := range texts {
		for dim := range dimensions(text) {
			if dim < len(c.DF) {
				c.DF[dim]++
			}
		}
	}
}

func (c *corpus) merge(other corpus) {
	if c.DF == nil {
		c.DF = make([]int, embedDims)
	}
	c.Docs += other.Docs
	for dim, df := range other.DF {
		if dim < len(c.DF) {
			c.DF[dim] += df
		}
	}
}

func dimensions(text string) map[int]struct{} {
	out := make(map[int]struct{})
	for _, term := range terms(text) {
		out[int(fnv32a(term)%embedDims)] = struct{}{}
	}
	return out
}

func embedText(text string, idf []float64) []float32 {
	counts := make(map[int]int)
	signs := make(map[int]float64)
	for _, term := range terms(text) {
		hash := fnv32a(term)
		dim := int(hash % embedDims)
		counts[dim]++
		sign := 1.0
		if (hash>>9)&1 == 1 {
			sign = -1
		}
		signs[dim] = sign
	}
	out := make([]float32, embedDims)
	var norm float64
	for dim, count := range counts {
		weight := signs[dim] * (1 + math.Log(float64(count))) * idf[dim]
		out[dim] = float32(weight)
		norm += weight * weight
	}
	if norm > 0 {
		scale := float32(1 / math.Sqrt(norm))
		for i := range out {
			out[i] *= scale
		}
	}
	return out
}

func terms(text string) []string {
	var words []string
	var current []rune
	flush := func() {
		if len(current) == 0 {
			return
		}
		words = append(words, string(current))
		current = nil
	}
	for _, r := range strings.ToLower(text) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			current = append(current, r)
			continue
		}
		flush()
	}
	flush()
	if len(words) < 2 {
		return words
	}
	out := make([]string, 0, len(words)*2)
	for i, word := range words {
		out = append(out, word)
		if i+1 < len(words) {
			out = append(out, word+" "+words[i+1])
		}
	}
	return out
}

func fnv32a(s string) uint32 {
	hash := uint32(2166136261)
	for i := 0; i < len(s); i++ {
		hash ^= uint32(s[i])
		hash *= 16777619
	}
	return hash
}

func encodeVector(id string, vector []float32) []byte {
	out := make([]byte, len(id)+1+len(vector)*4)
	copy(out, id)
	offset := len(id) + 1
	for i, value := range vector {
		binary.LittleEndian.PutUint32(out[offset+i*4:], math.Float32bits(value))
	}
	return out
}

func decodeVector(value []byte) (string, []float32, error) {
	before, after, ok := bytes.Cut(value, []byte{0})
	if !ok {
		return "", nil, ErrKnowledgeCorruptVector
	}
	payload := after
	if len(payload)%4 != 0 {
		return "", nil, ErrKnowledgeCorruptVector
	}
	vector := make([]float32, len(payload)/4)
	for i := range vector {
		vector[i] = math.Float32frombits(binary.LittleEndian.Uint32(payload[i*4:]))
	}
	return string(before), vector, nil
}

func cosine(a, b []float32) float64 {
	limit := min(len(a), len(b))
	var sum float64
	for i := range limit {
		sum += float64(a[i]) * float64(b[i])
	}
	return sum
}

const (
	maxCacheEntries  = 8
	walkSignatureCap = 4000
)

var (
	buildMu  sync.Mutex
	cacheMu  sync.Mutex
	cacheLRU []*state
)

func cacheKey(root string, opts CodeGraphOptions) string {
	return root + "|" + strconv.FormatBool(opts.Precise)
}

func cachedGraph(key, sig string) *CodeGraph {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	for _, st := range cacheLRU {
		if st.cacheKey != key {
			continue
		}
		if st.sig != sig || st.graph == nil {
			return nil
		}
		return st.graph
	}
	return nil
}

func cachedState(key, head string) *state {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	for _, st := range cacheLRU {
		if st.cacheKey != key {
			continue
		}
		if head == "" || st.head != head {
			return nil
		}
		return st
	}
	return nil
}

func storeState(key string, st *state) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	st.cacheKey = key
	kept := cacheLRU[:0]
	for _, entry := range cacheLRU {
		if entry.cacheKey != key {
			kept = append(kept, entry)
		}
	}
	cacheLRU = append([]*state{st}, kept...)
	if len(cacheLRU) > maxCacheEntries {
		cacheLRU = cacheLRU[:maxCacheEntries]
	}
}

func worktreeSignature(ctx context.Context, root string, env []string) (string, string) {
	head := gitOutput(ctx, root, env, "rev-parse", "HEAD")
	if head == "" {
		return "walk:" + walkSignature(root), ""
	}
	status := gitOutput(ctx, root, env, "status", "--porcelain", "-z")
	var fingerprint []byte
	fingerprint = append(fingerprint, status...)
	for _, path := range porcelainPaths(status) {
		abs := filepath.Join(root, path)
		info, err := os.Stat(abs)
		if err != nil {
			continue
		}
		fingerprint = append(fingerprint, fmt.Sprintf("\x00%s\x00%d\x00%d", path, info.Size(), info.ModTime().UnixNano())...)
	}
	sum := sha256.Sum256(fingerprint)
	return head + ":" + hex.EncodeToString(sum[:]), head
}

func porcelainPaths(status string) []string {
	var out []string
	for field := range strings.SplitSeq(status, "\x00") {
		if len(field) <= 3 {
			continue
		}
		path := field[3:]
		if path == "" || strings.HasSuffix(path, "/") {
			continue
		}
		out = append(out, path)
	}
	sort.Strings(out)
	return out
}

func gitOutput(ctx context.Context, root string, env []string, args ...string) string {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = root
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func walkSignature(root string) string {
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
		if !graphInput(entry.Name()) {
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

const (
	KnowledgeKindFile = "file"
	KnowledgeKindSym  = "sym"
)

var (
	fileRefPattern = regexp.MustCompile(`[\w./-]+\.(?:[a-z][a-z0-9]{0,5})(?::\d+(?:-\d+)?)?`)
	tickPattern    = regexp.MustCompile("`([^`\n]+)`")
	symPattern     = regexp.MustCompile(`\b[A-Za-z_]\w*\.[A-Z]\w*`)
)

type KnowledgeEntity struct {
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	Count int    `json:"count"`
}

func (e KnowledgeEntity) Key() string {
	return e.Kind + ":" + e.Name
}

func entityKey(kind, name string) string {
	return kind + ":" + name
}

func extractEntities(text string) map[string]int {
	out := make(map[string]int)
	add := func(kind, name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		out[entityKey(kind, name)]++
	}
	for _, match := range fileRefPattern.FindAllString(text, -1) {
		add(KnowledgeKindFile, fileRefName(match))
	}
	for _, match := range tickPattern.FindAllStringSubmatch(text, -1) {
		token := strings.TrimSpace(match[1])
		if token == "" || strings.ContainsAny(token, " \t") {
			continue
		}
		if fileRefPattern.MatchString(token) {
			add(KnowledgeKindFile, fileRefName(token))
			continue
		}
		if identifier(token) {
			add(KnowledgeKindSym, token)
		}
	}
	for _, match := range symPattern.FindAllString(text, -1) {
		add(KnowledgeKindSym, match)
	}
	return out
}

func fileRefName(match string) string {
	name := match
	if before, _, ok := strings.Cut(match, ":"); ok {
		name = before
	}
	name = strings.TrimPrefix(name, "./")
	return strings.TrimSpace(name)
}

func identifier(token string) bool {
	for _, r := range token {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '_', r == '.', r == '/', r == '#', r == '-':
		default:
			return false
		}
	}
	return token != ""
}
