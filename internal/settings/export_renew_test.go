package settings

import (
	"context"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/cloudflare"
)

// SetRenewer replaces how the sign-ins of a provider are renewed.
func SetRenewer(t *testing.T, provider string, renew func(context.Context, cloudflare.Grant) (cloudflare.Grant, error)) {
	was := renewers[provider]
	renewers[provider] = renew
	t.Cleanup(func() { renewers[provider] = was })
}
