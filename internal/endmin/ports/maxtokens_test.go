package ports

import (
	"context"
	"testing"
)

type plainModels struct{}

func (plainModels) Current() *Current { return nil }

func (plainModels) Find(provider, id string) (ModelRef, bool) { return ModelRef{}, false }

func (plainModels) SetModel(ModelRef) bool { return false }

func (plainModels) SetThinking(string) {}

func (plainModels) APIKey(context.Context, string) (string, error) { return "", nil }

func (plainModels) Available(context.Context) ([]Model, error) { return nil, nil }

func (plainModels) Complete(context.Context, CompleteRequest) (CompleteResponse, error) {
	return CompleteResponse{}, nil
}

type infoModels struct {
	plainModels
	info func() (ModelInfo, bool)
}

func (m infoModels) Info(string, string) (ModelInfo, bool) { return m.info() }

var (
	_ Models      = plainModels{}
	_ Models      = infoModels{}
	_ ModelInfoer = infoModels{}
)

func TestCapMaxTokens(t *testing.T) {
	var plain Models = plainModels{}
	if _, ok := plain.(ModelInfoer); ok {
		t.Fatal("plainModels must not implement ModelInfoer")
	}
	report := func(info ModelInfo, ok bool) Models {
		return infoModels{info: func() (ModelInfo, bool) { return info, ok }}
	}
	for _, tc := range []struct {
		name   string
		models Models
		want   int
	}{
		{"nil models", nil, 6144},
		{"no info", plain, 6144},
		{"info not ok", report(ModelInfo{MaxTokens: 1000}, false), 6144},
		{"zero limit", report(ModelInfo{}, true), 6144},
		{"smaller limit", report(ModelInfo{MaxTokens: 1000}, true), 1000},
		{"larger limit", report(ModelInfo{MaxTokens: 100000}, true), 6144},
		{"context window smaller", report(ModelInfo{ContextWindow: 2048}, true), 2048},
		{"context window larger", report(ModelInfo{ContextWindow: 200000}, true), 6144},
		{"zero max tokens keeps the window", report(ModelInfo{MaxTokens: 0, ContextWindow: 4096}, true), 4096},
		{"both bounds apply", report(ModelInfo{MaxTokens: 12000, ContextWindow: 4096}, true), 4096},
		{"negative bounds are ignored", report(ModelInfo{MaxTokens: -1, ContextWindow: -1}, true), 6144},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref := ModelRef{Provider: "zai", ID: "glm-5.4"}
			if got := CapMaxTokens(tc.models, ref, 6144); got != tc.want {
				t.Fatalf("CapMaxTokens(%T) = %d, want %d", tc.models, got, tc.want)
			}
		})
	}
}

func TestEstimateCost(t *testing.T) {
	info := ModelInfo{CostIn: 3, CostOut: 15, CacheRead: 0.3, CacheWrite: 3.75}
	for _, tc := range []struct {
		name                            string
		prompt, completion, read, write int64
		info                            ModelInfo
		want                            float64
	}{
		{name: "uncached prompt and completion", prompt: 1_000_000, completion: 1_000_000, info: info, want: 3 + 15},
		{name: "cache read is billed at its own rate", prompt: 1_000_000, read: 1_000_000, info: info, want: 0.3},
		{name: "cache write is billed at its own rate", prompt: 1_000_000, write: 1_000_000, info: info, want: 3.75},
		{name: "mixed prompt", prompt: 1_000_000, read: 400_000, write: 100_000, completion: 1_000, info: info,
			want: 0.5*3 + 0.4*0.3 + 0.1*3.75 + 0.001*15},
		{name: "a write rate of zero falls back to the input rate", prompt: 1_000_000, write: 1_000_000,
			info: ModelInfo{CostIn: 2, CostOut: 8}, want: 2},
		{name: "cache counts above the prompt are clamped", prompt: 100, read: 500, write: 500, info: info,
			want: 0.0001 * 0.3},
		{name: "negative counts are clamped to zero", prompt: -5, completion: -1, read: -9, info: info, want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.info.EstimateCost(tc.prompt, tc.completion, tc.read, tc.write)
			if diff := got - tc.want; diff > 1e-9 || diff < -1e-9 {
				t.Fatalf("EstimateCost = %v, want %v", got, tc.want)
			}
		})
	}
}
