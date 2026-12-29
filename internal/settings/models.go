package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/auth/cloudflare"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelsdev"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

type ConfigModel struct {
	ID          string
	Provider    string
	Name        string
	Description string
}

type catalogKeys struct {
	resolver llm.KeyResolver
	secrets  llm.SecretSource
}

func (c catalogKeys) APIKey(ctx context.Context, provider string) (string, error) {
	key, err := c.resolver.APIKey(ctx, provider)
	if err == nil && strings.TrimSpace(key) != "" {
		return key, nil
	}
	if c.secrets != nil {
		if renewer, ok := c.secrets.(llm.Renewer); ok {
			if err := renewer.Renew(ctx, provider); err != nil {
				return "", err
			}
		}
		value, ok, secretErr := c.secrets.Secret(ProviderSecretName(provider))
		if secretErr != nil {
			return "", secretErr
		}
		if ok && strings.TrimSpace(value) != "" {
			return value, nil
		}
	}
	if err != nil {
		return "", err
	}
	return "", fmt.Errorf("%w: %s", llm.ErrNoKey, provider)
}

// Catalog lists every model this installation can use, whichever transport
// serves it. API providers keep their live HTTP listing because it is the only
// path that reports per-provider failures to the caller; antigravity and acp
// providers are listed through the same backend registry a run resolves models
// against, so the catalog and the run never disagree about what exists. The
// run policy is applied here exactly as it is applied at run time: a disabled or
// unlisted provider contributes no models at all.
func (s *ConfigService) Catalog(ctx context.Context) ([]ConfigModel, error) {
	if s.Store == nil {
		return nil, fmt.Errorf("configops: the settings store is required")
	}
	cfg, err := s.Store.ModelConfig()
	if err != nil {
		return nil, err
	}
	out := make([]ConfigModel, 0, 16)
	failures := make([]error, 0, 8)
	s.appendAPIModels(ctx, cfg, &out, &failures)
	s.appendBackendModels(ctx, cfg, &out, &failures)

	out = dedupeModels(out)
	slices.SortFunc(out, func(a, b ConfigModel) int {
		if order := strings.Compare(a.Provider, b.Provider); order != 0 {
			return order
		}
		return strings.Compare(a.ID, b.ID)
	})
	if len(out) == 0 && len(failures) > 0 {
		return nil, errors.Join(failures...)
	}
	return out, nil
}

// appendAPIModels lists the configured API providers through the live lister.
// Unconfigured providers stay silent and provider failures are reported, which
// is what an operator sees when a key or an endpoint is wrong.
func (s *ConfigService) appendAPIModels(ctx context.Context, cfg spec.ModelConfig, out *[]ConfigModel, failures *[]error) {
	keys := catalogKeys{
		resolver: llm.KeyResolver{Providers: cfg.Providers, AgentDir: s.AgentDir, Env: s.Getenv},
		secrets:  s.Store,
	}
	listings := llm.NewProviderLister().Models(ctx, s.Doer, cfg, keys)
	known := modelsdev.Default()
	for _, listing := range listings {
		if !s.allowedAPIProvider(cfg, listing.Provider) {
			continue
		}
		ids := listing.Models
		// A provider that does not list its models, as MiniMax, has them
		// in models.dev; one that turns the key down has not. The Claude OAuth
		// token may be refused by the list endpoint while the subscription
		// still serves its models, so claude-oauth always takes the fallback.
		if len(ids) == 0 && (listing.Provider == spec.ProviderClaudeOAuth || (listing.Err != "HTTP 401" && listing.Err != "HTTP 403")) {
			if chat := known.Chat(listing.Provider); len(chat) > 0 {
				ids, listing.Err = chat, ""
			}
		}
		if listing.Err != "" {
			*failures = append(*failures, fmt.Errorf("%s: %s", listing.Provider, listing.Err))
			continue
		}
		for _, id := range ids {
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			model, ok := known.Model(listing.Provider, id)
			if ok && !model.Chat {
				continue // speech, images or embeddings: nothing to talk to
			}
			*out = append(*out, ConfigModel{ID: listing.Provider + "/" + id, Provider: listing.Provider, Name: model.Name})
		}
	}
}

