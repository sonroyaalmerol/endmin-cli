package webui

import (
	"context"
	"encoding/json"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	specpkg "github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/ui"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	modelFormProviderPrefix  = "provider"
	modelFormMaxTokensPrefix = "maxTokens"
	modelFormContextPrefix   = "contextWindows"
	modelFormRolePrefix      = "role."
	modelFormExcludeName     = "exclude"
)

type modelFormError struct {
	field  string
	detail string
}

func (e modelFormError) Error() string {
	if e.field == "" {
		return e.detail
	}
	return e.field + ": " + e.detail
}

func newModelForm() views.ConfigModelForm {
	defaults := spec.ModelConfig{}.FastBreakerConfig()
	form := views.ConfigModelForm{
		ProviderTemplate: views.ConfigProviderRow{Token: views.ConfigModelRowPlaceholder},
		Builtins:         views.ConfigModelBuiltins(),
		FastDefaults: views.ConfigFastDefaults{
			YellowTokens: strconv.Itoa(defaults.YellowTokens),
			RedTokens:    strconv.Itoa(defaults.RedTokens),
			YellowTurns:  strconv.Itoa(defaults.YellowTurns),
			RedTurns:     strconv.Itoa(defaults.RedTurns),
			SpendBudget:  strconv.FormatInt(defaults.SpendBudget, 10),
		},
		Roles: make([]views.ConfigRoleChain, 0, len(spec.AllRoles)),
	}
	for _, r := range spec.AllRoles {
		form.Roles = append(form.Roles, views.ConfigRoleChain{Name: r.String()})
	}
	return form
}

func modelFormFromDoc(doc []byte) views.ConfigModelForm {
	form := newModelForm()
	form.RawDoc = prettyJSON(doc)
	cfg, err := spec.ParseModelConfig(doc, nil)
	if err != nil {
		form.RawMode = true
		form.Error = err.Error()
		return form
	}
	for i, r := range spec.AllRoles {
		form.Roles[i].Chain = slices.Clone(cfg.Chain(r))
	}
	providerNames := make([]string, 0, len(cfg.Providers)+len(cfg.ExcludeProviders))
	for name := range cfg.Providers {
		providerNames = append(providerNames, name)
	}
	providerNames = append(providerNames, cfg.ExcludeProviders...)
	providerNames = append(providerNames, builtinProviderNames()...)
	form.Exclude = providerToggles(providerNames, cfg.ExcludeProviders)
	form.Providers = providerRows(cfg.Providers)
	form.MaxTokens = limitRows(cfg.MaxTokens)
	form.ContextWindows = limitRows(cfg.ContextWindows)
	if cfg.Skills != nil {
		form.SkillsMode = cfg.Skills.Mode
		if cfg.Skills.Max != 0 {
			form.SkillsMax = strconv.Itoa(cfg.Skills.Max)
		}
	}
	if cfg.Evidence != nil {
		form.EvidenceEnabled = boolText(cfg.Evidence.Enabled)
		form.EvidenceGate = cfg.Evidence.Gate
		form.EvidenceCoverage = cfg.Evidence.Coverage
		form.EvidencePrecise = cfg.Evidence.Precise
		if cfg.Evidence.MaxCheckMS != 0 {
			form.EvidenceMaxCheck = strconv.Itoa(cfg.Evidence.MaxCheckMS)
		}
		form.EvidencePreExec = boolText(cfg.Evidence.PreExecuteChecks)
	}
	if cfg.ShellGuard != nil {
		form.ShellGuardMode = cfg.ShellGuard.Mode
	}
	if cfg.FastBreaker != nil {
		form.FastMode = cfg.FastBreaker.Mode
		form.FastRedStage = cfg.FastBreaker.RedStage
		form.FastAutoTune = cfg.FastBreaker.AutoTune
		form.FastYellowTokens = countText(cfg.FastBreaker.YellowTokens)
		form.FastRedTokens = countText(cfg.FastBreaker.RedTokens)
		form.FastYellowTurns = countText(cfg.FastBreaker.YellowTurns)
		form.FastRedTurns = countText(cfg.FastBreaker.RedTurns)
		if cfg.FastBreaker.SpendBudget != 0 {
			form.FastSpendBudget = strconv.FormatInt(cfg.FastBreaker.SpendBudget, 10)
		}
	}
	top := map[string]json.RawMessage{}
	if err := json.Unmarshal(doc, &top); err == nil {
		form.PresetsJSON = prettyRaw(top["presets"])
	}
	return form
}

