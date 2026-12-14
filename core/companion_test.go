package core

import (
	"errors"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/backend"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

// testSecrets answers every API key lookup, so an api provider is runnable
// without touching the machine.
type testSecrets struct{}

func (testSecrets) Secret(string) (string, bool, error) { return "test-key", true, nil }

// uniformConfig declares one provider per kind so the registry has an api, an
// antigravity and an acp backend to answer for.
func uniformConfig() modelconfig.Config {
	return modelconfig.Config{
		Providers: map[string]modelconfig.Provider{
			"api-prov": {
				Kind:    modelconfig.ProviderKindAPI,
				BaseURL: "https://api.example.test/v1",
				Models:  []string{"api-model"},
			},
			"claude-acp": {
				Kind:    modelconfig.ProviderKindACP,
				Command: "claude-acp",
				Models:  []string{"sonnet"},
			},
		},
	}
}

// TestPreflightPrimaryUniformAcrossBackends checks that preflight treats api,
// antigravity and acp models identically: one runnable model anywhere in the
// primary pool is enough, and a pool with none reports *ErrPrimaryModel.
func TestPreflightPrimaryUniformAcrossBackends(t *testing.T) {
	cfg := uniformConfig()
	cfg.Roles = map[role.Role][]string{
		role.Primary: {"api-prov/api-model", "antigravity/gemini-4-neon-high", "claude-acp/sonnet"},
	}
	registry := backend.NewRegistry(backend.Deps{
		Config:  cfg,
		Secrets: testSecrets{},
		LookPath: func(string) (string, error) {
			return "/bin/agent", nil
		},
	})
	runnable := registry.Runnable(t.Context())

	if err := preflightPrimaryWithRegistry(t.Context(), cfg, "", runnable); err != nil {
		t.Fatalf("preflight across api, antigravity and acp models: %v", err)
	}

	// A primary pool whose only model resolves to an unknown provider has
	// nothing runnable.
	broken := cfg
	broken.Roles = map[role.Role][]string{role.Primary: {"nobody/no-such-model"}}
	err := preflightPrimaryWithRegistry(t.Context(), broken, "", runnable)
	var primaryErr *ErrPrimaryModel
	if !errors.As(err, &primaryErr) {
		t.Fatalf("preflight with no runnable model: got %v, want *ErrPrimaryModel", err)
	}
	if len(primaryErr.Attempts) != 1 || primaryErr.Attempts[0].Model != "nobody/no-such-model" {
		t.Fatalf("attempts: %+v", primaryErr.Attempts)
	}
	if !strings.Contains(err.Error(), "Primary model: no runnable model") {
		t.Fatalf("error = %q", err.Error())
	}

	// An empty pool is a preflight failure too, reported without attempts.
	failed := preflightPrimaryWithRegistry(t.Context(), uniformConfig(), "", runnable)
	var emptyErr *ErrPrimaryModel
	if !errors.As(failed, &emptyErr) || len(emptyErr.Attempts) != 0 {
		t.Fatalf("empty pool: got %v, want *ErrPrimaryModel without attempts", failed)
	}
}

// TestWithProviderRegistersACPBackend checks that a provider registered for one
// Core only is an ordinary model: it resolves, it is listed, and WithoutACP
// refuses it.
func TestWithProviderRegistersACPBackend(t *testing.T) {
	acpProvider := modelconfig.Provider{
		Kind:    modelconfig.ProviderKindACP,
		Command: "claude-acp",
		Models:  []string{"sonnet"},
	}
	core, err := New(
		WithAgentDir(t.TempDir()),
		WithProvider("claude-acp", acpProvider),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = core.Close(t.Context()) }()

	b, ref, err := core.Registry(modelconfig.Config{}).Resolve("claude-acp/sonnet")
	if err != nil {
		t.Fatalf("resolve claude-acp/sonnet: %v", err)
	}
	if b.Kind() != backend.KindACP || b.Name() != "claude-acp" {
		t.Fatalf("backend: got %s/%s, want acp/claude-acp", b.Name(), b.Kind())
	}
	if ref.Provider != "claude-acp" || ref.ID != "sonnet" {
		t.Fatalf("ref: got %+v, want claude-acp/sonnet", ref)
	}

	models, err := core.Models(t.Context())
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	if !containsModel(models, "claude-acp/sonnet") {
		t.Fatalf("Models: %v does not list claude-acp/sonnet", models)
	}

	blocked, err := New(
		WithAgentDir(t.TempDir()),
		WithoutACP(),
		WithProvider("claude-acp", acpProvider),
	)
	if err != nil {
		t.Fatalf("New blocked: %v", err)
	}
	defer func() { _ = blocked.Close(t.Context()) }()

	if _, _, err := blocked.Registry(modelconfig.Config{}).Resolve("claude-acp/sonnet"); err == nil {
		t.Fatal("resolve with WithoutACP: got no error, want refusal")
	}
	blockedModels, err := blocked.Models(t.Context())
	if err != nil {
		t.Fatalf("Models blocked: %v", err)
	}
	if containsModel(blockedModels, "claude-acp/sonnet") {
		t.Fatalf("Models with WithoutACP: %v still lists claude-acp/sonnet", blockedModels)
	}
}

func containsModel(models []Model, id string) bool {
	for _, model := range models {
		if model.ID == id {
			return true
		}
	}
	return false
}