// appendBackendModels lists the agent-backed providers (antigravity and acp)
// through the backend registry, which is the same table a run resolves model
// keys against. Only configured, allowed, non-excluded providers whose command
// exists are asked: a provider that was never declared, that the policy hides,
// or whose agent is not installed contributes nothing instead of failing the
// whole catalog. An agent that is installed but errors while listing is
// reported as a provider failure, like an API provider with a bad endpoint.
func (s *ConfigService) appendBackendModels(ctx context.Context, cfg spec.ModelConfig, out *[]ConfigModel, failures *[]error) {
	reg := agent.NewBackendRegistry(agent.BackendDeps{
		Config:     cfg,
		Policy:     s.Policy,
		AgentDir:   s.AgentDir,
		Secrets:    s.Store,
		Doer:       s.Doer,
		LookPath:   s.LookPath,
		AgyCatalog: s.AgyCatalog,
	})
	for _, b := range reg.Backends() {
		kind := b.Kind()
		if kind != agent.KindAntigravity && kind != agent.KindACP {
			continue
		}
		name := b.Name()
		if !s.agentConfigured(cfg, name, kind) {
			continue
		}
		if cfg.Excluded(name) {
			continue
		}
		if ok, _ := s.Policy.IsAllowed(name, kind); !ok {
			continue
		}
		if !s.providerCommandAvailable(cfg, name) {
			continue
		}
		models, err := b.Models(ctx)
		if err != nil {
			*failures = append(*failures, fmt.Errorf("%s: %w", name, err))
			continue
		}
		for _, model := range models {
			key := strings.TrimSpace(model.Key())
			if key == "" {
				continue
			}
			*out = append(*out, ConfigModel{ID: key, Provider: model.Provider, Name: model.Name})
		}
	}
}

// allowedAPIProvider reports whether an API provider may be listed. The kind is
// taken from the merged definition so an explicit "kind": "api" and an unset
// kind are treated identically.
func (s *ConfigService) allowedAPIProvider(cfg spec.ModelConfig, name string) bool {
	name = strings.TrimSpace(name)
	if name == "" || cfg.Excluded(name) {
		return false
	}
	if provider, ok := spec.LookupProvider(cfg.Providers, name); ok {
		if provider.TransportKind() != spec.ProviderKindAPI {
			return false
		}
	}
	ok, _ := s.Policy.IsAllowed(name, agent.KindAPI)
	return ok
}

// agentConfigured reports whether an agent-backed provider is part of this
// installation's configuration. A built-in agent whose binary happens to exist
// is not listed just because it exists: like an API provider without an
// endpoint, a provider the configuration never declares contributes nothing, so
// the catalog reports what was set up rather than everything on the PATH.
func (s *ConfigService) agentConfigured(cfg spec.ModelConfig, name string, kind agent.BackendKind) bool {
	if kind != agent.KindAntigravity && kind != agent.KindACP {
		return false
	}
	_, declared := cfg.Providers[name]
	return declared
}

// providerCommandAvailable reports whether the executable an agent-backed
// provider runs can be found. Providers without a command are never listed: an
// acp provider without a command cannot start anything.
func (s *ConfigService) providerCommandAvailable(cfg spec.ModelConfig, name string) bool {
	provider, ok := spec.LookupProvider(cfg.Providers, name)
	if !ok {
		return false
	}
	command := strings.TrimSpace(provider.Command)
	if command == "" {
		return false
	}
	if s.LookPath == nil {
		return true
	}
	_, err := s.LookPath(command)
	return err == nil
}

