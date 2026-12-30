package llm

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/auth/anthropic"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/contextbudget/output"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/wire"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const (
	ChatCompletionsPath = "/chat/completions"
	ContentTypeJSON     = "application/json"

	maxResponseBytes        = 8 << 20
	maxErrorBodyBytes       = 2 << 10
	maxAuthErrorDetailBytes = 512
	maxRetries              = 3
	baseBackoff             = 250 * time.Millisecond
	maxBackoff              = 8 * time.Second
	maxRetryAfter           = 10 * time.Second
	longReset               = time.Minute

	CompletionTimeout = 10 * time.Minute

	CodeModelRegionUnavailable = "model_region_unavailable"
	CodeContentPolicyRefused   = "content_policy_refused"
	CodeUpstreamRefused        = "upstream_refused"
)

var (
	ErrNilContext       = errors.New("llm: nil context")
	ErrUnknownProvider  = errors.New("llm: unknown provider")
	ErrNoBaseURL        = errors.New("llm: the provider has no base URL")
	ErrInvalidRequest   = errors.New("llm: invalid completion request")
	ErrNoKey            = errors.New("llm: no API key")
	ErrKeyFileMode      = errors.New("llm: the key file mode is too permissive")
	ErrAuth             = errors.New("llm: authentication failed")
	ErrResponseTooLarge = errors.New("llm: the response is larger than 8 MiB")
	ErrNoChoices        = wire.ErrNoChoices
	ErrProviderError    = wire.ErrProviderError
)

type Doer = spec.Doer

var errRedirectBlocked = errors.New("llm: redirects disallowed")

// sharedClient is the process-wide HTTP client. A fresh http.Client per call
// would create a fresh Transport and therefore a fresh connection pool, which
// throws away every keep-alive connection between turns; a completion that
// streams for minutes cannot afford a new TLS handshake each time.
var sharedClient = sync.OnceValue(func() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// The pool is tuned for a handful of conversations per process, each
	// reusing the same host.
	transport.MaxIdleConns = 64
	transport.MaxIdleConnsPerHost = 16
	transport.IdleConnTimeout = 90 * time.Second
	transport.TLSHandshakeTimeout = 15 * time.Second
	transport.ExpectContinueTimeout = time.Second
	return &http.Client{
		Transport: transport,
		// No Client.Timeout: a long reasoning stream must be allowed to
		// finish. Per-attempt deadlines live in newAttemptRequest and an idle
		// stream is caught by the SSE idle timeout instead.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errRedirectBlocked
		},
	}
})

// DefaultDoer returns the shared client so callers pool connections together.
func DefaultDoer() Doer {
	return sharedClient()
}

type KeySource interface {
	APIKey(ctx context.Context, provider string) (string, error)
}

type HTTPError struct {
	Status int
	Body   string
	// RetryAfter is the delay the provider asked us to wait, when it said so.
	// Downstream failover uses it to decide how long a model stays benched.
	RetryAfter time.Duration
}

// UsageExhausted distinguishes an exhausted allowance from a burst limit.
// Sending the same request again after a few seconds cannot restore it.
func (e *HTTPError) UsageExhausted() bool {
	return e.Status == http.StatusPaymentRequired || e.Status == http.StatusTooManyRequests && UsageExhaustedText(e.Body)
}

// UsageExhaustedText says whether a failure's text tells of an allowance used
// up for a day or longer, rather than a short burst limit.
func UsageExhaustedText(text string) bool {
	text = strings.ToLower(text)
	return strings.Contains(text, "weekly usage limit") ||
		strings.Contains(text, "weekly limit") ||
		strings.Contains(text, "insufficient balance") ||
		strings.Contains(text, "payment required") ||
		strings.Contains(text, "daily usage limit") ||
		strings.Contains(text, "monthly usage limit") ||
		strings.Contains(text, "individual quota reached") ||
		strings.Contains(text, "third-party quota reached") ||
		strings.Contains(text, "insufficient_quota")
}

var resetsInRe = regexp.MustCompile(`(?i)\bresets? in ((?:\d+h)?(?:\d+m)?(?:\d+(?:\.\d+)?s)?)\b`)

func ResetIn(text string) time.Duration {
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

func (e *HTTPError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("llm: http %d", e.Status)
	}
	return fmt.Sprintf("llm: http %d: %s", e.Status, e.Body)
}

