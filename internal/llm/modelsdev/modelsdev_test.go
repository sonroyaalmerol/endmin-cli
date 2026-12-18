package modelsdev

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

const sample = `{
	"google": {"models": {
		"gemini-pro": {"name": "Gemini Pro", "tool_call": true, "modalities": {"input": ["text", "image"], "output": ["text"]},
			"limit": {"context": 1048576, "output": 65536}, "cost": {"input": 1.25, "output": 10, "cache_read": 0.31}},
		"imagen": {"name": "Imagen", "type": "image", "modalities": {"input": ["text"], "output": ["image"]}}
	}},
	"groq": {"models": {"whisper": {"name": "Whisper", "type": "transcription", "modalities": {"input": ["audio"], "output": ["text"]}}}},
	"somewhere-else": {"models": {"x": {"name": "X"}}}
}`

func TestTheCatalogIsKeptByEndminsNames(t *testing.T) {
	cat, err := Parse([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cat.Providers["somewhere-else"]; ok {
		t.Error("kept a provider endmin does not know")
	}
	m, ok := cat.Model("gemini", "models/gemini-pro")
	if !ok || m.Name != "Gemini Pro" || m.Context != 1048576 || !m.Chat || !m.Vision || !m.Tools {
		t.Errorf("gemini-pro = %+v, %v", m, ok)
	}
	if got := cat.Chat("gemini"); !slices.Equal(got, []string{"gemini-pro"}) {
		t.Errorf("chat models of gemini: %v", got)
	}
	if got := cat.Chat("groq"); len(got) != 0 {
		t.Errorf("a transcription model talks: %v", got)
	}
	info, ok := cat.Info("gemini", "gemini-pro")
	if !ok || info.CostIn != 1.25 || info.CacheRead != 0.31 || info.MaxTokens != 65536 {
		t.Errorf("info = %+v", info)
	}
	if m, ok := cat.Key("gemini/gemini-pro"); !ok || m.Output != 65536 {
		t.Errorf("by key: %+v, %v", m, ok)
	}
}

func TestTheBuiltInSnapshotReads(t *testing.T) {
	cat := builtIn()
	if cat.Fetched.IsZero() || len(cat.Chat("anthropic")) == 0 {
		t.Fatalf("the snapshot has nothing of Anthropic, fetched %v", cat.Fetched)
	}
	if got := cat.Chat("claude-oauth"); !slices.Equal(got, cat.Chat("anthropic")) {
		t.Fatalf("chat models of claude-oauth = %v, want Anthropic's %v", got, cat.Chat("anthropic"))
	}
}

func TestClaudeOAuthTakesAnthropicsModelsAndPrices(t *testing.T) {
	const anthropic = `{"anthropic": {"models": {
		"claude-sonnet-4-5": {"name": "Claude Sonnet 4.5", "tool_call": true, "modalities": {"input": ["text", "image"], "output": ["text"]},
			"limit": {"context": 200000, "output": 64000}, "cost": {"input": 3, "output": 15, "cache_read": 0.3, "cache_write": 3.75}}
	}}}`
	cat, err := Parse([]byte(anthropic))
	if err != nil {
		t.Fatal(err)
	}
	if got := cat.Chat("claude-oauth"); !slices.Equal(got, []string{"claude-sonnet-4-5"}) {
		t.Fatalf("chat models of claude-oauth = %v, want the anthropic catalog", got)
	}
	info, ok := cat.Info("claude-oauth", "claude-sonnet-4-5")
	if !ok || info.CostIn != 3 || info.CostOut != 15 || info.CacheRead != 0.3 || info.MaxTokens != 64000 {
		t.Fatalf("info of claude-oauth = %+v, %v, want Anthropic's prices", info, ok)
	}
}

func TestAFresherCopyWins(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models-dev.json")
	fresh := Catalog{Fetched: time.Now().Add(time.Hour), Providers: map[string]map[string]Model{"groq": {"fast": {Name: "Fast", Chat: true}}}}
	raw, _ := json.Marshal(fresh)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { Use("") })
	Use(path)
	if m, ok := Default().Model("groq", "fast"); !ok || m.Name != "Fast" {
		t.Errorf("the fresher copy is not used: %+v", m)
	}
	stale := Catalog{Fetched: time.Unix(0, 0), Providers: fresh.Providers}
	raw, _ = json.Marshal(stale)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	Use(path)
	if _, ok := Default().Model("groq", "fast"); ok {
		t.Error("a copy older than the snapshot is used")
	}
}
