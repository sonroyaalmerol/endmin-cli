package settings

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func TestClaudeOAuthRenewerIsRegistered(t *testing.T) {
	if renewers[spec.ProviderClaudeOAuth] == nil {
		t.Fatal("no renewer is registered for claude-oauth")
	}
}