// dedupeModels drops repeated model keys while keeping the first record, so a
// provider listed by two sources appears once.
func dedupeModels(models []ConfigModel) []ConfigModel {
	seen := make(map[string]bool, len(models))
	out := make([]ConfigModel, 0, len(models))
	for _, model := range models {
		id := strings.TrimSpace(model.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		model.ID = id
		out = append(out, model)
	}
	return out
}

// Slot is one scoped model pool the worker tools choose from.
type ConfigSlot struct {
	Name    string
	List    []string
	Default bool
}

// Chains reports every scoped model pool in canonical role order. A slot is
// marked Default when the config names no chain of its own, so the caller can
// show that it inherits another pool at run time.
func (s *ConfigService) Chains() ([]ConfigSlot, error) {
	doc, err := s.Store.ModelConfigDoc()
	if err != nil {
		return nil, err
	}
	cfg, err := spec.ParseModelConfig(doc, nil)
	if err != nil {
		return nil, fmt.Errorf("configops: model config: %w", err)
	}
	out := make([]ConfigSlot, 0, len(spec.AllRoles))
	for _, r := range spec.AllRoles {
		_, ok := cfg.Roles[r]
		out = append(out, ConfigSlot{
			Name:    r.String(),
			List:    append([]string(nil), cfg.Chain(r)...),
			Default: !ok,
		})
	}
	return out, nil
}

// SetChain replaces the pool of one scoped role. The name must be one of the
// canonical role keys.
func (s *ConfigService) SetChain(name string, list []string) error {
	if err := checkRole(name); err != nil {
		return err
	}
	for _, key := range list {
		if !validAssignmentKey(key) {
			return fmt.Errorf("configops: %q must be provider/id", key)
		}
	}
	doc, err := s.Store.ModelConfigDoc()
	if err != nil {
		return err
	}
	top, err := decodeDoc(doc)
	if err != nil {
		return err
	}
	chains, err := decodeChains(top["roles"])
	if err != nil {
		return err
	}
	chains[name] = append([]string(nil), list...)
	if err := setValue(top, "roles", chains); err != nil {
		return err
	}
	return s.saveDoc(top)
}

// ResetChain drops one scoped role so it goes back to its inherited pool.
func (s *ConfigService) ResetChain(name string) error {
	if err := checkRole(name); err != nil {
		return err
	}
	doc, err := s.Store.ModelConfigDoc()
	if err != nil {
		return err
	}
	top, err := decodeDoc(doc)
	if err != nil {
		return err
	}
	chains, err := decodeChains(top["roles"])
	if err != nil {
		return err
	}
	delete(chains, name)
	if err := setValue(top, "roles", chains); err != nil {
		return err
	}
	return s.saveDoc(top)
}

// ResetAllChains drops every scoped pool.
func (s *ConfigService) ResetAllChains() error {
	doc, err := s.Store.ModelConfigDoc()
	if err != nil {
		return err
	}
	top, err := decodeDoc(doc)
	if err != nil {
		return err
	}
	delete(top, "roles")
	return s.saveDoc(top)
}

// saveDoc writes the model config back after stripping the keys scoped pools
// replaced, so a save always leaves a config the current release understands.
func (s *ConfigService) saveDoc(top map[string]json.RawMessage) error {
	delete(top, "preferences")
	delete(top, "router")
	delete(top, "decider")
	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return fmt.Errorf("configops: encode the model config: %w", err)
	}
	if _, err := spec.ParseModelConfig(out, nil); err != nil {
		return fmt.Errorf("configops: model config: %w", err)
	}
	return s.Store.SetModelConfig(out)
}

func checkRole(name string) error {
	if _, ok := spec.ParseRole(name); !ok {
		return fmt.Errorf("configops: unknown role %q", name)
	}
	return nil
}

func decodeDoc(doc []byte) (map[string]json.RawMessage, error) {
	top := map[string]json.RawMessage{}
	trimmed := strings.TrimSpace(string(doc))
	if trimmed == "" || trimmed == "null" {
		return top, nil
	}
	if err := json.Unmarshal(doc, &top); err != nil {
		return nil, fmt.Errorf("configops: the stored model config is not a JSON object")
	}
	if top == nil {
		top = map[string]json.RawMessage{}
	}
	return top, nil
}

func decodeChains(raw json.RawMessage) (map[string][]string, error) {
	chains := map[string][]string{}
	if len(raw) == 0 {
		return chains, nil
	}
	if err := json.Unmarshal(raw, &chains); err != nil {
		return nil, fmt.Errorf("configops: the stored model config has invalid chains: %w", err)
	}
	if chains == nil {
		chains = map[string][]string{}
	}
	return chains, nil
}

