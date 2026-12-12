package webui

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
)

const (
	modelFormProviderPrefix  = "provider"
	modelFormMaxTokensPrefix = "maxTokens"
	modelFormContextPrefix   = "contextWindows"
	modelFormPreferencesName = "pref"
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
	defaults := modelconfig.Config{}.FastBreakerConfig()
	form := views.ConfigModelForm{
		DriverOptions:    views.ConfigModelDriverOptions(""),
		ProviderTemplate: views.ConfigProviderRow{Token: views.ConfigModelRowPlaceholder},
		Builtins:         views.ConfigModelBuiltins(),
		FastDefaults: views.ConfigFastDefaults{
			YellowTokens: strconv.Itoa(defaults.YellowTokens),
			RedTokens:    strconv.Itoa(defaults.RedTokens),
			YellowTurns:  strconv.Itoa(defaults.YellowTurns),
			RedTurns:     strconv.Itoa(defaults.RedTurns),
			SpendBudget:  strconv.FormatInt(defaults.SpendBudget, 10),
		},
		Roles: make([]views.ConfigRoleChain, 0, len(role.All)),
	}
	for _, r := range role.All {
		form.Roles = append(form.Roles, views.ConfigRoleChain{Name: r.String()})
	}
	return form
}

func modelFormFromDoc(doc []byte) views.ConfigModelForm {
	form := newModelForm()
	form.RawDoc = prettyJSON(doc)
	cfg, err := modelconfig.Parse(doc, nil)
	if err != nil {
		form.RawMode = true
		form.Error = err.Error()
		return form
	}
	form.Preferences = slices.Clone(cfg.Chain(role.Primary))
	for i, r := range role.All {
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
	form.Driver = cfg.Driver
	form.DriverOptions = views.ConfigModelDriverOptions(cfg.Driver)
	top := map[string]json.RawMessage{}
	if err := json.Unmarshal(doc, &top); err == nil {
		form.RouterJSON = prettyRaw(top["router"])
		form.PresetsJSON = prettyRaw(top["presets"])
	}
	return form
}

func modelFormFromValues(form url.Values) views.ConfigModelForm {
	out := newModelForm()
	out.Preferences = formList(form, modelFormPreferencesName)
	for i, r := range role.All {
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
	out.RouterJSON = strings.TrimSpace(form.Get("router"))
	out.PresetsJSON = strings.TrimSpace(form.Get("presets"))
	out.Driver = strings.TrimSpace(form.Get("driver"))
	out.DriverOptions = views.ConfigModelDriverOptions(out.Driver)
	return out
}

func (s *Server) tenantModelDoc(ctx context.Context, doc []byte) ([]byte, error) {
	cfg, err := modelconfig.Parse(doc, nil)
	if err != nil {
		return nil, modelFormError{detail: err.Error()}
	}
	if err := s.tenantDriver(cfg.Driver); err != nil {
		return nil, err
	}
	if err := s.tenantProviderEgress(ctx, cfg.Providers); err != nil {
		return nil, err
	}
	if s.opts.Tenant.AntigravityOff {
		for _, r := range role.All {
			for _, key := range cfg.Chain(r) {
				if modelconfig.IsAntigravity(key) {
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
	if err := setModelValue(top, "driver", cfg.Driver); err != nil {
		return nil, err
	}
	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return nil, modelFormError{detail: err.Error()}
	}
	return out, nil
}

func (s *Server) tenantProviderEgress(ctx context.Context, providers map[string]modelconfig.Provider) error {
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

func (s *Server) tenantDriver(driver string) error {
	if s.opts.Tenant == nil {
		return nil
	}
	switch strings.TrimSpace(driver) {
	case "", "api":
		return nil
	case "agy":
		if s.opts.Tenant.AntigravityOff {
			return modelFormError{field: "driver", detail: "antigravity is disabled on this server"}
		}
		return nil
	case "acp":
		return modelFormError{field: "driver", detail: "acp is not available for tenant accounts"}
	default:
		return modelFormError{field: "driver", detail: "must be empty, agy or api"}
	}
}

func modelDocFromForm(base []byte, form url.Values) ([]byte, error) {
	doc, err := decodeModelDoc(base)
	if err != nil {
		return nil, err
	}
	if !blankModelDoc(base) {
		if _, err := modelconfig.Parse(base, nil); err != nil {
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
	primary := roles[role.Primary.String()]
	merged := make([]string, 0, len(form.Preferences)+len(primary))
	seen := make(map[string]bool, cap(merged))
	for _, key := range slices.Concat(form.Preferences, primary) {
		if seen[key] {
			continue
		}
		seen[key] = true
		merged = append(merged, key)
	}
	if len(merged) > 0 {
		roles[role.Primary.String()] = merged
	}
	delete(doc, "preferences")
	if err := setModelValue(doc, "roles", roles); err != nil {
		return err
	}
	if err := setModelValue(doc, "excludeProviders", checkedProviders(form.Exclude)); err != nil {
		return err
	}
	providers := map[string]modelconfig.Provider{}
	for _, row := range form.Providers {
		name := strings.TrimSpace(row.Name)
		if name == "" {
			if row.BaseURL != "" || row.APIKeyEnv != "" || row.JSONSchema || row.Tools {
				return modelFormError{field: "providers", detail: "a provider row is missing its name"}
			}
			continue
		}
		providers[name] = modelconfig.Provider{
			BaseURL:    strings.TrimSpace(row.BaseURL),
			APIKeyEnv:  strings.TrimSpace(row.APIKeyEnv),
			JSONSchema: row.JSONSchema,
			Tools:      row.Tools,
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
	if err := setModelValue(doc, "shellGuard", modelconfig.ShellGuard{Mode: strings.TrimSpace(form.ShellGuardMode)}); err != nil {
		return err
	}
	if err := applyModelFastBreaker(doc, form); err != nil {
		return err
	}
	driver := strings.TrimSpace(form.Driver)
	switch driver {
	case "", "agy", "acp", "api":
	default:
		return modelFormError{field: "driver", detail: "must be agy, acp or api"}
	}
	if err := setModelValue(doc, "driver", driver); err != nil {
		return err
	}
	if err := setModelJSONField(doc, "router", form.RouterJSON); err != nil {
		return err
	}
	return setModelJSONField(doc, "presets", form.PresetsJSON)
}

func applyModelSkills(doc map[string]json.RawMessage, form views.ConfigModelForm) error {
	skills := modelconfig.Skills{Mode: strings.TrimSpace(form.SkillsMode)}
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
	evidence := modelconfig.Evidence{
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
	fast := modelconfig.FastBreaker{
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

func providerRows(providers map[string]modelconfig.Provider) []views.ConfigProviderRow {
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
			JSONSchema: provider.JSONSchema,
			Tools:      provider.Tools,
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
