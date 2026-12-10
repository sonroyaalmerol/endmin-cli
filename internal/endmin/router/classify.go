package router

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
)

const (
	SourcePrior      = "prior"
	SourceCache      = "cache"
	SourceClassifier = "classifier"
	SourceFallback   = "fallback"
	SourceOff        = "off"

	deciderMaxTokens  = 40
	cacheEntries      = 512
	cacheKeyBytes     = 2048
	promptTailChars   = 300
	promptEllipsis    = "\n...\n"
	deciderRetention  = "short"
	unknownConfidence = 1.0
	categoryQuestion  = "category"
	questionChoice    = "choice"
	questionBool      = "bool"
)

const categoryInstructions = "Classify the task in `prompt` into exactly one label."

var labelLines = map[string]string{
	"agentic":   "multi-step tool use and repo edits",
	"coding":    "write or explain code in one shot",
	"reasoning": "design, research synthesis, math, logic",
	"data":      "tables, CSV/JSON, quantitative analysis",
	"language":  "summaries, prose, instruction following, handoffs",
}

func SystemPrompt(cfg modelconfig.Router) string {
	parts := []string{"Classify the task into exactly one label.\n"}
	for _, label := range sortedLabels(cfg.Categories) {
		line := labelLines[label]
		if line == "" {
			parts = append(parts, label+":\n")
			continue
		}
		parts = append(parts, label+": "+line+"\n")
	}
	parts = append(parts, `Reply JSON only: {"c":"<label>","p":<0.0-1.0>,"alt":"<label>"}`)
	return strings.Join(parts, "")
}

type Classifier struct {
	mu           sync.Mutex
	cache        map[string]map[string]float64
	order        []string
	verdicts     map[string]Verdict
	verdictOrder []string
}

func NewClassifier() *Classifier {
	return &Classifier{cache: map[string]map[string]float64{}}
}

var defaultClassifier = NewClassifier()

func DefaultClassifier() *Classifier {
	return defaultClassifier
}

func (c *Classifier) Reset() {
	c.mu.Lock()
	c.cache = map[string]map[string]float64{}
	c.order = nil
	c.verdicts = nil
	c.verdictOrder = nil
	c.mu.Unlock()
}

func Prior(cfg modelconfig.Router, stage string) map[string]float64 {
	if prior, ok := cfg.StagePriors[stage]; ok && len(prior) > 0 {
		if total := totalWeight(prior); total > 0 {
			out := make(map[string]float64, len(prior))
			for label, weight := range prior {
				if weight > 0 {
					out[label] = weight / total
				}
			}
			return out
		}
	}
	labels := sortedLabels(cfg.Categories)
	out := make(map[string]float64, len(labels))
	for _, label := range labels {
		out[label] = 1 / float64(len(labels))
	}
	return out
}

func (c *Classifier) Distribution(ctx context.Context, models ports.Models, cfg modelconfig.Router, stage, prompt string, deciderReady bool) (map[string]float64, string) {
	prior := Prior(cfg, stage)
	if maxWeight(prior) >= cfg.Skip() {
		return prior, SourcePrior
	}
	key := cacheKey(cfg, stage, prompt)
	if dist, ok := c.lookup(key); ok {
		return dist, SourceCache
	}
	provider, id, _ := strings.Cut(cfg.Decider, "/")
	if !deciderReady || models == nil {
		return prior, SourceFallback
	}
	if cfg.ClassifyMode() {
		return c.classifyDistribution(ctx, models, cfg, prior, key, provider, id, stage, prompt)
	}
	ref := ports.ModelRef{Provider: provider, ID: id}
	res, err := models.Complete(ctx, ports.CompleteRequest{
		Model:        ref,
		SystemPrompt: SystemPrompt(cfg),
		Messages: []ports.Message{{
			Role:      "user",
			Content:   "stage: " + stage + "\n\n" + TruncatePrompt(prompt, cfg.MaxClassifyChars),
			Timestamp: time.Now().UnixMilli(),
		}},
		MaxTokens:      ports.CapMaxTokens(models, ref, deciderMaxTokens),
		CacheRetention: deciderRetention,
	})
	if err != nil {
		return prior, SourceFallback
	}
	dist, ok := parseClassification(cfg, prior, res)
	if !ok {
		return prior, SourceFallback
	}
	dist = blend(cfg.Weight(), dist, prior)
	c.store(key, dist)
	return dist, SourceClassifier
}

func (c *Classifier) classifyDistribution(ctx context.Context, models ports.Models, cfg modelconfig.Router, prior map[string]float64, key, provider, id, stage, prompt string) (map[string]float64, string) {
	classifier, ok := models.(ports.ModelClassifier)
	if !ok {
		return prior, SourceFallback
	}
	res, err := classifier.Classify(ctx, ports.ClassifyRequest{
		Model: ports.ModelRef{Provider: provider, ID: id},
		State: map[string]any{"stage": stage, "prompt": TruncatePrompt(prompt, cfg.MaxClassifyChars)},
		Questions: map[string]ports.ClassifierQuestion{
			categoryQuestion: {Type: questionChoice, Instructions: categoryInstructions, Criteria: categoryCriteria(cfg)},
		},
	})
	if err != nil {
		return prior, SourceFallback
	}
	dist, ok := parseClassified(cfg, res)
	if !ok {
		return prior, SourceFallback
	}
	dist = blend(cfg.Weight(), dist, prior)
	c.store(key, dist)
	return dist, SourceClassifier
}

func categoryCriteria(cfg modelconfig.Router) map[string]string {
	labels := sortedLabels(cfg.Categories)
	out := make(map[string]string, len(labels))
	for _, label := range labels {
		line := labelLines[label]
		if line == "" {
			line = label
		}
		out[label] = line
	}
	return out
}

