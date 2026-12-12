package router

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

const (
	JudgeStage               = "review"
	JudgeVerdictTool         = "submit_verdict"
	JudgeTimeout             = 60 * time.Second
	JudgeReasonMaxRunes      = 280
	VerdictReasonUnavailable = "classifier unavailable"

	judgeMaxTokens   = 300
	judgeRepairTurns = 2
	judgeTaskChars   = 2000
	judgeOutputChars = 6000
	judgeRetention   = "short"
	judgeSchemaName  = "stage_verdict"
	judgePlaceholder = "(empty reply)"
	judgeRepairFmt   = "Your previous reply was rejected: %s. Reply again with only the JSON object {\"verdict\":\"accept|revise|recover|halt\",\"reason\":\"...\"}."
)

const JudgeSystemPrompt = `You judge the saved output of one stage of a staged engineering workflow against the task. Do not rewrite the output.
Reply with exactly one verdict from this closed set:
accept: the output fits the task; the stage's recorded outcome decides what happens next.
revise: the output does not fit the task; the same stage must be redone and the reason states what to fix.
recover: the premise is wrong, so the work must restart from research; the reason states why.
halt: the work cannot continue; the reason states the blocker.
Reply JSON only: {"verdict":"accept|revise|recover|halt","reason":"<at most 280 characters>"}`

const JudgeToolDescription = "Submit the verdict for the stage output."

const judgeSchema = `{"type":"object","additionalProperties":false,"required":["verdict","reason"],"properties":{"verdict":{"type":"string","enum":["accept","revise","recover","halt"]},"reason":{"type":"string","minLength":1,"maxLength":280}}}`

var (
	errInvalidVerdictReply = errors.New("router: the judge reply is not a verdict")
	ErrNilContext          = errors.New("router: nil context")
)

type statusCoder interface {
	HTTPStatusCode() int
}

type Judge struct {
	Cfg       modelconfig.Config
	Models    ports.Models
	AgentDir  string
	Now       func() time.Time
	Timeout   time.Duration
	Available func(ctx context.Context, key string) bool
}

func NewJudge(cfg modelconfig.Config, models ports.Models, agentDir string) *Judge {
	return &Judge{Cfg: cfg, Models: models, AgentDir: agentDir}
}

type judgeReply struct {
	Verdict string `json:"verdict"`
	Reason  string `json:"reason"`
}

func (j *Judge) Judge(ctx context.Context, task string, o pipeline.Output) (pipeline.Verdict, string, error) {
	if j == nil || j.Models == nil {
		return pipeline.VerdictAccept, VerdictReasonUnavailable, nil
	}
	if ctx == nil {
		return "", "", ErrNilContext
	}
	timeout := j.Timeout
	if timeout <= 0 {
		timeout = JudgeTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	keys := j.candidateKeys(ctx)
	if len(keys) == 0 {
		return pipeline.VerdictAccept, VerdictReasonUnavailable, nil
	}
	for _, key := range j.ranked(ctx, task, keys) {
		if !j.available(ctx, key) {
			continue
		}
		verdict, reason, err := j.ask(ctx, key, task, o)
		switch {
		case err == nil:
			return verdict, reason, nil
		case errors.Is(err, errInvalidVerdictReply):
			return pipeline.VerdictAccept, VerdictReasonUnavailable, nil
		}
	}
	return pipeline.VerdictAccept, VerdictReasonUnavailable, nil
}

func (j *Judge) candidateKeys(ctx context.Context) []string {
	var keys []string
	if listed, err := j.Models.Available(ctx); err == nil {
		keys = ports.Keys(listed)
	}
	keys = append(keys, j.configuredKeys()...)
	seen := make(map[string]bool, len(keys))
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		if key == "" || seen[key] || modelconfig.IsPattern(key) || modelconfig.IsAntigravity(key) || j.Cfg.ExcludedKey(key) {
			continue
		}
		seen[key] = true
		out = append(out, key)
	}
	return out
}

func (j *Judge) configuredKeys() []string {
	cfg := j.Cfg
	var keys []string
	if cfg.Router != nil {
		keys = append(keys, cfg.Router.Decider)
	}
	keys = append(keys, cfg.Chain(role.Reviewer)...)
	keys = append(keys, cfg.Chain(role.Compactor)...)
	keys = append(keys, cfg.Chain(role.Scout)...)
	keys = append(keys, cfg.Chain(role.Classifier)...)
	return keys
}

func (j *Judge) ranked(ctx context.Context, task string, keys []string) []string {
	cfg := j.Cfg.RouterConfig()
	skip := 1.0
	cfg.SkipThreshold = &skip
	deps := Deps{Cfg: cfg, Models: j.Models, AgentDir: j.AgentDir, Now: j.Now}
	decision := Order(ctx, deps, JudgeStage, task, keys)
	order := ApplyOrder(keys, decision, nil)
	if len(order) == 0 {
		order = slices.Clone(keys)
	}
	return cheapestFirst(order, decision.Ranked)
}

