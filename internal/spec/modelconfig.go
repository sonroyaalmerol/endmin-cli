package spec

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

const (
	ModelConfigFileName = "workflow-models.json"
	overrideKey         = "models"
	parseSubject        = "settings"

	DriverProvider = "antigravity"

	SkillsAuto    = "auto"
	SkillsLexical = "lexical"
	SkillsOff     = "off"

	defaultSkillsMax = 5
	minSkillsMax     = 1
	maxSkillsMax     = 10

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
	Skills           *SkillsConfig       `json:"skills,omitempty"`
	Evidence         *EvidenceConfig     `json:"evidence,omitempty"`
	ShellGuard       *ShellGuard         `json:"shellGuard,omitempty"`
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
	Skills           *SkillsConfig        `json:"skills"`
	// Driver is the deprecated way to pick a transport. Models now name their
	// provider directly, so the key stays decodable and is ignored.
	Driver *string `json:"driver"`
	// Stages is the deprecated per-stage model pool. Scoped role pools
	// replaced it, so the key stays decodable and is ignored.
	Stages      map[string][]string `json:"stages"`
	Evidence    *EvidenceConfig     `json:"evidence"`
	ShellGuard  *ShellGuard         `json:"shellGuard"`
	FastBreaker *FastBreaker        `json:"fastBreaker"`
}

type SkillsConfig struct {
	Mode string `json:"mode,omitempty"`
	Max  int    `json:"max,omitempty"`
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

func (c ModelConfig) SkillsConfig() SkillsConfig {
	out := SkillsConfig{Mode: SkillsAuto, Max: defaultSkillsMax}
	if c.Skills != nil {
		if c.Skills.Mode != "" {
			out.Mode = c.Skills.Mode
		}
		if c.Skills.Max != 0 {
			out.Max = c.Skills.Max
		}
	}
	out.Max = min(max(out.Max, minSkillsMax), maxSkillsMax)
	return out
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
	if l.Preferences != nil && len(*l.Preferences) > 0 && len(c.Chain(Primary)) == 0 {
		if _, ok := l.Roles[Primary.String()]; !ok {
			c.setChain(Primary, *l.Preferences)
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
	if l.Skills != nil {
		c.Skills = l.Skills
	}
	if l.Evidence != nil {
		c.Evidence = l.Evidence
	}
	if l.ShellGuard != nil {
		c.ShellGuard = l.ShellGuard
	}
	if l.FastBreaker != nil {
		c.FastBreaker = l.FastBreaker
	}
	return nil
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

func (c ModelConfig) ScopeList() []string {
	if list := c.Chain(Classifier); len(list) > 0 {
		return list
	}
	if list := c.Chain(Reviewer); len(list) > 0 {
		return list
	}
	return c.Chain(Primary)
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
		if !ok || r.String() != strings.TrimSpace(name) {
			return fmt.Errorf("%s: roles: %q: unknown role", subject, name)
		}
		c.setChain(r, l.Roles[name])
	}
	return nil
}

// MaxTokensFor reports the completion limit configured for a model, resolving
// the key the same way a configured map key is normalized.
func (c ModelConfig) MaxTokensFor(model string) int {
	return c.MaxTokens[NormalizeModelKey(model)]
}

// ContextWindowFor reports the context window configured for a model, resolving
// the key the same way a configured map key is normalized.
func (c ModelConfig) ContextWindowFor(model string) int {
	return c.ContextWindows[NormalizeModelKey(model)]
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
	if c.Skills != nil {
		switch c.Skills.Mode {
		case "", SkillsAuto, SkillsLexical, SkillsOff:
		default:
			return fmt.Errorf("skills: %q is not %q, %q or %q", c.Skills.Mode, SkillsAuto, SkillsLexical, SkillsOff)
		}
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
