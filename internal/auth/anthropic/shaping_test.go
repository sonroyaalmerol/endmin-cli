package anthropic_test

import (
	"net/http"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/auth/anthropic"
)

func TestIsOAuthTokenGatesOnTokenPrefix(t *testing.T) {
	if !anthropic.IsOAuthToken("sk-ant-oat01-abc") {
		t.Fatal(`IsOAuthToken("sk-ant-oat01-abc") = false, want true`)
	}
	if anthropic.IsOAuthToken("sk-ant-api03-abc") {
		t.Fatal(`IsOAuthToken("sk-ant-api03-abc") = true, want false for an API key`)
	}
}

func TestClaudeCodeVersionResolvesEnvPrecedence(t *testing.T) {
	cases := []struct {
		name     string
		endmin   string
		pi       string
		expected string
	}{
		{"endmin wins over pi", "2.1.400", "2.1.399", "2.1.400"},
		{"pi used when endmin unset", "", "2.1.399", "2.1.399"},
		{"invalid endmin falls through to pi", "nope", "2.1.399", "2.1.399"},
		{"invalid values ignored", "2.1", "v2.1.399", anthropic.DefaultClaudeCodeVersion},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ENDMIN_ANTHROPIC_CLAUDE_CODE_VERSION", tc.endmin)
			t.Setenv("PI_ANTHROPIC_AUTH_CLAUDE_CODE_VERSION", tc.pi)
			if got := anthropic.ClaudeCodeVersion(); got != tc.expected {
				t.Fatalf("ClaudeCodeVersion() = %q, want %q", got, tc.expected)
			}
		})
	}
}

func TestApplyOAuthHeadersShapesClaudeCodeRequest(t *testing.T) {
	h := http.Header{}
	h.Set("x-api-key", "old")
	anthropic.ApplyOAuthHeaders(h, "sk-ant-oat01-abc", "2.1.323", false)
	if got := h.Get("Authorization"); got != "Bearer sk-ant-oat01-abc" {
		t.Fatalf("Authorization = %q, want Bearer token", got)
	}
	if got := h.Get("x-api-key"); got != "" {
		t.Fatalf("x-api-key = %q, want it removed for an OAuth token", got)
	}
	if got := h.Get("anthropic-version"); got != "2023-06-01" {
		t.Fatalf("anthropic-version = %q, want 2023-06-01", got)
	}
	if got := h.Get("User-Agent"); got != "claude-cli/2.1.323" {
		t.Fatalf("User-Agent = %q, want claude-cli/2.1.323", got)
	}
	if got := h.Get("x-app"); got != "cli" {
		t.Fatalf("x-app = %q, want cli", got)
	}
	if got := h.Get("anthropic-beta"); got != "claude-code-20250219,oauth-2025-04-20" {
		t.Fatalf("anthropic-beta = %q, want base OAuth betas", got)
	}
}

func TestApplyOAuthHeadersKeepsExistingAndLongCacheBetas(t *testing.T) {
	h := http.Header{}
	h.Set("anthropic-beta", "extended-cache-ttl-2025-04-11,other-beta")
	anthropic.ApplyOAuthHeaders(h, "sk-ant-oat01-abc", "2.1.323", true)
	want := "claude-code-20250219,oauth-2025-04-20,extended-cache-ttl-2025-04-11,other-beta"
	if got := h.Get("anthropic-beta"); got != want {
		t.Fatalf("anthropic-beta = %q, want %q with no duplicate cache beta", got, want)
	}
}

func TestApplyOAuthHeadersKeepsExistingBetaWithoutCacheLong(t *testing.T) {
	h := http.Header{}
	h.Set("anthropic-beta", "other-beta")
	anthropic.ApplyOAuthHeaders(h, "sk-ant-oat01-abc", "2.1.323", false)
	want := "claude-code-20250219,oauth-2025-04-20,other-beta"
	if got := h.Get("anthropic-beta"); got != want {
		t.Fatalf("anthropic-beta = %q, want %q keeping the existing beta", got, want)
	}
}

func TestBillingHeaderGoldenVectors(t *testing.T) {
	cases := []struct {
		text    string
		version string
		want    string
	}{
		{"hello", "2.1.323", "x-anthropic-billing-header: cc_version=2.1.323.f6b; cc_entrypoint=sdk-cli; cch=2cf24;"},
		{"Please inspect the repository.", "2.1.323", "x-anthropic-billing-header: cc_version=2.1.323.01b; cc_entrypoint=sdk-cli; cch=28739;"},
		{"hi", "2.1.280", "x-anthropic-billing-header: cc_version=2.1.280.d7b; cc_entrypoint=sdk-cli; cch=8f434;"},
		{"", "2.1.323", ""},
	}
	for _, tc := range cases {
		if got := anthropic.BillingHeader(tc.version, tc.text); got != tc.want {
			t.Fatalf("BillingHeader(%q, %q) = %q, want %q", tc.version, tc.text, got, tc.want)
		}
	}
}
