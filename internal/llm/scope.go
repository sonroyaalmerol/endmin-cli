package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const (
	ScopeSlot                     = "classifier"
	ScopeVerdictTool              = "submit_verdict"
	ScopeTool                     = "submit_scope"
	ScopeTimeout                  = 60 * time.Second
	ScopeReasonMaxRunes           = 280
	ScopeVerdictReasonUnavailable = "scope check unavailable"

	verdictToolDescription = "Submit the verdict for the stage output."
	scopeToolDescription   = "Submit the scope verdict for the recent agent activity."
	verdictSchemaName      = "stage_verdict"
	scopeSchemaName        = "stage_scope"
	judgeRepairTurns       = 2
	judgePlaceholder       = "(empty reply)"
	judgeRepairFmt         = "Your previous reply was rejected: %s. Reply again with only the JSON object {\"verdict\":\"accept|revise|recover|halt\",\"reason\":\"...\"}."
	scopeRepairFmt         = "Your previous reply was rejected: %s. Reply again with only the JSON object {\"inScope\":true|false,\"reason\":\"...\"}."
)

var (
	ErrScopeNilContext = errors.New("scope: nil context")
	errInvalidReply    = errors.New("scope: the reply is not a verdict")
)

type statusCoder interface {
	HTTPStatusCode() int
}

type ScopeChecker struct {
	Cfg      spec.ModelConfig
	Models   spec.Models
	Ledger   *FailoverLedger
	Runnable FailoverRunnable
	Notify   func(string)
	Now      func() time.Time
	Timeout  time.Duration

	once sync.Once
}

func NewScopeChecker(cfg spec.ModelConfig, models spec.Models) *ScopeChecker {
	return &ScopeChecker{Cfg: cfg, Models: models}
}

type reply struct {
	Verdict string `json:"verdict"`
	Reason  string `json:"reason"`
}

type turnReply struct {
	InScope *bool  `json:"inScope"`
	Reason  string `json:"reason"`
}

func (c *ScopeChecker) Judge(ctx context.Context, task string, o spec.StageOutput) (spec.Verdict, string, error) {
	if c == nil || c.Models == nil {
		return spec.VerdictAccept, ScopeVerdictReasonUnavailable, nil
	}
	if ctx == nil {
		return "", "", ErrScopeNilContext
	}
	list := c.list()
	if len(list) == 0 {
		c.warn()
		return spec.VerdictAccept, ScopeVerdictReasonUnavailable, nil
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout()*2)
	defer cancel()
	var verdict spec.Verdict
	var reason string
	_, err := FailoverWalk(ctx, FailoverWalkOptions{
		Slot:     ScopeSlot,
		List:     list,
		Runnable: c.Runnable,
		Ledger:   c.ledger(),
		Try: func(model string) error {
			return c.ask(ctx, func(ctx context.Context) error {
				got, gotReason, err := c.judge(ctx, model, task, o)
				if err == nil {
					verdict, reason = got, gotReason
				}
				return err
			})
		},
	})
	if err != nil {
		c.warn()
		return spec.VerdictAccept, ScopeVerdictReasonUnavailable, nil
	}
	return verdict, reason, nil
}

func (c *ScopeChecker) Turn(ctx context.Context, stage, contract, summary string) (bool, string, error) {
	if c == nil || c.Models == nil {
		return true, ScopeVerdictReasonUnavailable, nil
	}
	if ctx == nil {
		return false, "", ErrScopeNilContext
	}
	list := c.list()
	if len(list) == 0 {
		c.warn()
		return true, ScopeVerdictReasonUnavailable, nil
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout()*2)
	defer cancel()
	inScope := true
	reason := ""
	_, err := FailoverWalk(ctx, FailoverWalkOptions{
		Slot:     ScopeSlot,
		List:     list,
		Runnable: c.Runnable,
		Ledger:   c.ledger(),
		Try: func(model string) error {
			return c.ask(ctx, func(ctx context.Context) error {
				got, gotReason, err := c.check(ctx, model, stage, contract, summary)
				if err == nil {
					inScope, reason = got, gotReason
				}
				return err
			})
		},
	})
	if err != nil {
		c.warn()
		return true, ScopeVerdictReasonUnavailable, nil
	}
	return inScope, reason, nil
}

// list are the models to ask, in order. The one the session runs on comes
// last: it works, so there is always someone to ask.
func (c *ScopeChecker) list() []string {
	list := slices.DeleteFunc(c.Cfg.ScopeList(), spec.IsPattern)
	if key := c.Models.Current().ModelKey(); key != "" {
		list = append(list, key)
	}
	return list
}