func (e *HTTPError) HTTPStatusCode() int {
	return e.Status
}

func (e *HTTPError) ErrorCode() string {
	code, _ := parseErrorDetail(e.Body)
	return code
}

type errorFields map[string]json.RawMessage

func (f errorFields) text(name string) string {
	var value string
	if err := json.Unmarshal(f[name], &value); err != nil {
		return ""
	}
	return base.OneLine(value)
}

func parseErrorDetail(body string) (code, message string) {
	body = strings.TrimSpace(body)
	if strings.HasPrefix(body, "<") {
		return "", ""
	}
	var top, nested errorFields
	if err := json.Unmarshal([]byte(body), &top); err != nil {
		return "", base.Head(base.OneLine(body), maxAuthErrorDetailBytes)
	}
	if err := json.Unmarshal(top["error"], &nested); err != nil {
		nested = nil
	}
	code = cmp.Or(nested.text("code"), top.text("code"), top.text("error"), nested.text("type"), top.text("type"))
	message = cmp.Or(nested.text("message"), top.text("error_description"), top.text("message"))
	return code, message
}

type authError struct {
	http    *HTTPError
	summary string
}

func newAuthError(httpErr *HTTPError) error {
	code, message := parseErrorDetail(httpErr.Body)
	summary := cmp.Or(code, message)
	if code != "" && message != "" {
		summary = code + ": " + message
	}
	return &authError{http: httpErr, summary: base.Head(summary, maxAuthErrorDetailBytes)}
}

func (e *authError) Error() string {
	if e.summary == "" {
		return fmt.Sprintf("%s: http %d", ErrAuth, e.http.Status)
	}
	return fmt.Sprintf("%s: http %d: %s", ErrAuth, e.http.Status, e.summary)
}

func (e *authError) Unwrap() []error {
	return []error{ErrAuth, e.http}
}

func isNonAuthForbiddenCode(code string) bool {
	switch strings.ToLower(code) {
	case CodeModelRegionUnavailable, CodeContentPolicyRefused, CodeUpstreamRefused:
		return true
	}
	return false
}

type (
	Image          = wire.Image
	ToolCall       = wire.ToolCall
	ToolSpec       = wire.ToolSpec
	ToolChoice     = wire.ToolChoice
	ResponseFormat = wire.ResponseFormat
	Message        = wire.Message
	ChatResponse   = wire.ChatResponse
	ByteBudget     = output.ByteBudget
	providerCompat = wire.Compat
)

var (
	NewByteBudget = output.NewByteBudget
	resolveCompat = wire.ResolveCompat
)

type ChatRequest struct {
	Provider        string
	Model           string
	Messages        []Message
	Tools           []ToolSpec
	ToolChoice      *ToolChoice
	ResponseFormat  *ResponseFormat
	MaxTokens       int
	ReasoningEffort string
	// least is how a request asks for the least thinking; see sendLeast.
	least        *leastSetting
	budgetWindow int64
	// CacheRetention selects the prompt cache lifetime: "" and "short" keep
	// the provider default, "long" asks for the extended window and "none"
	// disables caching altogether.
	CacheRetention string
	// CacheKey is the stable prefix identifier a provider keys its prompt
	// cache on. Reusing one per conversation is what makes the cache hit.
	CacheKey string
	// Alive, when set, is called for every piece of a streamed answer that
	// arrives, whatever it holds. It must be quick.
	Alive func()
}

type Delta struct {
	Content   string
	Reasoning string
}

type Client struct {
	images         imageCache
	Providers      map[string]spec.Provider
	ContextWindows map[string]int
	MaxTokens      map[string]int
	// Vision are the models that describe images, in order, for a model
	// whose provider refused them.
	Vision   []string
	Keys     KeySource
	Accounts AccountSource
	Doer     Doer
	// Gate is what every message passes on its way out. Loops on this client
	// pass their tool results through it too, where the source is known.
	Gate *modelio.Gate
	Wait func(ctx context.Context, delay time.Duration) error
	// StreamIdleTimeout bounds the silence between two SSE events. A zero value
	// selects DefaultStreamIdleTimeout.
	StreamIdleTimeout time.Duration
	// Metrics receives a record for every call and retry; nil discards them.
	Metrics metrics.Recorder
}

