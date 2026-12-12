package scope

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
)

const (
	Slot                     = "classifier"
	VerdictTool              = "submit_verdict"
	Timeout                  = 60 * time.Second
	ReasonMaxRunes           = 280
	VerdictReasonUnavailable = "scope check unavailable"

	verdictToolDescription = "Submit the verdict for the stage output."
	verdictSchemaName      = "stage_verdict"
	judgeRepairTurns       = 2
	judgePlaceholder       = "(empty reply)"
	judgeRepairFmt         = "Your previous reply was rejected: %s. Reply again with only the JSON object {\"verdict\":\"accept|revise|recover|halt\",\"reason\":\"...\"}."
)

var (
	ErrNilContext   = errors.New("scope: nil context")
	errInvalidReply = errors.New("scope: the reply is not a verdict")
)

type statusCoder interface {
	HTTPStatusCode() int
}

type Checker struct {
	Cfg      modelconfig.Config
	Models   ports.Models
	Ledger   *failover.Ledger
	Runnable failover.Runnable
	Notify   func(string)
	Now      func() time.Time
	Timeout  time.Duration

	once sync.Once
}

func NewChecker(cfg modelconfig.Config, models ports.Models) *Checker {
	return &Checker{Cfg: cfg, Models: models}
}

type reply struct {
	Verdict string `json:"verdict"`
	Reason  string `json:"reason"`
}

func (c *Checker) Judge(ctx context.Context, task string, o pipeline.Output) (pipeline.Verdict, string, error) {
	if c == nil || c.Models == nil {
		return pipeline.VerdictAccept, VerdictReasonUnavailable, nil
	}
	if ctx == nil {
		return "", "", ErrNilContext
	}
	list := c.Cfg.ScopeList()
	if len(list) == 0 {
		c.warn()
		return pipeline.VerdictAccept, VerdictReasonUnavailable, nil
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout())
	defer cancel()
	var verdict pipeline.Verdict
	var reason string
	_, err := failover.Walk(ctx, failover.WalkOptions{
		Slot:     Slot,
		List:     list,
		Runnable: c.Runnable,
		Ledger:   c.ledger(),
		Try: func(model string) error {
			got, gotReason, err := c.ask(ctx, model, task, o)
			if err != nil {
				return err
			}
			verdict, reason = got, gotReason
			return nil
		},
	})
	if err != nil {
		c.warn()
		return pipeline.VerdictAccept, VerdictReasonUnavailable, nil
	}
	return verdict, reason, nil
}

func (c *Checker) timeout() time.Duration {
	if c.Timeout > 0 {
		return c.Timeout
	}
	return Timeout
}

func (c *Checker) ledger() *failover.Ledger {
	if c.Ledger != nil {
		return c.Ledger
	}
	return failover.NewLedger(c.Now)
}

func (c *Checker) warn() {
	c.once.Do(func() {
		if c.Notify != nil {
			c.Notify(VerdictReasonUnavailable)
		}
	})
}

func (c *Checker) ask(ctx context.Context, model, task string, o pipeline.Output) (pipeline.Verdict, string, error) {
	provider, id, _ := strings.Cut(model, "/")
	ref := ports.ModelRef{Provider: provider, ID: id}
	req := ports.CompleteRequest{
		Model:          ref,
		SystemPrompt:   SystemPrompt,
		Messages:       []ports.Message{{Role: "user", Content: content(task, o), Timestamp: c.millis()}},
		MaxTokens:      ports.CapMaxTokens(c.Models, ref, judgeMaxTokens),
		CacheRetention: judgeRetention,
		ResponseFormat: &ports.ResponseFormat{
			Type:   "json_schema",
			Name:   verdictSchemaName,
			Schema: json.RawMessage(verdictSchema),
			Strict: true,
		},
	}
	return c.complete(ctx, req)
}

func (c *Checker) complete(ctx context.Context, req ports.CompleteRequest) (pipeline.Verdict, string, error) {
	var body string
	var rejected error
	for attempt := 0; ; attempt++ {
		var err error
		body, err = c.call(ctx, req)
		if err != nil && !errors.Is(err, errInvalidReply) {
			return "", "", err
		}
		if err == nil {
			verdict, reason, parseErr := parseVerdict(body)
			if parseErr == nil {
				return verdict, reason, nil
			}
			err = parseErr
		}
		if attempt >= judgeRepairTurns {
			return "", "", errors.Join(errInvalidReply, rejected, err)
		}
		rejected = err
		content := strings.TrimSpace(body)
		if content == "" {
			content = judgePlaceholder
		}
		req.Messages = append(req.Messages,
			ports.Message{Role: "assistant", Content: content, Timestamp: c.millis()},
			ports.Message{Role: "user", Content: fmt.Sprintf(judgeRepairFmt, err), Timestamp: c.millis()},
		)
	}
}

func (c *Checker) call(ctx context.Context, req ports.CompleteRequest) (string, error) {
	res, err := c.Models.Complete(ctx, req)
	if err != nil || res.StopReason == "error" {
		if !formatUnsupported(res, err) {
			return "", completeError(res, err)
		}
		req.ResponseFormat = nil
		req.Tools = []ports.ToolSpec{{
			Name:        VerdictTool,
			Description: verdictToolDescription,
			Parameters:  json.RawMessage(verdictSchema),
		}}
		req.ToolChoice = &ports.ToolChoice{Type: "function", Name: VerdictTool}
		res, err = c.Models.Complete(ctx, req)
		if err != nil || res.StopReason == "error" {
			return "", completeError(res, err)
		}
	}
	body, ok := verdictBody(res)
	if !ok {
		return "", errInvalidReply
	}
	return body, nil
}

func completeError(res ports.CompleteResponse, err error) error {
	if err != nil {
		return err
	}
	return fmt.Errorf("scope: the completion failed: %s", res.ErrorMessage)
}

func formatUnsupported(res ports.CompleteResponse, err error) bool {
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

func verdictBody(res ports.CompleteResponse) (string, bool) {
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
		if call.Name == VerdictTool && strings.TrimSpace(call.Arguments) != "" {
			return call.Arguments, true
		}
	}
	return "", false
}

func parseVerdict(body string) (pipeline.Verdict, string, error) {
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
	verdict, err := pipeline.ParseVerdict(parsed.Verdict)
	if err != nil {
		return "", "", err
	}
	reason := strings.TrimSpace(parsed.Reason)
	if reason == "" {
		return "", "", fmt.Errorf("verdict %q needs a reason", parsed.Verdict)
	}
	if utf8.RuneCountInString(reason) > ReasonMaxRunes {
		return "", "", fmt.Errorf("the reason is longer than %d characters", ReasonMaxRunes)
	}
	return verdict, reason, nil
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

func (c *Checker) millis() int64 {
	if c.Now != nil {
		return c.Now().UnixMilli()
	}
	return time.Now().UnixMilli()
}
