// Package failover classifies model failures and walks a model chain past them.
package failover

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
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
	TimedOut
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
	LabelTimedOutText        = "timed out"
)

var (
	availabilityFailureRe = base.LazyRegexp(`(?i)\b(?:401|402|403|404|408|429|50[0234]|quota|rate[- ]limit(?:ed)?|resource[_ -]exhausted|insufficient balance|no resource package|model (?:not found|unavailable)|authentication|unauthori[sz]ed|service unavailable|timed? ?out|connection (?:closed|refused|reset))\b`)
	paymentRequiredRe     = base.LazyRegexp(`\b402\b`)

	noKeyTextRe         = base.LazyRegexp(`(?i)\bno (?:api[ _-]?)?(?:key|token|credential)\b|\bmissing (?:api[ _-]?)?(?:key|token|credential)\b|\bcredential(?:s)? (?:missing|unavailable|not configured)\b|\bkey (?:is )?not configured\b|\bnot authenticated\b`)
	authTextRe          = base.LazyRegexp(`(?i)\b(?:401|403)\b|\bunauthori[sz]ed\b|\bforbidden\b|\bauthentication\b|\binvalid (?:api[ _-]?)?key\b|\bincorrect (?:api[ _-]?)?key\b|\bupgrade_required\b`)
	regionRefusalTextRe = base.LazyRegexp(`(?i)\b` + llm.CodeModelRegionUnavailable + `\b`)
	policyRefusalTextRe = base.LazyRegexp(`(?i)\b(?:` + llm.CodeContentPolicyRefused + `|` + llm.CodeUpstreamRefused + `)\b`)
	quotaTextRe         = base.LazyRegexp(`(?i)\b(?:402|quota|insufficient balance|resource[_ -]exhausted|no resource package|payment required|credit balance|usage limit)\b`)
	rateLimitTextRe     = base.LazyRegexp(`(?i)\b429\b|\brate[- _]limit(?:ed|ing|_error)?\b|\btoo many requests\b|\bthrottl`)
	rejectTextRe        = base.LazyRegexp(`(?i)\bmodel not found\b|\bmodel (?:is )?unavailable\b|\bmodel .* not (?:found|supported|available)\b|\bnot available on\b[^\n]*\bplan\b`)
	requestRejectTextRe = base.LazyRegexp(`(?i)\bcontext length\b|\bmaximum context length\b|\bcontext_length_exceeded\b|\bmax[ _-]tokens\b|\binvalid[_ ]params\b|\bdoes not support\b|\bunsupported\b`)
	contextOverflowRE   = base.LazyRegexp(`(?i)context[_ ]length[_ ]exceeded|\bmaximum context length\b|\bcontext length\b|\bprompt (?:is too long|too long)\b|\btoo many (?:input )?tokens\b|\bexceeds? the (?:model'?s? )?(?:maximum )?context\b`)
	// runawayTextRe is a reply that ran on without end, as a model caught in
	// a loop writes; another model may well answer.
	runawayTextRe  = base.LazyRegexp(`(?i)\bresponse is larger than\b`)
	overloadTextRe = base.LazyRegexp(`(?i)\b(?:500|502|503|504|529)\b|\boverloaded?\b|\bserver[_ ]overloaded\b|\btemporarily unavailable\b|\bservice unavailable\b|\btry again later\b|\bcapacity\b|\btimed? ?out\b|\bconnection (?:closed|refused|reset)\b`)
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
	case errors.Is(err, llm.ErrStreamIdle), errors.Is(err, llm.ErrStreamIncomplete), errors.Is(err, llm.ErrResponseTooLarge):
		return Provider
	case errors.Is(err, llm.ErrAuth):
		return Auth
	}
	var httpErr *llm.HTTPError
	if errors.As(err, &httpErr) {
		if httpErr.UsageExhausted() {
			return Quota
		}
		if kind := forbiddenKind(httpErr); kind != None {
			return kind
		}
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
	case noKeyTextRe().MatchString(text):
		return NoKey
	case regionRefusalTextRe().MatchString(text):
		return Rejected
	case policyRefusalTextRe().MatchString(text):
		return RequestRejected
	case authTextRe().MatchString(text):
		return Auth
	case quotaTextRe().MatchString(text), llm.UsageExhaustedText(text):
		return Quota
	case rateLimitTextRe().MatchString(text):
		return RateLimit
	case rejectTextRe().MatchString(text):
		return Rejected
	case requestRejectTextRe().MatchString(text):
		return RequestRejected
	case overloadTextRe().MatchString(text), runawayTextRe().MatchString(text):
		return Provider
	case availabilityFailureRe().MatchString(text):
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
	return contextOverflowRE().MatchString(err.Error())
}

func With(kind Kind, err error) error {
	if err == nil {
		return nil
	}
	return &KindError{Kind: kind, Err: err}
}

// Cooldown returns the provider's reset delay, or zero to use the ledger default.
func Cooldown(err error, kind Kind) time.Duration {
	text := err.Error()
	reset := llm.ResetIn(text)
	exhausted := llm.UsageExhaustedText(text)
	var failure *llm.HTTPError
	if errors.As(err, &failure) {
		reset = max(reset, failure.RetryAfter)
		exhausted = exhausted || failure.UsageExhausted()
	}
	// Probe again in an hour if the provider gave no reset time. The
	// allowance may renew or be upgraded during a long session. A worker's
	// failure often comes back as its text alone, without the HTTP error.
	if reset == 0 && kind == Quota && (exhausted || paymentRequiredRe().MatchString(text)) {
		return time.Hour
	}
	return reset
}

