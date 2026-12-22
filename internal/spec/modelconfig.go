package spec

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	ModelConfigFileName = "workflow-models.json"
	overrideKey         = "models"
	parseSubject        = "settings"

	DriverProvider = "antigravity"

	GateStrict = "strict"
	GateWarn   = "warn"
	GateOff    = "off"

	FastEnforce = "enforce"

	FastStageDesign = "design"
	FastStagePlan   = "plan"

	ScopeOff     = "off"
	ScopeWarn    = "warn"
	ScopeEnforce = "enforce"

	defaultScopeEveryTurns = 3

	defaultFastYellowTokens = 32000
	defaultFastRedTokens    = 64000
	defaultFastYellowTurns  = 12
)

var (
	errEmptyJSON = errors.New("empty or incomplete JSON")
	errTrailing  = errors.New("unexpected data after the JSON object")
)

type ModelConfig struct {
	MaxTokens        map[string]int      `json:"maxTokens,omitempty"`
	ContextWindows   map[string]int      `json:"contextWindows,omitempty"`
	Presets          []Preset            `json:"presets,omitempty"`
	Roles            map[Role][]string   `json:"roles,omitempty"`
	ExcludeProviders []string            `json:"excludeProviders,omitempty"`
	Providers        map[string]Provider `json:"providers,omitempty"`
	Scope            *ScopeConfig        `json:"scope,omitempty"`
	Evidence         *EvidenceConfig     `json:"evidence,omitempty"`
	ShellGuard       *ShellGuard         `json:"shellGuard,omitempty"`
	Hindsight        *Hindsight          `json:"hindsight,omitempty"`
	FastBreaker      *FastBreaker        `json:"fastBreaker,omitempty"`
}

type ScopeConfig struct {
	Mode       string `json:"mode,omitempty"`
	EveryTurns int    `json:"everyTurns,omitempty"`
}

type EvidenceConfig struct {
	Enabled          *bool  `json:"enabled,omitempty"`
	Gate             string `json:"gate,omitempty"`
	Coverage         bool   `json:"coverage,omitempty"`
	Precise          bool   `json:"precise,omitempty"`
	MaxCheckMS       int    `json:"maxCheckMs,omitempty"`
	PreExecuteChecks *bool  `json:"preExecuteChecks,omitempty"`
}

type ShellGuard struct {
	Mode string `json:"mode,omitempty"`
}

// Hindsight controls the learned tool-call rules: "warn" (default) or "off".
type Hindsight struct {
	Mode string `json:"mode,omitempty"`
}

type FastBreaker struct {
	Mode         string `json:"mode,omitempty"`
	RedStage     string `json:"redStage,omitempty"`
	AutoTune     bool   `json:"autoTune,omitempty"`
	YellowTokens int    `json:"yellowTokens,omitempty"`
	RedTokens    int    `json:"redTokens,omitempty"`
	YellowTurns  int    `json:"yellowTurns,omitempty"`
	RedTurns     int    `json:"redTurns,omitempty"`
	SpendBudget  int64  `json:"spendBudget,omitempty"`
}

type layer struct {
	MaxTokens        *map[string]int      `json:"maxTokens"`
	ContextWindows   *map[string]int      `json:"contextWindows"`
	Presets          *json.RawMessage     `json:"presets"`
	Roles            map[string][]string  `json:"roles"`
	Preferences      *[]string            `json:"preferences"`
	ExcludeProviders *[]string            `json:"excludeProviders"`
	Providers        *map[string]Provider `json:"providers"`
	Router           json.RawMessage      `json:"router"`
	Decider          json.RawMessage      `json:"decider"`
	Scope            *ScopeConfig         `json:"scope"`
	Evidence         *EvidenceConfig      `json:"evidence"`
	ShellGuard       *ShellGuard          `json:"shellGuard"`
	Hindsight        *Hindsight           `json:"hindsight"`
	FastBreaker      *FastBreaker         `json:"fastBreaker"`
}

func (c ModelConfig) EvidenceConfig() EvidenceConfig {
	out := EvidenceConfig{Enabled: new(true), Gate: GateWarn, PreExecuteChecks: new(true)}
	if c.Evidence == nil {
		return out
	}
	if c.Evidence.Enabled != nil {
		out.Enabled = c.Evidence.Enabled
	}
	if c.Evidence.Gate != "" {
		out.Gate = c.Evidence.Gate
	}
	out.Coverage = c.Evidence.Coverage
	out.Precise = c.Evidence.Precise
	out.MaxCheckMS = c.Evidence.MaxCheckMS
	if c.Evidence.PreExecuteChecks != nil {
		out.PreExecuteChecks = c.Evidence.PreExecuteChecks
	}
	return out
}

func (c ModelConfig) ShellGuardConfig() ShellGuard {
	out := ShellGuard{Mode: GateWarn}
	if c.ShellGuard == nil {
		return out
	}
	if c.ShellGuard.Mode != "" {
		out.Mode = c.ShellGuard.Mode
	}
	return out
}