func setValue[T any](top map[string]json.RawMessage, key string, value T) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("configops: encode %s: %w", key, err)
	}
	if string(raw) == "{}" || string(raw) == "null" {
		delete(top, key)
		return nil
	}
	top[key] = raw
	return nil
}

func validAssignmentKey(key string) bool {
	provider, id, ok := strings.Cut(key, "/")
	return ok && provider != "" && id != "" && !strings.ContainsAny(key, " \t\r\n")
}

type Kind int

const (
	KindString Kind = iota
	KindInt
	KindBool
	KindDuration
	KindEnum
	KindList
)

func (k Kind) String() string {
	switch k {
	case KindString:
		return "string"
	case KindInt:
		return "int"
	case KindBool:
		return "bool"
	case KindDuration:
		return "duration"
	case KindEnum:
		return "enum"
	case KindList:
		return "list"
	default:
		return "unknown"
	}
}

// The sections settings are shown in, in this order.
const (
	SectionModels          = "Models"
	SectionWorkflow        = "Workflow"
	SectionAwayPermissions = "Away and permissions"
	SectionSkills          = "Skills"
	SectionRemoteAccess    = "Remote access"
	SectionStorageBackups  = "Storage and backups"
	SectionAntigravityCLI  = "Antigravity CLI"
	SectionSignInApps      = "Sign-in apps"
	SectionInterface       = "Interface"
	SectionAdvanced        = "Advanced"
)

// Sections lists every section in the order they are shown.
var Sections = []string{
	SectionModels, SectionWorkflow, SectionAwayPermissions, SectionSkills, SectionRemoteAccess,
	SectionStorageBackups, SectionAntigravityCLI, SectionSignInApps, SectionInterface, SectionAdvanced,
}

type Def struct {
	Key string
	// Label names the setting for people; Key is what it is stored and typed as.
	Label          string
	Section        string
	Doc            string
	Kind           Kind
	Default        string
	Enum           []string
	RemoteWritable bool
}