func modelFormFromValues(form url.Values) views.ConfigModelForm {
	out := newModelForm()
	for i, r := range spec.AllRoles {
		out.Roles[i].Chain = formList(form, modelFormRolePrefix+r.String())
	}
	out.Providers = formProviderRows(form)
	excluded := formList(form, modelFormExcludeName)
	providerNames := slices.Clone(excluded)
	for _, row := range out.Providers {
		providerNames = append(providerNames, row.Name)
	}
	providerNames = append(providerNames, builtinProviderNames()...)
	out.Exclude = providerToggles(providerNames, excluded)
	out.MaxTokens = formLimitRows(form, modelFormMaxTokensPrefix)
	out.ContextWindows = formLimitRows(form, modelFormContextPrefix)
	out.SkillsMode = strings.TrimSpace(form.Get("skills.mode"))
	out.SkillsMax = strings.TrimSpace(form.Get("skills.max"))
	out.EvidenceEnabled = strings.TrimSpace(form.Get("evidence.enabled"))
	out.EvidenceGate = strings.TrimSpace(form.Get("evidence.gate"))
	out.EvidenceCoverage = form.Get("evidence.coverage") == "true"
	out.EvidencePrecise = form.Get("evidence.precise") == "true"
	out.EvidenceMaxCheck = strings.TrimSpace(form.Get("evidence.maxCheckMs"))
	out.EvidencePreExec = strings.TrimSpace(form.Get("evidence.preExecuteChecks"))
	out.ShellGuardMode = strings.TrimSpace(form.Get("shellGuard.mode"))
	out.FastMode = strings.TrimSpace(form.Get("fastBreaker.mode"))
	out.FastRedStage = strings.TrimSpace(form.Get("fastBreaker.redStage"))
	out.FastAutoTune = form.Get("fastBreaker.autoTune") == "true"
	out.FastYellowTokens = strings.TrimSpace(form.Get("fastBreaker.yellowTokens"))
	out.FastRedTokens = strings.TrimSpace(form.Get("fastBreaker.redTokens"))
	out.FastYellowTurns = strings.TrimSpace(form.Get("fastBreaker.yellowTurns"))
	out.FastRedTurns = strings.TrimSpace(form.Get("fastBreaker.redTurns"))
	out.FastSpendBudget = strings.TrimSpace(form.Get("fastBreaker.spendBudget"))
	out.PresetsJSON = strings.TrimSpace(form.Get("presets"))
	return out
}

func (s *Server) tenantModelDoc(ctx context.Context, doc []byte) ([]byte, error) {
	cfg, err := spec.ParseModelConfig(doc, nil)
	if err != nil {
		return nil, modelFormError{detail: err.Error()}
	}
	if err := s.tenantModelProviders(cfg.Providers); err != nil {
		return nil, err
	}
	if err := s.tenantProviderEgress(ctx, cfg.Providers); err != nil {
		return nil, err
	}
	if s.opts.Tenant.AntigravityOff {
		for _, r := range spec.AllRoles {
			for _, key := range cfg.Chain(r) {
				if spec.IsAntigravity(key) {
					return nil, modelFormError{field: "roles." + r.String(), detail: "antigravity models are not available on this server"}
				}
			}
		}
	}
	top := map[string]json.RawMessage{}
	if !blankModelDoc(doc) {
		if err := json.Unmarshal(doc, &top); err != nil {
			return nil, modelFormError{detail: "the model config is not a JSON object"}
		}
		if top == nil {
			top = map[string]json.RawMessage{}
		}
	}
	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return nil, modelFormError{detail: err.Error()}
	}
	return out, nil
}

// tenantModelProviders rejects providers a tenant account must never configure.
// ACP providers describe a local command to spawn, so they are only available
// to the operator running the server itself.
func (s *Server) tenantModelProviders(providers map[string]spec.Provider) error {
	if s.opts.Tenant == nil {
		return nil
	}
	names := make([]string, 0, len(providers))
	for name := range providers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if providers[name].TransportKind() == spec.ProviderKindACP {
			return modelFormError{field: "providers." + name, detail: "acp providers are disabled in multi-tenant mode"}
		}
	}
	return nil
}

func (s *Server) tenantProviderEgress(ctx context.Context, providers map[string]spec.Provider) error {
	if s.opts.Tenant == nil || s.opts.Tenant.Egress == nil {
		return nil
	}
	names := make([]string, 0, len(providers))
	for name := range providers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		baseURL := strings.TrimSpace(providers[name].BaseURL)
		if baseURL == "" {
			continue
		}
		if err := s.opts.Tenant.Egress.CheckURL(ctx, baseURL, nil); err != nil {
			return modelFormError{field: "providers." + name, detail: "the base URL points to a private or internal address; ask the operator to allow it"}
		}
	}
	return nil
}

func modelDocFromForm(base []byte, form url.Values) ([]byte, error) {
	doc, err := decodeModelDoc(base)
	if err != nil {
		return nil, err
	}
	if !blankModelDoc(base) {
		if _, err := spec.ParseModelConfig(base, nil); err != nil {
			return nil, modelFormError{detail: "the stored model config is invalid; repair it in the raw JSON editor first"}
		}
	}
	if err := applyModelForm(doc, modelFormFromValues(form)); err != nil {
		return nil, err
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, modelFormError{detail: err.Error()}
	}
	return out, nil
}

