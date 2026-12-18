package anthropic

import (
	"testing"
)

func TestLearnVersionFloorIsMonotonic(t *testing.T) {
	t.Cleanup(resetVersionFloor)
	resetVersionFloor()
	LearnVersionFloor("2.1.400")
	LearnVersionFloor("2.1.399")
	LearnVersionFloor("2.1.400")
	LearnVersionFloor("nope")
	LearnVersionFloor("2.1")
	if got := learnedVersionFloor(); got != "2.1.400" {
		t.Fatalf("floor = %q, want 2.1.400: lower, equal and invalid versions must not change it", got)
	}
	LearnVersionFloor("2.2.0")
	if got := learnedVersionFloor(); got != "2.2.0" {
		t.Fatalf("floor = %q, want 2.2.0: a higher version must raise it", got)
	}
}

func TestClaudeCodeVersionDefaultsToLearnedFloor(t *testing.T) {
	t.Cleanup(resetVersionFloor)
	resetVersionFloor()
	t.Setenv(ClaudeCodeVersionEnv, "")
	t.Setenv("PI_ANTHROPIC_AUTH_CLAUDE_CODE_VERSION", "")
	LearnVersionFloor(DefaultClaudeCodeVersion)
	if got := ClaudeCodeVersion(); got != DefaultClaudeCodeVersion {
		t.Fatalf("ClaudeCodeVersion() = %q, want the default %q when the floor is not higher", got, DefaultClaudeCodeVersion)
	}
	LearnVersionFloor("99.0.1")
	if got := ClaudeCodeVersion(); got != "99.0.1" {
		t.Fatalf("ClaudeCodeVersion() = %q, want the learned floor 99.0.1 over the default", got)
	}
}

func TestClaudeCodeVersionEnvOverridesLearnedFloor(t *testing.T) {
	t.Cleanup(resetVersionFloor)
	resetVersionFloor()
	LearnVersionFloor("2.1.500")
	t.Setenv(ClaudeCodeVersionEnv, "2.1.322")
	if got := ClaudeCodeVersion(); got != "2.1.322" {
		t.Fatalf("ClaudeCodeVersion() = %q, want the env override 2.1.322 even below the learned floor", got)
	}
}

func TestVersionRejectionMatchesAnthropicErrorShape(t *testing.T) {
	body := []byte(`{"type":"error","error":{"type":"invalid_request_error","message":"Claude Code 2.1.260 does not support this model; version 2.1.280 or newer is required. Please upgrade.","details":{"error_code":"claude_code_version_too_old"}},"request_id":"req_1"}`)
	floor, ok := VersionRejection(body)
	if !ok || floor != "2.1.280" {
		t.Fatalf("VersionRejection = (%q, %v), want (2.1.280, true) from the error details", floor, ok)
	}
}

func TestVersionRejectionIgnoresOtherErrors(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"other error code", `{"error":{"message":"version 2.1.280 or newer is required","details":{"error_code":"invalid_request"}}}`},
		{"missing details", `{"error":{"message":"version 2.1.280 or newer is required"}}`},
		{"unrelated message", `{"error":{"message":"model not found","details":{"error_code":"claude_code_version_too_old"}}}`},
		{"empty body", ``},
	}
	for _, tc := range cases {
		if floor, ok := VersionRejection([]byte(tc.body)); ok {
			t.Fatalf("%s: VersionRejection = (%q, true), want a refusal not to match", tc.name, floor)
		}
	}
}

func TestVersionRejectionFallsBackToRawBody(t *testing.T) {
	body := []byte(`upstream gateway: {"error":{"details":{"error_code":"claude_code_version_too_old"},"message":"version 2.1.281 or newer is required"`)
	floor, ok := VersionRejection(body)
	if !ok || floor != "2.1.281" {
		t.Fatalf("VersionRejection = (%q, %v), want (2.1.281, true) from the raw fallback", floor, ok)
	}
}

func TestVersionRejectionRawFallbackNeedsParseableVersion(t *testing.T) {
	body := []byte(`upstream gateway: claude_code_version_too_old without a version`)
	if floor, ok := VersionRejection(body); ok {
		t.Fatalf("VersionRejection = (%q, true), want ok false when the raw body names no required version", floor)
	}
}