func (c ModelConfig) HindsightConfig() Hindsight {
	out := Hindsight{Mode: GateWarn}
	if c.Hindsight == nil {
		return out
	}
	if c.Hindsight.Mode != "" {
		out.Mode = c.Hindsight.Mode
	}
	return out
}

func (c ModelConfig) FastBreakerConfig() FastBreaker {
	out := FastBreaker{
		Mode:         FastEnforce,
		RedStage:     FastStageDesign,
		YellowTokens: defaultFastYellowTokens,
		RedTokens:    defaultFastRedTokens,
		YellowTurns:  defaultFastYellowTurns,
	}
	if c.FastBreaker != nil {
		if c.FastBreaker.Mode != "" {
			out.Mode = c.FastBreaker.Mode
		}
		if c.FastBreaker.RedStage != "" {
			out.RedStage = c.FastBreaker.RedStage
		}
		out.AutoTune = c.FastBreaker.AutoTune
		if c.FastBreaker.YellowTokens > 0 {
			out.YellowTokens = c.FastBreaker.YellowTokens
		}
		if c.FastBreaker.RedTokens > 0 {
			out.RedTokens = c.FastBreaker.RedTokens
		}
		if c.FastBreaker.YellowTurns > 0 {
			out.YellowTurns = c.FastBreaker.YellowTurns
		}
		if c.FastBreaker.RedTurns > 0 {
			out.RedTurns = c.FastBreaker.RedTurns
		}
		if c.FastBreaker.SpendBudget > 0 {
			out.SpendBudget = c.FastBreaker.SpendBudget
		}
	}
	if out.RedTurns == 0 {
		out.RedTurns = 2 * out.YellowTurns
	}
	if out.RedTurns < out.YellowTurns {
		out.RedTurns = out.YellowTurns
	}
	if out.RedTokens < out.YellowTokens {
		out.RedTokens = out.YellowTokens
	}
	if out.SpendBudget == 0 {
		out.SpendBudget = int64(out.YellowTokens) * int64(out.RedTurns)
	}
	return out
}

func (c ModelConfig) FastBreakerOverrides() FastBreaker {
	if c.FastBreaker == nil {
		return FastBreaker{}
	}
	return *c.FastBreaker
}

func ModelConfigPath(agentDir string) string {
	return filepath.Join(agentDir, ModelConfigFileName)
}

func LoadModelConfig(agentDir string, override json.RawMessage) (ModelConfig, error) {
	var doc []byte
	if agentDir != "" {
		data, err := os.ReadFile(ModelConfigPath(agentDir))
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			return ModelConfig{}, fmt.Errorf("%s: %w", ModelConfigFileName, err)
		default:
			doc = data
		}
	}
	return parse(doc, ModelConfigFileName, override)
}

func ParseModelConfig(doc []byte, override json.RawMessage) (ModelConfig, error) {
	if blank(doc) {
		doc = nil
	}
	return parse(doc, parseSubject, override)
}

func parse(doc []byte, subject string, override json.RawMessage) (ModelConfig, error) {
	cfg := ModelConfig{}
	if doc != nil {
		if err := cfg.apply(doc, subject); err != nil {
			return ModelConfig{}, err
		}
	}
	if !blank(override) {
		subject = overrideKey
		if err := cfg.apply(override, subject); err != nil {
			return ModelConfig{}, err
		}
	}
	if err := cfg.Validate(); err != nil {
		return ModelConfig{}, fmt.Errorf("%s: %w", subject, err)
	}
	return cfg, nil
}

func blank(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed == "" || trimmed == "null"
}

func (c *ModelConfig) apply(raw []byte, subject string) error {
	var l layer
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&l); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			err = errEmptyJSON
		}
		return fmt.Errorf("%s: %w", subject, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errTrailing
		}
		return fmt.Errorf("%s: %w", subject, err)
	}
	if l.MaxTokens != nil {
		c.MaxTokens = mergeKeyMap(c.MaxTokens, normalizeKeyMap(*l.MaxTokens))
	}
	if l.ContextWindows != nil {
		c.ContextWindows = mergeKeyMap(c.ContextWindows, normalizeKeyMap(*l.ContextWindows))
	}
	if err := c.applyRoles(l, subject); err != nil {
		return err
	}
	if l.Preferences != nil && len(*l.Preferences) > 0 && len(c.Chain(Home)) == 0 {
		if _, ok := l.Roles[Home.String()]; !ok {
			c.setChain(Home, *l.Preferences)
		}
	}
	if l.ExcludeProviders != nil {
		c.ExcludeProviders = unionProviders(c.ExcludeProviders, *l.ExcludeProviders)
	}
	if l.Providers != nil {
		c.Providers = mergeProviders(c.Providers, *l.Providers)
	}
	if l.Presets != nil {
		var presets []Preset
		dec := json.NewDecoder(bytes.NewReader(*l.Presets))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&presets); err != nil {
			return fmt.Errorf("%s: presets: %w", subject, err)
		}
		c.Presets = presets
	}
	if l.Scope != nil {
		c.Scope = l.Scope
	}
	if l.Evidence != nil {
		c.Evidence = l.Evidence
	}
	if l.ShellGuard != nil {
		c.ShellGuard = l.ShellGuard
	}
	if l.Hindsight != nil {
		c.Hindsight = l.Hindsight
	}
	if l.FastBreaker != nil {
		c.FastBreaker = l.FastBreaker
	}
	return nil
}