func decodeModelDoc(base []byte) (map[string]json.RawMessage, error) {
	doc := map[string]json.RawMessage{}
	if blankModelDoc(base) {
		return doc, nil
	}
	if err := json.Unmarshal(base, &doc); err != nil {
		return nil, modelFormError{detail: "the stored model config is not a JSON object"}
	}
	if doc == nil {
		doc = map[string]json.RawMessage{}
	}
	return doc, nil
}

func blankModelDoc(doc []byte) bool {
	trimmed := strings.TrimSpace(string(doc))
	return trimmed == "" || trimmed == "null"
}

func applyModelForm(doc map[string]json.RawMessage, form views.ConfigModelForm) error {
	roles := map[string][]string{}
	for _, chain := range form.Roles {
		if len(chain.Chain) == 0 {
			continue
		}
		roles[chain.Name] = chain.Chain
	}
	delete(doc, "preferences")
	if err := setModelValue(doc, "roles", roles); err != nil {
		return err
	}
	if err := setModelValue(doc, "excludeProviders", checkedProviders(form.Exclude)); err != nil {
		return err
	}
	providers := map[string]spec.Provider{}
	for _, row := range form.Providers {
		name := strings.TrimSpace(row.Name)
		if name == "" {
			if row.BaseURL != "" || row.APIKeyEnv != "" || row.JSONSchema || row.Tools {
				return modelFormError{field: "providers", detail: "a provider row is missing its name"}
			}
			continue
		}
		providers[name] = spec.Provider{
			BaseURL:    strings.TrimSpace(row.BaseURL),
			APIKeyEnv:  strings.TrimSpace(row.APIKeyEnv),
			JSONSchema: spec.BoolPtr(row.JSONSchema),
			Tools:      spec.BoolPtr(row.Tools),
		}
	}
	if err := setModelValue(doc, "providers", providers); err != nil {
		return err
	}
	maxTokens, err := modelLimitMap(form.MaxTokens, modelFormMaxTokensPrefix)
	if err != nil {
		return err
	}
	if err := setModelValue(doc, "maxTokens", maxTokens); err != nil {
		return err
	}
	contextWindows, err := modelLimitMap(form.ContextWindows, modelFormContextPrefix)
	if err != nil {
		return err
	}
	if err := setModelValue(doc, "contextWindows", contextWindows); err != nil {
		return err
	}
	if err := applyModelSkills(doc, form); err != nil {
		return err
	}
	if err := applyModelEvidence(doc, form); err != nil {
		return err
	}
	if err := setModelValue(doc, "shellGuard", spec.ShellGuard{Mode: strings.TrimSpace(form.ShellGuardMode)}); err != nil {
		return err
	}
	if err := applyModelFastBreaker(doc, form); err != nil {
		return err
	}
	// The model config no longer carries a driver: every model key names its
	// provider, so drop any legacy value instead of writing it back.
	delete(doc, "driver")
	return setModelJSONField(doc, "presets", form.PresetsJSON)
}

func applyModelSkills(doc map[string]json.RawMessage, form views.ConfigModelForm) error {
	skills := spec.SkillsConfig{Mode: strings.TrimSpace(form.SkillsMode)}
	if raw := strings.TrimSpace(form.SkillsMax); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil {
			return modelFormError{field: "skills.max", detail: "must be an integer"}
		}
		skills.Max = value
	}
	return setModelValue(doc, "skills", skills)
}

func applyModelEvidence(doc map[string]json.RawMessage, form views.ConfigModelForm) error {
	evidence := spec.EvidenceConfig{
		Gate:     strings.TrimSpace(form.EvidenceGate),
		Coverage: form.EvidenceCoverage,
		Precise:  form.EvidencePrecise,
	}
	enabled, ok, err := modelTriState(form.EvidenceEnabled, "evidence.enabled")
	if err != nil {
		return err
	}
	if ok {
		evidence.Enabled = enabled
	}
	if raw := strings.TrimSpace(form.EvidenceMaxCheck); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil {
			return modelFormError{field: "evidence.maxCheckMs", detail: "must be an integer"}
		}
		evidence.MaxCheckMS = value
	}
	preExecute, ok, err := modelTriState(form.EvidencePreExec, "evidence.preExecuteChecks")
	if err != nil {
		return err
	}
	if ok {
		evidence.PreExecuteChecks = preExecute
	}
	return setModelValue(doc, "evidence", evidence)
}

func applyModelFastBreaker(doc map[string]json.RawMessage, form views.ConfigModelForm) error {
	fast := spec.FastBreaker{
		Mode:     strings.TrimSpace(form.FastMode),
		RedStage: strings.TrimSpace(form.FastRedStage),
		AutoTune: form.FastAutoTune,
	}
	var err error
	if fast.YellowTokens, err = modelCount(form.FastYellowTokens, "fastBreaker.yellowTokens"); err != nil {
		return err
	}
	if fast.RedTokens, err = modelCount(form.FastRedTokens, "fastBreaker.redTokens"); err != nil {
		return err
	}
	if fast.YellowTurns, err = modelCount(form.FastYellowTurns, "fastBreaker.yellowTurns"); err != nil {
		return err
	}
	if fast.RedTurns, err = modelCount(form.FastRedTurns, "fastBreaker.redTurns"); err != nil {
		return err
	}
	if raw := strings.TrimSpace(form.FastSpendBudget); raw != "" {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return modelFormError{field: "fastBreaker.spendBudget", detail: "must be an integer"}
		}
		fast.SpendBudget = value
	}
	return setModelValue(doc, "fastBreaker", fast)
}

