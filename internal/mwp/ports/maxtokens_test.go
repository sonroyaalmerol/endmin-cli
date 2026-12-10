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
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref := ModelRef{Provider: "zai", ID: "glm-5.4"}
			if got := CapMaxTokens(tc.models, ref, 6144); got != tc.want {
				t.Fatalf("CapMaxTokens(%T) = %d, want %d", tc.models, got, tc.want)
			}
		})
	}
}
