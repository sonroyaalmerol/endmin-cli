package modelconfig

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
)

const (
	UnscoredFallback          = "fallback"
	UnscoredDrop              = "drop"
	DefaultStage              = "default"
	priorTolerance            = 0.01
	DeciderModeComplete       = "complete"
	DeciderModeClassify       = "classify"
	thresholdFollowup         = 0.40
	thresholdFollowupClassify = 0.85
	thresholdStage            = 0.85
	thresholdStart            = 0.70
	thresholdVeto             = 0.80
	thresholdTimeoutMs        = 2500
	minTimeoutMs              = 200
	maxTimeoutMs              = 10000
	defaultRetryFloor         = 0.15
)

type Router struct {
	Unscored            string                        `json:"unscored,omitempty"`
	UnknownFamilies     map[string]string             `json:"unknownFamilies,omitempty"`
	Enabled             bool                          `json:"enabled"`
	Decider             string                        `json:"decider"`
	DeciderMode         string                        `json:"deciderMode,omitempty"`
	SkipThreshold       *float64                      `json:"skipThreshold"`
	ClassifierWeight    *float64                      `json:"classifierWeight"`
	QuotaShadowPrice    *float64                      `json:"quotaShadowPrice"`
	UnknownPenalty      *float64                      `json:"unknownPenalty"`
	MaxClassifyChars    int                           `json:"maxClassifyChars"`
	StaleDays           int                           `json:"staleDays"`
	DataPath            string                        `json:"dataPath"`
	OpenWeightProviders []string                      `json:"openWeightProviders"`
	ModelClasses        map[string]string             `json:"modelClasses"`
	Tiers               map[string]string             `json:"tiers"`
	MaxTier             map[string]string             `json:"maxTier"`
	QuotaProviders      []string                      `json:"quotaProviders"`
	Categories          map[string]map[string]float64 `json:"categories"`
	StagePriors         map[string]map[string]float64 `json:"stagePriors"`
	ScoreOverrides      map[string]map[string]float64 `json:"scoreOverrides"`
	Lambda              map[string]float64            `json:"lambda"`
	Floor               map[string]float64            `json:"floor"`
	OutTokens           map[string]int                `json:"outTokens"`
	Aliases             map[string]string             `json:"aliases"`
	Primary             *PrimaryRouter                `json:"primary,omitempty"`
	RetryFloorStep      *float64                      `json:"retryFloorStep"`
	WorkerCandidates    []string                      `json:"workerCandidates"`
}

type PrimaryRouter struct {
	Enabled     bool     `json:"enabled"`
	Followup    *float64 `json:"followup"`
	Stage       *float64 `json:"stage"`
	Start       *float64 `json:"start"`
	Veto        *float64 `json:"veto"`
	StageSwitch *bool    `json:"stageSwitch"`
	TimeoutMs   int      `json:"timeoutMs"`
}

type Thresholds struct {
	Followup    float64
	Stage       float64
	Start       float64
	Veto        float64
	StageSwitch bool
	TimeoutMs   int
}