func setModelValue[T any](doc map[string]json.RawMessage, key string, value T) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return modelFormError{field: key, detail: err.Error()}
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "{}" || trimmed == "[]" || trimmed == "null" || trimmed == `""` {
		delete(doc, key)
		return nil
	}
	doc[key] = raw
	return nil
}

func setModelJSONField(doc map[string]json.RawMessage, key, text string) error {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		delete(doc, key)
		return nil
	}
	if !json.Valid([]byte(trimmed)) {
		return modelFormError{field: key, detail: "invalid JSON"}
	}
	doc[key] = json.RawMessage(trimmed)
	return nil
}

func modelTriState(raw, field string) (*bool, bool, error) {
	switch strings.TrimSpace(raw) {
	case "":
		return nil, false, nil
	case "true":
		return new(true), true, nil
	case "false":
		return new(false), true, nil
	default:
		return nil, false, modelFormError{field: field, detail: "must be true or false"}
	}
}

func modelCount(raw, field string) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0, modelFormError{field: field, detail: "must be an integer"}
	}
	return value, nil
}

func modelLimitMap(rows []views.ConfigLimitRow, field string) (map[string]int, error) {
	out := map[string]int{}
	for _, row := range rows {
		key := strings.TrimSpace(row.Key)
		if key == "" {
			continue
		}
		value := strings.TrimSpace(row.Value)
		if value == "" {
			return nil, modelFormError{field: field + "." + key, detail: "enter a positive integer"}
		}
		parsed, err := strconv.Atoi(value)
		if err != nil {
			return nil, modelFormError{field: field + "." + key, detail: "must be an integer"}
		}
		out[key] = parsed
	}
	return out, nil
}

func formList(form url.Values, name string) []string {
	values := form[name]
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		out = append(out, value)
	}
	return out
}

func formProviderRows(form url.Values) []views.ConfigProviderRow {
	tokens := form[modelFormProviderPrefix+".row"]
	out := make([]views.ConfigProviderRow, 0, len(tokens))
	for _, token := range tokens {
		token = strings.TrimSpace(token)
		if token == "" {
			continue
		}
		out = append(out, views.ConfigProviderRow{
			Token:      token,
			Name:       strings.TrimSpace(form.Get(modelFormProviderPrefix + "." + token + ".name")),
			BaseURL:    strings.TrimSpace(form.Get(modelFormProviderPrefix + "." + token + ".baseURL")),
			APIKeyEnv:  strings.TrimSpace(form.Get(modelFormProviderPrefix + "." + token + ".apiKeyEnv")),
			JSONSchema: form.Get(modelFormProviderPrefix+"."+token+".jsonSchema") == "true",
			Tools:      form.Get(modelFormProviderPrefix+"."+token+".tools") == "true",
		})
	}
	return out
}

func formLimitRows(form url.Values, prefix string) []views.ConfigLimitRow {
	tokens := form[prefix+".row"]
	out := make([]views.ConfigLimitRow, 0, len(tokens))
	for _, token := range tokens {
		token = strings.TrimSpace(token)
		if token == "" {
			continue
		}
		out = append(out, views.ConfigLimitRow{
			Token: token,
			Key:   strings.TrimSpace(form.Get(prefix + "." + token + ".key")),
			Value: strings.TrimSpace(form.Get(prefix + "." + token + ".value")),
		})
	}
	return out
}

func providerRows(providers map[string]spec.Provider) []views.ConfigProviderRow {
	names := make([]string, 0, len(providers))
	for name := range providers {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]views.ConfigProviderRow, 0, len(names))
	for i, name := range names {
		provider := providers[name]
		out = append(out, views.ConfigProviderRow{
			Token:      "p" + strconv.Itoa(i),
			Name:       name,
			BaseURL:    provider.BaseURL,
			APIKeyEnv:  provider.APIKeyEnv,
			JSONSchema: provider.SupportsJSONSchema(),
			Tools:      provider.SupportsTools(),
		})
	}
	return out
}

func limitRows(values map[string]int) []views.ConfigLimitRow {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]views.ConfigLimitRow, 0, len(keys))
	for i, key := range keys {
		out = append(out, views.ConfigLimitRow{Token: "l" + strconv.Itoa(i), Key: key, Value: strconv.Itoa(values[key])})
	}
	return out
}