// NewClient asks for the gate so that no client is built without a thought for
// it; nil is for clients whose input already passed one.
func NewClient(cfg spec.ModelConfig, keys KeySource, doer Doer, gate *modelio.Gate) *Client {
	return &Client{Gate: gate, Providers: cfg.Providers, ContextWindows: cfg.ContextWindows, MaxTokens: cfg.MaxTokens, Vision: cfg.Chain(spec.Vision), Keys: keys, Doer: doer}
}

// preparedRequest is everything one request needs beyond the caller's
// context: where to send it, which headers and body to send, and which
// dialect decodes the answer.
type preparedRequest struct {
	endpoint string
	headers  http.Header
	body     []byte
	compat   providerCompat
	doer     Doer
	alive    func()
	oauth    bool
}

func (c *Client) prepare(ctx context.Context, req ChatRequest, stream bool) (preparedRequest, error) {
	if ctx == nil {
		return preparedRequest{}, ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return preparedRequest{}, err
	}
	provider, ok := spec.LookupProvider(c.Providers, req.Provider)
	if !ok {
		return preparedRequest{}, fmt.Errorf("%w: %q", ErrUnknownProvider, req.Provider)
	}
	if strings.TrimSpace(provider.BaseURL) == "" {
		return preparedRequest{}, fmt.Errorf("%w: %q", ErrNoBaseURL, req.Provider)
	}
	if strings.TrimSpace(req.Model) == "" {
		return preparedRequest{}, fmt.Errorf("%w: the model id is empty", ErrInvalidRequest)
	}
	baseURL := provider.BaseURL
	var key string
	if c.Accounts != nil {
		cred, err := c.Accounts.Credential(ctx, req.Provider, AccountFor(ctx, req.Provider))
		if err != nil {
			return preparedRequest{}, err
		}
		key = strings.TrimSpace(cred.Key)
		if key == "" {
			return preparedRequest{}, fmt.Errorf("%w: %s", ErrNoKey, req.Provider)
		}
		if strings.TrimSpace(cred.BaseURL) != "" {
			baseURL = cred.BaseURL
		}
	} else {
		var err error
		key, err = c.key(ctx, req.Provider)
		if err != nil {
			return preparedRequest{}, err
		}
	}
	compat := resolveCompat(req.Provider, provider, req.Model)
	headers := make(http.Header)
	var body []byte
	path := ChatCompletionsPath
	if compat.IsAnthropic() {
		path = AnthropicMessagesPath
	}
	endpoint, err := joinEndpoint(baseURL, path)
	if err != nil {
		return preparedRequest{}, err
	}
	oauth := compat.IsAnthropic() && anthropic.IsOAuthToken(key)
	if compat.IsAnthropic() {
		oauthVersion := ""
		if oauth {
			oauthVersion = anthropic.ClaudeCodeVersion()
		}
		prepared, err := anthropicRequestFrom(req, compat, stream, oauthVersion)
		if err != nil {
			return preparedRequest{}, err
		}
		body, err = encodeRequest(prepared, req)
		if err != nil {
			return preparedRequest{}, fmt.Errorf("llm: encode the request: %w", err)
		}
		cacheLong := wire.CacheRetention(req.CacheRetention) == "long" && compat.SupportsAnthropicCache
		if oauth {
			anthropic.ApplyOAuthHeaders(headers, key, oauthVersion, cacheLong)
		} else {
			headers.Set("x-api-key", key)
			headers.Set("anthropic-version", anthropicVersion)
			// The extended prompt-cache window only applies when the request asks
			// for it, and Anthropic gates the field behind a beta header.
			if cacheLong {
				headers.Set("anthropic-beta", anthropicCacheBeta)
			}
		}
	} else {
		out := wireRequestFrom(req, compat)
		if stream {
			out.Stream = true
			if compat.SupportsUsageInStreaming {
				out.StreamOptions = &wire.StreamOptions{IncludeUsage: true}
			}
		}
		body, err = encodeRequest(out, req)
		if err != nil {
			return preparedRequest{}, fmt.Errorf("llm: encode the request: %w", err)
		}
		headers.Set("Authorization", "Bearer "+key)
	}
	if compat.SessionHeader != "" {
		headers.Set(compat.SessionHeader, conversationKey(req))
	}
	headers.Set("Content-Type", ContentTypeJSON)
	doer := c.Doer
	if doer == nil {
		doer = DefaultDoer()
	}
	return preparedRequest{endpoint: endpoint, headers: headers, body: body, compat: compat, doer: doer, alive: req.Alive, oauth: oauth}, nil
}