// Now returns c. As a method value, cfg.Now is an accessor that always
// gives this config, for code that reads the live config through a function.
func (c ModelConfig) Now() ModelConfig {
	return c
}

func (c *ModelConfig) setChain(r Role, chain []string) {
	if c.Roles == nil {
		c.Roles = make(map[Role][]string)
	}
	c.Roles[r] = NormalizeModelKeys(chain)
}

// NormalizeModelKey addresses a bare model id the way a user means it: as an
// Antigravity model. A key that already names a provider keeps its provider
// and any nested id path.
func NormalizeModelKey(key string) string {
	trimmed := strings.TrimSpace(key)
	if trimmed == "" || strings.Contains(trimmed, "/") {
		return trimmed
	}
	return ProviderAntigravity + "/" + trimmed
}

// NormalizeModelKeys normalizes every key in a model list, preserving order
// and dropping blanks.
func NormalizeModelKeys(keys []string) []string {
	if len(keys) == 0 {
		return keys
	}
	out := make([]string, len(keys))
	for i, key := range keys {
		out[i] = NormalizeModelKey(key)
	}
	return out
}

// normalizeKeyMap rewrites a per-model map so its keys are canonical too; an
// entry written as a bare id addresses the Antigravity model of that name.
// Keys are visited in sorted order so two raw keys that normalize to the same
// canonical key always resolve the same way.
func normalizeKeyMap(values map[string]int) map[string]int {
	if len(values) == 0 {
		return values
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	out := make(map[string]int, len(values))
	for _, key := range keys {
		out[NormalizeModelKey(key)] = values[key]
	}
	return out
}

// mergeKeyMap layers overrides over base per key: a key the override sets wins,
// every other key keeps its earlier value.
func mergeKeyMap(base, override map[string]int) map[string]int {
	if len(override) == 0 {
		return base
	}
	out := make(map[string]int, len(base)+len(override))
	maps.Copy(out, base)
	maps.Copy(out, override)
	return out
}

// mergeProviders layers configured providers per name so a later layer only
// replaces the providers it names.
func mergeProviders(base, override map[string]Provider) map[string]Provider {
	if len(override) == 0 {
		return base
	}
	out := make(map[string]Provider, len(base)+len(override))
	maps.Copy(out, base)
	maps.Copy(out, override)
	return out
}

// unionProviders appends the new exclusions after the existing ones, dropping
// duplicates so an excluded provider is named once.
func unionProviders(base, extra []string) []string {
	if len(extra) == 0 {
		return base
	}
	out := make([]string, 0, len(base)+len(extra))
	seen := make(map[string]bool, len(base)+len(extra))
	for _, list := range [][]string{base, extra} {
		for _, provider := range list {
			if seen[provider] {
				continue
			}
			seen[provider] = true
			out = append(out, provider)
		}
	}
	return out
}

func (c ModelConfig) Chain(r Role) []string {
	return c.Roles[r]
}

// ChainFor is the pool of a role, or of the nearest role it inherits from that
// has one. When none has, it is the model the session runs on, which is the
// one model sure to work.
func (c ModelConfig) ChainFor(r Role, current *Current) []string {
	for ; r != ""; r = r.Spec().Inherits {
		if list := c.Chain(r); len(list) > 0 {
			return list
		}
	}
	if key := current.ModelKey(); key != "" {
		return []string{key}
	}
	return nil
}

// ScopeList are the models that may classify, the ones meant for it first:
// when none of those can, the reviewers do, and then home's models.
func (c ModelConfig) ScopeList() []string {
	return slices.Concat(c.Chain(Classifier), c.Chain(Reviewer), c.Chain(Home))
}

// Pool is the pool of a role, or of the nearest role it inherits from that
// has one; empty when none has.
func (c ModelConfig) Pool(r Role) []string {
	for ; r != ""; r = r.Spec().Inherits {
		if list := c.Chain(r); len(list) > 0 {
			return list
		}
	}
	return nil
}

// PoolOf is the role whose pool r uses: r, or the nearest role it inherits
// from that has one; empty when none has.
func (c ModelConfig) PoolOf(r Role) Role {
	for ; r != ""; r = r.Spec().Inherits {
		if len(c.Chain(r)) > 0 {
			return r
		}
	}
	return ""
}

func (c ModelConfig) ScopeConfig() ScopeConfig {
	out := ScopeConfig{Mode: ScopeWarn, EveryTurns: defaultScopeEveryTurns}
	if c.Scope == nil {
		return out
	}
	if c.Scope.Mode != "" {
		out.Mode = c.Scope.Mode
	}
	if c.Scope.EveryTurns > 0 {
		out.EveryTurns = c.Scope.EveryTurns
	}
	return out
}

func (c ModelConfig) AntigravityIDs(r Role) []string {
	var ids []string
	for _, key := range c.Chain(r) {
		if !IsAntigravity(key) {
			continue
		}
		id := AntigravityID(key)
		if strings.Contains(id, "*") {
			continue
		}
		ids = append(ids, id)
	}
	return ids
}

func (c *ModelConfig) applyRoles(l layer, subject string) error {
	names := make([]string, 0, len(l.Roles))
	for name := range l.Roles {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		r, ok := ParseRole(name)
		if retired, old := RetiredRole(name); old {
			if _, set := l.Roles[retired.String()]; set {
				continue
			}
			r, ok = retired, true
		} else if !ok || r.String() != strings.TrimSpace(name) {
			return fmt.Errorf("%s: roles: %q: unknown role", subject, name)
		}
		c.setChain(r, l.Roles[name])
	}
	return nil
}

// MaxTokensFor reports the completion limit configured for a model, resolving
// the key the same way a configured map key is normalized.
func (c ModelConfig) MaxTokensFor(model string) int {
	model, _ = SplitEffort(model)
	return c.MaxTokens[NormalizeModelKey(model)]
}

// ContextWindowFor reports the context window configured for a model, resolving
// the key the same way a configured map key is normalized.
func (c ModelConfig) ContextWindowFor(model string) int {
	model, _ = SplitEffort(model)
	return c.ContextWindows[NormalizeModelKey(model)]
}

func (c ModelConfig) ExplicitCacheRetentionFor(model string) string {
	name, _, ok := strings.Cut(NormalizeModelKey(model), "/")
	if !ok {
		return ""
	}
	provider, found := c.Provider(name)
	if !found {
		return ""
	}
	return provider.CacheRetention
}

// CacheRetentionFor reports the prompt-cache retention configured on a model's
// provider, defaulting to CacheRetentionShort.
func (c ModelConfig) CacheRetentionFor(model string) string {
	if retention := c.ExplicitCacheRetentionFor(model); retention != "" {
		return retention
	}
	return CacheRetentionShort
}

// CacheTTLFor reports the idle prompt-cache lifetime configured on a model's
// provider, or zero when none is, so the retention decides.
func (c ModelConfig) CacheTTLFor(model string) time.Duration {
	name, _, ok := strings.Cut(NormalizeModelKey(model), "/")
	if !ok {
		return 0
	}
	provider, found := c.Provider(name)
	if !found || provider.CacheTTL == "" {
		return 0
	}
	ttl, err := time.ParseDuration(provider.CacheTTL)
	if err != nil || ttl <= 0 {
		return 0
	}
	return ttl
}

// AssumesPromptCache reports whether a model's provider is declared to cache
// prompt prefixes without reporting cached tokens in its usage.
func (c ModelConfig) AssumesPromptCache(model string) bool {
	name, _, ok := strings.Cut(NormalizeModelKey(model), "/")
	if !ok {
		return false
	}
	provider, found := c.Provider(name)
	return found && provider.PromptCache != nil && *provider.PromptCache
}

func (c ModelConfig) Validate() error {
	for key, limit := range c.MaxTokens {
		if err := checkKey(key); err != nil {
			return fmt.Errorf("maxTokens: %q: %w", NormalizeModelKey(key), err)
		}
		if limit <= 0 {
			return fmt.Errorf("maxTokens: %q: must be positive", NormalizeModelKey(key))
		}
	}
	for key, window := range c.ContextWindows {
		if err := checkKey(key); err != nil {
			return fmt.Errorf("contextWindows: %q: %w", NormalizeModelKey(key), err)
		}
		if window <= 0 {
			return fmt.Errorf("contextWindows: %q: must be positive", NormalizeModelKey(key))
		}
	}
	seenProviders := make(map[string]bool, len(c.ExcludeProviders))
	for _, provider := range c.ExcludeProviders {
		var err error
		switch {
		case provider == "":
			err = errors.New("must be non-empty")
		case strings.Contains(provider, "/"):
			err = errors.New("must not contain /")
		case strings.IndexFunc(provider, unicode.IsSpace) >= 0:
			err = errors.New("must not contain whitespace")
		case seenProviders[provider]:
			err = errors.New("duplicate entry")
		}
		if err != nil {
			return fmt.Errorf("excludeProviders: %q: %w", provider, err)
		}
		seenProviders[provider] = true
	}
	for r := range c.Roles {
		if !r.Valid() {
			return fmt.Errorf("roles: %q: unknown role", r)
		}
	}
	for _, r := range AllRoles {
		seen := make(map[string]bool, len(c.Chain(r)))
		for _, raw := range c.Chain(r) {
			key := NormalizeModelKey(raw)
			err := checkKey(key)
			switch {
			case err != nil:
			case IsAntigravity(key) && !r.Spec().Antigravity:
				err = fmt.Errorf("antigravity models are not allowed for %s", r)
			case IsDecisionModel(key) && r != Classifier:
				err = fmt.Errorf("a decision model writes no text, so it can only be the classifier, not the %s", r)
			case seen[key]:
				err = errors.New("duplicate entry")
			}
			if err != nil {
				return fmt.Errorf("roles.%s: %q: %w", r, key, err)
			}
			seen[key] = true
		}
	}
	if c.Scope != nil {
		switch c.Scope.Mode {
		case "", ScopeOff, ScopeWarn, ScopeEnforce:
		default:
			return fmt.Errorf("scope: %q is not %q, %q or %q", c.Scope.Mode, ScopeOff, ScopeWarn, ScopeEnforce)
		}
		if c.Scope.EveryTurns < 0 {
			return fmt.Errorf("scope: everyTurns must not be negative")
		}
	}
	if err := validatePresets(c.Presets); err != nil {
		return err
	}
	if err := validateProviders(c.Providers); err != nil {
		return err
	}
	if c.Evidence != nil {
		switch c.Evidence.Gate {
		case "", GateStrict, GateWarn, GateOff:
		default:
			return fmt.Errorf("evidence: %q is not %q, %q or %q", c.Evidence.Gate, GateStrict, GateWarn, GateOff)
		}
		if c.Evidence.MaxCheckMS < 0 {
			return fmt.Errorf("evidence: maxCheckMs must not be negative")
		}
	}
	if c.ShellGuard != nil {
		switch c.ShellGuard.Mode {
		case "", GateStrict, GateWarn, GateOff:
		default:
			return fmt.Errorf("shellGuard: %q is not %q, %q or %q", c.ShellGuard.Mode, GateStrict, GateWarn, GateOff)
		}
	}
	if c.Hindsight != nil {
		switch c.Hindsight.Mode {
		case "", GateWarn, GateOff:
		default:
			return fmt.Errorf("hindsight: %q is not %q or %q", c.Hindsight.Mode, GateWarn, GateOff)
		}
	}
	if c.FastBreaker != nil {
		switch c.FastBreaker.Mode {
		case "", FastEnforce, GateWarn, GateOff:
		default:
			return fmt.Errorf("fastBreaker: %q is not %q, %q or %q", c.FastBreaker.Mode, FastEnforce, GateWarn, GateOff)
		}
		switch c.FastBreaker.RedStage {
		case "", FastStageDesign, FastStagePlan:
		default:
			return fmt.Errorf("fastBreaker: redStage %q is not %q or %q", c.FastBreaker.RedStage, FastStageDesign, FastStagePlan)
		}
	}
	return nil
}

func checkKey(key string) error {
	provider, id, ok := strings.Cut(NormalizeModelKey(key), "/")
	if !ok || provider == "" || id == "" {
		return errors.New("must be provider/id with both parts non-empty")
	}
	return nil
}

func (c ModelConfig) Excluded(provider string) bool {
	return slices.Contains(c.ExcludeProviders, provider)
}

func (c ModelConfig) ExcludedKey(key string) bool {
	provider, _, _ := strings.Cut(key, "/")
	if IsAntigravity(key) {
		provider = DriverProvider
	}
	return c.Excluded(provider)
}

func AntigravityKey(id string) string {
	return DriverProvider + "/" + id
}

func AntigravityID(key string) string {
	return strings.TrimPrefix(key, DriverProvider+"/")
}

func IsAntigravity(key string) bool {
	return strings.HasPrefix(key, DriverProvider+"/")
}

func IsPattern(key string) bool {
	return strings.Contains(key, "*")
}

func MatchKey(pattern, key string) bool {
	return pattern == key || IsPattern(pattern) && globMatch(pattern, key)
}

func ApplyModelPrefs(preferences, inventory []string) (keys, stale []string) {
	if len(preferences) == 0 {
		return slices.Clone(inventory), nil
	}
	seen := make(map[string]bool, len(inventory))
	for _, pattern := range preferences {
		matched := false
		for _, key := range inventory {
			if !MatchKey(pattern, key) {
				continue
			}
			matched = true
			if !seen[key] {
				keys = append(keys, key)
				seen[key] = true
			}
		}
		if !matched {
			stale = append(stale, pattern)
		}
	}
	return keys, stale
}

func JoinOr(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	case 2:
		return items[0] + " or " + items[1]
	}
	return strings.Join(items[:len(items)-1], ", ") + ", or " + items[len(items)-1]
}

