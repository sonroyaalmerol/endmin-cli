package classifier

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/progress"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const (
	ScopeSlot                     = "classifier"
	ScopeTimeout                  = 60 * time.Second
	ScopeReasonMaxRunes           = 280
	ScopeVerdictReasonUnavailable = "scope check unavailable"
	ScopeVerdictTooUnsure         = "; accepted, as that is too unsure to redo the stage"

	judgePlaceholder = "(empty reply)"
)

func init() {
	prompt.Value("ScopeReasonMaxRunes", ScopeReasonMaxRunes)
}

var (
	errInvalidReply = errors.New("classifier: the reply is not an answer")
	errNoDecider    = errors.New("this host cannot ask decision models")
)

type statusCoder interface {
	HTTPStatusCode() int
}

type ScopeChecker struct {
	Cfg spec.ModelConfig
	// Load, when set, is asked for the config on every use instead of Cfg, so a
	// checker that lives as long as a run sees a change in the settings.
	Load     func() spec.ModelConfig
	Models   spec.Models
	Ledger   *failover.Ledger
	Runnable failover.Runnable
	Notify   func(string)
	Now      func() time.Time
	Timeout  time.Duration

	once sync.Once
}

func NewScopeChecker(cfg spec.ModelConfig, models spec.Models) *ScopeChecker {
	return &ScopeChecker{Cfg: cfg, Models: models}
}

// NewLiveScopeChecker is a checker that reads the config from load each time.
func NewLiveScopeChecker(load func() spec.ModelConfig, models spec.Models) *ScopeChecker {
	return &ScopeChecker{Load: load, Models: models}
}

func (c *ScopeChecker) config() spec.ModelConfig {
	if c.Load != nil {
		return c.Load()
	}
	return c.Cfg
}

var verdictOptions = [][2]string{
	{string(spec.VerdictAccept), "The output conforms to the stage contract and fits the task."},
	{string(spec.VerdictRevise), "The output does not conform to the contract or does not fit the task; the same stage must be redone."},
	{string(spec.VerdictRecover), "The premise is wrong, so the work must restart from research."},
	{string(spec.VerdictHalt), "The work cannot continue."},
}

// Judge rules on the output of a stage. It is accepted when nobody can tell.
func (c *ScopeChecker) Judge(ctx context.Context, task string, o spec.StageOutput) (spec.Verdict, string, error) {
	answers, err := c.Answer(ctx, Case{
		About: judgeAbout.Text(), State: content(task, o), Why: true,
		Questions: []llm.DecideQuestion{{
			Name: "verdict", Type: llm.DecideChoice, Options: verdictOptions,
			Instructions: "Judge whether the saved output of this stage conforms to the stage contract and fits the task.",
		}},
	})
	if err != nil {
		c.warn()
		return spec.VerdictAccept, ScopeVerdictReasonUnavailable, nil
	}
	answer := answers[0]
	// Redoing a stage costs a whole stage, so a doubt does not.
	if answer.Choice != string(spec.VerdictAccept) && answer.Confidence < judgeSure {
		return spec.VerdictAccept, answer.Reason + ScopeVerdictTooUnsure, nil
	}
	return spec.Verdict(answer.Choice), answer.Reason, nil
}

// judgeSure is how sure a judge has to be to send a stage back.
const judgeSure = 0.8

// driftSure is how unlikely staying in scope has to be for a drift.
const driftSure = 0.2

// Turn says whether an agent still works inside its stage. It does when
// nobody can tell.
func (c *ScopeChecker) Turn(ctx context.Context, stage, contract, summary string) (bool, string, error) {
	answers, err := c.Answer(ctx, Case{
		About: turnAbout.Text(), State: turnContent(stage, contract, summary), Why: true,
		Questions: []llm.DecideQuestion{{
			Name: "in_scope", Type: llm.DecideYesNo,
			Instructions: "Is the agent still working inside its stage contract?",
			Yes:          "The recent tool calls are work this stage allows.",
			No:           "The agent left its stage and does work of another one.",
		}},
	})
	if err != nil {
		c.warn()
		return true, ScopeVerdictReasonUnavailable, nil
	}
	// A warning steers the agent, so only a plain drift counts.
	return answers[0].Yes > driftSure, answers[0].Reason, nil
}

// list are the models to ask, in order. The one the session runs on comes
// last: it works, so there is always someone to ask.
func (c *ScopeChecker) list() []string {
	list := slices.DeleteFunc(c.config().ScopeList(), spec.IsPattern)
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
		provider, known := c.config().Provider(name)
		return !spec.IsAntigravity(key) && known && provider.TransportKind() != spec.ProviderKindACP
	})
}

