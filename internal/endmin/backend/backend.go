// Package backend treats every model source as the same thing: a provider of
// models that can list what it offers, say whether a model is runnable, build a
// runtime for it and run a worker on it. Antigravity, plain HTTP APIs and ACP
// subprocess agents differ only in how those four questions are answered, so
// callers never need to branch on the transport again.
package backend

import (
	"context"
	"log/slog"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agyagent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
)

// Kind is the transport a provider uses to answer model questions.
type Kind string

const (
	// KindAPI is an HTTP model API spoken directly through llm.Client.
	KindAPI Kind = modelconfig.ProviderKindAPI
	// KindAntigravity is the agy subprocess agent.
	KindAntigravity Kind = modelconfig.ProviderKindAntigravity
	// KindACP is any agent speaking the Agent Client Protocol over stdio.
	KindACP Kind = modelconfig.ProviderKindACP
)

// String returns the wire name of the kind.
func (k Kind) String() string { return string(k) }

// Valid reports whether the kind names a transport this package implements.
func (k Kind) Valid() bool {
	switch k {
	case KindAPI, KindAntigravity, KindACP:
		return true
	}
	return false
}

// Policy is the single place that decides which providers a run may use. It is
// enforced uniformly by the registry for catalog listing, runnability checks,
// runtime preparation and worker execution, so a disabled backend cannot leak
// models or spawn processes through any other path.
type Policy struct {
	// DisableAntigravity hides and refuses every antigravity provider.
	DisableAntigravity bool
	// DisableACP hides and refuses every acp provider, including ephemeral
	// providers registered from the CLI. Tenants must set this.
	DisableACP bool
	// AllowedProviders, when non-empty, is an allowlist of provider names. A
	// provider absent from the map is refused.
	AllowedProviders map[string]bool
}

// IsAllowed reports whether provider of the given kind may be used. When it may
// not, the returned reason explains why in one sentence suitable for a warning.
func (p Policy) IsAllowed(provider string, kind Kind) (bool, string) {
	switch {
	case !kind.Valid():
		return false, "unknown backend kind " + kind.String()
	case kind == KindAntigravity && p.DisableAntigravity:
		return false, "the antigravity backend is disabled"
	case kind == KindACP && p.DisableACP:
		return false, "the acp backend is disabled"
	case len(p.AllowedProviders) > 0 && !p.AllowedProviders[provider]:
		return false, "provider " + provider + " is not allowed"
	}
	return true, ""
}

// CommandRunner runs one command and returns its captured output. It is
// deliberately narrower than worker.Runner and agycatalog.CommandRunner so
// either can adapt to it without this package importing them, which would
// create an import cycle once worker depends on backend.
type CommandRunner interface {
	Run(ctx context.Context, name string, args []string, cwd string, stdin string) (stdout string, stderr string, err error)
}

// RuntimeEnv is everything a backend may need from the run that is preparing a
// runtime: where the run lives, what it may spawn and which model config the
// caller resolved.
type RuntimeEnv struct {
	RunID    string
	AgentDir string
	Home     string
	Cwd      string
	AddDirs  []string
	Env      []string
	// AgentSpec is the agent definition the antigravity backend installs for
	// this run. It lives here so the backend needs no reference to the workflow
	// package that renders it, keeping the import graph acyclic.
	AgentSpec   agyagent.Spec
	ModelConfig func() (modelconfig.Config, error)
	Secrets     llm.SecretSource
	Doer        llm.Doer
	Runner      CommandRunner
	// ProviderName, when set, overrides the user-facing runtime label.
	ProviderName string
	AgyAvailable bool
	Logger       *slog.Logger
}

// RuntimeSpec is the transport-neutral description of the process to start for
// a model. One shape covers agy, api and acp so workflow can key runtimes by
// RuntimeKey without knowing which backend produced them.
type RuntimeSpec struct {
	Key           string
	Path          string
	Args          []string
	RawArgs       bool
	Env           []string
	Starter       acp.Starter
	Agent         string
	GeminiDir     string
	LogFile       string
	ExpectVersion string
	ProviderName  string
	// Cleanup releases backend-owned resources (for example an agy profile)
	// once the runtime is closed. It may be nil.
	Cleanup func()
}

// WorkerRequest is one unattended worker turn on a model. Backends translate it
// into their own transport: an llm.Client completion for api, an agy
// subprocess for antigravity and a scoped ACP session for acp.
type WorkerRequest struct {
	Model   string
	Prompt  string
	RunID   string
	Cwd     string
	AddDirs []string
	Env     []string
	Stdin   string
	Timeout time.Duration
	// ReadOnly asks an agent backend to grant read-only tool access, which is
	// what scout and discover workers need.
	ReadOnly bool
	Policy   agent.PermissionPolicy
}

// WorkerResult is the transport-neutral outcome of a worker turn.
type WorkerResult struct {
	Model     string
	Text      string
	Stdout    string
	Stderr    string
	Code      int
	Killed    bool
	Truncated bool
}

// Backend is one model source. Every implementation answers the same four
// questions, so callers treat antigravity, api and acp identically.
type Backend interface {
	// Name is the provider name used as the first half of a model key.
	Name() string
	// Kind is the transport this backend speaks.
	Kind() Kind
	// RuntimeKey identifies the runtime instance this backend needs. Models
	// sharing a runtime key share one subprocess or client session.
	RuntimeKey() string
	// WireModel converts a model id into whatever the transport expects. It
	// returns "" when the transport selects a model itself.
	WireModel(id string) string
	// Models lists the models this backend offers.
	Models(ctx context.Context) ([]ports.Model, error)
	// Runnable reports whether the model can run now, and why not when it
	// cannot.
	Runnable(ctx context.Context, modelID string) (bool, string)
	// PrepareRuntime describes the process to start for this backend.
	PrepareRuntime(ctx context.Context, env RuntimeEnv) (RuntimeSpec, error)
	// ExecuteWorker runs one unattended worker turn on the model.
	ExecuteWorker(ctx context.Context, req WorkerRequest) (WorkerResult, error)
}
