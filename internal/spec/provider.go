package spec

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// ProviderAntigravity is the provider name every Antigravity model is
	// addressed under, so antigravity models look like every other model:
	// "antigravity/<id>".
	ProviderAntigravity = "antigravity"

	// ProviderKind* are the transport kinds a provider can declare. A provider
	// is a model source first and a transport second, so every kind answers the
	// same questions: which models does it list, can they run, how do we start a
	// runtime for them and how do we run a worker on one.
	ProviderKindAPI         = "api"
	ProviderKindAntigravity = "antigravity"
	ProviderKindACP         = "acp"

	// DialectOpenAICompletions and DialectAnthropicMessages are the wire
	// dialects an API provider can speak. An empty dialect means the resolver
	// picks one from the provider name and base URL.
	DialectOpenAICompletions = "openai-completions"
	DialectAnthropicMessages = "anthropic-messages"

	// CacheRetention* are the prompt-cache lifetimes a provider can be asked
	// for. An empty retention means CacheRetentionShort.
	CacheRetentionShort = "short"
	CacheRetentionLong  = "long"
	CacheRetentionNone  = "none"

	ProviderZAI         = "zai"
	ProviderOllamaCloud = "ollama-cloud"
	ProviderOpenCodeGo  = "opencode-go"
	ProviderOpenAI      = "openai"
	ProviderDeepSeek    = "deepseek"
	ProviderOpenRouter  = "openrouter"
	ProviderMoonshot    = "moonshot"
	ProviderCloudflare  = "cloudflare"
	ProviderAnthropic   = "anthropic"
	ProviderClaudeOAuth = "claude-oauth"
	ProviderGemini      = "gemini"
	ProviderXAI         = "xai"
	ProviderMistral     = "mistral"
	ProviderGroq        = "groq"
	ProviderCommandCode = "commandcode"

	apiKeySuffix = "_API_KEY"

	antigravityCommand = "agy"
)

var (
	envNameRE        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	providerNameRE   = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
	builtinProviders struct {
		once   sync.Once
		byName map[string]Provider
	}
)

// Provider describes one source of models. Kind selects the transport; empty
// Kind means ProviderKindAPI so that every provider written before kinds
// existed keeps working.
type Provider struct {
	Kind      string          `json:"kind,omitempty"`
	BaseURL   string          `json:"baseURL,omitempty"`
	APIKeyEnv string          `json:"apiKeyEnv,omitempty"`
	API       string          `json:"api,omitempty"`
	Compat    *ProviderCompat `json:"compat,omitempty"`
	// CacheRetention is the prompt-cache lifetime an API session asks this
	// provider for: "short" (the default, a 5-minute entry), "long" (a 1-hour
	// entry, or 24 hours where the provider offers it, at a higher write price)
	// or "none" to send no cache hints.
	CacheRetention string `json:"cacheRetention,omitempty"`
	// CacheTTL is how long the provider keeps an idle prompt cache, as a Go
	// duration such as "30m", when it outlives what the retention implies.
	// Sessions treat the cache as warm for at least this long and learn longer
	// lifetimes from use. Empty means the retention decides.
	CacheTTL string `json:"cacheTTL,omitempty"`
	// PromptCache says the provider reuses cached prompt prefixes even though
	// its usage reports no cached tokens, so a session treats its cache as
	// live from the first request. Nil inherits the builtin default.
	PromptCache *bool `json:"promptCache,omitempty"`
	// JSONSchema and Tools are tri-state so a configured provider can switch a
	// builtin capability off: nil inherits the builtin default, a non-nil value
	// wins.
	JSONSchema *bool    `json:"jsonSchema,omitempty"`
	Tools      *bool    `json:"tools,omitempty"`
	Command    string   `json:"command,omitempty"`
	Args       []string `json:"args,omitempty"`
	Env        []string `json:"env,omitempty"`
	Models     []string `json:"models,omitempty"`
}