var defs = []Def{
	{
		Key:            "agy.path",
		Label:          "agy binary",
		Section:        SectionAntigravityCLI,
		Doc:            "Path to the agy binary. A new path applies once no run is working: the daemon starts again in place, and the runs go on.",
		Kind:           KindString,
		RemoteWritable: true,
	},
	{
		Key:            "agy.auto_install",
		Label:          "Install agy when missing",
		Section:        SectionAntigravityCLI,
		Doc:            "Install the official agy CLI when you sign in with a Google account and no binary is found.",
		Kind:           KindBool,
		Default:        "true",
		RemoteWritable: false,
	},
	{
		Key:            "agy.auto_update",
		Label:          "Update agy by itself",
		Section:        SectionAntigravityCLI,
		Doc:            "Update agy with the official updater. The daemon checks when it starts, every hour, and when an agy setting changes.",
		Kind:           KindBool,
		Default:        "true",
		RemoteWritable: false,
	},
	{
		Key:            "agy.update_interval",
		Label:          "Update at most every",
		Section:        SectionAntigravityCLI,
		Doc:            "Minimum time between two agy update attempts, 0s for every check.",
		Kind:           KindDuration,
		Default:        "24h",
		RemoteWritable: false,
	},
	{
		Key:     CloudflareClientSetting,
		Label:   "Cloudflare OAuth client",
		Section: SectionSignInApps,
		Doc:     "Client ID of an OAuth client of your Cloudflare account, for signing in with the browser. Its redirect URL has to be " + cloudflare.CallbackURL + ", and its token authentication none.",
		Kind:    KindString,
	},
	{
		Key:     CloudflareScopesSetting,
		Label:   "Cloudflare scopes",
		Section: SectionSignInApps,
		Doc:     "Scopes to ask for with that client, when it allows others than: " + strings.Join(cloudflare.Scopes, " ") + ".",
		Kind:    KindString,
	},
	{
		Key:            "agy.retry_interval",
		Label:          "Retry a failed update after",
		Section:        SectionAntigravityCLI,
		Doc:            "First backoff delay after a failed agy install or update; it doubles on each consecutive failure up to agy.update_interval. 0s uses 15m.",
		Kind:           KindDuration,
		Default:        "15m",
		RemoteWritable: false,
	},
	{
		Key:            "agy.install_base_url",
		Label:          "Download agy from",
		Section:        SectionAntigravityCLI,
		Doc:            "Base URL the agy installer and update probe are fetched from, empty for the official one.",
		Kind:           KindString,
		Default:        "",
		RemoteWritable: false,
	},
	{
		Key:            "default.effort",
		Label:          "Default thinking effort",
		Section:        SectionModels,
		Doc:            "Reasoning effort used by a run unless the run picks one. A model that lacks the level runs at the nearest one it has.",
		Kind:           KindEnum,
		Enum:           spec.Efforts,
		RemoteWritable: true,
	},
	{
		Key:            "backup.repository",
		Label:          "Backup location",
		Section:        SectionStorageBackups,
		Doc:            "Where ops keeps the files it backs up before it changes them: a folder on this machine, or sftp:HOST:/folder on an ssh host. Empty means backups/ in the endmin folder. restic reads them with --insecure-no-password.",
		Kind:           KindString,
		RemoteWritable: true,
	},
	{
		Key:            "backup.keep_all",
		Label:          "Keep every backup for",
		Section:        SectionStorageBackups,
		Doc:            "How long every backup ops takes before a change is kept.",
		Kind:           KindDuration,
		Default:        "168h",
		RemoteWritable: true,
	},
	{
		Key:            "backup.keep_daily",
		Label:          "Keep daily backups for",
		Section:        SectionStorageBackups,
		Doc:            "How long the newest backup of each day is kept, for each set of files. The first backup of a set, the state before any change, stays longer, until the size limit is reached.",
		Kind:           KindDuration,
		Default:        "720h",
		RemoteWritable: true,
	},
	{
		Key:            "backup.max_mb",
		Label:          "Backup size limit (MiB)",
		Section:        SectionStorageBackups,
		Doc:            "How large the backups may grow together, in MiB; the oldest go first, the newest never. 0 sets no limit.",
		Kind:           KindInt,
		Default:        "2048",
		RemoteWritable: true,
	},
	{
		Key:            embedBaseURLSetting,
		Label:          "Embeddings endpoint",
		Section:        SectionStorageBackups,
		Doc:            "URL of an OpenAI-compatible API, such as http://localhost:11434/v1, that memory uses to recall by meaning. Set it together with the embeddings model. Empty means recall by words only.",
		Kind:           KindString,
		RemoteWritable: true,
	},
	{
		Key:            embedModelSetting,
		Label:          "Embeddings model",
		Section:        SectionStorageBackups,
		Doc:            "Model the embeddings endpoint turns text into vectors with. Set it together with the embeddings endpoint.",
		Kind:           KindString,
		RemoteWritable: true,
	},
	{
		Key:            embedTimeoutSetting,
		Label:          "Embeddings timeout",
		Section:        SectionStorageBackups,
		Doc:            "How long one request to the embeddings endpoint may take.",
		Kind:           KindDuration,
		Default:        "30s",
		RemoteWritable: true,
	},
	{
		Key:            "memory.learn",
		Label:          "Remember lasting instructions",
		Section:        SectionWorkflow,
		Doc:            "Remember what you say that should last, such as how you want things done, for later sessions. You are told each time, and /memory shows and removes it.",
		Kind:           KindBool,
		Default:        "true",
		RemoteWritable: true,
	},
	{
		Key:            "workflow.commit",
		Label:          "Commit after Execute",
		Section:        SectionWorkflow,
		Doc:            "Commit what a coding run changed once its Execute stage is done, with the one-line message the stage wrote in the style of the repository's commits. Files that were already uncommitted before the run are left as they were. A change that no reviewer approved is committed only when you say so.",
		Kind:           KindBool,
		Default:        "true",
		RemoteWritable: true,
	},
	{
		Key:            "workflow.verify",
		Label:          "Verify before done",
		Section:        SectionWorkflow,
		Doc:            "Before a coding run's Execute stage is accepted as done, a Reviewer model in a session of its own checks the whole change against the task and the plan. When it finds work left, Execute goes on with its findings, at most three times; what is still open after that is written into the handoff.",
		Kind:           KindBool,
		Default:        "true",
		RemoteWritable: true,
	},
	{
		Key:            "workflow.passReview",
		Label:          "Review each pass",
		Section:        SectionWorkflow,
		Doc:            "A Reviewer model checks each pass of the implementer before the next one starts. Turned off, a run costs less and finds mistakes later: only the review at the end remains. It has no effect while Verify before done is off, as something always reviews a change.",
		Kind:           KindBool,
		Default:        "true",
		RemoteWritable: true,
	},
	{
		Key:            "workflow.sandbox",
		Label:          "Confine coding workers",
		Section:        SectionWorkflow,
		Doc:            "Commands that coding workers run may write only in the project, temporary directories and the caches of build tools, and cannot read stored credentials such as private SSH keys, cloud logins and endmin's own settings. Commands you approve run without it. Linux only; elsewhere this does nothing.",
		Kind:           KindBool,
		Default:        "true",
		RemoteWritable: false,
	},
	{
		Key:            "workflow.unslop",
		Label:          "Unslop before commit",
		Section:        SectionWorkflow,
		Doc:            "Before a coding run is committed, check the documents it wrote and its commit messages against the unslop rules. Fixes that need no judgement, such as straight quotes, are made at once; a Reviewer model rewrites the rest, and a rewrite is kept only when it keeps every code span, link and number and breaks fewer rules.",
		Kind:           KindBool,
		Default:        "true",
		RemoteWritable: true,
	},
	{
		Key:            "afk.risk",
		Label:          "Most a model approves while away",
		Section:        SectionAwayPermissions,
		Doc:            "The most that a model may agree to for you while you are away with /afk. low: everyday choices. medium: also installs, the project's own checks, new ssh hosts. high: also changes to live systems, pushes and syncs. extreme: also what may lose data or access. Secrets are never asked of a model.",
		Kind:           KindEnum,
		Default:        "high",
		Enum:           risk.Names(),
		RemoteWritable: true,
	},
	{
		Key:            "queue.steeringMode",
		Label:          "Deliver queued steering",
		Section:        SectionWorkflow,
		Doc:            "How queued steering messages are delivered: one at a time or all at once.",
		Kind:           KindEnum,
		Default:        "one-at-a-time",
		Enum:           []string{"one-at-a-time", "all"},
		RemoteWritable: true,
	},
	{
		Key:            "queue.followUpMode",
		Label:          "Deliver queued follow-ups",
		Section:        SectionWorkflow,
		Doc:            "How queued follow-up messages are delivered: one at a time or all at once.",
		Kind:           KindEnum,
		Default:        "one-at-a-time",
		Enum:           []string{"one-at-a-time", "all"},
		RemoteWritable: true,
	},
	{
		Key:            "permission.timeout",
		Label:          "Permission prompt waits",
		Section:        SectionAwayPermissions,
		Doc:            "How long a permission prompt waits.",
		Kind:           KindDuration,
		Default:        "0s",
		RemoteWritable: true,
	},
	{
		Key:            "cancel.grace",
		Label:          "Grace before killing a cancelled run",
		Section:        SectionAwayPermissions,
		Doc:            "Grace period before a cancelled run is killed.",
		Kind:           KindDuration,
		Default:        "0s",
		RemoteWritable: true,
	},
	{
		Key:            "storage.keep_logs",
		Label:          "Keep logs for",
		Section:        SectionStorageBackups,
		Doc:            "How long worker logs, agy logs, the copies agy keeps of conversations, browser screenshots and what /undo needs are kept, 0s for ever. Worker logs are compressed after a day.",
		Kind:           KindDuration,
		Default:        "720h",
		RemoteWritable: true,
	},
	{
		Key:            "github.client_id",
		Label:          "GitHub OAuth client",
		Section:        SectionSignInApps,
		Doc:            "The client ID of an OAuth app of your own to sign in to GitHub with, by a code. It needs its device flow enabled, and is no secret.",
		Kind:           KindString,
		Default:        "",
		RemoteWritable: true,
	},
	{
		Key:     "tailscale.enabled",
		Label:   "Join your tailnet",
		Section: SectionRemoteAccess,
		Doc:     "Put the daemon on your tailnet, so your other devices reach its terminal and web UI. The secret tailscale.authkey joins it without a login in the browser; otherwise endmin daemon status shows the link to sign in with.",
		Kind:    KindBool,
		Default: "false",
	},
	{
		Key:     "tailscale.hostname",
		Label:   "Name on the tailnet",
		Section: SectionRemoteAccess,
		Doc:     "The daemon's name on your tailnet.",
		Kind:    KindString,
		Default: "endmin",
	},
	{
		Key:     "tailscale.control_url",
		Label:   "Tailnet control server",
		Section: SectionRemoteAccess,
		Doc:     "The server that runs your tailnet, for one of your own such as Headscale. Empty is Tailscale's.",
		Kind:    KindString,
		Default: "",
	},
	{
		Key:     "tailscale.allow",
		Label:   "Tailnet logins let in",
		Section: SectionRemoteAccess,
		Doc:     "The tailnet logins let in, such as you@example.com. Empty lets in only the login the daemon's node belongs to.",
		Kind:    KindList,
		Default: "",
	},
	{
		Key:            "daemon.idle_close",
		Label:          "Close idle runs after",
		Section:        SectionRemoteAccess,
		Doc:            "How long a run may sit idle, with no terminal attached, before the daemon closes it, 0s for never. It stays saved, and /resume starts it again.",
		Kind:           KindDuration,
		Default:        "2h",
		RemoteWritable: true,
	},
	{
		Key:            "storage.keep_history",
		Label:          "Keep sessions and history for",
		Section:        SectionStorageBackups,
		Doc:            "How long saved sessions, workflow runs, the log of ops changes and the history of folders without Git are kept after their last change, 0s for no limit but storage.max_mb. Sessions are compressed after a week.",
		Kind:           KindDuration,
		Default:        "2160h",
		RemoteWritable: true,
	},
	{
		Key:            "storage.max_mb",
		Label:          "History size limit (MiB)",
		Section:        SectionStorageBackups,
		Doc:            "How large saved sessions, runs, logs, screenshots and what /undo needs may grow together, in MiB. The oldest go first; runs that are open and what changed within a day never do. 0 sets no limit.",
		Kind:           KindInt,
		Default:        "2048",
		RemoteWritable: true,
	},
	{
		Key:            "storage.keep_metrics",
		Label:          "Keep metrics for",
		Section:        SectionStorageBackups,
		Doc:            "How long the metrics of every project are kept for the insights of /metrics, on which models, tools and skills work best, 0s for ever. A deleted run's metrics stay until then.",
		Kind:           KindDuration,
		Default:        "2160h",
		RemoteWritable: true,
	},
	{
		Key:            "fs.advertise",
		Label:          "Advertise filesystem tools",
		Section:        SectionAdvanced,
		Doc:            "Advertise filesystem tools to the agent.",
		Kind:           KindBool,
		Default:        "false",
		RemoteWritable: true,
	},
	{
		Key:            "log.level",
		Label:          "Log level",
		Section:        SectionAdvanced,
		Doc:            "Log level: debug, info, warn or error.",
		Kind:           KindEnum,
		Default:        "info",
		Enum:           []string{"debug", "info", "warn", "error"},
		RemoteWritable: true,
	},
	{
		Key:            "add_dirs",
		Label:          "Extra folders runs may read",
		Section:        SectionWorkflow,
		Doc:            "Extra directories every run may read.",
		Kind:           KindList,
		RemoteWritable: true,
	},
	{
		Key:            "web.addr",
		Label:          "Web UI address",
		Section:        SectionRemoteAccess,
		Doc:            "Listen address of the web UI.",
		Kind:           KindString,
		Default:        "127.0.0.1:7878",
		RemoteWritable: true,
	},
	{
		Key:            "web.remote_config_writes",
		Label:          "Let any machine use the web UI",
		Section:        SectionRemoteAccess,
		Doc:            "Let browsers on other machines use the web UI at web.addr, though nothing says who they are: they can do anything on this machine. Those on your tailnet always can.",
		Kind:           KindBool,
		Default:        "false",
		RemoteWritable: false,
	},
	{
		Key:            "tui.mouse",
		Label:          "Mouse in the terminal",
		Section:        SectionInterface,
		Doc:            "Mouse clicks and wheel scrolling in the terminal UI: on or off.",
		Kind:           KindEnum,
		Default:        "on",
		Enum:           []string{"on", "off"},
		RemoteWritable: true,
	},
	{
		Key:            "skills.roots",
		Label:          "Skill folders",
		Section:        SectionSkills,
		Doc:            "The only folders skills are looked for in; empty for the repository's .agents/skills and .claude/skills, <agent-dir>/skills, ~/.agents/skills and ~/.claude/skills.",
		Kind:           KindList,
		RemoteWritable: true,
	},
	{
		Key:            "skills.enabled",
		Label:          "Enabled skills",
		Section:        SectionSkills,
		Doc:            "The only skills the models and slash commands may use; empty for every skill found.",
		Kind:           KindList,
		RemoteWritable: true,
	},
	{
		Key:            "skills.sources",
		Label:          "Skills from GitHub",
		Section:        SectionSkills,
		Doc:            "GitHub repositories, or folders of them such as https://github.com/<owner>/<repo>/tree/<ref>/<folder>, whose skills are used besides the ones found here. endmin keeps a copy of each and follows its branch; /skills add and endmin skills add list one.",
		Kind:           KindList,
		RemoteWritable: true,
	},
}