func providerToggles(names, excluded []string) []views.ConfigProviderToggle {
	unique := make([]string, 0, len(names))
	seen := map[string]bool{}
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		unique = append(unique, name)
	}
	sort.Strings(unique)
	out := make([]views.ConfigProviderToggle, 0, len(unique))
	for _, name := range unique {
		out = append(out, views.ConfigProviderToggle{Name: name, Excluded: slices.Contains(excluded, name)})
	}
	return out
}

func checkedProviders(toggles []views.ConfigProviderToggle) []string {
	out := make([]string, 0, len(toggles))
	for _, toggle := range toggles {
		if toggle.Excluded {
			out = append(out, toggle.Name)
		}
	}
	return out
}

func builtinProviderNames() []string {
	builtins := views.ConfigModelBuiltins()
	names := make([]string, 0, len(builtins))
	for _, provider := range builtins {
		names = append(names, provider.Name)
	}
	return names
}

func boolText(value *bool) string {
	if value == nil {
		return ""
	}
	if *value {
		return "true"
	}
	return "false"
}

func countText(value int) string {
	if value == 0 {
		return ""
	}
	return strconv.Itoa(value)
}

func prettyRaw(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	return prettyJSON(raw)
}

const (
	assignmentSlotPrefix       = "slot."
	assignmentAddPrefix        = "add."
	assignmentAgyRuntimeReason = "checked by the agy CLI at run time"
	agyModelsTimeout           = 3 * time.Second
	assignmentOptionsPerGroup  = 50
	assignmentOptionsTotal     = 200
	assignmentCustomGroup      = "Custom"
)

type assignmentState struct {
	Error string
	Saved bool
	Dirty bool
}

type assignmentCatalog struct {
	entries  []views.AssignmentModel
	check    func(string, specpkg.Role) (bool, string)
	listings []llm.ProviderListing
}

func (c assignmentCatalog) runnable(key string, r specpkg.Role) (bool, string) {
	if c.check == nil {
		return false, "no model inventory is available"
	}
	return c.check(key, r)
}

func (s *Server) modelConfig() specpkg.ModelConfig {
	if s.opts.Settings == nil {
		return specpkg.ModelConfig{}
	}
	cfg, err := s.opts.Settings.ModelConfig()
	if err != nil {
		return specpkg.ModelConfig{}
	}
	return cfg
}

// assignmentCatalog lists every model this server may use, whatever serves it.
// api, antigravity and acp models share one list keyed by <provider>/<id>: a
// model's provider is part of its key, so no transport is privileged here.
func (s *Server) assignmentCatalog(ctx context.Context) assignmentCatalog {
	cfg := s.modelConfig()
	resolver := llm.KeyResolver{Providers: cfg.Providers, AgentDir: s.opts.AgentDir}
	if s.opts.Settings != nil {
		resolver.Secrets = s.opts.Settings
	}
	api := llm.APIRunnable(ctx, cfg, resolver)
	var agyIDs map[string]bool
	var agyErr error
	check := func(key string, r specpkg.Role) (bool, string) {
		key = strings.TrimSpace(key)
		switch {
		case key == "":
			return false, "empty model key"
		case specpkg.IsPattern(key):
			return false, "a pattern is not a model"
		case specpkg.IsAntigravity(key) && !r.Spec().Antigravity:
			return false, "antigravity models are not allowed for " + r.String()
		case specpkg.IsAntigravity(key):
			if s.opts.AgyModels == nil {
				return false, "antigravity models need the agy CLI, which is not available here"
			}
			if agyErr != nil {
				if r == specpkg.Primary {
					return false, "the agy CLI could not list its models: " + agyErr.Error()
				}
				return true, assignmentAgyRuntimeReason
			}
			if agyIDs != nil {
				if agyIDs[specpkg.AntigravityID(key)] {
					return true, ""
				}
				return false, "the agy CLI does not list this model"
			}
			return true, assignmentAgyRuntimeReason
		default:
			return api(key)
		}
	}
	keys := make([]string, 0, 16)
	seen := map[string]bool{}
	names := map[string]string{}
	add := func(key string) {
		key = strings.TrimSpace(key)
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		keys = append(keys, key)
	}
	if s.opts.AgyModels != nil {
		listCtx, cancel := context.WithTimeout(ctx, agyModelsTimeout)
		models, err := s.opts.AgyModels.Models(listCtx)
		cancel()
		if err != nil {
			agyErr = err
		} else {
			agyIDs = make(map[string]bool, len(models))
			for _, model := range models {
				agyIDs[model.ID] = true
				add(specpkg.AntigravityKey(model.ID))
			}
		}
	}
	for _, model := range s.cachedModels(ctx) {
		key := specpkg.NormalizeModelKey(model.ID)
		if key == "" || !strings.Contains(key, "/") {
			continue
		}
		if name := strings.TrimSpace(model.Name); name != "" {
			names[key] = name
		}
		add(key)
	}
	var listings []llm.ProviderListing
	if s.opts.ProviderModels != nil {
		listings = s.opts.ProviderModels.Models(ctx, s.providerTestDoer(), cfg, resolver)
		for _, listing := range listings {
			for _, id := range listing.Models {
				add(listing.Provider + "/" + id)
			}
		}
	}
	for _, r := range specpkg.AllRoles {
		for _, key := range cfg.Chain(r) {
			add(key)
		}
	}
	sort.Strings(keys)
	entries := make([]views.AssignmentModel, 0, len(keys))
	for _, key := range keys {
		provider, id, _ := strings.Cut(key, "/")
		label := llm.ProviderLabel(provider)
		name := strings.TrimSpace(names[key])
		if name == "" {
			name = id
		}
		if label == "" {
			label = name
		} else if name != "" && name != label && label+" · "+name != key {
			label = label + " · " + name
		}
		entries = append(entries, views.AssignmentModel{Key: key, Label: label})
	}
	return assignmentCatalog{entries: entries, check: check, listings: listings}
}

