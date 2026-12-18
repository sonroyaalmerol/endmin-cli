package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/auth/cloudflare"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// DecidePath is the endpoint of decision models, which answer questions
// with probabilities instead of writing text.
const DecidePath = "/systemone"

// IsDecisionModel says whether a model, named provider/id, only decides.
func IsDecisionModel(key string) bool { return spec.IsDecisionModel(key) }

// DecideRequest asks a decision model questions about one state.
type DecideRequest struct {
	Provider, Model string
	// State is the text the questions are about.
	State     string
	Questions []DecideQuestion
}

// The types of question.
const (
	DecideChoice = "choice"
	DecideYesNo  = "noul"
)

// DecideQuestion is one question: a choice between options, or yes or no.
type DecideQuestion struct {
	Name, Type, Instructions string
	// Options are the choices, each key with its description.
	Options [][2]string
	// Yes and No describe what true and false mean for a yes or no question.
	Yes, No string
}

// DecideAnswer is the answer to one question.
type DecideAnswer struct {
	Name string
	// Choice and Probabilities answer a choice; Yes is the probability of
	// yes for a yes or no question.
	Choice        string
	Probabilities map[string]float64
	Confidence    float64
	Yes           float64
	// Reason says why, when that was asked.
	Reason string
}

// Decider is a host that can ask decision models.
type Decider interface {
	Decide(ctx context.Context, req DecideRequest) ([]DecideAnswer, error)
}

type wireDecideQuestion struct {
	Type         string `json:"type"`
	Instructions string `json:"instructions"`
	Criteria     any    `json:"criteria,omitempty"`
}

type wireDecideAnswer struct {
	Type          string             `json:"type"`
	Choice        string             `json:"choice"`
	Probabilities map[string]float64 `json:"probabilities"`
	Confidence    float64            `json:"confidence"`
	Noul          float64            `json:"noul"`
}

// orderedCriteria keeps the options of a choice in the order given, which
// decides ties.
type orderedCriteria [][2]string

func (o orderedCriteria) MarshalJSON() ([]byte, error) {
	out := []byte{'{'}
	for i, option := range o {
		if i > 0 {
			out = append(out, ',')
		}
		key, err := json.Marshal(option[0])
		if err != nil {
			return nil, err
		}
		value, err := json.Marshal(option[1])
		if err != nil {
			return nil, err
		}
		out = append(append(append(out, key...), ':'), value...)
	}
	return append(out, '}'), nil
}

// Decide asks a decision model. What it sends passes the client's gate, as
// every message does.
func (c *Client) Decide(ctx context.Context, req DecideRequest) ([]DecideAnswer, error) {
	provider, ok := spec.LookupProvider(c.Providers, req.Provider)
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnknownProvider, req.Provider)
	}
	key, err := c.key(ctx, req.Provider)
	if err != nil {
		return nil, err
	}
	endpoint, err := joinEndpoint(provider.BaseURL, DecidePath)
	if err != nil {
		return nil, err
	}
	model := req.Model
	// Cloudflare runs it as any other of its models, and wraps the answer.
	account := cloudflare.AccountOf(provider.BaseURL)
	if account != "" {
		endpoint = cloudflare.Site + "/accounts/" + account + "/ai/run/" + req.Model
		model = req.Model[strings.LastIndexByte(req.Model, '/')+1:]
	}
	gate := func(text string) string {
		return c.Gate.ToModel(ctx, modelio.Input{Source: "a question to " + req.Model, Text: text})
	}
	questions := make(map[string]wireDecideQuestion, len(req.Questions))
	for _, q := range req.Questions {
		wire := wireDecideQuestion{Type: q.Type, Instructions: gate(q.Instructions)}
		switch q.Type {
		case DecideChoice:
			wire.Criteria = orderedCriteria(q.Options)
		case DecideYesNo:
			wire.Criteria = map[string]string{"true": q.Yes, "false": q.No}
		}
		questions[q.Name] = wire
	}
	body, err := json.Marshal(map[string]any{"model": model, "state": gate(req.State), "questions": questions})
	if err != nil {
		return nil, err
	}
	doer := c.Doer
	if doer == nil {
		doer = DefaultDoer()
	}
	httpReq, cancel, err := newAttemptRequest(ctx, preparedRequest{endpoint: endpoint, body: body, headers: decideHeaders(key)}, ContentTypeJSON)
	if err != nil {
		return nil, err
	}
	defer cancel()
	resp, err := doer.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("llm: send the question: %w", err)
	}
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if closeErr := resp.Body.Close(); readErr == nil {
		readErr = closeErr
	}
	if readErr != nil {
		return nil, fmt.Errorf("llm: read the answer: %w", readErr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _, err := statusError(resp, data)
		return nil, err
	}
	var parsed struct {
		Answers map[string]wireDecideAnswer `json:"answers"`
		Result  struct {
			Answers map[string]wireDecideAnswer `json:"answers"`
		} `json:"result"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("llm: the answer of %s: %w", req.Model, err)
	}
	if account != "" {
		parsed.Answers = parsed.Result.Answers
	}
	answers := make([]DecideAnswer, 0, len(req.Questions))
	for _, q := range req.Questions {
		a, ok := parsed.Answers[q.Name]
		if !ok {
			return nil, fmt.Errorf("llm: %s did not answer %q", req.Model, q.Name)
		}
		answers = append(answers, DecideAnswer{Name: q.Name, Choice: a.Choice, Probabilities: a.Probabilities, Confidence: a.Confidence, Yes: a.Noul})
	}
	return answers, nil
}

func decideHeaders(key string) map[string][]string {
	return map[string][]string{"Authorization": {"Bearer " + key}, "Content-Type": {ContentTypeJSON}}
}
