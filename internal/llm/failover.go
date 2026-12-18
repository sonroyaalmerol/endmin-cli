package llm

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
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
	quotaFailureRe        = regexp.MustCompile(`(?i)\b(?:402|quota|rate[- ]limit(?:ed)?|resource[_ -]exhausted|insufficient balance|no resource package|usage limit)\b`)

	noKeyTextRe         = regexp.MustCompile(`(?i)\bno (?:api[ _-]?)?(?:key|token|credential)\b|\bmissing (?:api[ _-]?)?(?:key|token|credential)\b|\bcredential(?:s)? (?:missing|unavailable|not configured)\b|\bkey (?:is )?not configured\b|\bnot authenticated\b`)
	authTextRe          = regexp.MustCompile(`(?i)\b(?:401|403)\b|\bunauthori[sz]ed\b|\bforbidden\b|\bauthentication\b|\binvalid (?:api[ _-]?)?key\b|\bincorrect (?:api[ _-]?)?key\b`)
	quotaTextRe         = regexp.MustCompile(`(?i)\b(?:402|quota|insufficient balance|resource[_ -]exhausted|no resource package|payment required|credit balance|usage limit)\b`)
	resetsInRe          = regexp.MustCompile(`(?i)\bresets? in ((?:\d+h)?(?:\d+m)?(?:\d+(?:\.\d+)?s)?)\b`)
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
	case errors.Is(err, ErrStreamIdle), errors.Is(err, ErrStreamIncomplete):
		return FailoverProvider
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

// FailoverResetIn is how long a failure says to wait, such as agy's "Resets in
// 4h20m21s"; zero when it does not say.
func FailoverResetIn(text string) time.Duration {
	match := resetsInRe.FindStringSubmatch(text)
	if match == nil || match[1] == "" {
		return 0
	}
	wait, err := time.ParseDuration(match[1])
	if err != nil || wait < 0 {
		return 0
	}
	return wait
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

type FailoverRunnable func(model string) (bool, string)

type FailoverAttempt struct {
	Model  string
	Reason string
}

type FailoverExhaustedError struct {
	Slot     string
	Attempts []FailoverAttempt
}

func (e *FailoverExhaustedError) Error() string {
	if e == nil {
		return ""
	}
	prefix := "all models exhausted"
	if e.Slot != "" {
		prefix = e.Slot + ": all models exhausted"
	}
	detail := FailoverFmtAttempts(e.Attempts)
	if detail == "" {
		return prefix
	}
	return prefix + " - " + detail
}

type FailoverWalkOptions struct {
	Slot     string
	List     []string
	Runnable FailoverRunnable
	Ledger   *FailoverLedger
	Try      func(model string) error
	OnSkip   func(model, reason string)
	// Metrics receives a failover record when the walk advances past a model;
	// nil discards them.
	Metrics metrics.Recorder
}

func FailoverWalk(ctx context.Context, o FailoverWalkOptions) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if o.Try == nil {
		return "", errors.New("failover: no walk function")
	}
	recorder := metrics.OrNop(o.Metrics)
	seen := make(map[string]bool, len(o.List))
	attempts := make([]FailoverAttempt, 0, len(o.List))
	for _, model := range o.List {
		if model == "" || seen[model] {
			continue
		}
		seen[model] = true
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if reason := skipReason(model, o); reason != "" {
			attempts = append(attempts, FailoverAttempt{Model: model, Reason: reason})
			notifySkip(o.OnSkip, model, reason)
			recordFailover(ctx, recorder, o.List, seen, model, reason)
			continue
		}
		err := o.Try(model)
		if err == nil {
			return model, nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}
		kind := FailoverClassify(err)
		if kind == FailoverNone {
			return "", err
		}
		reason := FailoverLabel(kind)
		if reason == "" {
			reason = err.Error()
		}
		o.Ledger.Mark(model, kind, FailoverResetIn(err.Error()))
		attempts = append(attempts, FailoverAttempt{Model: model, Reason: reason})
		notifySkip(o.OnSkip, model, reason)
		recordFailover(ctx, recorder, o.List, seen, model, reason)
	}
	return "", &FailoverExhaustedError{Slot: o.Slot, Attempts: attempts}
}

// recordFailover reports the switch from a failed model to the next candidate
// the walk will try. A model with no candidate after it is not a failover.
func recordFailover(ctx context.Context, recorder metrics.Recorder, list []string, seen map[string]bool, from, reason string) {
	next, ok := nextCandidate(list, seen, from)
	if !ok {
		return
	}
	fromProvider, fromModel := metrics.SplitModelRef(from)
	toProvider, toModel := metrics.SplitModelRef(next)
	recorder.RecordFailover(ctx, metrics.FailoverRecord{
		FromProvider: fromProvider,
		FromModel:    fromModel,
		ToProvider:   toProvider,
		ToModel:      toModel,
		Reason:       reason,
	})
}

func nextCandidate(list []string, seen map[string]bool, after string) (string, bool) {
	passed := false
	for _, model := range list {
		if model == after {
			passed = true
			continue
		}
		if !passed || model == "" || seen[model] {
			continue
		}
		return model, true
	}
	return "", false
}

func skipReason(model string, o FailoverWalkOptions) string {
	if o.Runnable != nil {
		if ok, reason := o.Runnable(model); !ok {
			if reason == "" {
				reason = FailoverLabelUnavailableText
			}
			return reason
		}
	}
	if ok, reason := o.Ledger.Usable(model); !ok {
		if reason == "" {
			reason = FailoverLabelUnavailableText
		}
		return reason
	}
	return ""
}

func notifySkip(onSkip func(model, reason string), model, reason string) {
	if onSkip != nil {
		onSkip(model, reason)
	}
}

const (
	FailoverRateLimitCooldown = 60 * time.Second
	FailoverProviderCooldown  = 30 * time.Second
)

type FailoverLedger struct {
	mu      sync.Mutex
	now     func() time.Time
	entries map[string]entry
}

type entry struct {
	dead   bool
	until  time.Time
	reason string
}

func NewFailoverLedger(now func() time.Time) *FailoverLedger {
	if now == nil {
		now = time.Now
	}
	return &FailoverLedger{now: now, entries: make(map[string]entry)}
}

func (l *FailoverLedger) Mark(model string, kind FailoverKind, retryAfter time.Duration) {
	if l == nil || model == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.entries == nil {
		l.entries = make(map[string]entry)
	}
	e := entry{reason: FailoverLabel(kind)}
	switch kind {
	case FailoverNoKey, FailoverAuth, FailoverRejected:
		e.dead = true
	case FailoverRateLimit, FailoverQuota:
		if retryAfter <= 0 {
			retryAfter = FailoverRateLimitCooldown
		}
		e.until = l.now().Add(retryAfter)
	case FailoverProvider:
		e.until = l.now().Add(FailoverProviderCooldown)
	default:
		return
	}
	if prior, ok := l.entries[model]; ok && prior.dead {
		return
	}
	l.entries[model] = e
}

func (l *FailoverLedger) Usable(model string) (bool, string) {
	if l == nil {
		return true, ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[model]
	if !ok {
		return true, ""
	}
	if e.dead {
		return false, e.reason
	}
	if !e.until.IsZero() && l.now().Before(e.until) {
		return false, e.reason
	}
	return true, ""
}

func (l *FailoverLedger) Dead(model string) bool {
	ok, _ := l.Usable(model)
	return !ok
}