// conversationKey names the conversation of a request: its cache key, or what
// it starts with, which stays the same from turn to turn.
func conversationKey(req ChatRequest) string {
	if req.CacheKey != "" {
		return req.CacheKey
	}
	var start []byte
	for _, message := range req.Messages[:min(len(req.Messages), 2)] {
		start = append(append(append(append(start, message.Role...), 0), message.Content...), 0)
	}
	sum := sha256.Sum256(start)
	return "endmin-" + hex.EncodeToString(sum[:16])
}

// joinEndpoint appends an endpoint path to a provider base URL without
// duplicating a suffix the base already carries: an operator who writes
// "https://host/v1/chat/completions" as the base URL must not produce
// ".../chat/completions/chat/completions".
func joinEndpoint(base, path string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(base), "/")
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("%w: %q: %w", ErrNoBaseURL, base, err)
	}
	if strings.HasSuffix(parsed.Path, path) {
		return trimmed, nil
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + path
	return parsed.String(), nil
}

// Complete asks for an answer in one piece. A model that cannot see images
// is given descriptions of them instead, also when its provider refuses
// them only now.
func (c *Client) Complete(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	return c.atEffort(ctx, req, c.completeSighted)
}

func (c *Client) completeSighted(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	resp, err := c.complete(ctx, c.withSight(ctx, req))
	if c.refusedImages(req, err) {
		return c.complete(ctx, c.withSight(ctx, req))
	}
	return resp, err
}

func (c *Client) complete(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	return c.persist(ctx, req, false, func(prepared preparedRequest, _ time.Time) (ChatResponse, time.Duration, bool, time.Duration, error) {
		response, retry, delay, err := c.attempt(ctx, prepared)
		return response, 0, retry, delay, err
	})
}

// persist makes a request until it is answered or trying again cannot help.
// try gives the answer, the time to its first token, and whether and after
// how long a failed attempt may be repeated.
func (c *Client) persist(ctx context.Context, req ChatRequest, stream bool, try func(prepared preparedRequest, started time.Time) (ChatResponse, time.Duration, bool, time.Duration, error)) (ChatResponse, error) {
	req.Messages = gateMessages(ctx, c.Gate, req.Model, req.Messages)
	prepared, err := c.prepare(ctx, req, stream)
	if err != nil {
		return ChatResponse{}, err
	}
	started := time.Now()
	recorder := metrics.OrNop(c.Metrics)
	var last error
	var lastTTFT time.Duration
	recoveredVersion := false
	for attempt := 0; ; {
		response, ttft, retry, delay, err := try(prepared, started)
		if err == nil {
			recorder.RecordCall(ctx, callRecord(req, response, started, ttft))
			return response, nil
		}
		last, lastTTFT = err, ttft
		if floor, ok := claudeCodeVersionRefusal(prepared, err); ok {
			// A version refusal is deterministic, so retry once with the
			// required version without waiting, spending retries or recording
			// a retry.
			if recoveredVersion {
				last = versionTooOldHint(err)
				break
			}
			recoveredVersion = true
			prepared, err = c.recoverVersion(ctx, req, stream, floor, last)
			if err != nil {
				last = err
				break
			}
			continue
		}
		if !retry || attempt >= maxRetries {
			break
		}
		if delay <= 0 {
			delay = backoff(attempt)
		}
		recorder.RecordRetry(ctx, retryRecord(req, last, attempt+1, delay))
		if err := c.wait(ctx, delay); err != nil {
			last = errors.Join(last, err)
			break
		}
		attempt++
	}
	recorder.RecordCall(ctx, failedCallRecord(req, prepared, last, started, lastTTFT))
	return ChatResponse{}, last
}

