// Package anthropic shapes Anthropic OAuth requests to look like Claude Code
// the same way pi-anthropic-auth does. The API-key dialect stays untouched.
package anthropic

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// DefaultClaudeCodeVersion is the Claude Code release the billing header
// reports. It must be raised when Anthropic raises the minimum it accepts.
const DefaultClaudeCodeVersion = "2.1.323"

// IdentityPrompt is the system block Claude Code opens its system prompt with.
const IdentityPrompt = "You are Claude Code, Anthropic's official CLI for Claude."

const (
	betaClaudeCode       = "claude-code-20250219"
	betaOAuth            = "oauth-2025-04-20"
	betaExtendedCacheTTL = "extended-cache-ttl-2025-04-11"
	anthropicVersion     = "2023-06-01"
)

// billingHeaderSalt and billingHeaderPositions come from
// ~/pi-anthropic-auth/src/billing-header.ts: the suffix hashes a fixed salt,
// three characters sampled from the first user message, and the version.
const billingHeaderSalt = "59cf53e54c78"

var (
	billingHeaderPositions = []int{4, 7, 20}
	claudeCodeVersionRe    = regexp.MustCompile(`^\d+\.\d+\.\d+$`)
)

// IsOAuthToken reports whether an Anthropic credential is an OAuth access
// token rather than an API key.
func IsOAuthToken(key string) bool {
	return strings.Contains(key, "sk-ant-oat")
}

// ClaudeCodeVersion resolves the Claude Code version the billing header
// reports: the first valid X.Y.Z override wins outright, else the higher of
// DefaultClaudeCodeVersion and the floor Anthropic last demanded.
func ClaudeCodeVersion() string {
	for _, name := range []string{ClaudeCodeVersionEnv, "PI_ANTHROPIC_AUTH_CLAUDE_CODE_VERSION"} {
		if version := strings.TrimSpace(os.Getenv(name)); claudeCodeVersionRe.MatchString(version) {
			return version
		}
	}
	if floor := learnedVersionFloor(); base.CompareVersions(floor, DefaultClaudeCodeVersion) > 0 {
		return floor
	}
	return DefaultClaudeCodeVersion
}

// ApplyOAuthHeaders shapes an outgoing request as an OAuth (Claude
// subscription) call. Existing beta tokens on the header are kept, since the
// caller may have selected an extended cache window.
func ApplyOAuthHeaders(h http.Header, key, version string, cacheLong bool) {
	h.Set("Authorization", "Bearer "+key)
	h.Set("anthropic-version", anthropicVersion)
	h.Set("User-Agent", "claude-cli/"+version)
	h.Set("x-app", "cli")
	h.Del("x-api-key")
	betas := []string{betaClaudeCode, betaOAuth}
	for _, token := range strings.Split(h.Get("anthropic-beta"), ",") {
		if token = strings.TrimSpace(token); token != "" && !slices.Contains(betas, token) {
			betas = append(betas, token)
		}
	}
	if cacheLong && !slices.Contains(betas, betaExtendedCacheTTL) {
		betas = append(betas, betaExtendedCacheTTL)
	}
	h.Set("anthropic-beta", strings.Join(betas, ","))
}

// BillingHeader builds the x-anthropic-billing-header system block text from
// the first user message, following ~/pi-anthropic-auth/src/billing-header.ts.
// It returns "" when there is no first user text to hash against.
func BillingHeader(version, firstUserText string) string {
	if firstUserText == "" {
		return ""
	}
	cch := sha256Hex(firstUserText)[:5]
	units := utf16.Encode([]rune(firstUserText))
	sampled := make([]rune, 0, len(billingHeaderPositions))
	for _, index := range billingHeaderPositions {
		if index >= len(units) {
			sampled = append(sampled, '0')
			continue
		}
		// Encode as in JavaScript: a lone surrogate becomes U+FFFD.
		sampled = append(sampled, utf16.Decode(units[index : index+1])[0])
	}
	suffix := sha256Hex(billingHeaderSalt + string(sampled) + version)[:3]
	return "x-anthropic-billing-header: cc_version=" + version + "." + suffix + "; cc_entrypoint=sdk-cli; cch=" + cch + ";"
}

func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}
