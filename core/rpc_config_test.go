package core_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func newConfigHarness(t *testing.T) (*harness, *settings.Store) {
	t.Helper()
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open settings: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close settings: %v", err)
		}
	})
	h := newHarnessWithStarter(t, testkit.NewACPHost(), core.RPCOptions{Settings: store})
	return h, store
}

func entryOf(t *testing.T, frame map[string]any) map[string]any {
	t.Helper()
	return dataOf(t, frame)
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal %v: %v", value, err)
	}
	return string(data)
}

func TestConfigCommands(t *testing.T) {
	h, store := newConfigHarness(t)

	config := h.request(map[string]any{"id": "c0", "type": "get_config"}, "get_config")
	data := entryOf(t, config)
	entries, ok := data["entries"].([]any)
	if !ok || len(entries) == 0 {
		t.Fatalf("get_config entries = %v", data["entries"])
	}

	set := h.request(map[string]any{"id": "c1", "type": "set_config", "key": "log.level", "value": "debug"}, "set_config")
	entry := entryOf(t, set)
	if entry["key"] != "log.level" || entry["value"] != "debug" || entry["source"] != "db" || entry["apply"] != "restart" {
		t.Fatalf("set_config data = %v", entry)
	}
	stored, err := store.String("log.level")
	if err != nil || stored != "debug" {
		t.Fatalf("stored log.level = %q, %v", stored, err)
	}

	unset := h.request(map[string]any{"id": "c2", "type": "unset_config", "key": "log.level"}, "unset_config")
	entry = entryOf(t, unset)
	if entry["value"] != "info" || entry["source"] != "default" {
		t.Fatalf("unset_config data = %v", entry)
	}

	warn := h.request(map[string]any{"id": "c3", "type": "set_config", "key": "log.level", "value": "warn"}, "set_config")
	entry = entryOf(t, warn)
	if entry["key"] != "log.level" || entry["value"] != "warn" || entry["source"] != "db" {
		t.Fatalf("set_config log.level data = %v", entry)
	}

	bad := h.request(map[string]any{"id": "c4", "type": "set_config", "key": "log.level", "value": "bogus"}, "set_config")
	if success, _ := bad["success"].(bool); success {
		t.Fatalf("set_config accepted an invalid enum: %v", bad)
	}
	if value, err := store.String("log.level"); err != nil || value != "warn" {
		t.Fatalf("log.level = %q after a rejected write, %v", value, err)
	}

	missing := h.request(map[string]any{"id": "c5", "type": "set_config", "value": "x"}, "set_config")
	if success, _ := missing["success"].(bool); success {
		t.Fatalf("set_config without a key succeeded: %v", missing)
	}

	h.send(map[string]any{"id": "s1", "type": "shutdown"})
	h.wait(5*time.Second, "the shutdown response", response("shutdown"))
}

func TestConfigSecretsAreMasked(t *testing.T) {
	h, store := newConfigHarness(t)
	const secret = "sk-rpc-test-value-9876"

	set := h.request(map[string]any{"id": "k1", "type": "set_secret", "name": "provider/openai", "value": secret}, "set_secret")
	data := entryOf(t, set)
	if data["name"] != "provider/openai" || data["status"] != "…9876" {
		t.Fatalf("set_secret data = %v", data)
	}
	if strings.Contains(mustJSON(t, set), secret) {
		t.Fatalf("set_secret response leaked the value: %v", set)
	}
	if value, ok, err := store.Secret("provider/openai"); err != nil || !ok || value != secret {
		t.Fatalf("stored secret = %q, %v, %v", value, ok, err)
	}

	config := h.request(map[string]any{"id": "k2", "type": "get_config"}, "get_config")
	secrets, ok := entryOf(t, config)["secrets"].(map[string]any)
	if !ok {
		t.Fatalf("get_config secrets = %v", data["secrets"])
	}
	if secrets["provider/openai"] != "…9876" {
		t.Fatalf("get_config secrets = %v", secrets)
	}
	if strings.Contains(mustJSON(t, config), secret) {
		t.Fatalf("get_config leaked the value: %v", config)
	}

	bad := h.request(map[string]any{"id": "k3", "type": "set_secret", "name": "OpenAI", "value": secret}, "set_secret")
	if success, _ := bad["success"].(bool); success {
		t.Fatalf("set_secret accepted an invalid name: %v", bad)
	}
	missing := h.request(map[string]any{"id": "k4", "type": "set_secret", "value": secret}, "set_secret")
	if success, _ := missing["success"].(bool); success {
		t.Fatalf("set_secret without a name succeeded: %v", missing)
	}

	del := h.request(map[string]any{"id": "k5", "type": "delete_secret", "name": "provider/openai"}, "delete_secret")
	if success, _ := del["success"].(bool); !success {
		t.Fatalf("delete_secret = %v", del)
	}
	if _, ok, err := store.Secret("provider/openai"); err != nil || ok {
		t.Fatalf("the secret survived delete_secret: %v, %v", ok, err)
	}

	h.send(map[string]any{"id": "s1", "type": "shutdown"})
	h.wait(5*time.Second, "the shutdown response", response("shutdown"))
}

func TestModelConfigCommands(t *testing.T) {
	h, store := newConfigHarness(t)
	const doc = `{"driver":"api"}`

	set := h.request(map[string]any{"id": "m1", "type": "set_model_config", "value": doc}, "set_model_config")
	if got, _ := entryOf(t, set)["doc"].(string); got != doc {
		t.Fatalf("set_model_config doc = %q", got)
	}
	get := h.request(map[string]any{"id": "m2", "type": "get_model_config"}, "get_model_config")
	if got, _ := entryOf(t, get)["doc"].(string); got != doc {
		t.Fatalf("get_model_config doc = %q", got)
	}
	invalid := h.request(map[string]any{"id": "m3", "type": "set_model_config", "value": `{"driver":`}, "set_model_config")
	if success, _ := invalid["success"].(bool); success {
		t.Fatalf("set_model_config accepted invalid json: %v", invalid)
	}
	raw, err := store.ModelConfigDoc()
	if err != nil || strings.TrimSpace(string(raw)) != doc {
		t.Fatalf("stored model config = %q, %v", raw, err)
	}

	h.send(map[string]any{"id": "s1", "type": "shutdown"})
	h.wait(5*time.Second, "the shutdown response", response("shutdown"))
}

func TestConfigUnavailable(t *testing.T) {
	h := newHarness(t, testkit.Script{Delay: 5 * time.Millisecond})
	frame := h.request(map[string]any{"id": "n1", "type": "get_config"}, "get_config")
	if success, _ := frame["success"].(bool); success {
		t.Fatalf("get_config without a store succeeded: %v", frame)
	}
	if text, _ := frame["error"].(string); !strings.Contains(text, core.ErrRPCNoSettings.Error()) {
		t.Fatalf("get_config error = %q", frame["error"])
	}
	h.send(map[string]any{"id": "s1", "type": "shutdown"})
	h.wait(5*time.Second, "the shutdown response", response("shutdown"))
}