// claudeCodeVersionRefusal reports the floor Anthropic requires when an OAuth
// request was refused for reporting too old a Claude Code version.
func claudeCodeVersionRefusal(prepared preparedRequest, err error) (string, bool) {
	if !prepared.oauth {
		return "", false
	}
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || httpErr.Status != http.StatusBadRequest {
		return "", false
	}
	return anthropic.VersionRejection([]byte(httpErr.Body))
}

// recoverVersion learns the required floor and rebuilds the request so it is
// shaped with the newer version. A failed rebuild keeps the refusal reachable.
func (c *Client) recoverVersion(ctx context.Context, req ChatRequest, stream bool, floor string, refusal error) (preparedRequest, error) {
	anthropic.LearnVersionFloor(floor)
	prepared, err := c.prepare(ctx, req, stream)
	if err != nil {
		return preparedRequest{}, versionTooOldHint(errors.Join(refusal, err))
	}
	return prepared, nil
}

// versionTooOldHint wraps a Claude Code version refusal with the escape hatch
// an operator needs, keeping the refusal reachable for errors.As.
func versionTooOldHint(err error) error {
	return fmt.Errorf("%w (set %s to the required version and retry)", err, anthropic.ClaudeCodeVersionEnv)
}

func retryRecord(req ChatRequest, err error, attempt int, delay time.Duration) metrics.RetryRecord {
	return metrics.RetryRecord{
		Provider:     req.Provider,
		RequestModel: req.Model,
		Reason:       retryReason(err),
		Attempt:      attempt,
		WaitDuration: delay,
		StatusCode:   httpStatus(err),
	}
}

// retryReason names why an attempt is being retried using a bounded set of
// reasons, so retry metrics stay low-cardinality.
func retryReason(err error) string {
	status := httpStatus(err)
	switch {
	case status == http.StatusTooManyRequests:
		return "rate_limit_429"
	case status >= 500:
		return "server_5xx"
	case errors.Is(err, ErrStreamIdle), errors.Is(err, ErrStreamIncomplete):
		return "stream_idle"
	}
	return "transport"
}

func httpStatus(err error) int {
	var httpErr *HTTPError
	if errors.As(err, &httpErr) {
		return httpErr.Status
	}
	return 0
}

func callRecord(req ChatRequest, response ChatResponse, started time.Time, ttft time.Duration) metrics.CallRecord {
	record := metrics.CallRecord{
		Provider:      req.Provider,
		RequestModel:  req.Model,
		FinishReason:  response.FinishReason,
		Duration:      time.Since(started),
		TTFT:          ttft,
		Context:       contextBytes(req),
		ContextWindow: int(req.budgetWindow),
		ReplyLimit:    req.MaxTokens,
	}
	if usage, ok := ParseUsage(response.Usage); ok {
		record.PromptTokens = usage.PromptTokens
		record.CompletionTokens = usage.CompletionTokens
		record.ReasoningTokens = usage.ReasoningTokens
		record.CacheReadTokens = usage.CacheReadTokens
		record.CacheWriteTokens = usage.CacheWriteTokens
		record.CacheWrite5mTokens = usage.CacheWrite5mTokens
		record.CacheWrite1hTokens = usage.CacheWrite1hTokens
		record.ServiceTier = usage.ServiceTier
	}
	return record
}

func blockBytes(text, open, close string) int64 {
	var total int64
	for {
		_, rest, ok := strings.Cut(text, open)
		if !ok {
			return total
		}
		body, tail, ok := strings.Cut(rest, close)
		if !ok {
			return total
		}
		total += int64(len(open) + len(body) + len(close))
		text = tail
	}
}

func contextBytes(req ChatRequest) metrics.ContextBytes {
	var out metrics.ContextBytes
	out.Offered = len(req.Tools)
	files := map[string]bool{}
	for _, tool := range req.Tools {
		out.Schemas += int64(len(tool.Name) + len(tool.Description.String()) + len(tool.Parameters))
	}
	for i := range req.Messages {
		message := &req.Messages[i]
		size := int64(len(message.Content) + len(message.Images)*ImagePromptBytes)
		for _, call := range message.ToolCalls {
			size += int64(len(call.Arguments))
			if call.Name == "read_file" || call.Name == "code_definition" || call.Name == "review_diff" {
				files[call.ID] = true
			}
		}
		out.Memory += blockBytes(message.Content, "<persistent-memory>", "</persistent-memory>")
		working := blockBytes(message.Content, "<working-context run=", "</working-context>")
		out.Working += working
		switch message.Role {
		case "system":
			out.System += size
		case "tool":
			out.ToolResults += size
			if files[message.ToolCallID] {
				out.Source += int64(len(message.Content)) - working
			}
		default:
			out.Dialogue += size
		}
	}
	return out
}