func (s *Server) configAssignments(r *http.Request) views.AssignmentsCard {
	lists := map[string][]string{}
	if s.opts.Settings != nil {
		if cfg, err := s.opts.Settings.ModelConfig(); err == nil {
			for _, spec := range views.AssignmentSlotSpecs() {
				lists[spec.Name] = cfg.Chain(specpkg.Role(spec.Name))
			}
		}
	}
	return s.assignmentsCard(r, lists, assignmentState{})
}

func (s *Server) assignmentsCard(r *http.Request, lists map[string][]string, state assignmentState) views.AssignmentsCard {
	cat := s.assignmentCatalog(r.Context())
	card := views.AssignmentsCard{Listings: assignmentListings(cat.listings), Writable: s.remoteConfigWritable(r), Error: state.Error, Saved: state.Saved, Dirty: state.Dirty}
	for _, spec := range views.AssignmentSlotSpecs() {
		list := lists[spec.Name]
		rows := make([]views.AssignmentsRow, 0, len(list))
		for i, key := range list {
			ok, reason := cat.runnable(key, specpkg.Role(spec.Name))
			rows = append(rows, views.AssignmentsRow{
				Position: i + 1,
				Key:      key,
				Runnable: ok,
				Reason:   reason,
				CanUp:    i > 0,
				CanDown:  i < len(list)-1,
			})
		}
		card.Slots = append(card.Slots, views.AssignmentsSlot{Name: spec.Name, Label: spec.Label, Hint: spec.Hint, Rows: rows})
	}
	return card
}

func assignmentListings(listings []llm.ProviderListing) []views.ProviderListingNote {
	out := make([]views.ProviderListingNote, 0, len(listings))
	for _, listing := range listings {
		label := llm.ProviderLabel(listing.Provider)
		if label == "" {
			label = listing.Provider
		}
		out = append(out, views.ProviderListingNote{Label: label, Count: len(listing.Models), Err: listing.Err})
	}
	return out
}

// configWriteGate reports whether the request may change the stored config,
// answering the client itself when it may not.
func (s *Server) configWriteGate(w http.ResponseWriter, r *http.Request) bool {
	if s.opts.Settings == nil {
		s.fail(w, r, http.StatusNotFound, "Settings are not available")
		return false
	}
	if !s.remoteConfigWritable(r) {
		s.fail(w, r, http.StatusForbidden, "Config writes are not allowed for this client")
		return false
	}
	return true
}

func assignmentStatus(r *http.Request, status int) int {
	if r.Header.Get("HX-Request") == "true" {
		return http.StatusOK
	}
	return status
}

func (s *Server) renderAssignments(w http.ResponseWriter, r *http.Request, status int, lists map[string][]string, state assignmentState, message, level string) {
	card := s.assignmentsCard(r, lists, state)
	if message == "" {
		s.renderAt(w, r, status, views.AssignmentCard(card))
		return
	}
	s.renderAt(w, r, status, views.AssignmentCard(card), views.AssignmentToast(message, level))
}

func assignmentLists(form url.Values) (map[string][]string, error) {
	known := map[string]bool{}
	for _, name := range views.AssignmentSlotNames() {
		known[name] = true
	}
	for key := range form {
		if !strings.HasPrefix(key, assignmentSlotPrefix) {
			continue
		}
		name := strings.TrimPrefix(key, assignmentSlotPrefix)
		if !known[name] {
			return nil, modelFormError{field: key, detail: "unknown assignment slot"}
		}
	}
	lists := map[string][]string{}
	for _, name := range views.AssignmentSlotNames() {
		list := make([]string, 0, len(form[assignmentSlotPrefix+name]))
		seen := map[string]bool{}
		for _, raw := range form[assignmentSlotPrefix+name] {
			key := strings.TrimSpace(raw)
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			list = append(list, key)
		}
		if len(list) > 0 {
			lists[name] = list
		}
	}
	return lists, nil
}