func forbiddenKind(httpErr *llm.HTTPError) Kind {
	if httpErr.Status != http.StatusForbidden {
		return None
	}
	switch strings.ToLower(httpErr.ErrorCode()) {
	case llm.CodeModelRegionUnavailable:
		return Rejected
	case llm.CodeContentPolicyRefused, llm.CodeUpstreamRefused:
		return RequestRejected
	}
	return None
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

func FailureText(err error, kind Kind) (reason, message string) {
	reason = Label(kind)
	if reason == "" {
		reason = err.Error()
	}
	message = reason
	var accountsErr *AccountsExhaustedError
	if errors.As(err, &accountsErr) {
		message = accountsErr.Error()
	}
	return reason, message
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
	case TimedOut:
		return LabelTimedOutText
	case RequestRejected:
		return LabelRequestRejectedText
	}
	return ""
}

func QuotaFailure(text string) bool {
	return quotaTextRe().MatchString(text) || rateLimitTextRe().MatchString(text) || llm.UsageExhaustedText(text)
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

type Runnable func(model string) (bool, string)

type Attempt struct {
	Model  string
	Reason string
}

type ExhaustedError struct {
	Slot     string
	Attempts []Attempt
}

func (e *ExhaustedError) Error() string {
	if e == nil {
		return ""
	}
	prefix := "all models exhausted"
	if e.Slot != "" {
		prefix = e.Slot + ": all models exhausted"
	}
	detail := FmtAttempts(e.Attempts)
	if detail == "" {
		return prefix
	}
	return prefix + " - " + detail
}

type WalkOptions struct {
	Slot     string
	List     []string
	Runnable Runnable
	Ledger   *Ledger
	Try      func(model string) error
	OnSkip   func(model, reason string)
	// Metrics receives a failover record when the walk advances past a model;
	// nil discards them.
	Metrics metrics.Recorder
}

func Walk(ctx context.Context, o WalkOptions) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if o.Try == nil {
		return "", errors.New("failover: no walk function")
	}
	recorder := metrics.OrNop(o.Metrics)
	seen := make(map[string]bool, len(o.List))
	attempts := make([]Attempt, 0, len(o.List))
	for _, model := range o.List {
		if model == "" || seen[model] {
			continue
		}
		seen[model] = true
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if reason := skipReason(model, o); reason != "" {
			attempts = append(attempts, Attempt{Model: model, Reason: reason})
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
		kind := Classify(err)
		if kind == None {
			return "", err
		}
		reason, message := FailureText(err, kind)
		o.Ledger.Mark(model, kind, Cooldown(err, kind))
		attempts = append(attempts, Attempt{Model: model, Reason: message})
		notifySkip(o.OnSkip, model, message)
		recordFailover(ctx, recorder, o.List, seen, model, reason)
	}
	return "", &ExhaustedError{Slot: o.Slot, Attempts: attempts}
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

func skipReason(model string, o WalkOptions) string {
	if o.Runnable != nil {
		if ok, reason := o.Runnable(model); !ok {
			if reason == "" {
				reason = LabelUnavailableText
			}
			return reason
		}
	}
	if ok, reason := o.Ledger.Usable(model); !ok {
		if reason == "" {
			reason = LabelUnavailableText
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
	RateLimitCooldown = 60 * time.Second
	ProviderCooldown  = 30 * time.Second
)

type Ledger struct {
	mu         sync.Mutex
	now        func() time.Time
	entries    map[string]entry
	allowances map[string]entry
}

type entry struct {
	dead   bool
	until  time.Time
	reason string
}

func NewLedger(now func() time.Time) *Ledger {
	if now == nil {
		now = time.Now
	}
	return &Ledger{now: now, entries: make(map[string]entry), allowances: make(map[string]entry)}
}

func allowanceKey(model string) string {
	base, _ := spec.SplitEffort(model)
	if spec.IsAntigravity(base) {
		base, _ = spec.SplitAgyEffort(base)
	}
	return base
}

func (l *Ledger) Mark(model string, kind Kind, retryAfter time.Duration) {
	if l == nil || model == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.entries == nil {
		l.entries = make(map[string]entry)
	}
	if l.allowances == nil {
		l.allowances = make(map[string]entry)
	}
	e := entry{reason: Label(kind)}
	switch kind {
	case NoKey, Auth, Rejected:
		e.dead = true
	case RateLimit, Quota:
		if retryAfter <= 0 {
			retryAfter = RateLimitCooldown
		}
		e.until = l.now().Add(retryAfter)
	case Provider:
		e.until = l.now().Add(ProviderCooldown)
	default:
		return
	}
	if prior, ok := l.entries[model]; ok && prior.dead {
		return
	}
	if kind == RateLimit || kind == Quota {
		l.allowances[allowanceKey(model)] = e
		return
	}
	l.entries[model] = e
}

func (l *Ledger) Usable(model string) (bool, string) {
	if l == nil {
		return true, ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if ok, reason := l.entryUsable(l.entries[model]); !ok {
		return false, reason
	}
	return l.entryUsable(l.allowances[allowanceKey(model)])
}

func (l *Ledger) entryUsable(e entry) (bool, string) {
	if e.dead {
		return false, e.reason
	}
	if !e.until.IsZero() && l.now().Before(e.until) {
		return false, e.reason
	}
	return true, ""
}

func (l *Ledger) Dead(model string) bool {
	ok, _ := l.Usable(model)
	return !ok
}