// ProviderCompat overrides the per-provider compatibility defaults the LLM
// client resolves from the provider name, base URL and dialect. A nil field
// keeps the resolved default.
type ProviderCompat struct {
	SupportsUsageInStreaming     *bool `json:"supportsUsageInStreaming,omitempty"`
	SupportsCacheControl         *bool `json:"supportsCacheControl,omitempty"`
	SupportsPromptCacheKey       *bool `json:"supportsPromptCacheKey,omitempty"`
	SupportsPromptCacheRetention *bool `json:"supportsPromptCacheRetention,omitempty"`
	SupportsReasoningEffort      *bool `json:"supportsReasoningEffort,omitempty"`
	UseMaxCompletionTokens       *bool `json:"useMaxCompletionTokens,omitempty"`
}

// BoolPtr returns a pointer to value so a caller can express an explicit
// false in a tri-state provider field.
func BoolPtr(value bool) *bool {
	return &value
}

// SupportsJSONSchema reports whether the provider honours a JSON-schema
// response format.
func (p Provider) SupportsJSONSchema() bool {
	return p.JSONSchema != nil && *p.JSONSchema
}

// SupportsTools reports whether the provider accepts a tool list.
func (p Provider) SupportsTools() bool {
	return p.Tools != nil && *p.Tools
}

// TransportKind returns the provider kind, defaulting an unset kind to "api".
func (p Provider) TransportKind() string {
	if p.Kind == "" {
		return ProviderKindAPI
	}
	return p.Kind
}