func Defs() []Def {
	out := make([]Def, len(defs))
	for i, def := range defs {
		def.Enum = slices.Clone(def.Enum)
		out[i] = def
	}
	return out
}

func Lookup(key string) (Def, bool) {
	for _, def := range defs {
		if def.Key == key {
			def.Enum = slices.Clone(def.Enum)
			return def, true
		}
	}
	return Def{}, false
}

func parse(def Def, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	switch def.Kind {
	case KindString:
		return trimmed, nil
	case KindInt:
		value, err := strconv.Atoi(trimmed)
		if err != nil {
			return "", fmt.Errorf("%s: %w", def.Key, err)
		}
		if value < 0 {
			return "", fmt.Errorf("%s: %d must not be negative", def.Key, value)
		}
		return strconv.Itoa(value), nil
	case KindBool:
		value, err := strconv.ParseBool(trimmed)
		if err != nil {
			return "", fmt.Errorf("%s: %w", def.Key, err)
		}
		return strconv.FormatBool(value), nil
	case KindDuration:
		value, err := time.ParseDuration(trimmed)
		if err != nil {
			return "", fmt.Errorf("%s: %w", def.Key, err)
		}
		if value < 0 {
			return "", fmt.Errorf("%s: %s must not be negative", def.Key, value)
		}
		return value.String(), nil
	case KindEnum:
		if !slices.Contains(def.Enum, trimmed) {
			return "", fmt.Errorf("%s: %q must be one of %s", def.Key, trimmed, strings.Join(def.Enum, ", "))
		}
		return trimmed, nil
	case KindList:
		items := []string{}
		if strings.HasPrefix(trimmed, "[") {
			if err := json.Unmarshal([]byte(trimmed), &items); err != nil {
				return "", fmt.Errorf("%s: %w", def.Key, err)
			}
			if items == nil {
				items = []string{}
			}
		} else {
			items = splitList(trimmed)
		}
		encoded, err := json.Marshal(items)
		if err != nil {
			return "", fmt.Errorf("%s: %w", def.Key, err)
		}
		return string(encoded), nil
	default:
		return "", fmt.Errorf("%s: unsupported kind", def.Key)
	}
}

func splitList(raw string) []string {
	items := []string{}
	for _, item := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' }) {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		items = append(items, item)
	}
	return items
}

func normalizeDefault(def Def) (string, error) {
	if def.Default == "" {
		if def.Kind == KindList {
			return "[]", nil
		}
		return "", nil
	}
	return parse(def, def.Default)
}
