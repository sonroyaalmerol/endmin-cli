package failover

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
)

type Kind int

const (
	None Kind = iota
	NoKey
	Auth
	RateLimit
	Quota
	Provider
	Rejected
	StartFailed
	Unavailable
	RequestRejected
)

const (
	LabelNoKeyText       = "no API key"
	LabelAuthText        = "authentication failed"
	LabelRateLimitText   = "rate limited"
	LabelQuotaText       = "quota exhausted"
	LabelProviderText    = "provider unavailable"
	LabelRejectedText    = "model rejected"
	LabelStartFailedText = "session start failed"
	LabelUnavailableText = "model unavailable"

	LabelRequestRejectedText = "request rejected"
)

var (
	availabilityFailureRe = regexp.MustCompile(`(?i)\b(?:401|402|403|404|408|429|50[0234]|quota|rate[- ]limit(?:ed)?|resource[_ -]exhausted|insufficient balance|no resource package|model (?:not found|unavailable)|authentication|unauthori[sz]ed|service unavailable|timed? ?out|connection (?:closed|refused|reset))\b`)
	quotaFailureRe        = regexp.MustCompile(`(?i)\b(?:402|quota|rate[- ]limit(?:ed)?|resource[_ -]exhausted|insufficient balance|no resource package)\b`)
	statusCodeRe          = regexp.MustCompile(`\b(?:401|402|403|404|408|429|50[0234])\b`)

	noKeyTextRe         = regexp.MustCompile(`(?i)\bno (?:api[ _-]?)?(?:key|token|credential)\b|\bmissing (?:api[ _-]?)?(?:key|token|credential)\b|\bcredential(?:s)? (?:missing|unavailable|not configured)\b|\bkey (?:is )?not configured\b|\bnot authenticated\b`)
	authTextRe          = regexp.MustCompile(`(?i)\b(?:401|403)\b|\bunauthori[sz]ed\b|\bforbidden\b|\bauthentication\b|\binvalid (?:api[ _-]?)?key\b|\bincorrect (?:api[ _-]?)?key\b`)
	quotaTextRe         = regexp.MustCompile(`(?i)\b(?:402|quota|insufficient balance|resource[_ -]exhausted|no resource package|payment required|credit balance)\b`)
	rateLimitTextRe     = regexp.MustCompile(`(?i)\b429\b|\brate[- ]limit(?:ed|ing)?\b|\btoo many requests\b|\bthrottl`)
	rejectTextRe        = regexp.MustCompile(`(?i)\bmodel not found\b|\bmodel (?:is )?unavailable\b|\bmodel .* not (?:found|supported|available)\b|\bnot available on\b[^\n]*\bplan\b`)
	requestRejectTextRe = regexp.MustCompile(`(?i)\bcontext length\b|\bmaximum context length\b|\bcontext_length_exceeded\b|\bmax[ _-]tokens\b|\binvalid[_ ]params\b|\bdoes not support\b|\bunsupported\b`)
	contextOverflowRE   = regexp.MustCompile(`(?i)context[_ ]length[_ ]exceeded|\bmaximum context length\b|\bcontext length\b|\bprompt (?:is too long|too long)\b|\btoo many (?:input )?tokens\b|\bexceeds? the (?:model'?s? )?(?:maximum )?context\b`)
	overloadTextRe      = regexp.MustCompile(`(?i)\b(?:500|502|503|504|529)\b|\boverloaded?\b|\bserver[_ ]overloaded\b|\btemporarily unavailable\b|\bservice unavailable\b|\btry again later\b|\bcapacity\b|\btimed? ?out\b|\bconnection (?:closed|refused|reset)\b`)
)

func Classify(err error) Kind {
	if err == nil {
		return None
	}
	var marked *KindError
	if errors.As(err, &marked) && marked.Kind != None {
		return marked.Kind
	}
	switch {
	case errors.Is(err, llm.ErrNoKey):
		return NoKey
	case errors.Is(err, llm.ErrAuth):
		return Auth
	}
	var httpErr *llm.HTTPError
	if errors.As(err, &httpErr) {
		if kind := statusKind(httpErr.Status); kind != None {
			return kind
		}
		if httpErr.Status == 400 || httpErr.Status == 422 {
			if kind := ClassifyText(err.Error()); kind != None {
				return kind
			}
			return RequestRejected
		}
	}
	if errors.Is(err, llm.ErrProviderError) {
		return Provider
	}
	return ClassifyText(err.Error())
}

func ClassifyText(text string) Kind {
	if strings.TrimSpace(text) == "" {
		return None
	}
	switch {
	case noKeyTextRe.MatchString(text):
		return NoKey
	case authTextRe.MatchString(text):
		return Auth
	case quotaTextRe.MatchString(text):
		return Quota
	case rateLimitTextRe.MatchString(text):
		return RateLimit
	case rejectTextRe.MatchString(text):
		return Rejected
	case requestRejectTextRe.MatchString(text):
		return RequestRejected
	case overloadTextRe.MatchString(text):
		return Provider
	case availabilityFailureRe.MatchString(text):
		return Provider
	}
	return None
}

type KindError struct {
	Kind Kind
	Err  error
}

func (e *KindError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err == nil {
		return Label(e.Kind)
	}
	return e.Err.Error()
}

func (e *KindError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// IsContextOverflow reports whether an error says the prompt itself blew the
// model's context window. That is our own prompt's fault rather than a sign the
// model is unavailable, so the caller can compact and retry the same model
// instead of benching it.
func IsContextOverflow(err error) bool {
	if err == nil {
		return false
	}
	return contextOverflowRE.MatchString(err.Error())
}

func With(kind Kind, err error) error {
	if err == nil {
		return nil
	}
	return &KindError{Kind: kind, Err: err}
}

func statusKind(status int) Kind {
	switch {
	case status == 401 || status == 403:
		return Auth
	case status == 402:
		return Quota
	case status == 429:
		return RateLimit
	case status == 404:
		return Rejected
	case status == 408 || status == 409 || status == 425:
		return Provider
	case status >= 500:
		return Provider
	}
	return None
}

func Label(kind Kind) string {
	switch kind {
	case NoKey:
		return LabelNoKeyText
	case Auth:
		return LabelAuthText
	case RateLimit:
		return LabelRateLimitText
	case Quota:
		return LabelQuotaText
	case Provider:
		return LabelProviderText
	case Rejected:
		return LabelRejectedText
	case StartFailed:
		return LabelStartFailedText
	case Unavailable:
		return LabelUnavailableText
	case RequestRejected:
		return LabelRequestRejectedText
	}
	return ""
}

func AvailabilityFailure(text string) bool {
	return availabilityFailureRe.MatchString(text)
}

func QuotaFailure(text string) bool {
	return quotaFailureRe.MatchString(text)
}

func FailureLabel(text string) string {
	if code := statusCodeRe.FindString(text); code != "" {
		return code
	}
	if QuotaFailure(text) {
		return LabelQuotaText
	}
	return LabelProviderText
}

func ProviderOf(key string) string {
	provider, _, _ := strings.Cut(key, "/")
	return provider
}

func FmtAttempts(attempts []Attempt) string {
	if len(attempts) == 0 {
		return ""
	}
	parts := make([]string, 0, len(attempts))
	for _, attempt := range attempts {
		if attempt.Reason == "" {
			parts = append(parts, attempt.Model)
			continue
		}
		parts = append(parts, fmt.Sprintf("%s: %s", attempt.Model, attempt.Reason))
	}
	return strings.Join(parts, "; ")
}
