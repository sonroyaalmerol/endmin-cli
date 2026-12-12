package availability

import (
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

const (
	WaitOption     = "Wait — do not send a request"
	OptionLabelFmt = "%s — %s"

	LabelQuotaExhausted      = "quota exhausted"
	LabelProviderUnavailable = "provider unavailable"

	DetailModelOrCredentialUnavailable = "model or credential unavailable"
	DetailModelsUnavailable            = "the harness could not list its models"
	DetailQuotaUnmetered               = "quota not metered"
	DetailQuotaMeterUnavailable        = "quota meter unavailable"
	DetailWaitingQuotaRecheck          = "waiting for quota recheck"

	SelectReplacementFmt = "%s: %s unavailable (%s). Choose a temporary replacement."
	NotifyRestoredFmt    = "%s: restored %s"

	UnconfiguredPrimary          = "primary/unconfigured"
	FailureNoActiveModel         = "no active model"
	NotifyActivateFailedFmt      = "Could not activate %s; no request was sent."
	NotifyUsingFutureTurnsFmt    = "Using %s for future turns. The failed prompt was not resent."
	NotifyNoPrimaryPromptNotSent = "No primary model selected; the prompt was not sent."
	CmdModelReplacementClearDesc = "Clear a temporary model replacement for a worker role"
	NotifyClearedOverrideFmt     = "Cleared the %s override. Use /model to change an already active primary model."
)

func OptionLabelText(key, detail string) string {
	return fmt.Sprintf(OptionLabelFmt, key, detail)
}

func SelectReplacementTitle(r role.Role, failed, failure string) string {
	return fmt.Sprintf(SelectReplacementFmt, r, failed, failure)
}

func RestoredText(r role.Role, original string) string {
	return fmt.Sprintf(NotifyRestoredFmt, r, original)
}

func ActivateFailedText(key string) string {
	return fmt.Sprintf(NotifyActivateFailedFmt, key)
}

func UsingFutureTurnsText(selected string) string {
	return fmt.Sprintf(NotifyUsingFutureTurnsFmt, selected)
}

func ClearedOverrideText(r role.Role) string {
	return fmt.Sprintf(NotifyClearedOverrideFmt, r)
}

func UsageReplacementClearText() string {
	names := make([]string, 0, len(role.Replaceable()))
	for _, r := range role.Replaceable() {
		names = append(names, r.String())
	}
	return "Usage: /model-replacement-clear " + strings.Join(names, "|")
}

const (
	DefaultGLMURL  = "https://api.z.ai/api/monitor/usage/quota/limit"
	DefaultMimoURL = "https://ollama.com/api/balance"
	DefaultGoURL   = "https://opencode.ai/inference/go/v1/usage"

	ProviderZAI        = "zai"
	ProviderOllama     = "ollama-cloud"
	ProviderOpenCodeGo = "opencode-go"

	GeminiModelsGroup = "Gemini Models"

	DetailNoCredential          = "no credential"
	DetailQuotaHTTPFmt          = "quota check returned HTTP %d"
	DetailQuotaUnknown          = "quota unknown"
	DetailIncludedHeadroomFmt   = "%d%% included headroom"
	DetailProviderCheckFmt      = "%s quota check unavailable"
	DetailGeminiRemainingFmt    = "%d%% Gemini quota remaining"
	DetailQuotaCheckUnavailable = "quota check unavailable"
	DetailQuotaUnverified       = "quota could not be verified"
	DetailAntigravityDisabled   = "antigravity is disabled on this server"
)

func QuotaHTTPText(status int) string {
	return fmt.Sprintf(DetailQuotaHTTPFmt, status)
}

func IncludedHeadroomText(pct int) string {
	return fmt.Sprintf(DetailIncludedHeadroomFmt, pct)
}

func ProviderCheckUnavailableText(provider string) string {
	return fmt.Sprintf(DetailProviderCheckFmt, provider)
}

func GeminiRemainingText(pct int) string {
	return fmt.Sprintf(DetailGeminiRemainingFmt, pct)
}