func failedCallRecord(req ChatRequest, prepared preparedRequest, err error, started time.Time, ttft time.Duration) metrics.CallRecord {
	record := callRecord(req, ChatResponse{}, started, ttft)
	record.Error = err.Error()
	record.StatusCode = httpStatus(err)
	record.WastedTokens = record.PromptTokens + record.CompletionTokens
	if record.WastedTokens == 0 && len(prepared.body) > 0 {
		// The provider gave no usage before failing, so charge the request
		// bytes that were sent at the customary four bytes per token.
		record.WastedTokens = int64(len(prepared.body)) / 4
	}
	return record
}

func (c *Client) key(ctx context.Context, provider string) (string, error) {
	if c.Keys == nil {
		return "", fmt.Errorf("%w: %s", ErrNoKey, provider)
	}
	key, err := c.Keys.APIKey(ctx, provider)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(key) == "" {
		return "", fmt.Errorf("%w: %s", ErrNoKey, provider)
	}
	return key, nil
}

func (c *Client) wait(ctx context.Context, delay time.Duration) error {
	if c.Wait != nil {
		return c.Wait(ctx, delay)
	}
	return base.Sleep(ctx, delay)
}

func backoff(attempt int) time.Duration {
	return base.Backoff(baseBackoff, maxBackoff, attempt)
}

func newAttemptRequest(ctx context.Context, prepared preparedRequest, accept string) (*http.Request, context.CancelFunc, error) {
	attemptCtx, cancel := context.WithTimeout(ctx, CompletionTimeout)
	req, err := http.NewRequestWithContext(attemptCtx, http.MethodPost, prepared.endpoint, bytes.NewReader(prepared.body))
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("llm: build the request: %w", err)
	}
	for name, values := range prepared.headers {
		for _, value := range values {
			req.Header.Set(name, value)
		}
	}
	req.Header.Set("Accept", accept)
	return req, cancel, nil
}

func statusError(resp *http.Response, data []byte) (bool, time.Duration, error) {
	delay, hasDelay := retryAfter(resp)
	failure := newHTTPError(resp.StatusCode, data)
	if hasDelay {
		failure.RetryAfter = delay
		delay = min(delay, maxRetryAfter)
	}
	switch {
	case resp.StatusCode == http.StatusForbidden && isNonAuthForbiddenCode(failure.ErrorCode()):
		return false, 0, failure
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden:
		return false, 0, newAuthError(failure)
	case failure.UsageExhausted():
		return false, 0, failure
	case resp.StatusCode == http.StatusTooManyRequests:
		if max(failure.RetryAfter, ResetIn(failure.Body)) > longReset {
			return false, 0, failure
		}
		return true, delay, failure
	case resp.StatusCode == http.StatusRequestTimeout, resp.StatusCode == http.StatusConflict, resp.StatusCode >= 500:
		// A timeout or a conflict from a stateless inference endpoint means
		// the request never completed, so another attempt is worth it.
		return true, delay, failure
	default:
		return false, 0, failure
	}
}

// retryableTransport reports whether a failed round trip is worth another
// attempt. A dropped connection is transient; a cancelled or expired context
// means the caller gave up, so retrying would only delay the error.
func retryableTransport(err error) bool {
	if err == nil {
		return false
	}
	return !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
}

