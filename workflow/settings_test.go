package workflow

import (
	"context"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
)

type stubSecrets map[string]string

func (s stubSecrets) Secret(name string) (string, bool, error) {
	value, ok := s[name]
	return value, ok, nil
}

func TestHostUsesTheInjectedModelConfigAndSecrets(t *testing.T) {
	server, srv := newChatServer(t, func(int, map[string]any) string {
		return chatReply("the answer", false)
	})
	t.Setenv("TEST_API_KEY", "env-secret")
	cfg := workerConfig(srv.URL)
	fx := newFixture(t, func(opts *Options) {
		opts.AgentDir = t.TempDir()
		opts.ModelConfig = func() (endmin.ModelConfig, error) {
			return cfg, nil
		}
		opts.Secrets = stubSecrets{"provider/test": "db-secret"}
	})
	if _, ok := fx.host.Find("test", "judge-model"); !ok {
		t.Fatal("the injected model config was not applied")
	}
	key, err := fx.host.APIKey(context.Background(), "test")
	if err != nil {
		t.Fatal(err)
	}
	if key != "db-secret" {
		t.Fatalf("key = %q, want the injected secret", key)
	}
	if server.count() != 0 {
		t.Fatalf("requests = %d, want the key to resolve without a call", server.count())
	}
}
