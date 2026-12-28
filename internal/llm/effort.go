package llm

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// How little a model can be made to think, and how it is told, differs by
// provider and by model, and one that does not know a setting refuses the
// request. So the least is found by trying, from no thinking up, and
// remembered for the model.

// leastSetting is one way to ask for little thinking; the empty one leaves it
// to the model.
type leastSetting struct {
	// effort is the reasoning effort, where the provider takes one.
	effort string
	// off says to turn thinking off, where that is a switch of its own.
	off bool
}

// thinkRoom is added to what a model may write when it might think anyway, as
// thinking counts towards that and would leave nothing for the answer.
const thinkRoom = 2048

// leastSettings are the settings to try for a provider, the least first. A
// provider whose settings are not known is sent none.
func leastSettings(name string, provider spec.Provider, compat providerCompat) []leastSetting {
	host := baseURLHost(provider.BaseURL)
	asks := []leastSetting{}
	switch {
	case provider.Compat != nil && provider.Compat.SupportsReasoningEffort != nil && !*provider.Compat.SupportsReasoningEffort:
	case compat.isAnthropic():
		asks = append(asks, leastSetting{off: true}, leastSetting{effort: "low"})
	case name == "zai" || host == "api.z.ai", name == "deepseek" || host == "api.deepseek.com":
		asks = append(asks, leastSetting{off: true})
	case compat.supportsReasoningEffort, name == "ollama-cloud" || host == "ollama.com":
		asks = append(asks, leastSetting{effort: "none"}, leastSetting{effort: "minimal"}, leastSetting{effort: "low"})
	}
	return append(asks, leastSetting{})
}

// leastKnown is which of the settings each model took.
var leastKnown sync.Map

var effortRefusalRe = regexp.MustCompile(`(?i)reasoning|effort|thinking`)

// send makes one request the way Complete or Stream does.
type send func(context.Context, ChatRequest) (ChatResponse, error)

// atEffort sends req at the effort it asks for: in ReasoningEffort, or as the
// suffix of a model entry such as glm-5.4:high, which the user chose and so
// wins over the caller's. none asks for as little thinking as the model allows.
func (c *Client) atEffort(ctx context.Context, req ChatRequest, send send) (ChatResponse, error) {
	if id, effort := spec.SplitEffort(req.Model); effort != "" {
		req.Model, req.ReasoningEffort = id, effort
	}
	switch req.ReasoningEffort {
	case "":
		return send(ctx, req)
	case spec.LeastEffort, "none":
		return c.sendLeast(ctx, req, send)
	}
	return c.sendStepping(ctx, req, send)
}

func (c *Client) BudgetReply(req *ChatRequest, window int64, stream bool) {
	if req.budgetWindow > 0 {
		return
	}
	req.budgetWindow = window
	id, effort := spec.SplitEffort(req.Model)
	if effort == "" {
		effort = req.ReasoningEffort
	}
	if req.MaxTokens <= 0 {
		req.MaxTokens = (spec.ModelConfig{MaxTokens: c.MaxTokens}).MaxTokensFor(req.Provider + "/" + id)
	}
	provider, ok := spec.LookupProvider(c.Providers, req.Provider)
	if ok && (effort == spec.LeastEffort || effort == "none") && req.MaxTokens > 0 {
		req.MaxTokens += thinkRoom
	}
	anthropic := resolveCompat(req.Provider, provider, id).isAnthropic()
	if anthropic && req.MaxTokens <= 0 {
		req.MaxTokens = anthropicCeiling(req.Provider, id, stream)
	}
	req.MaxTokens = min(req.MaxTokens, max(1, int(window/2)))
	if anthropic {
		req.MaxTokens = withThinkingRoom(req.MaxTokens, anthropicThinkingBudget(effort))
	}
}

// sendLeast sends req with as little thinking as the model allows.
func (c *Client) sendLeast(ctx context.Context, req ChatRequest, send send) (ChatResponse, error) {
	req.ReasoningEffort = ""
	provider, ok := spec.LookupProvider(c.Providers, req.Provider)
	if !ok {
		return send(ctx, req)
	}
	if req.budgetWindow == 0 && req.MaxTokens > 0 {
		req.MaxTokens += thinkRoom
	}
	settings := leastSettings(strings.ToLower(req.Provider), provider, resolveCompat(req.Provider, provider, req.Model))
	key := provider.BaseURL + " " + req.Model
	at := 0
	if known, ok := leastKnown.Load(key); ok {
		at, _ = known.(int)
	}
	for ; ; at++ {
		req.least = &settings[min(at, len(settings)-1)]
		response, err := send(ctx, req)
		if err == nil {
			leastKnown.Store(key, at)
			return response, nil
		}
		if at >= len(settings)-1 || !refusesEffort(err) {
			return response, err
		}
	}
}

// steppedKnown is the level each model took for a level it was asked for.
var steppedKnown sync.Map

// sendStepping sends req at its effort, or at the nearest lower level the
// model takes when it refuses that one, down to its own default.
func (c *Client) sendStepping(ctx context.Context, req ChatRequest, send send) (ChatResponse, error) {
	provider, ok := spec.LookupProvider(c.Providers, req.Provider)
	if !ok {
		return send(ctx, req)
	}
	key := provider.BaseURL + " " + req.Model + " " + req.ReasoningEffort
	if known, ok := steppedKnown.Load(key); ok {
		req.ReasoningEffort, _ = known.(string)
	}
	for {
		response, err := send(ctx, req)
		if err == nil {
			steppedKnown.Store(key, req.ReasoningEffort)
			return response, nil
		}
		if req.ReasoningEffort == "" || !refusesEffort(err) {
			return response, err
		}
		req.ReasoningEffort = lowerEffort(req.ReasoningEffort)
	}
}

// lowerEffort is the level below effort, or none at all below low, as a
// model that refuses low takes no effort setting.
func lowerEffort(effort string) string {
	if at := slices.Index(spec.Efforts, effort); at > 1 {
		return spec.Efforts[at-1]
	}
	return ""
}

func refusesEffort(err error) bool {
	var status *HTTPError
	return errors.As(err, &status) && (status.Status == 400 || status.Status == 422) && effortRefusalRe.MatchString(status.Body)
}

// wireThinking is the switch of providers that have one for thinking.
type wireThinking struct {
	Type string `json:"type"`
}

// wireReasoning is how OpenRouter takes an effort.
type wireReasoning struct {
	Effort string `json:"effort"`
}

type anthropicOutput struct {
	Effort string           `json:"effort,omitempty"`
	Format *anthropicFormat `json:"format,omitempty"`
}

type anthropicFormat struct {
	Type   string          `json:"type"`
	Schema json.RawMessage `json:"schema,omitempty"`
}

func (s *leastSetting) apply(out *wireRequest, openRouter bool) {
	switch {
	case s == nil:
	case s.off:
		out.Thinking = &wireThinking{Type: "disabled"}
	case s.effort != "" && openRouter:
		out.Reasoning = &wireReasoning{Effort: s.effort}
	default:
		out.ReasoningEffort = s.effort
	}
}

func (s *leastSetting) applyAnthropic(out *anthropicRequest) {
	switch {
	case s == nil:
	case s.off:
		out.Thinking = &anthropicThinking{Type: "disabled"}
	case s.effort != "":
		outputConfigOf(out).Effort = s.effort
	}
}