// BuiltinProviders declares the dialect of every built-in API provider so the
// request builder never has to infer a wire format from the provider name or
// the base URL host. Anthropic's native /messages dialect is not a builtin: it
// is declared by the provider entry that points at api.anthropic.com.
//
// The table is built once and cloned on every call so a caller cannot mutate
// the shared defaults.
func BuiltinProviders() map[string]Provider {
	builtinProviders.once.Do(func() {
		builtinProviders.byName = map[string]Provider{
			ProviderAntigravity:     {Kind: ProviderKindAntigravity, Command: antigravityCommand},
			ProviderZAI:             {BaseURL: "https://api.z.ai/api/paas/v4", APIKeyEnv: "ZAI_API_KEY", API: DialectOpenAICompletions, Tools: BoolPtr(true)},
			ProviderOllamaCloud:     {BaseURL: "https://ollama.com/v1", APIKeyEnv: "OLLAMA_CLOUD_API_KEY", API: DialectOpenAICompletions, Tools: BoolPtr(true), CacheTTL: "30m"},
			ProviderOpenCodeGo:      {BaseURL: "https://opencode.ai/inference/go/v1", APIKeyEnv: "OPENCODE_GO_API_KEY", API: DialectOpenAICompletions, Tools: BoolPtr(true)},
			ProviderOpenAI:          {BaseURL: "https://api.openai.com/v1", APIKeyEnv: "OPENAI_API_KEY", API: DialectOpenAICompletions, Tools: BoolPtr(true), JSONSchema: BoolPtr(true)},
			ProviderDeepSeek:        {BaseURL: "https://api.deepseek.com/v1", APIKeyEnv: "DEEPSEEK_API_KEY", API: DialectOpenAICompletions, Tools: BoolPtr(true)},
			ProviderOpenRouter:      {BaseURL: "https://openrouter.ai/api/v1", APIKeyEnv: "OPENROUTER_API_KEY", API: DialectOpenAICompletions, Tools: BoolPtr(true)},
			ProviderMoonshot:        openAICompatible("https://api.moonshot.ai/v1", "MOONSHOT_API_KEY"),
			"moonshot-cn":           openAICompatible("https://api.moonshot.cn/v1", "MOONSHOT_API_KEY"),
			ProviderAnthropic:       {BaseURL: "https://api.anthropic.com/v1", APIKeyEnv: "ANTHROPIC_API_KEY", API: DialectAnthropicMessages, Tools: BoolPtr(true)},
			ProviderClaudeOAuth:     {BaseURL: "https://api.anthropic.com/v1", APIKeyEnv: "CLAUDE_CODE_OAUTH_TOKEN", API: DialectAnthropicMessages, Tools: BoolPtr(true)},
			ProviderGemini:          openAICompatible("https://generativelanguage.googleapis.com/v1beta/openai", "GEMINI_API_KEY"),
			ProviderXAI:             openAICompatible("https://api.x.ai/v1", "XAI_API_KEY"),
			ProviderMistral:         openAICompatible("https://api.mistral.ai/v1", "MISTRAL_API_KEY"),
			ProviderGroq:            openAICompatible("https://api.groq.com/openai/v1", "GROQ_API_KEY"),
			ProviderCommandCode:     openAICompatible("https://api.commandcode.ai/provider/v1", "COMMANDCODE_API_KEY"),
			"cerebras":              openAICompatible("https://api.cerebras.ai/v1", "CEREBRAS_API_KEY"),
			"together":              openAICompatible("https://api.together.ai/v1", "TOGETHER_API_KEY"),
			"fireworks":             openAICompatible("https://api.fireworks.ai/inference/v1", "FIREWORKS_API_KEY"),
			"huggingface":           openAICompatible("https://router.huggingface.co/v1", "HF_TOKEN"),
			"nvidia":                openAICompatible("https://integrate.api.nvidia.com/v1", "NVIDIA_API_KEY"),
			"baseten":               openAICompatible("https://inference.baseten.co/v1", "BASETEN_API_KEY"),
			"vercel-ai-gateway":     openAICompatible("https://ai-gateway.vercel.sh/v1", "AI_GATEWAY_API_KEY"),
			"opencode":              openAICompatible("https://opencode.ai/inference/openai/v1", "OPENCODE_API_KEY"),
			"zai-coding":            openAICompatible("https://api.z.ai/api/coding/paas/v4", "ZAI_API_KEY"),
			"zai-coding-cn":         openAICompatible("https://open.bigmodel.cn/api/coding/paas/v4", "ZAI_CODING_CN_API_KEY"),
			"kimi-coding":           openAICompatible("https://api.kimi.ai/coding/v1", "KIMI_API_KEY"),
			"kimi-coding-cn":        openAICompatible("https://api.kimi.com/coding/v1", "KIMI_API_KEY"),
			"minimax":               {BaseURL: "https://api.minimax.io/anthropic/v1", APIKeyEnv: "MINIMAX_API_KEY", API: DialectAnthropicMessages, Tools: BoolPtr(true)},
			"minimax-cn":            {BaseURL: "https://api.minimaxi.com/anthropic/v1", APIKeyEnv: "MINIMAX_CN_API_KEY", API: DialectAnthropicMessages, Tools: BoolPtr(true)},
			"xiaomi":                openAICompatible("https://api.xiaomimimo.com/v1", "XIAOMI_API_KEY"),
			"xiaomi-token-plan-cn":  openAICompatible("https://token-plan-cn.xiaomimimo.com/v1", "XIAOMI_TOKEN_PLAN_CN_API_KEY"),
			"xiaomi-token-plan-ams": openAICompatible("https://token-plan-ams.xiaomimimo.com/v1", "XIAOMI_TOKEN_PLAN_AMS_API_KEY"),
			"xiaomi-token-plan-sgp": openAICompatible("https://token-plan-sgp.xiaomimimo.com/v1", "XIAOMI_TOKEN_PLAN_SGP_API_KEY"),
			"qwen-token-plan":       openAICompatible("https://token-plan.maas.qwencloudapi.com/compatible-mode/v1", "QWEN_TOKEN_PLAN_API_KEY"),
			"qwen-token-plan-cn":    openAICompatible("https://token-plan.maas.qianwenaiapi.com/compatible-mode/v1", "QWEN_TOKEN_PLAN_CN_API_KEY"),
			"ant-ling":              openAICompatible("https://api.ant-ling.com/v1", "ANT_LING_API_KEY"),
			// Its address has the account in it, which signing in finds out.
			ProviderCloudflare: {APIKeyEnv: "CLOUDFLARE_API_TOKEN", API: DialectOpenAICompletions, Tools: BoolPtr(true)},
		}
	})
	return maps.Clone(builtinProviders.byName)
}

