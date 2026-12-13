package workflow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/acptest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/inventory"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

func TestStageListSkipsNoKeyModel(t *testing.T) {
	server, srv := newChatServer(t, func(int, map[string]any) string {
		return chatReply("done", false)
	})
	t.Setenv("OLLAMA_CLOUD_API_KEY", "")
	agentDir := t.TempDir()
	cfg := endmin.ModelConfig{
		Providers: map[string]modelconfig.Provider{"fake": {BaseURL: srv.URL, Tools: true}},
		Stages:    map[string][]string{modelconfig.StageDesign: {"ollama-cloud/x", "fake/y"}},
		Roles:     map[role.Role][]string{role.Primary: {"fake/y"}},
	}
	secrets := stubSecrets{"provider/fake": "fake-key"}
	var log eventLog
	fx := newFixture(t, func(opts *Options) {
		opts.AgentDir = agentDir
		opts.Driver = DriverAPI
		opts.Models = cfg
		opts.Secrets = secrets
		opts.Events = log.sink
		opts.Runnable = inventory.APIRunnable(context.Background(), cfg, llm.KeyResolver{Providers: cfg.Providers, AgentDir: agentDir, Secrets: secrets})
	})
	fx.fake.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	usable := make([]string, 0, 2)
	for _, model := range fx.host.stageList(endmin.StageDesign, true) {
		if ok, _ := fx.host.opts.Runnable(model); ok {
			usable = append(usable, model)
		}
	}
	if len(usable) != 1 || usable[0] != "fake/y" {
		t.Fatalf("usable design models = %v, want [fake/y]", usable)
	}
	if ok, reason := fx.host.opts.Runnable("ollama-cloud/x"); ok || !strings.Contains(reason, "no API key") {
		t.Fatalf("ollama-cloud/x = (%v, %q), want a no API key skip", ok, reason)
	}
	if _, err := fx.host.NewSession(context.Background(), stageSpec(t, endmin.StageDesign)); err != nil {
		t.Fatal(err)
	}
	expectModel(t, fx.host, "fake/y", "design")
	log.find(t, "Design: skipped ollama-cloud/x")
	log.find(t, "no API key")
	if _, err := fx.host.Complete(context.Background(), endmin.CompleteRequest{
		Model:    endmin.ModelRef{Provider: "fake", ID: "y"},
		Messages: []endmin.Message{{Role: "user", Content: "hello"}},
	}); err != nil {
		t.Fatal(err)
	}
	if got := server.count(); got != 1 {
		t.Fatalf("chat requests = %d, want 1", got)
	}
	server.mu.Lock()
	request := server.requests[0]
	server.mu.Unlock()
	if got := request["model"]; got != "y" {
		t.Fatalf("request model = %v, want y", got)
	}
}
