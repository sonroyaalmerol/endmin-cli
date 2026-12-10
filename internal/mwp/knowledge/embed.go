package knowledge

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"unicode"
)

const (
	embedDims  = 512
	embedderID = "hashed-tfidf-512:v1"
)

var (
	ErrCorruptVector = errors.New("knowledge: corrupt vector")
	ErrNoStore       = errors.New("knowledge: missing store")
)

type Embedder interface {
	ID() string
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

type corpus struct {
	Docs int   `json:"docs"`
	DF   []int `json:"df"`
}

type HashedTFIDF struct {
	Corpus corpus
}

func (h HashedTFIDF) ID() string {
	return embedderID
}

func (h HashedTFIDF) Embed(ctx context.Context, texts []string) ([][]float32, error) {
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

func (h HashedTFIDF) idf() []float64 {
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
	idx := bytes.IndexByte(value, 0)
	if idx < 0 {
		return "", nil, ErrCorruptVector
	}
	payload := value[idx+1:]
	if len(payload)%4 != 0 {
		return "", nil, ErrCorruptVector
	}
	vector := make([]float32, len(payload)/4)
	for i := range vector {
		vector[i] = math.Float32frombits(binary.LittleEndian.Uint32(payload[i*4:]))
	}
	return string(value[:idx]), vector, nil
}

func cosine(a, b []float32) float64 {
	limit := min(len(a), len(b))
	var sum float64
	for i := 0; i < limit; i++ {
		sum += float64(a[i]) * float64(b[i])
	}
	return sum
}