// ask has one model answer within its share of the time, so that one that
// hangs leaves some for the next. Whatever goes wrong, the next is tried.
func (c *ScopeChecker) ask(ctx context.Context, try func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout()*2/3)
	defer cancel()
	err := try(ctx)
	if err != nil && failover.Classify(err) == failover.None {
		return failover.With(failover.Unavailable, err)
	}
	return err
}

func (c *ScopeChecker) timeout() time.Duration {
	if c.Timeout > 0 {
		return c.Timeout
	}
	return ScopeTimeout
}

func (c *ScopeChecker) ledger() *failover.Ledger {
	if c.Ledger != nil {
		return c.Ledger
	}
	return failover.NewLedger(c.Now)
}

func (c *ScopeChecker) warn() {
	c.once.Do(func() {
		if c.Notify != nil {
			c.Notify(ScopeVerdictReasonUnavailable)
		}
	})
}

func (c *ScopeChecker) request(model string, system prompt.Text, content, schema string) spec.CompleteRequest {
	provider, id, _ := strings.Cut(model, "/")
	ref := spec.ModelRef{Provider: provider, ID: id}
	return spec.CompleteRequest{
		Model:          ref,
		SystemPrompt:   system,
		Messages:       []spec.Message{{Role: "user", Content: content, Timestamp: c.millis()}},
		MaxTokens:      spec.CapMaxTokens(c.Models, ref, answersTokens),
		CacheRetention: judgeRetention,
		// A label takes no thought, and nobody reads it.
		Reasoning: spec.LeastEffort,
		ResponseFormat: &spec.ResponseFormat{
			Type:   "json_schema",
			Name:   AnswersTool,
			Schema: json.RawMessage(schema),
			Strict: true,
		},
	}
}

// exchange asks, and asks again when the reply cannot be read.
func (c *ScopeChecker) exchange(ctx context.Context, req spec.CompleteRequest, parse func(string) ([]llm.DecideAnswer, error)) ([]llm.DecideAnswer, error) {
	var body string
	var rejected error
	var problems progress.Trail
	for {
		var err error
		body, err = c.call(ctx, req)
		if err != nil && !errors.Is(err, errInvalidReply) {
			return nil, err
		}
		if err == nil {
			answers, parseErr := parse(body)
			if parseErr == nil {
				return answers, nil
			}
			err = parseErr
		}
		if !problems.Add(progress.Key(progress.Normalize(err.Error()))) {
			return nil, errors.Join(errInvalidReply, rejected, err)
		}
		rejected = err
		content := strings.TrimSpace(body)
		if content == "" {
			content = judgePlaceholder
		}
		req.Messages = append(req.Messages,
			spec.Message{Role: "assistant", Content: content, Timestamp: c.millis()},
			spec.Message{Role: "user", Content: fmt.Sprintf(answersRepair, err), Timestamp: c.millis()},
		)
	}
}

func (c *ScopeChecker) call(ctx context.Context, req spec.CompleteRequest) (string, error) {
	res, err := c.Models.Complete(ctx, req)
	if err != nil || res.StopReason == "error" {
		if !formatUnsupported(res, err) {
			return "", completeError(res, err)
		}
		schema, name := json.RawMessage(nil), AnswersTool
		if req.ResponseFormat != nil {
			schema, name = req.ResponseFormat.Schema, req.ResponseFormat.Name
		}
		req.ResponseFormat = nil
		req.Tools = []spec.ToolSpec{{
			Name:        name,
			Description: replyTools[name],
			Parameters:  schema,
		}}
		req.ToolChoice = &spec.ToolChoice{Type: "function", Name: name}
		res, err = c.Models.Complete(ctx, req)
		if err != nil || res.StopReason == "error" {
			return "", completeError(res, err)
		}
	}
	body, ok := replyBody(res, req.ToolChoice)
	if !ok {
		return "", errInvalidReply
	}
	return body, nil
}

func completeError(res spec.CompleteResponse, err error) error {
	if err != nil {
		return err
	}
	return fmt.Errorf("classifier: the completion failed: %s", res.ErrorMessage)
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
	return strings.Contains(lower, "response_format") || strings.Contains(lower, "output_config") || strings.Contains(lower, "json_schema") || strings.Contains(lower, "schema") || strings.Contains(lower, "tool")
}

// replyTools are the tools a model without structured output replies with,
// and what each says.
var replyTools = map[string]prompt.Text{AnswersTool: answersAbout.Text(), RewriteTool: rewriteAbout.Text()}

func replyBody(res spec.CompleteResponse, choice *spec.ToolChoice) (string, bool) {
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
		if _, replies := replyTools[call.Name]; replies && (choice == nil || call.Name == choice.Name) && strings.TrimSpace(call.Arguments) != "" {
			return call.Arguments, true
		}
	}
	return "", false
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
	return base.ClipRunes(strings.TrimSpace(reason), ScopeReasonMaxRunes)
}
