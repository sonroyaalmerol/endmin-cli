package llm

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/auth/anthropic"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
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
	ErrNoChoices        = errors.New("llm: the response holds no choices")
	ErrProviderError    = errors.New("llm: the provider reported an error")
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

type ToolCall struct {
	ID        string
	Name      string
	Arguments string
}

type ToolSpec struct {
	Name        string
	Description prompt.Text
	Parameters  json.RawMessage
}

type ToolChoice struct {
	Type string
	Name string
}

type ResponseFormat struct {
	Type   string
	Name   string
	Schema json.RawMessage
	Strict bool
}

type Message struct {
	Role    string
	Content string
	// Images are pictures that go with Content; a tool message's are the
	// tool's result.
	Images     []Image
	ToolCalls  []ToolCall
	ToolCallID string
	Failed     bool
	Name       string
	// Reasoning is what the model thought before an assistant message, which
	// some providers want back with it.
	Reasoning string
}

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

type ChatResponse struct {
	Content      string
	Reasoning    string
	ToolCalls    []ToolCall
	FinishReason string
	Usage        json.RawMessage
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
	if compat.isAnthropic() {
		path = AnthropicMessagesPath
	}
	endpoint, err := joinEndpoint(baseURL, path)
	if err != nil {
		return preparedRequest{}, err
	}
	oauth := compat.isAnthropic() && anthropic.IsOAuthToken(key)
	if compat.isAnthropic() {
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
		cacheLong := cacheRetention(req.CacheRetention) == "long" && compat.supportsAnthropicCache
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
		wire := wireRequestFrom(req, compat)
		if stream {
			wire.Stream = true
			if compat.supportsUsageInStreaming {
				wire.StreamOptions = &wireStreamOptions{IncludeUsage: true}
			}
		}
		body, err = encodeRequest(wire, req)
		if err != nil {
			return preparedRequest{}, fmt.Errorf("llm: encode the request: %w", err)
		}
		headers.Set("Authorization", "Bearer "+key)
	}
	if compat.sessionHeader != "" {
		headers.Set(compat.sessionHeader, conversationKey(req))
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
	req.Messages = gateMessages(ctx, c.Gate, req.Model, req.Messages)
	prepared, err := c.prepare(ctx, req, false)
	if err != nil {
		return ChatResponse{}, err
	}
	started := time.Now()
	recorder := metrics.OrNop(c.Metrics)
	var last error
	recoveredVersion := false
	for attempt := 0; ; {
		response, retry, delay, err := c.attempt(ctx, prepared)
		if err == nil {
			recorder.RecordCall(ctx, callRecord(req, response, started, 0))
			return response, nil
		}
		last = err
		if floor, ok := claudeCodeVersionRefusal(prepared, err); ok {
			// A version refusal is deterministic, so retry once with the
			// required version without waiting, spending retries or recording
			// a retry.
			if recoveredVersion {
				last = versionTooOldHint(err)
				break
			}
			recoveredVersion = true
			prepared, err = c.recoverVersion(ctx, req, false, floor, last)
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
	recorder.RecordCall(ctx, failedCallRecord(req, prepared, last, started, 0))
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

func contextBytes(req ChatRequest) metrics.ContextBytes {
	var out metrics.ContextBytes
	for _, tool := range req.Tools {
		out.Schemas += int64(len(tool.Name) + len(tool.Description.String()) + len(tool.Parameters))
	}
	for i := range req.Messages {
		message := &req.Messages[i]
		size := int64(len(message.Content) + len(message.Images)*ImagePromptBytes)
		for _, call := range message.ToolCalls {
			size += int64(len(call.Arguments))
		}
		switch message.Role {
		case "system":
			out.System += size
		case "tool":
			out.ToolResults += size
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
	return waitFor(ctx, delay)
}

func waitFor(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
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
	if compat.isAnthropic() {
		return decodeAnthropicResponse(data)
	}
	return decodeResponse(data)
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

type wireMessage struct {
	Role       string         `json:"role"`
	Content    any            `json:"content"`
	ToolCalls  []wireToolCall `json:"tool_calls,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
	Name       string         `json:"name,omitempty"`
	// ReasoningContent is sent, even empty, on every assistant message to a
	// provider that wants its thinking back.
	ReasoningContent *string `json:"reasoning_content,omitempty"`
}

// wireContentPart is the content-part form OpenRouter accepts cache_control
// markers on.
type wireContentPart struct {
	Type         string            `json:"type"`
	Text         string            `json:"text"`
	CacheControl *wireCacheControl `json:"cache_control,omitempty"`
}

// wireImagePart is an image in the OpenAI content-part form.
type wireImagePart struct {
	Type     string `json:"type"`
	ImageURL struct {
		URL string `json:"url"`
	} `json:"image_url"`
}

// imageParts is text and images as content parts, the text first.
func imageParts(text string, images []Image) []any {
	parts := []any{wireContentPart{Type: "text", Text: text}}
	for _, img := range images {
		part := wireImagePart{Type: "image_url"}
		part.ImageURL.URL = img.dataURL()
		parts = append(parts, part)
	}
	return parts
}

type wireCacheControl struct {
	Type string `json:"type"`
	TTL  string `json:"ttl,omitempty"`
}

type wireToolCall struct {
	ID       string       `json:"id,omitempty"`
	Type     string       `json:"type"`
	Function wireFunction `json:"function"`
}

type wireFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments,omitempty"`
}

type wireTool struct {
	Type     string       `json:"type"`
	Function wireToolSpec `json:"function"`
}

type wireToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type wireResponseFormat struct {
	Type       string          `json:"type"`
	JSONSchema *wireJSONSchema `json:"json_schema,omitempty"`
}

type wireJSONSchema struct {
	Name   string          `json:"name"`
	Schema json.RawMessage `json:"schema"`
	Strict bool            `json:"strict,omitempty"`
}

type wireRequest struct {
	Model                string              `json:"model"`
	Messages             []wireMessage       `json:"messages"`
	Tools                []wireTool          `json:"tools,omitempty"`
	ToolChoice           any                 `json:"tool_choice,omitempty"`
	ResponseFormat       *wireResponseFormat `json:"response_format,omitempty"`
	MaxTokens            int                 `json:"max_tokens,omitempty"`
	MaxCompletionTokens  int                 `json:"max_completion_tokens,omitempty"`
	ReasoningEffort      string              `json:"reasoning_effort,omitempty"`
	Reasoning            *wireReasoning      `json:"reasoning,omitempty"`
	Thinking             *wireThinking       `json:"thinking,omitempty"`
	PromptCacheKey       string              `json:"prompt_cache_key,omitempty"`
	PromptCacheRetention string              `json:"prompt_cache_retention,omitempty"`
	CacheControl         *wireCacheControl   `json:"cache_control,omitempty"`
	Stream               bool                `json:"stream,omitempty"`
	StreamOptions        *wireStreamOptions  `json:"stream_options,omitempty"`
}

type wireResponseMessage struct {
	Role             string         `json:"role"`
	Content          string         `json:"content"`
	Reasoning        string         `json:"reasoning"`
	ReasoningContent string         `json:"reasoning_content"`
	ToolCalls        []wireToolCall `json:"tool_calls"`
}

type wireResponse struct {
	Choices []struct {
		Message      wireResponseMessage `json:"message"`
		FinishReason string              `json:"finish_reason"`
	} `json:"choices"`
	Usage json.RawMessage `json:"usage"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

// anthropicCacheBeta enables Anthropic's extended prompt-cache window. It is
// sent only when the request asks for the long retention.
const anthropicCacheBeta = "extended-cache-ttl-2025-04-11"

// maxCacheBreakpoints is Anthropic's documented limit on cache_control
// breakpoints per request; OpenRouter applies the same rule to its content
// parts.
const maxCacheBreakpoints = 4

func wireRequestFrom(req ChatRequest, compat providerCompat) wireRequest {
	out := wireRequest{Model: req.Model}
	if len(req.Messages) > 0 {
		out.Messages = make([]wireMessage, 0, len(req.Messages))
	}
	if len(req.Tools) > 0 {
		out.Tools = make([]wireTool, 0, len(req.Tools))
	}
	// reasoning_effort is an OpenAI-family field: a custom or third-party
	// endpoint that does not document it rejects the whole request.
	if compat.supportsReasoningEffort {
		out.ReasoningEffort = req.ReasoningEffort
	}
	req.least.apply(&out, compat.openRouter)
	if req.MaxTokens > 0 {
		if compat.useMaxCompletionTokens {
			out.MaxCompletionTokens = req.MaxTokens
		} else {
			out.MaxTokens = req.MaxTokens
		}
	}
	retention := cacheRetention(req.CacheRetention)
	if retention != "none" && compat.supportsPromptCacheKey && req.CacheKey != "" {
		out.PromptCacheKey = req.CacheKey
	}
	if retention == "long" && compat.supportsPromptCacheRetention {
		out.PromptCacheRetention = "24h"
	}
	marker := cacheMarker{enabled: compat.supportsCacheControl && retention != "none", retention: retention}
	// The system prompt always takes an explicit marker, so the expensive
	// shared prefix has a read point whatever happens later in the messages.
	// Where the endpoint documents top-level automatic caching, that field
	// caches the growing tail: it moves the breakpoint onto the last cacheable
	// block every turn, tool results included, so each turn of a tool loop
	// reads the previous one. Elsewhere the newest non-tool user turn takes the
	// second marker, because an arbitrary endpoint may reject content parts on
	// a tool message.
	automatic := marker.enabled && compat.supportsAutomaticCache
	if automatic {
		out.CacheControl = marker.control()
	}
	lastSystem := -1
	lastUser := -1
	if marker.enabled {
		for i, message := range req.Messages {
			switch message.Role {
			case "system":
				if message.Content != "" {
					lastSystem = i
				}
			case "user":
				if message.Content != "" && !automatic {
					lastUser = i
				}
			}
		}
	}
	marked := 0
	// Tool messages cannot carry images in this dialect: the images of a run
	// of tool results follow it in one user message.
	var pending []Image
	flush := func() {
		if len(pending) > 0 {
			out.Messages = append(out.Messages, wireMessage{Role: "user", Content: imageParts("The images the tool calls above returned:", pending)})
			pending = nil
		}
	}
	for i, message := range req.Messages {
		if message.Role != "tool" {
			flush()
		}
		wire := wireMessage{
			Role:       message.Role,
			Content:    message.Content,
			ToolCallID: message.ToolCallID,
			Name:       message.Name,
		}
		if compat.returnsReasoning && message.Role == "assistant" {
			wire.ReasoningContent = &req.Messages[i].Reasoning
		}
		if len(message.ToolCalls) > 0 {
			wire.ToolCalls = make([]wireToolCall, 0, len(message.ToolCalls))
		}
		for _, call := range message.ToolCalls {
			wire.ToolCalls = append(wire.ToolCalls, wireToolCall{
				ID:       call.ID,
				Type:     "function",
				Function: wireFunction{Name: call.Name, Arguments: call.Arguments},
			})
		}
		boundary := marker.enabled && message.Role != "tool" && marked < maxCacheBreakpoints && (i == lastSystem || i == lastUser)
		switch {
		case len(message.Images) > 0 && message.Role == "tool":
			pending = append(pending, message.Images...)
		case len(message.Images) > 0:
			parts := imageParts(message.Content, message.Images)
			if boundary {
				parts[0] = wireContentPart{Type: "text", Text: message.Content, CacheControl: marker.control()}
				marked++
			}
			wire.Content = parts
		case boundary:
			wire.Content = []wireContentPart{{
				Type:         "text",
				Text:         message.Content,
				CacheControl: marker.control(),
			}}
			marked++
		}
		out.Messages = append(out.Messages, wire)
	}
	flush()
	for _, tool := range req.Tools {
		out.Tools = append(out.Tools, wireTool{
			Type:     "function",
			Function: wireToolSpec{Name: tool.Name, Description: tool.Description.String(), Parameters: tool.Parameters},
		})
	}
	if req.ToolChoice != nil {
		out.ToolChoice = wireToolChoice(*req.ToolChoice)
	}
	if req.ResponseFormat != nil {
		out.ResponseFormat = wireFormat(*req.ResponseFormat)
	}
	return out
}

// cacheMarker encodes the provider cache_control marker for one request.
type cacheMarker struct {
	enabled   bool
	retention string
}

func (m cacheMarker) control() *wireCacheControl {
	control := &wireCacheControl{Type: "ephemeral"}
	if m.retention == "long" {
		control.TTL = "1h"
	}
	return control
}

func wireToolChoice(choice ToolChoice) any {
	if choice.Type == "function" && choice.Name != "" {
		return map[string]any{
			"type":     "function",
			"function": map[string]any{"name": choice.Name},
		}
	}
	if choice.Type != "" {
		return choice.Type
	}
	return "auto"
}

func wireFormat(format ResponseFormat) *wireResponseFormat {
	if format.Type == "json_schema" {
		return &wireResponseFormat{
			Type: "json_schema",
			JSONSchema: &wireJSONSchema{
				Name:   format.Name,
				Schema: format.Schema,
				Strict: format.Strict,
			},
		}
	}
	return &wireResponseFormat{Type: format.Type}
}

func decodeResponse(data []byte) (ChatResponse, error) {
	var payload wireResponse
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&payload); err != nil {
		return ChatResponse{}, fmt.Errorf("llm: decode the response: %w", err)
	}
	if payload.Error != nil && payload.Error.Message != "" {
		return ChatResponse{}, fmt.Errorf("%w: %s", ErrProviderError, payload.Error.Message)
	}
	if len(payload.Choices) == 0 {
		return ChatResponse{}, ErrNoChoices
	}
	choice := payload.Choices[0]
	reasoning := choice.Message.Reasoning
	if reasoning == "" {
		reasoning = choice.Message.ReasoningContent
	}
	out := ChatResponse{
		Content:      choice.Message.Content,
		Reasoning:    reasoning,
		FinishReason: choice.FinishReason,
		Usage:        payload.Usage,
	}
	for _, call := range choice.Message.ToolCalls {
		out.ToolCalls = append(out.ToolCalls, ToolCall{
			ID:        call.ID,
			Name:      call.Function.Name,
			Arguments: call.Function.Arguments,
		})
	}
	return out, nil
}

// providerCompat is the resolved compatibility profile of one provider/model
// pair. It decides which wire dialect the request speaks and which of the
// provider's optional cache and usage knobs are safe to send, so a custom
// OpenAI-compatible proxy never receives a field it would reject.
type providerCompat struct {
	// anthropicMessages selects the native /messages wire dialect.
	anthropicMessages        bool
	anthropicFirstParty      bool
	supportsUsageInStreaming bool
	// supportsAnthropicCache enables native Anthropic cache_control
	// breakpoints.
	supportsAnthropicCache bool
	// supportsCacheControl enables OpenRouter cache_control content parts,
	// which only Claude models accept.
	supportsCacheControl bool
	// supportsAutomaticCache enables OpenRouter's top-level cache_control,
	// which places the conversation-tail breakpoint on the last cacheable
	// block of every request.
	supportsAutomaticCache       bool
	supportsPromptCacheKey       bool
	supportsPromptCacheRetention bool
	// supportsReasoningEffort gates the reasoning_effort field: a provider
	// that does not document it rejects the request instead of ignoring it.
	supportsReasoningEffort bool
	useMaxCompletionTokens  bool
	openRouter              bool
	// sessionHeader names the header that carries the conversation, for
	// providers that route by it.
	sessionHeader string
	// returnsReasoning sends each assistant message's thinking back as
	// reasoning_content: DeepSeek's thinking mode refuses a request with tool
	// calls it cannot match to its own output (endmin mints tool-call ids)
	// unless it has them.
	returnsReasoning bool
}

// isAnthropic reports whether the resolved profile speaks Anthropic's native
// /messages dialect.
func (c providerCompat) isAnthropic() bool {
	return c.anthropicMessages
}

func resolveCompat(providerName string, provider spec.Provider, model string) providerCompat {
	name := strings.ToLower(strings.TrimSpace(providerName))
	host := baseURLHost(provider.BaseURL)
	compat := providerCompat{supportsUsageInStreaming: true}

	isCommandCode := name == spec.ProviderCommandCode || host == "api.commandcode.ai"
	if isCommandCode {
		compat.sessionHeader = "CommandCode-Session-Id"
	}

	anthropic := provider.API == spec.DialectAnthropicMessages ||
		(isCommandCode && isAnthropicModel(model)) ||
		(provider.API == "" && (name == "anthropic" || host == "api.anthropic.com"))
	if anthropic {
		compat.anthropicMessages = true
		compat.anthropicFirstParty = host == "api.anthropic.com"
		compat.supportsAnthropicCache = true
		compat.supportsUsageInStreaming = true
		applyCompatOverrides(&compat, provider.Compat)
		return compat
	}

	// A reasoning model takes max_completion_tokens wherever it is served:
	// an OpenAI-compatible proxy in front of an o-series model has the same
	// field name as OpenAI itself.
	compat.useMaxCompletionTokens = isReasoningModel(model)
	switch {
	case name == spec.ProviderOpenRouter || host == "openrouter.ai":
		// OpenRouter only accepts cache_control content parts on Claude
		// models; other models reject the marked content parts.
		compat.openRouter = true
		compat.supportsCacheControl = isAnthropicModel(model)
		compat.supportsAutomaticCache = compat.supportsCacheControl
		compat.supportsReasoningEffort = true
	case name == spec.ProviderOpenCodeGo || host == "opencode.ai":
		compat.sessionHeader = "x-opencode-session"
	case name == spec.ProviderOpenAI || host == "api.openai.com":
		compat.supportsPromptCacheKey = true
		compat.supportsPromptCacheRetention = true
		compat.supportsReasoningEffort = true
	case name == spec.ProviderDeepSeek || host == "api.deepseek.com":
		compat.returnsReasoning = true
	}
	applyCompatOverrides(&compat, provider.Compat)
	return compat
}

// applyCompatOverrides applies the explicit provider config last so an
// operator can opt in or out of any resolved default.
func applyCompatOverrides(compat *providerCompat, overrides *spec.ProviderCompat) {
	if overrides == nil {
		return
	}
	if overrides.SupportsUsageInStreaming != nil {
		compat.supportsUsageInStreaming = *overrides.SupportsUsageInStreaming
	}
	if overrides.SupportsCacheControl != nil {
		compat.supportsCacheControl = *overrides.SupportsCacheControl
		compat.supportsAnthropicCache = *overrides.SupportsCacheControl
	}
	if overrides.SupportsPromptCacheKey != nil {
		compat.supportsPromptCacheKey = *overrides.SupportsPromptCacheKey
	}
	if overrides.SupportsPromptCacheRetention != nil {
		compat.supportsPromptCacheRetention = *overrides.SupportsPromptCacheRetention
	}
	if overrides.SupportsReasoningEffort != nil {
		compat.supportsReasoningEffort = *overrides.SupportsReasoningEffort
	}
	if overrides.UseMaxCompletionTokens != nil {
		compat.useMaxCompletionTokens = *overrides.UseMaxCompletionTokens
	}
}

func baseURLHost(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	return strings.ToLower(parsed.Hostname())
}

// isAnthropicModel matches the Claude model ids an OpenRouter cache_control
// part is valid for.
func isAnthropicModel(model string) bool {
	id := strings.ToLower(strings.TrimSpace(model))
	if id == "" {
		return false
	}
	if strings.HasPrefix(id, "anthropic/") || strings.HasPrefix(id, "claude") {
		return true
	}
	if _, tail, ok := strings.Cut(id, "/"); ok {
		return strings.HasPrefix(tail, "claude")
	}
	return false
}

// isReasoningModel matches the OpenAI reasoning families that take
// max_completion_tokens instead of max_tokens.
func isReasoningModel(model string) bool {
	id := strings.ToLower(strings.TrimSpace(model))
	if _, tail, ok := strings.Cut(id, "/"); ok {
		id = tail
	}
	for _, prefix := range []string{"o1", "o3", "o4", "gpt-5"} {
		if strings.HasPrefix(id, prefix) {
			return true
		}
	}
	return false
}

// cacheRetention normalizes a requested retention. An empty value means the
// provider's default short-lived cache.
func cacheRetention(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "none":
		return "none"
	case "long":
		return "long"
	default:
		return "short"
	}
}

// CacheTTL is how long a prompt cache entry outlives its last use under a
// retention. Long retention is an hour on Anthropic and OpenRouter and up to a
// day on OpenAI, so an hour is the bound every provider honours; short and an
// unhinted cache are Anthropic's 5 minutes, the lower bound of OpenAI's
// in-memory retention. Erring short only costs one cache write on a cache that
// was still warm.
func CacheTTL(retention string) time.Duration {
	if cacheRetention(retention) == "long" {
		return time.Hour
	}
	return 5 * time.Minute
}

const (
	KeysDirName   = "keys"
	keyFilePerm   = 0o600
	permOtherBits = 0o077
	secretPrefix  = "provider/"
)

type SecretSource interface {
	Secret(name string) (string, bool, error)
}

// Renewer is a SecretSource with keys that end, such as those of a sign-in.
// Renew renews the key of a provider when it is about to.
type Renewer interface {
	Renew(ctx context.Context, provider string) error
}

type KeyResolver struct {
	Providers map[string]spec.Provider
	AgentDir  string
	Env       func(string) string
	Secrets   SecretSource
}

func (r KeyResolver) APIKey(ctx context.Context, provider string) (string, error) {
	if ctx == nil {
		return "", ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	name := strings.TrimSpace(provider)
	if err := spec.CheckProviderName(name); err != nil {
		return "", fmt.Errorf("%w: %w", ErrUnknownProvider, err)
	}
	if r.Secrets != nil {
		if accounts, ok := r.Secrets.(AccountSource); ok {
			cred, err := accounts.Credential(ctx, name, AccountFor(ctx, name))
			if err != nil {
				return "", err
			}
			key := strings.TrimSpace(cred.Key)
			if key == "" {
				return "", fmt.Errorf("%w: %s", ErrNoKey, name)
			}
			return key, nil
		}
		if renewer, ok := r.Secrets.(Renewer); ok {
			if err := renewer.Renew(ctx, name); err != nil {
				return "", fmt.Errorf("llm: the key of %s: %w", name, err)
			}
		}
		return r.secretKey(name)
	}
	env := r.Env
	if env == nil {
		env = os.Getenv
	}
	if configured, ok := spec.LookupProvider(r.Providers, name); ok && configured.APIKeyEnv != "" {
		if key := strings.TrimSpace(env(configured.APIKeyEnv)); key != "" {
			return key, nil
		}
	}
	if key := strings.TrimSpace(env(spec.APIKeyEnvName(name))); key != "" {
		return key, nil
	}
	return r.fileKey(name)
}

func (r KeyResolver) secretKey(provider string) (string, error) {
	key, ok, err := r.Secrets.Secret(secretPrefix + provider)
	if err != nil {
		return "", fmt.Errorf("llm: read the secret for %s: %w", provider, err)
	}
	key = strings.TrimSpace(key)
	if !ok || key == "" {
		return "", fmt.Errorf("%w: %s", ErrNoKey, provider)
	}
	return key, nil
}

func (r KeyResolver) fileKey(provider string) (string, error) {
	if strings.TrimSpace(r.AgentDir) == "" {
		return "", fmt.Errorf("%w: %s", ErrNoKey, provider)
	}
	path := filepath.Join(r.AgentDir, KeysDirName, provider)
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "", fmt.Errorf("%w: %s", ErrNoKey, provider)
	case err != nil:
		return "", fmt.Errorf("llm: stat the key file for %s: %w", provider, err)
	case !info.Mode().IsRegular():
		return "", fmt.Errorf("llm: the key file for %s is not a regular file", provider)
	case runtime.GOOS != "windows" && info.Mode().Perm()&permOtherBits != 0:
		return "", fmt.Errorf("%w: %s is %04o, want %04o", ErrKeyFileMode, path, info.Mode().Perm(), keyFilePerm)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("llm: read the key file for %s: %w", provider, err)
	}
	key := strings.TrimSpace(string(data))
	if key == "" {
		return "", fmt.Errorf("%w: %s", ErrNoKey, provider)
	}
	return key, nil
}

// Usage is the normalized token accounting of one completion. CacheReadTokens
// are prompt tokens the provider served from its prompt cache; they are part
// of PromptTokens for every provider that reports them. ReasoningTokens is the
// share of CompletionTokens the model spent thinking, reported separately so a
// cheap reply that thought hard is still accounted for.
type Usage struct {
	PromptTokens       int64
	CompletionTokens   int64
	TotalTokens        int64
	CacheReadTokens    int64
	CacheWriteTokens   int64
	CacheWrite5mTokens int64
	CacheWrite1hTokens int64
	ReasoningTokens    int64
	ServiceTier        string
}

// usageFields covers every provider spelling of the usage object. The OpenAI
// family nests cache reads under prompt_tokens_details, DeepSeek puts them at
// the top level, and Anthropic names them cache_*_input_tokens.
type usageFields struct {
	PromptTokens             int64  `json:"prompt_tokens"`
	CompletionTokens         int64  `json:"completion_tokens"`
	TotalTokens              int64  `json:"total_tokens"`
	InputTokens              int64  `json:"input_tokens"`
	OutputTokens             int64  `json:"output_tokens"`
	ReasoningTokens          int64  `json:"reasoning_tokens"`
	CacheReadInputTokens     int64  `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64  `json:"cache_creation_input_tokens"`
	PromptCacheHitTokens     int64  `json:"prompt_cache_hit_tokens"`
	PromptCacheMissTokens    int64  `json:"prompt_cache_miss_tokens"`
	CacheWriteTokens         int64  `json:"cache_write_tokens"`
	ServiceTier              string `json:"service_tier"`
	CacheCreation            *struct {
		Ephemeral5mInputTokens int64 `json:"ephemeral_5m_input_tokens"`
		Ephemeral1hInputTokens int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
	PromptTokensDetails *struct {
		CachedTokens int64 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails *struct {
		ReasoningTokens int64 `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

// ParseUsage normalizes a provider usage object. It reports false for an
// absent or empty payload so callers can skip a usage update.
func ParseUsage(raw json.RawMessage) (Usage, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return Usage{}, false
	}
	var fields usageFields
	if err := json.Unmarshal(raw, &fields); err != nil {
		return Usage{}, false
	}
	usage := Usage{
		PromptTokens:     fields.PromptTokens,
		CompletionTokens: fields.CompletionTokens,
		TotalTokens:      fields.TotalTokens,
		CacheWriteTokens: fields.CacheCreationInputTokens,
		ReasoningTokens:  fields.ReasoningTokens,
		ServiceTier:      fields.ServiceTier,
	}
	if fields.CacheCreation != nil {
		usage.CacheWrite5mTokens = fields.CacheCreation.Ephemeral5mInputTokens
		usage.CacheWrite1hTokens = fields.CacheCreation.Ephemeral1hInputTokens
	}
	if usage.CacheWriteTokens == 0 {
		// OpenRouter and a few OpenAI-compatible proxies report the stored
		// prefix as cache_write_tokens rather than Anthropic's spelling.
		usage.CacheWriteTokens = fields.CacheWriteTokens
	}
	if usage.CacheWriteTokens == 0 {
		usage.CacheWriteTokens = usage.CacheWrite5mTokens + usage.CacheWrite1hTokens
	}
	if usage.ReasoningTokens == 0 && fields.CompletionTokensDetails != nil {
		usage.ReasoningTokens = fields.CompletionTokensDetails.ReasoningTokens
	}
	usage.CacheReadTokens = fields.CacheReadInputTokens
	if usage.CacheReadTokens == 0 {
		usage.CacheReadTokens = fields.PromptCacheHitTokens
	}
	if usage.CacheReadTokens == 0 && fields.PromptTokensDetails != nil {
		usage.CacheReadTokens = fields.PromptTokensDetails.CachedTokens
	}
	// Anthropic reports the uncached input, the cache read and the cache
	// write separately, so the prompt size is their sum. DeepSeek's
	// prompt_cache_miss_tokens is deliberately ignored: a miss is not a
	// cache write.
	if fields.PromptTokens == 0 && (fields.InputTokens != 0 || usage.CacheReadTokens != 0 || usage.CacheWriteTokens != 0) {
		usage.PromptTokens = fields.InputTokens + usage.CacheReadTokens + usage.CacheWriteTokens
	}
	// output_tokens is the only completion count Anthropic and some proxies
	// report; map it whenever the OpenAI field is absent, whether or not a
	// prompt count came along with it.
	if usage.CompletionTokens == 0 {
		usage.CompletionTokens = fields.OutputTokens
	}
	if usage.TotalTokens == 0 {
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	}
	if usage.PromptTokens == 0 && usage.CompletionTokens == 0 && usage.TotalTokens == 0 {
		return Usage{}, false
	}
	return usage, true
}

type ByteBudget struct {
	limit  int
	buffer []byte
	reason string
}

// appendWriter appends what is written to buf.
type appendWriter struct{ buf []byte }

func (w *appendWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	return len(p), nil
}

// encodeRequest is v as the JSON of a request, encoded into one buffer sized
// from the conversation: json.Marshal would grow its buffer step by step and
// then copy the result, which for a long conversation is most of a turn's
// cost.
func encodeRequest(v any, req ChatRequest) ([]byte, error) {
	size := 1024
	if wire, ok := v.(wireRequest); ok {
		for _, m := range wire.Messages {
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
	// The encoder writes through its own pooled buffer into this one, sized
	// once: given a bytes.Buffer it would grow it for the worst-case escaping
	// of every long string. The v1 options keep the output byte for byte what
	// json.Marshal makes.
	out := &appendWriter{buf: make([]byte, 0, size+size/8)}
	options := json.DefaultOptionsV1()
	if err := jsonv2.MarshalEncode(jsontext.NewEncoder(out, options), v, options); err != nil {
		return nil, err
	}
	return bytes.TrimRight(out.buf, "\n"), nil
}

func NewByteBudget(limit, hint int) *ByteBudget {
	return &ByteBudget{limit: limit, buffer: make([]byte, 0, hint)}
}

// Bytes is the output written so far.
func (b *ByteBudget) Bytes() []byte {
	return b.buffer
}

// WriteLine appends line n, with an unpadded line number, and reports whether it
// fit; see Write.
func (b *ByteBudget) WriteLine(n int, text []byte) bool {
	if b.reason != "" {
		return false
	}
	digits := 1
	for v := n; v >= 10; v /= 10 {
		digits++
	}
	need := digits + 1 + len(text) + 1
	if remaining := b.limit - len(b.buffer); remaining <= 0 || need > remaining {
		b.SetReason("bytes")
		return false
	}
	b.buffer = strconv.AppendInt(b.buffer, int64(n), 10)
	b.buffer = append(b.buffer, '\t')
	b.buffer = append(b.buffer, text...)
	b.buffer = append(b.buffer, '\n')
	return true
}

func (b *ByteBudget) Len() int {
	return len(b.buffer)
}

func (b *ByteBudget) Reason() string {
	return b.reason
}

func (b *ByteBudget) SetReason(reason string) {
	if b.reason == "" {
		b.reason = reason
	}
}