// CapMaxTokens clamps a requested completion limit against the model's own
// output cap and its context window. Either bound may be missing (<= 0); the
// surviving bound still applies, so a model that only publishes a context
// window is not treated as unbounded.
func CapMaxTokens(models Models, ref ModelRef, limit int) int {
	if models == nil {
		return limit
	}
	informer, ok := models.(ModelInfoer)
	if !ok {
		return limit
	}
	id, _ := SplitEffort(ref.ID)
	info, ok := informer.Info(ref.Provider, id)
	if !ok {
		return limit
	}
	capped := limit
	if info.MaxTokens > 0 {
		capped = min(capped, info.MaxTokens)
	}
	if info.ContextWindow > 0 {
		capped = min(capped, info.ContextWindow)
	}
	return capped
}

type Role string

const (
	// Home holds the conversation: every message reaches it first.
	Home Role = "home"
	// Orchestrator leads every workflow's sessions; a workflow's own
	// orchestrator role falls back to it.
	Orchestrator       Role = "orchestrator"
	CodingOrchestrator Role = "orchestrator-coding"
	OpsOrchestrator    Role = "orchestrator-ops"
	Scout              Role = "scout"
	Reviewer           Role = "reviewer"
	Implementer        Role = "implementer"
	// Technician works on live systems; the others are the specialists for
	// one platform.
	Technician           Role = "technician"
	LinuxTechnician      Role = "technician-linux"
	WindowsTechnician    Role = "technician-windows"
	NetworkTechnician    Role = "technician-network"
	KubernetesTechnician Role = "technician-kubernetes"
	Compactor            Role = "compactor"
	// Vision describes images for the models that cannot see them.
	Vision     Role = "vision"
	Classifier Role = "classifier"
)