// Slow says that only models that come as agent processes can be asked, which
// takes too long to wait for in the middle of a turn.
func (c *ScopeChecker) Slow() bool {
	if c == nil || c.Models == nil {
		return false
	}
	list := c.list()
	return len(list) > 0 && !slices.ContainsFunc(list, func(key string) bool {
		name, _, _ := strings.Cut(key, "/")
		provider, known := c.Cfg.Provider(name)
		return !spec.IsAntigravity(key) && known && provider.TransportKind() != spec.ProviderKindACP
	})
}

// ask has one model answer within its share of the time, so that one that
// hangs leaves some for the next. Whatever goes wrong, the next is tried.
func (c *ScopeChecker) ask(ctx context.Context, try func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout()*2/3)
	defer cancel()
	err := try(ctx)
	if err != nil && FailoverClassify(err) == FailoverNone {
		return FailoverWith(FailoverUnavailable, err)
	}
	return err
}

func (c *ScopeChecker) timeout() time.Duration {
	if c.Timeout > 0 {
		return c.Timeout
	}
	return ScopeTimeout
}

func (c *ScopeChecker) ledger() *FailoverLedger {
	if c.Ledger != nil {
		return c.Ledger
	}
	return NewFailoverLedger(c.Now)
}

func (c *ScopeChecker) warn() {
	c.once.Do(func() {
		if c.Notify != nil {
			c.Notify(ScopeVerdictReasonUnavailable)
		}
	})
}

func (c *ScopeChecker) judge(ctx context.Context, model, task string, o spec.StageOutput) (spec.Verdict, string, error) {
	if IsDecisionModel(model) {
		return c.judgeDecided(ctx, model, task, o)
	}
	req := c.request(model, ScopeSystemPrompt, content(task, o), verdictSchemaName, verdictSchema)
	return exchange(c, ctx, req, ScopeVerdictTool, verdictToolDescription, judgeRepairFmt, parseVerdict)
}

func (c *ScopeChecker) check(ctx context.Context, model, stage, contract, summary string) (bool, string, error) {
	if IsDecisionModel(model) {
		return c.checkDecided(ctx, model, stage, contract, summary)
	}
	req := c.request(model, ScopeTurnSystemPrompt, turnContent(stage, contract, summary), scopeSchemaName, turnSchema)
	return exchange(c, ctx, req, ScopeTool, scopeToolDescription, scopeRepairFmt, parseTurn)
}

func (c *ScopeChecker) request(model, system, content, schemaName, schema string) spec.CompleteRequest {
	provider, id, _ := strings.Cut(model, "/")
	ref := spec.ModelRef{Provider: provider, ID: id}
	return spec.CompleteRequest{
		Model:          ref,
		SystemPrompt:   system,
		Messages:       []spec.Message{{Role: "user", Content: content, Timestamp: c.millis()}},
		MaxTokens:      spec.CapMaxTokens(c.Models, ref, judgeMaxTokens),
		CacheRetention: judgeRetention,
		// A label takes no thought, and nobody reads it.
		Reasoning: spec.LeastEffort,
		ResponseFormat: &spec.ResponseFormat{
			Type:   "json_schema",
			Name:   schemaName,
			Schema: json.RawMessage(schema),
			Strict: true,
		},
	}
}

func exchange[T any](c *ScopeChecker, ctx context.Context, req spec.CompleteRequest, tool, toolDescription, repairFmt string, parse func(string) (T, string, error)) (T, string, error) {
	var zero T
	var body string
	var rejected error
	for attempt := 0; ; attempt++ {
		var err error
		body, err = c.call(ctx, req, tool, toolDescription)
		if err != nil && !errors.Is(err, errInvalidReply) {
			return zero, "", err
		}
		if err == nil {
			value, reason, parseErr := parse(body)
			if parseErr == nil {
				return value, reason, nil
			}
			err = parseErr
		}
		if attempt >= judgeRepairTurns {
			return zero, "", errors.Join(errInvalidReply, rejected, err)
		}
		rejected = err
		content := strings.TrimSpace(body)
		if content == "" {
			content = judgePlaceholder
		}
		req.Messages = append(req.Messages,
			spec.Message{Role: "assistant", Content: content, Timestamp: c.millis()},
			spec.Message{Role: "user", Content: fmt.Sprintf(repairFmt, err), Timestamp: c.millis()},
		)
	}
}

