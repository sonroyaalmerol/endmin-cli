package router

import (
	"crypto/sha256"
	"maps"
	"math"
	"slices"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
)

const (
	escalatorEntries = 256
	retryFloorCap    = 0.9
)

type Escalator struct {
	mu    sync.Mutex
	used  map[string][]string
	order []string
}

func NewEscalator() *Escalator {
	return &Escalator{used: map[string][]string{}}
}

func TaskKey(runID, stage, prompt string) string {
	sum := sha256.Sum256([]byte(runID + "\x00" + stage + "\x00" + normalizePrompt(prompt)))
	return string(sum[:])
}

func (e *Escalator) Prepare(cfg modelconfig.Router, key, stage string, keys []string) (modelconfig.Router, map[string]bool, int) {
	used := e.usedModels(key)
	if len(used) == 0 {
		return cfg, nil, 0
	}
	out := cfg
	out.Floor = maps.Clone(cfg.Floor)
	if out.Floor == nil {
		out.Floor = map[string]float64{}
	}
	out.Floor[stage] = math.Min(retryFloorCap, cfg.FloorFor(stage)+cfg.RetryStep()*float64(len(used)))
	out.MaxTier = maps.Clone(cfg.MaxTier)
	if out.MaxTier == nil {
		out.MaxTier = map[string]string{}
	}
	out.MaxTier[stage] = min(modelconfig.TierFrontier, cfg.MaxTierFor(stage)+modelconfig.Tier(len(used))).String()
	exclude := map[string]bool{}
	for _, model := range used {
		if slices.Contains(keys, model) {
			exclude[model] = true
		}
	}
	return out, exclude, len(used)
}

func (e *Escalator) Record(key, model string) {
	if e == nil || key == "" || model == "" {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.used == nil {
		e.used = map[string][]string{}
	}
	if _, exists := e.used[key]; !exists {
		e.order = append(e.order, key)
		if len(e.order) > escalatorEntries {
			delete(e.used, e.order[0])
			e.order = e.order[1:]
		}
	}
	if !slices.Contains(e.used[key], model) {
		e.used[key] = append(e.used[key], model)
	}
}

func (e *Escalator) usedModels(key string) []string {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.used[key])
}