func DefaultRouter() Router {
	return Router{
		SkipThreshold:       new(0.75),
		ClassifierWeight:    new(0.7),
		QuotaShadowPrice:    new(0.02),
		UnknownPenalty:      new(0.05),
		RetryFloorStep:      new(defaultRetryFloor),
		MaxClassifyChars:    2000,
		StaleDays:           45,
		OpenWeightProviders: []string{"opencode-go", "ollama-cloud"},
		MaxTier:             map[string]string{"execute": "standard", "discover": "standard"},
		QuotaProviders:      []string{"antigravity", "ollama-cloud", "opencode-go"},
		Categories: map[string]map[string]float64{
			"agentic":   {"long_agentic": 0.6, "coding": 0.2, "browser": 0.2},
			"coding":    {"coding": 0.8, "long_agentic": 0.2},
			"reasoning": {"reasoning": 0.6, "design": 0.25, "data_analysis": 0.15},
			"data":      {"data_analysis": 0.8, "reasoning": 0.2},
			"language":  {"research": 0.6, "design": 0.4},
		},
		StagePriors: map[string]map[string]float64{
			"execute":  {"agentic": 0.8, "coding": 0.2},
			"plan":     {"reasoning": 0.6, "language": 0.4},
			"design":   {"reasoning": 0.8, "language": 0.2},
			"research": {"reasoning": 0.6, "language": 0.4},
			"discover": {"reasoning": 0.6, "language": 0.4},
			"review":   {"coding": 0.6, "reasoning": 0.4},
		},
		Lambda: map[string]float64{
			DefaultStage: 0.15,
			"execute":    0.10,
			"review":     0.10,
			"design":     0.12,
			"plan":       0.15,
			"research":   0.20,
			"discover":   0.20,
		},
		Floor:     map[string]float64{DefaultStage: 0.35, "execute": 0.5},
		OutTokens: map[string]int{DefaultStage: 1500, "execute": 4000},
	}
}

func DefaultPrimaryRouter() PrimaryRouter {
	return PrimaryRouter{
		Followup:    new(thresholdFollowup),
		Stage:       new(thresholdStage),
		Start:       new(thresholdStart),
		Veto:        new(thresholdVeto),
		StageSwitch: new(true),
		TimeoutMs:   thresholdTimeoutMs,
	}
}

func (p PrimaryRouter) Thresholds() Thresholds {
	out := Thresholds{Followup: thresholdFollowup, Stage: thresholdStage, Start: thresholdStart, Veto: thresholdVeto, StageSwitch: true, TimeoutMs: thresholdTimeoutMs}
	if p.Followup != nil {
		out.Followup = *p.Followup
	}
	if p.Stage != nil {
		out.Stage = *p.Stage
	}
	if p.Start != nil {
		out.Start = *p.Start
	}
	if p.Veto != nil {
		out.Veto = *p.Veto
	}
	if p.StageSwitch != nil {
		out.StageSwitch = *p.StageSwitch
	}
	if p.TimeoutMs != 0 {
		out.TimeoutMs = p.TimeoutMs
	}
	return out
}

func (r Router) PrimaryEnabled() bool {
	return r.Enabled && r.Primary != nil && r.Primary.Enabled
}

func (r Router) DropUnscored() bool {
	return r.Unscored == UnscoredDrop
}

func (r Router) ClassifyMode() bool {
	return r.DeciderMode == DeciderModeClassify
}

func (r Router) Thresholds() Thresholds {
	var primary PrimaryRouter
	if r.Primary != nil {
		primary = *r.Primary
	}
	if primary.Followup == nil {
		primary.Followup = new(r.defaultFollowup())
	}
	return primary.Thresholds()
}

func (r Router) defaultFollowup() float64 {
	if r.ClassifyMode() {
		return thresholdFollowupClassify
	}
	return thresholdFollowup
}

func (r Router) RetryStep() float64 {
	if r.RetryFloorStep != nil {
		return *r.RetryFloorStep
	}
	return defaultRetryFloor
}

func (c Config) RouterConfig() Router {
	if c.Router == nil {
		return DefaultRouter()
	}
	return c.Router.Layered()
}