// Scope is where a role's models work, as the model settings group them.
type Scope string

const (
	ScopeConversation Scope = "Conversation"
	ScopeCoding       Scope = "Coding"
	ScopeOps          Scope = "Ops"
	ScopeShared       Scope = "Shared"
)

// Scopes are the scopes in the order the user sees them.
var Scopes = []Scope{ScopeConversation, ScopeCoding, ScopeOps, ScopeShared}

// RoleSpec is everything there is to know about a role. A new role is a new
// entry of roleSpecs; the settings and both UIs list what is there.
type RoleSpec struct {
	Role Role
	// Stage is the report a worker of this role hands in.
	Stage StageID
	// Antigravity says whether the role may use agy models.
	Antigravity bool
	Replaceable bool
	// Leads says the role's models hold a session the user talks to, home
	// or a workflow's, rather than doing a worker's task.
	Leads bool
	// Inherits is the role whose models stand in while this one has none;
	// empty for home, whose fallback is the model the session runs on.
	Inherits Role
	Scope    Scope
	Label    string
	// Hint says what the role does.
	Hint string
}

// roleSpecs are the roles in the order the user sees them.
var roleSpecs = []RoleSpec{
	{Role: Home, Antigravity: true, Replaceable: true, Leads: true, Scope: ScopeConversation, Label: "Home", Hint: "Holds the conversation: answers, makes small changes, and hands larger work to a workflow."},
	{Role: Orchestrator, Antigravity: true, Replaceable: true, Leads: true, Inherits: Home, Scope: ScopeShared, Label: "Workflow orchestrator", Hint: "Leads every workflow's sessions unless the workflow has its own."},
	{Role: CodingOrchestrator, Antigravity: true, Replaceable: true, Leads: true, Inherits: Orchestrator, Scope: ScopeCoding, Label: "Orchestrator", Hint: "Leads the coding workflow's stages: research, design, plan and execute."},
	{Role: Scout, Stage: StageDiscover, Replaceable: true, Inherits: CodingOrchestrator, Scope: ScopeCoding, Label: "Scout", Hint: "Researches the repo for a coding task."},
	{Role: Reviewer, Stage: StageReview, Antigravity: true, Replaceable: true, Inherits: CodingOrchestrator, Scope: ScopeCoding, Label: "Reviewer", Hint: "Reviews a code change before it lands."},
	{Role: Implementer, Stage: StageImplement, Antigravity: true, Inherits: CodingOrchestrator, Scope: ScopeCoding, Label: "Implementer", Hint: "Writes the code for a coding task."},
	{Role: OpsOrchestrator, Antigravity: true, Replaceable: true, Leads: true, Inherits: Orchestrator, Scope: ScopeOps, Label: "Orchestrator", Hint: "Leads the ops workflow: investigates, plans changes and hands work to technicians."},
	{Role: Technician, Stage: StageOperate, Antigravity: true, Inherits: OpsOrchestrator, Scope: ScopeOps, Label: "Technician", Hint: "Does ops work that spans platforms."},
	{Role: LinuxTechnician, Stage: StageOperate, Antigravity: true, Inherits: Technician, Scope: ScopeOps, Label: "Linux technician", Hint: "Does ops work on Linux and other Unix servers."},
	{Role: WindowsTechnician, Stage: StageOperate, Antigravity: true, Inherits: Technician, Scope: ScopeOps, Label: "Windows technician", Hint: "Does ops work on Windows hosts."},
	{Role: NetworkTechnician, Stage: StageOperate, Antigravity: true, Inherits: Technician, Scope: ScopeOps, Label: "Network technician", Hint: "Does ops work on firewalls and routers."},
	{Role: KubernetesTechnician, Stage: StageOperate, Antigravity: true, Inherits: Technician, Scope: ScopeOps, Label: "Kubernetes technician", Hint: "Does ops work on clusters, plain or run with Helm, Argo CD or Flux."},
	{Role: Compactor, Replaceable: true, Inherits: Home, Scope: ScopeShared, Label: "Compactor", Hint: "Summarizes long sessions when the context fills up."},
	{Role: Classifier, Replaceable: true, Inherits: Reviewer, Scope: ScopeShared, Label: "Classifier", Hint: "Checks that a turn stays in scope and screens strings that look like secrets. Decision models such as ollama-cloud/clef fit it best."},
	{Role: Vision, Replaceable: true, Scope: ScopeShared, Label: "Vision", Hint: "Describes images, with what the conversation needs from each, for models that cannot see them."},
}

