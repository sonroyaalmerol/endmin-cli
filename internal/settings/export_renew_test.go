package settings

import (
	"context"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/oauth"
)

// SetRenewer replaces how the sign-ins of a provider are renewed.
func SetRenewer(t *testing.T, provider string, renew func(context.Context, oauth.Grant) (oauth.Grant, error)) {
	was := renewers[provider]
	renewers[provider] = renew
	t.Cleanup(func() { renewers[provider] = was })
}