func parseClassified(cfg modelconfig.Router, res ports.ClassifyResult) (map[string]float64, bool) {
	if res.StopReason != "stop" {
		return nil, false
	}
	answer, ok := res.Answers[categoryQuestion]
	if !ok || answer.Type != questionChoice {
		return nil, false
	}
	dist := make(map[string]float64, len(answer.Probabilities))
	for label, probability := range answer.Probabilities {
		if _, known := cfg.Categories[label]; !known || probability <= 0 || math.IsNaN(probability) {
			continue
		}
		dist[label] = clamp01(probability)
	}
	total := totalWeight(dist)
	if total <= 0 {
		return nil, false
	}
	for label := range dist {
		dist[label] /= total
	}
	return dist, true
}

func TruncatePrompt(prompt string, maxChars int) string {
	runes := []rune(prompt)
	if maxChars <= 0 || len(runes) <= maxChars {
		return prompt
	}
	ellipsis := []rune(promptEllipsis)
	if maxChars <= promptTailChars+len(ellipsis) {
		return string(runes[:maxChars])
	}
	head := maxChars - promptTailChars - len(ellipsis)
	return string(runes[:head]) + promptEllipsis + string(runes[len(runes)-promptTailChars:])
}

type classification struct {
	C   string   `json:"c"`
	P   *float64 `json:"p"`
	Alt string   `json:"alt"`
}

func parseClassification(cfg modelconfig.Router, prior map[string]float64, res ports.CompleteResponse) (map[string]float64, bool) {
	if res.StopReason == "error" {
		return nil, false
	}
	body, ok := responseJSON(res)
	if !ok {
		return nil, false
	}
	var parsed classification
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		return nil, false
	}
	if _, known := cfg.Categories[parsed.C]; !known {
		return nil, false
	}
	confidence := unknownConfidence
	if parsed.P != nil && !math.IsNaN(*parsed.P) {
		confidence = clamp01(*parsed.P)
	}
	dist := map[string]float64{parsed.C: confidence}
	rest := 1 - confidence
	if rest <= 0 {
		return dist, true
	}
	if _, known := cfg.Categories[parsed.Alt]; known && parsed.Alt != parsed.C {
		dist[parsed.Alt] = dist[parsed.Alt] + rest
		return dist, true
	}
	spread(dist, prior, rest)
	return dist, true
}

func firstJSONobject(text string) (string, bool) {
	start := strings.IndexByte(text, '{')
	if start < 0 {
		return "", false
	}
	depth := 0
	for i := start; i < len(text); i++ {
		switch text[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return text[start : i+1], true
			}
		}
	}
	return "", false
}

func responseJSON(res ports.CompleteResponse) (string, bool) {
	var blocks []string
	for _, block := range res.Content {
		if block.Type == "text" {
			blocks = append(blocks, block.Text)
		}
	}
	return firstJSONobject(strings.Join(blocks, ""))
}

func blend(beta float64, cls, prior map[string]float64) map[string]float64 {
	out := make(map[string]float64, len(prior)+len(cls))
	for label, weight := range prior {
		out[label] += (1 - beta) * weight
	}
	for label, weight := range cls {
		out[label] += beta * weight
	}
	for label, weight := range out {
		if weight <= 0 {
			delete(out, label)
		}
	}
	return out
}

func spread(dist, prior map[string]float64, mass float64) {
	total := totalWeight(prior)
	if total <= 0 {
		return
	}
	for label, weight := range prior {
		dist[label] += mass * weight / total
	}
}

func totalWeight(dist map[string]float64) float64 {
	total := 0.0
	for _, weight := range dist {
		if weight > 0 {
			total += weight
		}
	}
	return total
}

func maxWeight(dist map[string]float64) float64 {
	total := 0.0
	for _, weight := range dist {
		total = math.Max(total, weight)
	}
	return total
}

func deciderKey(cfg modelconfig.Router) string {
	mode := modelconfig.DeciderModeComplete
	if cfg.ClassifyMode() {
		mode = modelconfig.DeciderModeClassify
	}
	return cfg.Decider + "\x00" + mode + "\x00"
}

func cacheKey(cfg modelconfig.Router, stage, prompt string) string {
	sum := sha256.Sum256([]byte(deciderKey(cfg) + stage + "\x00" + normalizePrompt(prompt)))
	return string(sum[:])
}

func normalizePrompt(prompt string) string {
	normalized := strings.Join(strings.Fields(prompt), " ")
	cut := min(cacheKeyBytes, len(normalized))
	for cut > 0 && cut < len(normalized) && !utf8.RuneStart(normalized[cut]) {
		cut--
	}
	return normalized[:cut]
}

func (c *Classifier) lookup(key string) (map[string]float64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	dist, ok := c.cache[key]
	if !ok {
		return nil, false
	}
	c.touch(key)
	return maps.Clone(dist), true
}

func (c *Classifier) store(key string, dist map[string]float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cache == nil {
		c.cache = map[string]map[string]float64{}
	}
	if _, exists := c.cache[key]; !exists {
		c.order = append(c.order, key)
		if len(c.order) > cacheEntries {
			delete(c.cache, c.order[0])
			c.order = c.order[1:]
		}
	}
	c.cache[key] = maps.Clone(dist)
	c.touch(key)
}

func (c *Classifier) touch(key string) {
	c.order = moveToFront(c.order, key)
}

func moveToFront(order []string, key string) []string {
	if i := slices.Index(order, key); i >= 0 && i < len(order)-1 {
		order = append(order[:i], order[i+1:]...)
		order = append(order, key)
	}
	return order
}

func sortedLabels(categories map[string]map[string]float64) []string {
	return slices.Sorted(maps.Keys(categories))
}