// retiredRoles are role names older releases wrote, and the role each is
// now: one pool ran every session before home and the workflows had their
// own.
var retiredRoles = map[string]Role{"primary": Home}

// RetiredRole is the role a name older releases wrote is now.
func RetiredRole(name string) (Role, bool) {
	r, ok := retiredRoles[strings.TrimSpace(name)]
	return r, ok
}

// AllRoles are the roles of roleSpecs, in the same order.
var AllRoles = func() []Role {
	roles := make([]Role, len(roleSpecs))
	for i, s := range roleSpecs {
		roles[i] = s.Role
	}
	return roles
}()

// Spec describes r; an unknown role has only its name.
func (r Role) Spec() RoleSpec {
	for _, s := range roleSpecs {
		if s.Role == r {
			return s
		}
	}
	return RoleSpec{Role: r}
}

func (r Role) String() string {
	return string(r)
}

func (r Role) Valid() bool {
	return slices.Contains(AllRoles, r)
}

func ParseRole(s string) (Role, bool) {
	trimmed := strings.TrimSpace(s)
	for _, r := range AllRoles {
		if trimmed == r.String() {
			return r, true
		}
	}
	return "", false
}

const (
	AgyModelsTimeout = 20 * time.Second
	AgyCatalogTTL    = 10 * time.Minute
	AgyErrorTTL      = 30 * time.Second
	AgyProviderName  = "Antigravity"

	DetailAntigravityDisabled = "antigravity is disabled on this server"

	agyModelsArgs = "models"
	agyDiagnostic = 200
)