func openAICompatible(baseURL, keyEnv string) Provider {
	return Provider{BaseURL: baseURL, APIKeyEnv: keyEnv, API: DialectOpenAICompletions, Tools: BoolPtr(true)}
}

// builtinProvider reads the shared table without cloning it. Callers must not
// mutate the returned value's slices, which LookupProvider honours: it only
// ever copies fields onto it.
func builtinProvider(name string) (Provider, bool) {
	BuiltinProviders()
	provider, ok := builtinProviders.byName[name]
	return provider, ok
}

// LookupProvider resolves a provider name against the configured providers and
// the builtins. Names resolve case-insensitively, and a configured entry layers
// only the fields it sets over the builtin it overrides.
func LookupProvider(providers map[string]Provider, name string) (Provider, bool) {
	key := strings.ToLower(strings.TrimSpace(name))
	builtin, hasBuiltin := builtinProvider(key)
	configured, hasConfigured := configuredProvider(providers, key)
	switch {
	case !hasBuiltin && !hasConfigured:
		return Provider{}, false
	case !hasConfigured:
		return builtin, true
	case !hasBuiltin:
		return configured, true
	}
	merged := builtin
	if configured.BaseURL != "" {
		merged.BaseURL = configured.BaseURL
	}
	if configured.APIKeyEnv != "" {
		merged.APIKeyEnv = configured.APIKeyEnv
	}
	if configured.Kind != "" {
		merged.Kind = configured.Kind
	}
	if configured.API != "" {
		merged.API = configured.API
	}
	if configured.Compat != nil {
		merged.Compat = mergeCompat(merged.Compat, configured.Compat)
	}
	if configured.CacheRetention != "" {
		merged.CacheRetention = configured.CacheRetention
	}
	if configured.CacheTTL != "" {
		merged.CacheTTL = configured.CacheTTL
	}
	if configured.PromptCache != nil {
		merged.PromptCache = configured.PromptCache
	}
	if configured.Command != "" {
		merged.Command = configured.Command
	}
	if len(configured.Args) > 0 {
		merged.Args = configured.Args
	}
	if len(configured.Env) > 0 {
		merged.Env = configured.Env
	}
	if len(configured.Models) > 0 {
		merged.Models = configured.Models
	}
	// An explicit false has to win over a builtin true, so only a non-nil
	// override replaces the inherited value.
	if configured.JSONSchema != nil {
		merged.JSONSchema = configured.JSONSchema
	}
	if configured.Tools != nil {
		merged.Tools = configured.Tools
	}
	return merged, true
}

// configuredProvider finds a configured provider by its lower-case name.
func configuredProvider(providers map[string]Provider, key string) (Provider, bool) {
	if provider, ok := providers[key]; ok {
		return provider, true
	}
	for name, provider := range providers {
		if strings.ToLower(strings.TrimSpace(name)) == key {
			return provider, true
		}
	}
	return Provider{}, false
}

func (c ModelConfig) Provider(name string) (Provider, bool) {
	return LookupProvider(c.Providers, name)
}