func (c *Client) attempt(ctx context.Context, prepared preparedRequest) (ChatResponse, bool, time.Duration, error) {
	req, cancel, err := newAttemptRequest(ctx, prepared, ContentTypeJSON)
	if err != nil {
		return ChatResponse{}, false, 0, err
	}
	defer cancel()

	resp, err := prepared.doer.Do(req)
	if err != nil {
		// A dropped connection before the response started is transient; a
		// cancelled or expired context means the caller gave up.
		return ChatResponse{}, retryableTransport(err), 0, fmt.Errorf("llm: send the request: %w", err)
	}
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	closeErr := resp.Body.Close()
	if readErr != nil {
		return ChatResponse{}, false, 0, fmt.Errorf("llm: read the response: %w", readErr)
	}
	if closeErr != nil {
		return ChatResponse{}, false, 0, fmt.Errorf("llm: close the response: %w", closeErr)
	}
	if len(data) > maxResponseBytes {
		return ChatResponse{}, false, 0, ErrResponseTooLarge
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		response, err := decodedResponse(prepared.compat, data)
		return response, false, 0, err
	}
	retry, delay, err := statusError(resp, data)
	return ChatResponse{}, retry, delay, err
}

// decodedResponse picks the decoder for the negotiated dialect.
func decodedResponse(compat providerCompat, data []byte) (ChatResponse, error) {
	if compat.IsAnthropic() {
		return decodeAnthropicResponse(data)
	}
	return wire.DecodeResponse(data)
}

func newHTTPError(status int, body []byte) *HTTPError {
	return &HTTPError{Status: status, Body: trimBody(body, maxErrorBodyBytes)}
}

func trimBody(body []byte, limit int) string {
	text := strings.TrimSpace(string(body))
	if len(text) > limit {
		text = text[:limit]
	}
	return strings.TrimSpace(strings.ToValidUTF8(text, ""))
}

func retryAfter(resp *http.Response) (time.Duration, bool) {
	value := strings.TrimSpace(resp.Header.Get("Retry-After"))
	if value == "" {
		return 0, false
	}
	// Retry-After is either a delay in seconds or an HTTP-date; providers use
	// both spellings.
	var delay time.Duration
	if seconds, err := strconv.Atoi(value); err == nil {
		delay = time.Duration(seconds) * time.Second
	} else if when, err := http.ParseTime(value); err == nil {
		delay = time.Until(when)
	} else {
		return 0, false
	}
	return max(delay, 0), true
}

func wireRequestFrom(req ChatRequest, compat providerCompat) wire.Request {
	out := wire.BuildRequest(wire.RequestInput{
		Model:           req.Model,
		Messages:        req.Messages,
		Tools:           req.Tools,
		ToolChoice:      req.ToolChoice,
		ResponseFormat:  req.ResponseFormat,
		MaxTokens:       req.MaxTokens,
		ReasoningEffort: req.ReasoningEffort,
		CacheRetention:  req.CacheRetention,
		CacheKey:        req.CacheKey,
	}, compat)
	req.least.apply(&out, compat.OpenRouter)
	return out
}

// anthropicCacheBeta enables Anthropic's extended prompt-cache window. It is
// sent only when the request asks for the long retention.
const anthropicCacheBeta = "extended-cache-ttl-2025-04-11"

// CacheTTL is how long a prompt cache entry outlives its last use under a
// retention. Long retention is an hour on Anthropic and OpenRouter and up to a
// day on OpenAI, so an hour is the bound every provider honours; short and an
// unhinted cache are Anthropic's 5 minutes, the lower bound of OpenAI's
// in-memory retention. Erring short only costs one cache write on a cache that
// was still warm.
func CacheTTL(retention string) time.Duration {
	if wire.CacheRetention(retention) == "long" {
		return time.Hour
	}
	return 5 * time.Minute
}

// encodeRequest is v as the JSON of a request, encoded into one buffer sized
// from the conversation: json.Marshal would grow its buffer step by step and
// then copy the result, which for a long conversation is most of a turn's
// cost.
func encodeRequest(v any, req ChatRequest) ([]byte, error) {
	size := 1024
	if out, ok := v.(wire.Request); ok {
		for _, m := range out.Messages {
			if m.ReasoningContent != nil {
				size += len(*m.ReasoningContent)
			}
		}
	}
	for _, message := range req.Messages {
		size += len(message.Content) + 64
		for _, call := range message.ToolCalls {
			size += len(call.Name) + len(call.Arguments) + 64
		}
		for _, img := range message.Images {
			size += len(img.Data)*4/3 + 64
		}
	}
	for _, tool := range req.Tools {
		size += len(tool.Name) + len(tool.Description.String()) + len(tool.Parameters) + 64
	}
	// Escapes make text longer than its bytes; an eighth covers most.
	return wire.Encode(v, size+size/8)
}