func (r Router) Layered() Router {
	out := DefaultRouter()
	out.Enabled = r.Enabled
	if r.Unscored != "" {
		out.Unscored = r.Unscored
	}
	out.UnknownFamilies = layeredValues(nil, r.UnknownFamilies)
	if r.Decider != "" {
		out.Decider = r.Decider
	}
	if r.DeciderMode != "" {
		out.DeciderMode = r.DeciderMode
	}
	if r.SkipThreshold != nil {
		out.SkipThreshold = r.SkipThreshold
	}
	if r.ClassifierWeight != nil {
		out.ClassifierWeight = r.ClassifierWeight
	}
	if r.QuotaShadowPrice != nil {
		out.QuotaShadowPrice = r.QuotaShadowPrice
	}
	if r.UnknownPenalty != nil {
		out.UnknownPenalty = r.UnknownPenalty
	}
	if r.MaxClassifyChars != 0 {
		out.MaxClassifyChars = r.MaxClassifyChars
	}
	if r.StaleDays != 0 {
		out.StaleDays = r.StaleDays
	}
	if r.DataPath != "" {
		out.DataPath = r.DataPath
	}
	if len(r.QuotaProviders) > 0 {
		out.QuotaProviders = slices.Clone(r.QuotaProviders)
	}
	if r.Primary != nil {
		merged := DefaultPrimaryRouter()
		merged.Enabled = r.Primary.Enabled
		merged.Followup = new(r.defaultFollowup())
		if r.Primary.Followup != nil {
			merged.Followup = r.Primary.Followup
		}
		if r.Primary.Stage != nil {
			merged.Stage = r.Primary.Stage
		}
		if r.Primary.Start != nil {
			merged.Start = r.Primary.Start
		}
		if r.Primary.Veto != nil {
			merged.Veto = r.Primary.Veto
		}
		if r.Primary.StageSwitch != nil {
			merged.StageSwitch = r.Primary.StageSwitch
		}
		if r.Primary.TimeoutMs != 0 {
			merged.TimeoutMs = r.Primary.TimeoutMs
		}
		out.Primary = &merged
	}
	if r.RetryFloorStep != nil {
		out.RetryFloorStep = r.RetryFloorStep
	}
	if len(r.WorkerCandidates) > 0 {
		out.WorkerCandidates = slices.Clone(r.WorkerCandidates)
	}
	out.Categories = layeredMaps(out.Categories, r.Categories)
	out.StagePriors = layeredMaps(out.StagePriors, r.StagePriors)
	out.ScoreOverrides = layeredMaps(nil, r.ScoreOverrides)
	out.Lambda = layeredValues(out.Lambda, r.Lambda)
	out.Floor = layeredValues(out.Floor, r.Floor)
	out.OutTokens = layeredValues(out.OutTokens, r.OutTokens)
	if r.OpenWeightProviders != nil {
		out.OpenWeightProviders = append([]string{}, r.OpenWeightProviders...)
	}
	out.ModelClasses = layeredValues(nil, r.ModelClasses)
	out.Tiers = layeredValues(nil, r.Tiers)
	out.MaxTier = layeredValues(out.MaxTier, r.MaxTier)
	out.Aliases = layeredValues(nil, r.Aliases)
	return out
}

func layeredMaps(base, over map[string]map[string]float64) map[string]map[string]float64 {
	if base == nil && over == nil {
		return nil
	}
	out := make(map[string]map[string]float64, len(base)+len(over))
	for key, value := range base {
		out[key] = maps.Clone(value)
	}
	for key, value := range over {
		out[key] = maps.Clone(value)
	}
	return out
}

func layeredValues[V any](base, over map[string]V) map[string]V {
	if base == nil && over == nil {
		return nil
	}
	out := make(map[string]V, len(base)+len(over))
	maps.Copy(out, base)
	maps.Copy(out, over)
	return out
}

func (r Router) Skip() float64 {
	if r.SkipThreshold != nil {
		return *r.SkipThreshold
	}
	return *DefaultRouter().SkipThreshold
}

func (r Router) Weight() float64 {
	if r.ClassifierWeight != nil {
		return *r.ClassifierWeight
	}
	return *DefaultRouter().ClassifierWeight
}

func (r Router) ShadowPrice() float64 {
	if r.QuotaShadowPrice != nil {
		return *r.QuotaShadowPrice
	}
	return *DefaultRouter().QuotaShadowPrice
}

func (r Router) Penalty() float64 {
	if r.UnknownPenalty != nil {
		return *r.UnknownPenalty
	}
	return *DefaultRouter().UnknownPenalty
}

func (r Router) LambdaFor(stage string) float64 {
	return stageValue(r.Lambda, stage, func() map[string]float64 { return DefaultRouter().Lambda })
}