func cheapestFirst(order []string, ranked []Scored) []string {
	costs := make(map[string]float64, len(ranked))
	for _, scored := range ranked {
		if scored.Known {
			costs[scored.Key] = scored.C
		}
	}
	slices.SortStableFunc(order, func(a, b string) int {
		costA, knownA := costs[a]
		costB, knownB := costs[b]
		switch {
		case knownA && knownB:
			return cmp.Compare(costA, costB)
		case knownA:
			return -1
		case knownB:
			return 1
		}
		return 0
	})
	return order
}

func (j *Judge) available(ctx context.Context, key string) bool {
	if j.Available != nil {
		return j.Available(ctx, key)
	}
	provider, id, ok := strings.Cut(key, "/")
	if !ok {
		return false
	}
	if _, found := j.Models.Find(provider, id); !found {
		return false
	}
	apiKey, err := j.Models.APIKey(ctx, provider)
	return err == nil && apiKey != ""
}

func (j *Judge) ask(ctx context.Context, key, task string, o pipeline.Output) (pipeline.Verdict, string, error) {
	provider, id, _ := strings.Cut(key, "/")
	ref := ports.ModelRef{Provider: provider, ID: id}
	req := ports.CompleteRequest{
		Model:          ref,
		SystemPrompt:   JudgeSystemPrompt,
		Messages:       []ports.Message{{Role: "user", Content: judgeContent(task, o), Timestamp: j.millis()}},
		MaxTokens:      ports.CapMaxTokens(j.Models, ref, judgeMaxTokens),
		CacheRetention: judgeRetention,
		ResponseFormat: &ports.ResponseFormat{
			Type:   "json_schema",
			Name:   judgeSchemaName,
			Schema: json.RawMessage(judgeSchema),
			Strict: true,
		},
	}
	var rejected error
	for attempt := 0; ; attempt++ {
		body, err := j.call(ctx, req)
		if err != nil && !errors.Is(err, errInvalidVerdictReply) {
			return "", "", err
		}
		if err == nil {
			verdict, reason, parseErr := parseVerdictReply(body)
			if parseErr == nil {
				return verdict, reason, nil
			}
			err = parseErr
		}
		if attempt >= judgeRepairTurns {
			return "", "", errors.Join(errInvalidVerdictReply, rejected, err)
		}
		rejected = err
		content := strings.TrimSpace(body)
		if content == "" {
			content = judgePlaceholder
		}
		req.Messages = append(req.Messages,
			ports.Message{Role: "assistant", Content: content, Timestamp: j.millis()},
			ports.Message{Role: "user", Content: fmt.Sprintf(judgeRepairFmt, err), Timestamp: j.millis()},
		)
	}
}

func (j *Judge) call(ctx context.Context, req ports.CompleteRequest) (string, error) {
	res, err := j.Models.Complete(ctx, req)
	if err != nil || res.StopReason == "error" {
		if !formatUnsupported(res, err) {
			return "", completeError(res, err)
		}
		req.ResponseFormat = nil
		req.Tools = []ports.ToolSpec{{
			Name:        JudgeVerdictTool,
			Description: JudgeToolDescription,
			Parameters:  json.RawMessage(judgeSchema),
		}}
		req.ToolChoice = &ports.ToolChoice{Type: "function", Name: JudgeVerdictTool}
		res, err = j.Models.Complete(ctx, req)
		if err != nil || res.StopReason == "error" {
			return "", completeError(res, err)
		}
	}
	body, ok := verdictBody(res)
	if !ok {
		return "", errInvalidVerdictReply
	}
	return body, nil
}

func completeError(res ports.CompleteResponse, err error) error {
	if err != nil {
		return err
	}
	return fmt.Errorf("router: the judge completion failed: %s", res.ErrorMessage)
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
		if call.Name == JudgeVerdictTool && strings.TrimSpace(call.Arguments) != "" {
			return call.Arguments, true
		}
	}
	return "", false
}

func parseVerdictReply(body string) (pipeline.Verdict, string, error) {
	object, ok := firstJSONobject(body)
	if !ok {
		return "", "", errors.New("the reply holds no JSON object")
	}
	dec := json.NewDecoder(strings.NewReader(object))
	dec.DisallowUnknownFields()
	var reply judgeReply
	if err := dec.Decode(&reply); err != nil {
		return "", "", fmt.Errorf("the reply is not the verdict object: %w", err)
	}
	verdict, err := pipeline.ParseVerdict(reply.Verdict)
	if err != nil {
		return "", "", err
	}
	reason := strings.TrimSpace(reply.Reason)
	if reason == "" {
		return "", "", fmt.Errorf("verdict %q needs a reason", reply.Verdict)
	}
	if utf8.RuneCountInString(reason) > JudgeReasonMaxRunes {
		return "", "", fmt.Errorf("the reason is longer than %d characters", JudgeReasonMaxRunes)
	}
	return verdict, reason, nil
}

func judgeContent(task string, o pipeline.Output) string {
	parts := []string{
		"Task:\n" + TruncatePrompt(strings.TrimSpace(task), judgeTaskChars),
		"Stage: " + string(o.Stage),
		"Recorded outcome: " + string(o.Outcome),
		"Output:\n" + TruncatePrompt(o.Markdown, judgeOutputChars),
	}
	return strings.Join(parts, "\n\n")
}

func (j *Judge) millis() int64 {
	if j.Now != nil {
		return j.Now().UnixMilli()
	}
	return time.Now().UnixMilli()
}