var (
	ErrNoAgyModels         = errors.New("agy lists no models")
	ErrAntigravityDisabled = errors.New("agycatalog: " + DetailAntigravityDisabled)
)

// LeastEffort asks for as little thinking as a model allows, none if it can.
const LeastEffort = "least"

// Efforts are the effort levels a model can be asked for, lowest first. A
// model without a level runs at the nearest one it has.
var Efforts = []string{"none", "low", "medium", "high", "xhigh", "max"}

// effortMark separates a model key from the effort its entry asks for, as in
// zai/glm-5.4:high.
const effortMark = ":"

// SplitEffort splits the effort an entry such as zai/glm-5.4:high asks for
// off its key. The suffix counts only when it is one of Efforts, so an id
// with a colon of its own, such as ollama/qwen3:32b, comes back whole.
func SplitEffort(key string) (base, effort string) {
	cut := strings.LastIndex(key, effortMark)
	if cut <= 0 || !slices.Contains(Efforts, key[cut+len(effortMark):]) {
		return key, ""
	}
	return key[:cut], key[cut+len(effortMark):]
}

// WithEffort is key asking for effort; an empty effort leaves key as it is.
func WithEffort(key, effort string) string {
	base, _ := SplitEffort(key)
	if effort == "" {
		return base
	}
	return base + effortMark + effort
}

// SplitAgyEffort splits a trailing effort level off an agy model id:
// gemini-4-neon-high is gemini-4-neon at high. An id without one comes back
// whole with no effort.
func SplitAgyEffort(id string) (base, effort string) {
	cut := strings.LastIndexByte(id, '-')
	if cut <= 0 || !slices.Contains(Efforts, id[cut+1:]) {
		return id, ""
	}
	return id[:cut], id[cut+1:]
}

// EffortFor picks the level among a model's efforts, lowest first, that comes
// closest to want without going over, or its lowest when every level does:
// agents refuse a level the model does not list. LeastEffort is the lowest.
func EffortFor(efforts []string, want string) string {
	if want == "" || len(efforts) == 0 {
		return ""
	}
	if want == LeastEffort {
		return efforts[0]
	}
	limit := slices.Index(Efforts, want)
	best := efforts[0]
	for _, effort := range efforts {
		if at := slices.Index(Efforts, effort); at >= 0 && at <= limit {
			best = effort
		}
	}
	return best
}

