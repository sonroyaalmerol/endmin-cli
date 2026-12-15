package acp_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func TestFlagsIncludeAgentProfile(t *testing.T) {
	cfg := acp.Config{
		AddDirs:   []string{"/tmp/one"},
		Agent:     "endmin",
		GeminiDir: "/tmp/agent/agy/gemini",
		LogFile:   "/tmp/agent/agy/logs/acp-run.log",
	}
	want := "acp --add-dir /tmp/one --agent endmin --gemini-dir /tmp/agent/agy/gemini --log-file /tmp/agent/agy/logs/acp-run.log"
	if got := strings.Join(cfg.Flags(), " "); got != want {
		t.Fatalf("flags = %q, want %q", got, want)
	}
	plain := acp.Config{}
	if got := strings.Join(plain.Flags(), " "); got != "acp" {
		t.Fatalf("empty flags = %q", got)
	}
}

func TestSpawnRejectsRelativePaths(t *testing.T) {
	tests := []struct {
		name string
		cfg  acp.Config
	}{
		{"gemini dir", acp.Config{GeminiDir: "relative/gemini"}},
		{"log file", acp.Config{LogFile: "logs/acp.log"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			starter := func(context.Context, acp.Config, []string) (io.ReadCloser, io.WriteCloser, acp.Command, error) {
				t.Fatal("starter must not be called")
				return nil, nil, nil, nil
			}
			tt.cfg.Starter = starter
			if _, err := acp.Spawn(context.Background(), tt.cfg); !errors.Is(err, acp.ErrRelativePath) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestNewSessionMetaCarriesSystemPrompt(t *testing.T) {
	params := acp.NewSessionParams{
		Cwd: "/tmp/work",
		Meta: &acp.SessionMeta{Antigravity: &acp.AntigravityMeta{
			SystemPrompt: &acp.SystemPromptMeta{Append: "be brief"},
		}},
	}
	data, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	want := `"_meta":{"antigravity":{"systemPrompt":{"append":"be brief"}}}`
	if !strings.Contains(string(data), want) {
		t.Fatalf("json = %s", data)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if _, ok := decoded["systemPrompt"]; ok {
		t.Fatalf("json has a top-level systemPrompt: %s", data)
	}
	empty, err := json.Marshal(acp.NewSessionParams{Cwd: "/tmp/work"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(empty), "_meta") {
		t.Fatalf("json = %s", empty)
	}
}

func TestAgentCapabilitiesSystemPromptAppend(t *testing.T) {
	tests := []struct {
		name string
		meta string
		want bool
	}{
		{"advertised", `{"antigravity":{"tier":true,"systemPrompt":{"append":true}}}`, true},
		{"string append", `{"antigravity":{"systemPrompt":{"append":"yes"}}}`, true},
		{"disabled", `{"antigravity":{"systemPrompt":{"append":false}}}`, false},
		{"missing append", `{"antigravity":{"systemPrompt":{}}}`, false},
		{"missing system prompt", `{"antigravity":{"tier":true}}`, false},
		{"missing antigravity", `{}`, false},
		{"empty", ``, false},
		{"invalid", `not json`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			caps := acp.AgentCapabilities{Meta: json.RawMessage(tt.meta)}
			if got := caps.SystemPromptAppend(); got != tt.want {
				t.Fatalf("SystemPromptAppend() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestInitializeSendsProtocolVersion(t *testing.T) {
	host := testkit.NewACPHost()
	process, err := acp.Spawn(context.Background(), acp.Config{
		Starter: host.Starter(),
		Handler: acp.ClientHandlers{},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := process.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	if _, err := process.Agent.Initialize(context.Background(), acp.InitializeParams{}); err != nil {
		t.Fatal(err)
	}
	params := host.Fake().InitializeParams()
	if params.ProtocolVersion != 1 {
		t.Fatalf("protocol version = %d, want 1", params.ProtocolVersion)
	}
	if params.ClientCapabilities.FS == nil || !params.ClientCapabilities.FS.ReadTextFile {
		t.Fatalf("capabilities = %+v", params.ClientCapabilities)
	}
}

func TestUsageUpdateMetaRoundTrip(t *testing.T) {
	raw := []byte(`{"sessionUpdate":"usage_update","used":16,"size":0,"_meta":{"promptTokens":11,"completionTokens":5}}`)
	var update acp.SessionUpdate
	if err := json.Unmarshal(raw, &update); err != nil {
		t.Fatal(err)
	}
	usage, ok := update.Usage()
	if !ok {
		t.Fatal("usage update did not decode")
	}
	if usage.Used != 16 || usage.Size != 0 || usage.Meta == nil || usage.Meta.PromptTokens != 11 || usage.Meta.CompletionTokens != 5 {
		t.Fatalf("usage = %+v", usage)
	}
	encoded, err := json.Marshal(usage)
	if err != nil {
		t.Fatal(err)
	}
	var decoded acp.UsageUpdate
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Used != usage.Used || decoded.Size != usage.Size || decoded.Meta == nil || *decoded.Meta != *usage.Meta {
		t.Fatalf("decoded usage = %+v, want %+v", decoded, usage)
	}
}

func TestCanResume(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		set  bool
		want bool
	}{
		{name: "absent"},
		{name: "null", raw: "null", set: true},
		{name: "spaced null", raw: " null ", set: true},
		{name: "empty object", raw: "{}", set: true, want: true},
		{name: "object", raw: `{"maxBytes":1}`, set: true, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			caps := acp.AgentCapabilities{}
			if tt.set {
				caps.SessionCapabilities.Resume = json.RawMessage(tt.raw)
			}
			if got := caps.CanResume(); got != tt.want {
				t.Fatalf("CanResume = %v, want %v", got, tt.want)
			}
		})
	}
}
