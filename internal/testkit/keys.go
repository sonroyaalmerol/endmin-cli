package testkit

import (
	"context"
	"encoding/base64"
	"fmt"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
)

// TestKey is a fixed API key for tests that only need a provider configured.
const TestKey = "test-secret"

// Keys is an API key source backed by a map; a provider without a non-empty
// entry has none configured.
type Keys map[string]string

func (k Keys) APIKey(_ context.Context, provider string) (string, error) {
	if key := k[provider]; key != "" {
		return key, nil
	}
	return "", fmt.Errorf("%w: %s", llm.ErrNoKey, provider)
}

// IDToken is an unsigned OpenID token that names email, as a sign-in returns.
func IDToken(email string) string {
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"email":"` + email + `"}`))
	return "eyJhbGciOiJub25lIn0." + payload + ".sig"
}

// AgySecret is a client secret the agy credential discovery takes for the
// published one.
const AgySecret = "GOCSPX-abcdefghijklmnopqrstuvwxyzAB"