func (s *Server) handleConfigAssignmentsEdit(w http.ResponseWriter, r *http.Request) {
	if !s.configWriteGate(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "Invalid form")
		return
	}
	lists, err := assignmentLists(r.PostForm)
	if err != nil {
		s.renderAssignments(w, r, assignmentStatus(r, http.StatusUnprocessableEntity), lists, assignmentState{Error: err.Error(), Dirty: true}, "", "")
		return
	}
	slot := strings.TrimSpace(r.URL.Query().Get("slot"))
	if !views.KnownAssignmentSlot(slot) {
		s.renderAssignments(w, r, assignmentStatus(r, http.StatusUnprocessableEntity), lists, assignmentState{Error: "unknown assignment slot", Dirty: true}, "", "")
		return
	}
	op := strings.TrimSpace(r.URL.Query().Get("op"))
	index, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("index")))
	if err != nil {
		index = 0
	}
	list, err := assignmentEdit(lists[slot], op, index, r.PostForm.Get(assignmentAddPrefix+slot))
	if err != nil {
		s.renderAssignments(w, r, assignmentStatus(r, http.StatusUnprocessableEntity), lists, assignmentState{Error: err.Error(), Dirty: true}, "", "")
		return
	}
	if len(list) == 0 {
		delete(lists, slot)
	} else {
		lists[slot] = list
	}
	s.renderAssignments(w, r, http.StatusOK, lists, assignmentState{Dirty: true}, "", "")
}

func assignmentEdit(list []string, op string, index int, model string) ([]string, error) {
	switch op {
	case "up":
		if index <= 0 || index >= len(list) {
			return nil, modelFormError{detail: "that model cannot move up"}
		}
		list[index-1], list[index] = list[index], list[index-1]
	case "down":
		if index < 0 || index >= len(list)-1 {
			return nil, modelFormError{detail: "that model cannot move down"}
		}
		list[index], list[index+1] = list[index+1], list[index]
	case "remove":
		if index < 0 || index >= len(list) {
			return nil, modelFormError{detail: "that model is no longer in the list"}
		}
		list = slices.Delete(list, index, index+1)
	case "add":
		key := strings.TrimSpace(model)
		if !validAssignmentKey(key) {
			return nil, modelFormError{field: "add", detail: "enter a model id such as ollama-cloud/name or antigravity/name"}
		}
		if !slices.Contains(list, key) {
			list = append(list, key)
		}
	default:
		return nil, modelFormError{detail: "unknown assignment operation"}
	}
	if list == nil {
		list = []string{}
	}
	return list, nil
}

func validAssignmentKey(key string) bool {
	provider, id, ok := strings.Cut(key, "/")
	return ok && provider != "" && id != "" && !strings.ContainsAny(key, " \t\r\n")
}

func (s *Server) handleConfigAssignments(w http.ResponseWriter, r *http.Request) {
	if !s.configWriteGate(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "Invalid form")
		return
	}
	lists, err := assignmentLists(r.PostForm)
	if err != nil {
		s.renderAssignments(w, r, assignmentStatus(r, http.StatusUnprocessableEntity), lists, assignmentState{Error: err.Error(), Dirty: true}, "", "")
		return
	}
	cat := s.assignmentCatalog(r.Context())
	if err := s.validateAssignments(lists, cat); err != nil {
		s.renderAssignments(w, r, assignmentStatus(r, http.StatusUnprocessableEntity), lists, assignmentState{Error: err.Error(), Dirty: true}, "", "")
		return
	}
	doc, err := s.opts.Settings.ModelConfigDoc()
	if err != nil {
		s.renderAssignments(w, r, assignmentStatus(r, http.StatusUnprocessableEntity), lists, assignmentState{Error: err.Error(), Dirty: true}, "", "")
		return
	}
	top, err := decodeModelDoc(doc)
	if err != nil {
		s.renderAssignments(w, r, assignmentStatus(r, http.StatusUnprocessableEntity), lists, assignmentState{Error: err.Error(), Dirty: true}, "", "")
		return
	}
	roles := map[string][]string{}
	for name, list := range lists {
		roles[name] = list
	}
	if err := setModelValue(top, "roles", roles); err != nil {
		s.renderAssignments(w, r, assignmentStatus(r, http.StatusUnprocessableEntity), lists, assignmentState{Error: err.Error(), Dirty: true}, "", "")
		return
	}
	delete(top, "stages")
	delete(top, "preferences")
	delete(top, "router")
	delete(top, "decider")
	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		s.renderAssignments(w, r, assignmentStatus(r, http.StatusUnprocessableEntity), lists, assignmentState{Error: err.Error(), Dirty: true}, "", "")
		return
	}
	if s.opts.Tenant != nil {
		sanitized, err := s.tenantModelDoc(r.Context(), out)
		if err != nil {
			s.renderAssignments(w, r, assignmentStatus(r, http.StatusUnprocessableEntity), lists, assignmentState{Error: err.Error(), Dirty: true}, "", "")
			return
		}
		out = sanitized
	}
	if err := s.opts.Settings.SetModelConfig(out); err != nil {
		s.renderAssignments(w, r, assignmentStatus(r, http.StatusUnprocessableEntity), lists, assignmentState{Error: err.Error(), Dirty: true}, "", "")
		return
	}
	s.modelsMu.Lock()
	s.modelsLoaded = false
	s.modelsMu.Unlock()
	s.invalidateProviderModels()
	message := "Saved the model assignments."
	if r.Header.Get("HX-Request") != "true" {
		http.Redirect(w, r, "/config", http.StatusSeeOther)
		return
	}
	s.renderAssignments(w, r, http.StatusOK, lists, assignmentState{Saved: true}, message, "ok")
}