func (r Router) FloorFor(stage string) float64 {
	return stageValue(r.Floor, stage, func() map[string]float64 { return DefaultRouter().Floor })
}

func (r Router) OutTokensFor(stage string) int {
	return stageValue(r.OutTokens, stage, func() map[string]int { return DefaultRouter().OutTokens })
}

func (r Router) OpenWeightOnly() []string {
	if r.OpenWeightProviders != nil {
		return r.OpenWeightProviders
	}
	return DefaultRouter().OpenWeightProviders
}

func (r Router) MaxTierFor(stage string) Tier {
	value := stageValue(r.MaxTier, stage, func() map[string]string { return DefaultRouter().MaxTier })
	if tier, ok := ParseTier(value); ok {
		return tier
	}
	return TierFrontier
}

func stageValue[V any](values map[string]V, stage string, defaults func() map[string]V) V {
	if values == nil {
		values = defaults()
	}
	if v, ok := values[stage]; ok {
		return v
	}
	if v, ok := values[DefaultStage]; ok {
		return v
	}
	var zero V
	return zero
}

func (r Router) Validate() error {
	if r.Decider == "" {
		if r.Enabled {
			return errors.New("decider: must name an available decision model as provider/id")
		}
	} else if err := checkKey(r.Decider); err != nil {
		return fmt.Errorf("decider: %w", err)
	}
	switch r.DeciderMode {
	case "", DeciderModeComplete, DeciderModeClassify:
	default:
		return fmt.Errorf("deciderMode: %q is not %q or %q", r.DeciderMode, DeciderModeComplete, DeciderModeClassify)
	}
	for _, item := range []struct {
		name  string
		value *float64
		unit  bool
	}{
		{"skipThreshold", r.SkipThreshold, true},
		{"classifierWeight", r.ClassifierWeight, true},
		{"quotaShadowPrice", r.QuotaShadowPrice, false},
		{"unknownPenalty", r.UnknownPenalty, false},
		{"retryFloorStep", r.RetryFloorStep, true},
	} {
		if item.value == nil {
			continue
		}
		if badNumber(*item.value, item.unit) {
			return fmt.Errorf("%s: %v is outside its range", item.name, *item.value)
		}
	}
	if r.Primary != nil {
		if err := r.Primary.Validate(); err != nil {
			return err
		}
	}
	for _, key := range r.WorkerCandidates {
		if err := checkKey(key); err != nil {
			return fmt.Errorf("workerCandidates: %w", err)
		}
	}
	for _, item := range []struct {
		name  string
		value int
	}{{"maxClassifyChars", r.MaxClassifyChars}, {"staleDays", r.StaleDays}} {
		if item.value < 0 {
			return fmt.Errorf("%s: %d is negative", item.name, item.value)
		}
	}
	if slices.Contains(r.QuotaProviders, "") {
		return errors.New("quotaProviders: entries must not be empty")
	}
	for _, provider := range r.OpenWeightProviders {
		if strings.TrimSpace(provider) == "" {
			return errors.New("openWeightProviders: entries must not be empty")
		}
	}
	switch r.Unscored {
	case "", UnscoredFallback, UnscoredDrop:
	default:
		return fmt.Errorf("unscored: %q is not fallback or drop", r.Unscored)
	}
	for _, p := range sortedKeys(r.UnknownFamilies) {
		if strings.TrimSpace(p) == "" {
			return errors.New("unknownFamilies: pattern must not be empty")
		}
		if v := r.UnknownFamilies[p]; v != "allow" && v != "deny" {
			return fmt.Errorf("unknownFamilies.%s: %q is not allow or deny", p, v)
		}
	}
	for _, p := range sortedKeys(r.ModelClasses) {
		if strings.TrimSpace(p) == "" {
			return errors.New("modelClasses: pattern must not be empty")
		}
		if v := r.ModelClasses[p]; v != "open" && v != "proprietary" {
			return fmt.Errorf("modelClasses.%s: %q is not open or proprietary", p, v)
		}
	}
	for _, p := range sortedKeys(r.Tiers) {
		if strings.TrimSpace(p) == "" {
			return errors.New("tiers: pattern must not be empty")
		}
		if _, ok := ParseTier(r.Tiers[p]); !ok {
			return fmt.Errorf("tiers.%s: unknown tier %q", p, r.Tiers[p])
		}
	}
	for _, stage := range sortedKeys(r.MaxTier) {
		if _, ok := ParseTier(r.MaxTier[stage]); !ok {
			return fmt.Errorf("maxTier.%s: unknown tier %q", stage, r.MaxTier[stage])
		}
	}
	labels := r.Layered().Categories
	for _, label := range sortedKeys(r.Categories) {
		if err := checkWeights("categories."+label, r.Categories[label]); err != nil {
			return err
		}
	}
	for _, stage := range sortedKeys(r.StagePriors) {
		weights := r.StagePriors[stage]
		prefix := "stagePriors." + stage
		if err := checkWeights(prefix, weights); err != nil {
			return err
		}
		sum := 0.0
		for _, weight := range weights {
			sum += weight
		}
		if math.Abs(sum-1) > priorTolerance {
			return fmt.Errorf("%s: weights sum to %.4g, want 1", prefix, sum)
		}
		for _, label := range sortedKeys(weights) {
			if _, ok := labels[label]; !ok {
				return fmt.Errorf("%s: unknown label %q", prefix, label)
			}
		}
	}
	for _, key := range sortedKeys(r.ScoreOverrides) {
		if err := checkKey(key); err != nil {
			return fmt.Errorf("scoreOverrides: %w", err)
		}
		for label, score := range r.ScoreOverrides[key] {
			if badNumber(score, false) {
				return fmt.Errorf("scoreOverrides.%s.%s: %v is negative or not finite", key, label, score)
			}
		}
	}
	for _, table := range []struct {
		name   string
		values map[string]float64
	}{{"lambda", r.Lambda}, {"floor", r.Floor}} {
		for _, stage := range sortedKeys(table.values) {
			if value := table.values[stage]; badNumber(value, false) {
				return fmt.Errorf("%s.%s: %v is negative or not finite", table.name, stage, value)
			}
		}
	}
	for _, stage := range sortedKeys(r.OutTokens) {
		if r.OutTokens[stage] < 0 {
			return fmt.Errorf("outTokens.%s: %d is negative", stage, r.OutTokens[stage])
		}
	}
	for _, key := range sortedKeys(r.Aliases) {
		if err := checkKey(key); err != nil {
			return fmt.Errorf("aliases: %w", err)
		}
		if r.Aliases[key] == "" {
			return fmt.Errorf("aliases.%s: must not be empty", key)
		}
	}
	return nil
}

func (p PrimaryRouter) Validate() error {
	for _, item := range []struct {
		name  string
		value *float64
	}{
		{"followup", p.Followup},
		{"stage", p.Stage},
		{"start", p.Start},
		{"veto", p.Veto},
	} {
		if item.value == nil {
			continue
		}
		if badNumber(*item.value, true) {
			return fmt.Errorf("primary.%s: %v is outside its range", item.name, *item.value)
		}
	}
	if p.TimeoutMs != 0 && (p.TimeoutMs < minTimeoutMs || p.TimeoutMs > maxTimeoutMs) {
		return fmt.Errorf("primary.timeoutMs: %d is outside its range", p.TimeoutMs)
	}
	return nil
}

func badNumber(v float64, unit bool) bool {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return true
	}
	return unit && v > 1
}

func checkWeights(prefix string, weights map[string]float64) error {
	for _, name := range sortedKeys(weights) {
		if value := weights[name]; badNumber(value, false) {
			return fmt.Errorf("%s.%s: %v is negative or not finite", prefix, name, value)
		}
	}
	return nil
}

func sortedKeys[V any](values map[string]V) []string {
	return slices.Sorted(maps.Keys(values))
}