// mergeCompat layers the non-nil override fields over the base compat so a
// configured provider can tweak one knob and inherit the rest.
func mergeCompat(base, override *ProviderCompat) *ProviderCompat {
	merged := ProviderCompat{}
	if base != nil {
		merged = *base
	}
	if override.SupportsUsageInStreaming != nil {
		merged.SupportsUsageInStreaming = override.SupportsUsageInStreaming
	}
	if override.SupportsCacheControl != nil {
		merged.SupportsCacheControl = override.SupportsCacheControl
	}
	if override.SupportsPromptCacheKey != nil {
		merged.SupportsPromptCacheKey = override.SupportsPromptCacheKey
	}
	if override.SupportsPromptCacheRetention != nil {
		merged.SupportsPromptCacheRetention = override.SupportsPromptCacheRetention
	}
	if override.SupportsReasoningEffort != nil {
		merged.SupportsReasoningEffort = override.SupportsReasoningEffort
	}
	if override.UseMaxCompletionTokens != nil {
		merged.UseMaxCompletionTokens = override.UseMaxCompletionTokens
	}
	return &merged
}

func APIKeyEnvName(provider string) string {
	upper := strings.ToUpper(provider)
	mapped := strings.Map(func(r rune) rune {
		switch {
		case r >= 'A' && r <= 'Z':
			return r
		case r >= '0' && r <= '9':
			return r
		default:
			return '_'
		}
	}, upper)
	return mapped + apiKeySuffix
}

func validateProviders(providers map[string]Provider) error {
	names := make([]string, 0, len(providers))
	for name := range providers {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if err := CheckProviderName(name); err != nil {
			return fmt.Errorf("providers: %q: %w", name, err)
		}
		if err := checkProvider(name, providers[name]); err != nil {
			return fmt.Errorf("providers: %q: %w", name, err)
		}
	}
	return nil
}