// ParseAgyModels reads `agy models`. agy lists each effort level of a model
// as its own id, "gemini-4-neon-high  Gemini 4 Neon (High)"; those collapse
// into one model carrying its efforts, since effort is a setting of its own.
// A suffix only counts when the display name names the same level, so a
// model whose id merely ends like an effort keeps its id.
func ParseAgyModels(stdout string) []Model {
	var out []Model
	index := map[string]int{}
	for line := range strings.SplitSeq(stdout, "\n") {
		id, name, ok := strings.Cut(strings.TrimRight(line, "\r"), "\t")
		id, name = strings.TrimSpace(id), strings.TrimSpace(name)
		if !ok || id == "" || strings.ContainsAny(id, " \t") {
			continue
		}
		base, effort := SplitAgyEffort(id)
		suffix := " (" + effort + ")"
		if effort != "" && len(name) > len(suffix) && strings.EqualFold(name[len(name)-len(suffix):], suffix) {
			name = name[:len(name)-len(suffix)]
		} else {
			base, effort = id, ""
		}
		at, seen := index[base]
		if !seen {
			at = len(out)
			index[base] = at
			out = append(out, Model{Provider: DriverProvider, ID: base, Name: name, ProviderName: AgyProviderName})
		}
		if effort != "" && !slices.Contains(out[at].Efforts, effort) {
			out[at].Efforts = append(out[at].Efforts, effort)
			slices.SortFunc(out[at].Efforts, func(a, b string) int {
				return slices.Index(Efforts, a) - slices.Index(Efforts, b)
			})
		}
	}
	return out
}

type CommandOutput struct {
	Stdout string
	Stderr string
	Code   int
}

type CommandRunner interface {
	RunCommand(ctx context.Context, name string, args []string) (CommandOutput, error)
}

type CommandFunc func(ctx context.Context, name string, args []string) (CommandOutput, error)

func (f CommandFunc) RunCommand(ctx context.Context, name string, args []string) (CommandOutput, error) {
	return f(ctx, name, args)
}

type AgyCatalog struct {
	runner CommandRunner
	now    func() time.Time

	mu       sync.Mutex
	models   []Model
	fetched  time.Time
	err      error
	loaded   bool
	inflight *agyFetch
	wg       sync.WaitGroup
}

type agyFetch struct {
	done   chan struct{}
	models []Model
	err    error
}

func NewAgyCatalog(runner CommandRunner) *AgyCatalog {
	return &AgyCatalog{runner: runner, now: time.Now}
}

func (c *AgyCatalog) SetNow(now func() time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now
}

func (c *AgyCatalog) Models(ctx context.Context) ([]Model, error) {
	if c == nil {
		return nil, errors.New("the Antigravity inventory is not available here")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.loaded && c.now().Sub(c.fetched) < c.ttl(c.err) {
		models, err := slices.Clone(c.models), c.err
		c.mu.Unlock()
		return models, err
	}
	fetch := c.inflight
	if fetch == nil {
		fetch = &agyFetch{done: make(chan struct{})}
		c.inflight = fetch
		c.wg.Go(func() { c.load(context.WithoutCancel(ctx), fetch) })
	}
	c.mu.Unlock()
	select {
	case <-fetch.done:
		return slices.Clone(fetch.models), fetch.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *AgyCatalog) load(ctx context.Context, fetch *agyFetch) {
	models, err := AgyModels(ctx, c.runner)
	fetch.models, fetch.err = models, err
	c.mu.Lock()
	if !errors.Is(err, context.Canceled) {
		c.models, c.err, c.fetched, c.loaded = models, err, c.now(), true
	}
	c.inflight = nil
	c.mu.Unlock()
	close(fetch.done)
}

func (c *AgyCatalog) ttl(err error) time.Duration {
	if err != nil {
		return AgyErrorTTL
	}
	return AgyCatalogTTL
}

// AgyArgs are the arguments of an agy command that answers and exits. Without
// the flag, agy leaves a log file behind for each.
func AgyArgs(args ...string) []string {
	return append([]string{"--log-file", os.DevNull}, args...)
}

func AgyModels(ctx context.Context, runner CommandRunner) ([]Model, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if runner == nil {
		return nil, errors.New("agy models: the agy CLI runner is not available here")
	}
	runCtx, cancel := context.WithTimeout(ctx, AgyModelsTimeout)
	defer cancel()
	out, err := runner.RunCommand(runCtx, "agy", AgyArgs(agyModelsArgs))
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("agy models: %w", err)
	}
	models := ParseAgyModels(out.Stdout)
	if out.Code != 0 && len(models) == 0 {
		return nil, fmt.Errorf("agy models: exited with code %d%s", out.Code, agyTail(out.Stderr))
	}
	if len(models) == 0 {
		return nil, ErrNoAgyModels
	}
	return models, nil
}

func agyTail(stderr string) string {
	last := ""
	for line := range strings.SplitSeq(stderr, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			last = trimmed
		}
	}
	if last == "" {
		return ""
	}
	runes := []rune(last)
	if len(runes) > agyDiagnostic {
		last = string(runes[:agyDiagnostic])
	}
	return ": " + last
}

// decisionModels answer questions with probabilities and write no text,
// such as Clef. A name may carry a tag, as clef:cloud.
var decisionModels = []string{"clef", "clef-2", "clef-flash", "nimble", "tev", "tev1"}

// IsDecisionModel says whether a model, named provider/id, only decides.
func IsDecisionModel(key string) bool {
	_, id, _ := strings.Cut(key, "/")
	name, _, _ := strings.Cut(id, ":")
	// Cloudflare's names have their author in them: @cf/cloudflare/clef.
	name = name[strings.LastIndexByte(name, '/')+1:]
	return slices.Contains(decisionModels, strings.ToLower(name))
}