func (s *Server) validateAssignments(lists map[string][]string, cat assignmentCatalog) error {
	for _, spec := range views.AssignmentSlotSpecs() {
		list := lists[spec.Name]
		if len(list) == 0 {
			continue
		}
		runnable := false
		reason := ""
		for _, key := range list {
			ok, why := cat.runnable(key, specpkg.Role(spec.Name))
			if ok {
				runnable = true
				break
			}
			if reason == "" {
				reason = key + ": " + why
			}
		}
		if !runnable {
			return modelFormError{field: assignmentSlotPrefix + spec.Name, detail: spec.Label + ": none of these models can run. " + reason}
		}
	}
	return nil
}

func assignmentGroupLabel(key string) string {
	provider, _, _ := strings.Cut(key, "/")
	label := llm.ProviderLabel(provider)
	if label == "" {
		label = provider
	}
	return label
}

func assignmentSlotSpec(name string) (views.AssignmentSlotSpec, bool) {
	for _, spec := range views.AssignmentSlotSpecs() {
		if spec.Name == name {
			return spec, true
		}
	}
	return views.AssignmentSlotSpec{}, false
}

func assignmentOptionMeta(entry views.AssignmentModel, reason string) string {
	if reason != "" {
		return "checked at run time"
	}
	if _, name, ok := strings.Cut(entry.Label, " · "); ok {
		return name
	}
	return ""
}

func (s *Server) handleConfigAssignmentOptions(w http.ResponseWriter, r *http.Request) {
	if !s.configWriteGate(w, r) {
		return
	}
	slot := strings.TrimSpace(r.URL.Query().Get("slot"))
	spec, ok := assignmentSlotSpec(slot)
	if !ok {
		s.fail(w, r, http.StatusNotFound, "unknown assignment slot")
		return
	}
	typed := strings.TrimSpace(r.URL.Query().Get(assignmentAddPrefix + slot))
	query := strings.ToLower(typed)
	current := map[string]bool{}
	for _, raw := range r.URL.Query()[assignmentSlotPrefix+slot] {
		key := strings.TrimSpace(raw)
		if key != "" {
			current[key] = true
		}
	}
	cat := s.assignmentCatalog(r.Context())
	known := make(map[string]bool, len(cat.entries))
	grouped := map[string][]views.AssignmentModel{}
	for _, entry := range cat.entries {
		known[entry.Key] = true
		if current[entry.Key] {
			continue
		}
		if runnable, _ := cat.runnable(entry.Key, specpkg.Role(spec.Name)); !runnable {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(entry.Key), query) && !strings.Contains(strings.ToLower(entry.Label), query) {
			continue
		}
		group := assignmentGroupLabel(entry.Key)
		grouped[group] = append(grouped[group], entry)
	}
	groups := make([]string, 0, len(grouped))
	for group := range grouped {
		groups = append(groups, group)
	}
	sort.Strings(groups)
	if first := llm.ProviderLabel(specpkg.DriverProvider); first != "" {
		if index := slices.Index(groups, first); index > 0 {
			groups = append([]string{first}, append(groups[:index], groups[index+1:]...)...)
		}
	}
	options := make([]ui.ComboboxOption, 0, 64)
	if typed != "" && !known[typed] && validAssignmentKey(typed) {
		options = append(options, ui.ComboboxOption{Value: typed, Label: typed, Meta: "Use \"" + typed + "\"", Group: assignmentCustomGroup})
	}
	remaining := assignmentOptionsTotal - len(options)
	hidden := 0
	for _, group := range groups {
		entries := grouped[group]
		if remaining <= 0 {
			hidden += len(entries)
			continue
		}
		limit := min(len(entries), assignmentOptionsPerGroup, remaining)
		for _, entry := range entries[:limit] {
			_, reason := cat.runnable(entry.Key, specpkg.Role(spec.Name))
			options = append(options, ui.ComboboxOption{Value: entry.Key, Label: entry.Key, Meta: assignmentOptionMeta(entry, reason), Group: group})
		}
		hidden += len(entries) - limit
		remaining -= limit
	}
	if hidden > 0 {
		options = append(options, ui.ComboboxOption{Label: strconv.Itoa(hidden) + " more, keep typing to narrow", Disabled: true})
	}
	if len(options) == 0 {
		options = append(options, ui.ComboboxOption{Label: "No runnable models match", Disabled: true})
	}
	s.renderAt(w, r, http.StatusOK, ui.ComboboxOptions(options))
}