func (c *ScopeChecker) call(ctx context.Context, req spec.CompleteRequest, tool, toolDescription string) (string, error) {
	res, err := c.Models.Complete(ctx, req)
	if err != nil || res.StopReason == "error" {
		if !formatUnsupported(res, err) {
			return "", completeError(res, err)
		}
		schema := json.RawMessage(nil)
		if req.ResponseFormat != nil {
			schema = req.ResponseFormat.Schema
		}
		req.ResponseFormat = nil
		req.Tools = []spec.ToolSpec{{
			Name:        tool,
			Description: toolDescription,
			Parameters:  schema,
		}}
		req.ToolChoice = &spec.ToolChoice{Type: "function", Name: tool}
		res, err = c.Models.Complete(ctx, req)
		if err != nil || res.StopReason == "error" {
			return "", completeError(res, err)
		}
	}
	body, ok := verdictBody(res, tool)
	if !ok {
		return "", errInvalidReply
	}
	return body, nil
}

func completeError(res spec.CompleteResponse, err error) error {
	if err != nil {
		return err
	}
	return fmt.Errorf("scope: the completion failed: %s", res.ErrorMessage)
}

func formatUnsupported(res spec.CompleteResponse, err error) bool {
	var coder statusCoder
	if errors.As(err, &coder) {
		return unsupportedStatus(coder.HTTPStatusCode())
	}
	if res.StopReason == "error" {
		return unsupportedStatusText(res.ErrorMessage)
	}
	if err != nil {
		return unsupportedStatusText(err.Error())
	}
	return false
}

func unsupportedStatus(status int) bool {
	return status == 400 || status == 404 || status == 422
}

func unsupportedStatusText(text string) bool {
	lower := strings.ToLower(text)
	if !strings.Contains(lower, "400") && !strings.Contains(lower, "422") && !strings.Contains(lower, "404") {
		return false
	}
	return strings.Contains(lower, "response_format") || strings.Contains(lower, "json_schema") || strings.Contains(lower, "schema") || strings.Contains(lower, "tool")
}

func verdictBody(res spec.CompleteResponse, tool string) (string, bool) {
	var blocks []string
	for _, block := range res.Content {
		if block.Type == "text" && strings.TrimSpace(block.Text) != "" {
			blocks = append(blocks, block.Text)
		}
	}
	if len(blocks) > 0 {
		return strings.Join(blocks, ""), true
	}
	for _, call := range res.ToolCalls {
		if call.Name == tool && strings.TrimSpace(call.Arguments) != "" {
			return call.Arguments, true
		}
	}
	return "", false
}

func parseVerdict(body string) (spec.Verdict, string, error) {
	object, ok := firstJSONObject(body)
	if !ok {
		return "", "", errors.New("the reply holds no JSON object")
	}
	dec := json.NewDecoder(strings.NewReader(object))
	dec.DisallowUnknownFields()
	var parsed reply
	if err := dec.Decode(&parsed); err != nil {
		return "", "", fmt.Errorf("the reply is not the verdict object: %w", err)
	}
	verdict, err := spec.ParseVerdict(parsed.Verdict)
	if err != nil {
		return "", "", err
	}
	reason := strings.TrimSpace(parsed.Reason)
	if reason == "" {
		return "", "", fmt.Errorf("verdict %q needs a reason", parsed.Verdict)
	}
	reason = clipReason(reason)
	return verdict, reason, nil
}

func parseTurn(body string) (bool, string, error) {
	object, ok := firstJSONObject(body)
	if !ok {
		return false, "", errors.New("the reply holds no JSON object")
	}
	dec := json.NewDecoder(strings.NewReader(object))
	dec.DisallowUnknownFields()
	var parsed turnReply
	if err := dec.Decode(&parsed); err != nil {
		return false, "", fmt.Errorf("the reply is not the scope object: %w", err)
	}
	if parsed.InScope == nil {
		return false, "", errors.New("the scope object has no inScope field")
	}
	reason := strings.TrimSpace(parsed.Reason)
	if reason == "" {
		return false, "", errors.New("the scope verdict needs a reason")
	}
	reason = clipReason(reason)
	return *parsed.InScope, reason, nil
}

func firstJSONObject(text string) (string, bool) {
	start := strings.IndexByte(text, '{')
	if start < 0 {
		return "", false
	}
	depth := 0
	for i := start; i < len(text); i++ {
		switch text[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return text[start : i+1], true
			}
		}
	}
	return "", false
}

func (c *ScopeChecker) millis() int64 {
	if c.Now != nil {
		return c.Now().UnixMilli()
	}
	return time.Now().UnixMilli()
}

// clipReason cuts a reason that is longer than it should be. The verdict it
// comes with counts all the same: asking again would only cost it twice.
func clipReason(reason string) string {
	reason = strings.TrimSpace(reason)
	if utf8.RuneCountInString(reason) <= ScopeReasonMaxRunes {
		return reason
	}
	return string([]rune(reason)[:ScopeReasonMaxRunes-1]) + "…"
}
