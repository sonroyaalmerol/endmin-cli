package llm

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

type FailoverKind int

const (
	FailoverNone FailoverKind = iota
	FailoverNoKey
	FailoverAuth
	FailoverRateLimit
	FailoverQuota
	FailoverProvider
	FailoverRejected
	FailoverStartFailed
	FailoverUnavailable
	FailoverRequestRejected
)

const (
	FailoverLabelNoKeyText       = "no API key"
	FailoverLabelAuthText        = "authentication failed"
	FailoverLabelRateLimitText   = "rate limited"
	FailoverLabelQuotaText       = "quota exhausted"
	FailoverLabelProviderText    = "provider unavailable"
	FailoverLabelRejectedText    = "model rejected"
	FailoverLabelStartFailedText = "session start failed"
	FailoverLabelUnavailableText = "model unavailable"

	FailoverLabelRequestRejectedText = "request rejected"
)

var (
	availabilityFailureRe = regexp.MustCompile(`(?i)\b(?:401|402|403|404|408|429|50[0234]|quota|rate[- ]limit(?:ed)?|resource[_ -]exhausted|insufficient balance|no resource package|model (?:not found|unavailable)|authentication|unauthori[sz]ed|service unavailable|timed? ?out|connection (?:closed|refused|reset))\b`)
	quotaFailureRe        = regexp.MustCompile(`(?i)\b(?:402|quota|rate[- ]limit(?:ed)?|resource[_ -]exhausted|insufficient balance|no resource package)\b`)

	noKeyTextRe         = regexp.MustCompile(`(?i)\bno (?:api[ _-]?)?(?:key|token|credential)\b|\bmissing (?:api[ _-]?)?(?:key|token|credential)\b|\bcredential(?:s)? (?:missing|unavailable|not configured)\b|\bkey (?:is )?not configured\b|\bnot authenticated\b`)
	authTextRe          = regexp.MustCompile(`(?i)\b(?:401|403)\b|\bunauthori[sz]ed\b|\bforbidden\b|\bauthentication\b|\binvalid (?:api[ _-]?)?key\b|\bincorrect (?:api[ _-]?)?key\b`)
	quotaTextRe         = regexp.MustCompile(`(?i)\b(?:402|quota|insufficient balance|resource[_ -]exhausted|no resource package|payment required|credit balance)\b`)
	rateLimitTextRe     = regexp.MustCompile(`(?i)\b429\b|\brate[- ]limit(?:ed|ing)?\b|\btoo many requests\b|\bthrottl`)
	rejectTextRe        = regexp.MustCompile(`(?i)\bmodel not found\b|\bmodel (?:is )?unavailable\b|\bmodel .* not (?:found|supported|available)\b|\bnot available on\b[^\n]*\bplan\b`)
	requestRejectTextRe = regexp.MustCompile(`(?i)\bcontext length\b|\bmaximum context length\b|\bcontext_length_exceeded\b|\bmax[ _-]tokens\b|\binvalid[_ ]params\b|\bdoes not support\b|\bunsupported\b`)
	contextOverflowRE   = regexp.MustCompile(`(?i)context[_ ]length[_ ]exceeded|\bmaximum context length\b|\bcontext length\b|\bprompt (?:is too long|too long)\b|\btoo many (?:input )?tokens\b|\bexceeds? the (?:model'?s? )?(?:maximum )?context\b`)
	overloadTextRe      = regexp.MustCompile(`(?i)\b(?:500|502|503|504|529)\b|\boverloaded?\b|\bserver[_ ]overloaded\b|\btemporarily unavailable\b|\bservice unavailable\b|\btry again later\b|\bcapacity\b|\btimed? ?out\b|\bconnection (?:closed|refused|reset)\b`)
)

func FailoverClassify(err error) FailoverKind {
	if err == nil {
		return FailoverNone
	}
	var marked *FailoverKindError
	if errors.As(err, &marked) && marked.Kind != FailoverNone {
		return marked.Kind
	}
	switch {
	case errors.Is(err, ErrNoKey):
		return FailoverNoKey
	case errors.Is(err, ErrAuth):
		return FailoverAuth
	}
	var httpErr *HTTPError
	if errors.As(err, &httpErr) {
		if kind := statusKind(httpErr.Status); kind != FailoverNone {
			return kind
		}
		if httpErr.Status == 400 || httpErr.Status == 422 {
			if kind := FailoverClassifyText(err.Error()); kind != FailoverNone {
				return kind
			}
			return FailoverRequestRejected
		}
	}
	if errors.Is(err, ErrProviderError) {
		return FailoverProvider
	}
	return FailoverClassifyText(err.Error())
}

func FailoverClassifyText(text string) FailoverKind {
	if strings.TrimSpace(text) == "" {
		return FailoverNone
	}
	switch {
	case noKeyTextRe.MatchString(text):
		return FailoverNoKey
	case authTextRe.MatchString(text):
		return FailoverAuth
	case quotaTextRe.MatchString(text):
		return FailoverQuota
	case rateLimitTextRe.MatchString(text):
		return FailoverRateLimit
	case rejectTextRe.MatchString(text):
		return FailoverRejected
	case requestRejectTextRe.MatchString(text):
		return FailoverRequestRejected
	case overloadTextRe.MatchString(text):
		return FailoverProvider
	case availabilityFailureRe.MatchString(text):
		return FailoverProvider
	}
	return FailoverNone
}

type FailoverKindError struct {
	Kind FailoverKind
	Err  error
}

func (e *FailoverKindError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err == nil {
		return FailoverLabel(e.Kind)
	}
	return e.Err.Error()
}

func (e *FailoverKindError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// IsContextOverflow reports whether an error says the prompt itself blew the
// model's context window. That is our own prompt's fault rather than a sign the
// model is unavailable, so the caller can compact and retry the same model
// instead of benching it.
func FailoverIsContextOverflow(err error) bool {
	if err == nil {
		return false
	}
	return contextOverflowRE.MatchString(err.Error())
}

func FailoverWith(kind FailoverKind, err error) error {
	if err == nil {
		return nil
	}
	return &FailoverKindError{Kind: kind, Err: err}
}

func statusKind(status int) FailoverKind {
	switch {
	case status == 401 || status == 403:
		return FailoverAuth
	case status == 402:
		return FailoverQuota
	case status == 429:
		return FailoverRateLimit
	case status == 404:
		return FailoverRejected
	case status == 408 || status == 409 || status == 425:
		return FailoverProvider
	case status >= 500:
		return FailoverProvider
	}
	return FailoverNone
}

func FailoverLabel(kind FailoverKind) string {
	switch kind {
	case FailoverNoKey:
		return FailoverLabelNoKeyText
	case FailoverAuth:
		return FailoverLabelAuthText
	case FailoverRateLimit:
		return FailoverLabelRateLimitText
	case FailoverQuota:
		return FailoverLabelQuotaText
	case FailoverProvider:
		return FailoverLabelProviderText
	case FailoverRejected:
		return FailoverLabelRejectedText
	case FailoverStartFailed:
		return FailoverLabelStartFailedText
	case FailoverUnavailable:
		return FailoverLabelUnavailableText
	case FailoverRequestRejected:
		return FailoverLabelRequestRejectedText
	}
	return ""
}

func FailoverQuotaFailure(text string) bool {
	return quotaFailureRe.MatchString(text)
}

func FailoverFmtAttempts(attempts []FailoverAttempt) string {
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