// CheckProviderName limits provider names to the lower-case identifier shape a
// model key can carry, so "provider/model" keys stay unambiguous.
func CheckProviderName(name string) error {
	switch {
	case name == "":
		return errors.New("must be non-empty")
	case strings.ContainsAny(name, `/\`):
		return errors.New("must not contain a path separator")
	case strings.IndexFunc(name, func(r rune) bool { return r <= ' ' || r == 0x7f }) >= 0:
		return errors.New("must not contain whitespace")
	case !providerNameRE.MatchString(name):
		return errors.New("must start with a lowercase letter and contain only lowercase letters, digits, '-' or '_'")
	}
	return nil
}

func checkProvider(name string, provider Provider) error {
	kind := provider.TransportKind()
	switch kind {
	case ProviderKindAPI, ProviderKindAntigravity, ProviderKindACP:
	default:
		return fmt.Errorf("kind: %q is not %q, %q or %q", provider.Kind, ProviderKindAPI, ProviderKindAntigravity, ProviderKindACP)
	}
	if provider.BaseURL != "" {
		parsed, err := url.Parse(provider.BaseURL)
		if err != nil {
			return fmt.Errorf("baseURL: %w", err)
		}
		if parsed.Scheme != "http" && parsed.Scheme != "https" {
			return fmt.Errorf("baseURL: scheme %q is not http or https", parsed.Scheme)
		}
		if parsed.Host == "" {
			return errors.New("baseURL: must name a host")
		}
		if parsed.User != nil {
			return errors.New("baseURL: must not carry user info")
		}
		if parsed.RawQuery != "" || parsed.Fragment != "" {
			return errors.New("baseURL: must not carry a query or fragment")
		}
	}
	if provider.APIKeyEnv != "" && !envNameRE.MatchString(provider.APIKeyEnv) {
		return fmt.Errorf("apiKeyEnv: %q is not an environment variable name", provider.APIKeyEnv)
	}
	switch provider.API {
	case "", DialectOpenAICompletions, DialectAnthropicMessages:
	default:
		return fmt.Errorf("api: %q is not %q or %q", provider.API, DialectOpenAICompletions, DialectAnthropicMessages)
	}
	switch provider.CacheRetention {
	case "", CacheRetentionShort, CacheRetentionLong, CacheRetentionNone:
	default:
		return fmt.Errorf("cacheRetention: %q is not %q, %q or %q", provider.CacheRetention, CacheRetentionShort, CacheRetentionLong, CacheRetentionNone)
	}
	if provider.CacheTTL != "" {
		if ttl, err := time.ParseDuration(provider.CacheTTL); err != nil || ttl <= 0 {
			return fmt.Errorf("cacheTTL: %q is not a positive duration such as 30m", provider.CacheTTL)
		}
	}
	// A provider declares one transport; fields that only make sense for
	// another transport are rejected so a typo cannot silently select it.
	switch kind {
	case ProviderKindACP:
		if strings.TrimSpace(provider.Command) == "" {
			return errors.New("command: acp providers need a command")
		}
		if provider.BaseURL != "" {
			return errors.New("baseURL: acp providers do not take a base URL")
		}
		if provider.APIKeyEnv != "" {
			return errors.New("apiKeyEnv: acp providers do not take an API key")
		}
		if provider.API != "" {
			return errors.New("api: acp providers do not take a wire dialect")
		}
		if provider.Compat != nil {
			return errors.New("compat: acp providers do not take compatibility overrides")
		}
	case ProviderKindAntigravity:
		if provider.BaseURL != "" {
			return errors.New("baseURL: antigravity providers do not take a base URL")
		}
		if provider.APIKeyEnv != "" {
			return errors.New("apiKeyEnv: antigravity providers do not take an API key")
		}
		if provider.API != "" {
			return errors.New("api: antigravity providers do not take a wire dialect")
		}
		if provider.Compat != nil {
			return errors.New("compat: antigravity providers do not take compatibility overrides")
		}
	case ProviderKindAPI:
		if provider.Command != "" {
			return errors.New("command: api providers do not take a command")
		}
		if len(provider.Args) > 0 {
			return errors.New("args: api providers do not take arguments")
		}
		if len(provider.Env) > 0 {
			return errors.New("env: api providers do not take environment variables")
		}
		// An API provider needs somewhere to send the request. A builtin
		// override may omit the URL because the builtin supplies it.
		if strings.TrimSpace(provider.BaseURL) == "" {
			if _, builtin := builtinProvider(strings.ToLower(strings.TrimSpace(name))); !builtin {
				return errors.New("baseURL: api providers need a base URL")
			}
		}
	}
	return nil
}

const (
	DefaultPreset      = "claude"
	maxPresetNudges    = 5
	presetLineBytes    = 1000
	presetKickoffBytes = 4096
	defaultNudgeFmt    = "The {stage} stage is not finished. Continue autonomously; do not wait for the operator. When done, call workflow_handoff with outcome advance, done, or blocked as the stage contract defines."
	strictNudge        = "The {stage} stage is not finished and no handoff was saved. Do not reply with text only: call the next tool now, and finish by calling workflow_handoff with outcome advance, done, or blocked."
)

type Preset struct {
	Name         string   `json:"name"`
	Match        []string `json:"match,omitempty"`
	KickoffExtra []string `json:"kickoffExtra,omitempty"`
	Nudge        string   `json:"nudge,omitempty"`
	MaxNudges    *int     `json:"maxNudges,omitempty"`
	LenientArgs  bool     `json:"lenientArgs,omitempty"`
	IntentVerbs  []string `json:"intentVerbs,omitempty"`
}

func BuiltinPresets() []Preset {
	family := func(name string, match []string, lines ...string) Preset {
		return Preset{Name: name, Match: match, KickoffExtra: lines, Nudge: strictNudge, LenientArgs: true}
	}
	return []Preset{
		{Name: DefaultPreset, Match: []string{"anthropic/*", "*claude*"}},
		family("deepseek", []string{"deepseek/*", "*deepseek*"},
			"Act only through real tool calls; never write a tool call as JSON or prose.",
			"Keep your reasoning out of the reply.",
			"This stage is unfinished until workflow_handoff succeeds.",
			"Never end a turn with only a plan; take the next action."),
		family("openweights", []string{"*qwen*", "*kimi*", "*moonshot*", "*glm*", "*zhipu*", "*gpt-oss*", "*minimax*", "*mimo*", "*llama*", "*mistral*"},
			"Emit tool calls only through the tool interface, with no prose around them.",
			"Use enum values exactly in lowercase: advance, fast, done, blocked, and stage names research, design, plan, execute.",
			"Finish by calling workflow_handoff."),
		family("openai", []string{"openai/*", "*/gpt-*", "*/o1*", "*/o3*", "*/o4*"},
			"Do not ask the operator for confirmation or permission.",
			"When unsure, take the safest option, record it in the handoff, and continue."),
		family("google", []string{"google/*", "*gemini*"},
			"A summary is not completion; always finish by calling workflow_handoff.",
			"The stage contract and its do-not rules override any generic planning or approval instructions; never wait for user approval."),
	}
}

func globMatch(pattern, s string) bool {
	expr := strings.ReplaceAll(regexp.QuoteMeta(strings.ToLower(pattern)), `\*`, `.*`)
	ok, err := regexp.MatchString("^"+expr+"$", strings.ToLower(s))
	if err != nil {
		return false
	}
	return ok
}

func (c ModelConfig) PresetFor(provider, id string) Preset {
	builtins := BuiltinPresets()
	fallback := builtins[0]
	shadowed := map[string]bool{}
	matches := func(p Preset) bool {
		if provider == "" && id == "" {
			return false
		}
		for _, pat := range p.Match {
			if globMatch(pat, provider+"/"+id) {
				return true
			}
		}
		return false
	}
	for _, p := range c.Presets {
		if len(p.Match) == 0 {
			for _, b := range builtins {
				if b.Name == p.Name {
					p.Match = b.Match
					break
				}
			}
		}
		if matches(p) {
			return p
		}
		shadowed[p.Name] = true
		if p.Name == DefaultPreset {
			fallback = p
		}
	}
	for _, p := range builtins {
		if !shadowed[p.Name] && matches(p) {
			return p
		}
	}
	return fallback
}

func (p Preset) Nudges() int {
	if p.MaxNudges != nil {
		return *p.MaxNudges
	}
	return 0
}
func (p Preset) NudgeText(stage string) string {
	return strings.ReplaceAll(cmp.Or(p.Nudge, defaultNudgeFmt), "{stage}", stage)
}

var intentVerbRE = regexp.MustCompile(`^[a-z][a-z-]{1,30}$`)

func validatePresets(ps []Preset) error {
	builtin := map[string]bool{}
	for _, p := range BuiltinPresets() {
		builtin[p.Name] = true
	}
	seen := map[string]bool{}
	for _, p := range ps {
		invalid := func(reason string) error { return fmt.Errorf("presets: %q: %s", p.Name, reason) }
		if strings.TrimSpace(p.Name) == "" || seen[p.Name] {
			return invalid("name must be non-empty and unique")
		}
		seen[p.Name] = true
		if !builtin[p.Name] && len(p.Match) == 0 {
			return invalid("match is required")
		}
		for _, pat := range p.Match {
			if strings.TrimSpace(pat) == "" {
				return invalid("empty match pattern")
			}
		}
		if p.Nudges() < 0 || p.Nudges() > maxPresetNudges {
			return invalid("maxNudges must be 0..5")
		}
		total := 0
		for _, line := range p.KickoffExtra {
			if strings.TrimSpace(line) == "" || len(line) > presetLineBytes {
				return invalid("invalid kickoffExtra line")
			}
			total += len(line)
		}
		if total > presetKickoffBytes {
			return invalid("kickoffExtra exceeds 4096 bytes")
		}
		if len(p.Nudge) > presetLineBytes {
			return invalid("nudge exceeds 1000 bytes")
		}
		for _, verb := range p.IntentVerbs {
			if !intentVerbRE.MatchString(verb) {
				return invalid("invalid intent verb: " + verb)
			}
		}
	}
	return nil
}
