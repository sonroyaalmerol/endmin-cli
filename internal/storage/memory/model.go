package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"strings"
)

type Completer interface {
	CompleteJSON(ctx context.Context, model string, system prompt.Text, user string) (string, error)
}

type ModelConsolidator struct {
	Completer Completer
	Models    []string
}

func NewModelConsolidator(c Completer, models []string) *ModelConsolidator {
	clean := make([]string, 0, len(models))
	for _, model := range models {
		if strings.TrimSpace(model) == "" {
			continue
		}
		clean = append(clean, model)
	}
	return &ModelConsolidator{Completer: c, Models: clean}
}

func (c *ModelConsolidator) Consolidate(ctx context.Context, req ConsolidateRequest) (ConsolidatePlan, error) {
	if c == nil || c.Completer == nil || len(c.Models) == 0 {
		return ConsolidatePlan{}, errors.New("memory: no consolidation model is configured")
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return ConsolidatePlan{}, err
	}
	prompt := "Current topics, index and pending observations:\n" + string(payload)
	var last error
	for _, model := range c.Models {
		reply, err := c.Completer.CompleteJSON(ctx, model, ConsolidateSystem.Text(), prompt)
		if err != nil {
			last = err
			continue
		}
		plan, err := ParseConsolidateReply(reply)
		if err != nil {
			last = err
			continue
		}
		return plan, nil
	}
	return ConsolidatePlan{}, last
}

func ParseConsolidateReply(body string) (ConsolidatePlan, error) {
	object, ok := firstJSONObject(body)
	if !ok {
		return ConsolidatePlan{}, errors.New("memory: the consolidation reply holds no JSON object")
	}
	var plan ConsolidatePlan
	dec := json.NewDecoder(strings.NewReader(object))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&plan); err != nil {
		return ConsolidatePlan{}, fmt.Errorf("memory: the consolidation reply is not a topic set: %w", err)
	}
	if plan.Topics == nil {
		return ConsolidatePlan{}, errors.New("memory: the consolidation reply holds no topics")
	}
	return plan, nil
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

var ConsolidateSystem = prompt.New("memory/ConsolidateSystem", "You maintain what is remembered of one project between sessions, from the reports of finished runs. Merge them into a small set of topics, at most {{.MaxLearnedTopics}}, each on one area and named after it. Keep what helps the next session work and is hard to find again: why something is the way it is, what was tried and failed, traps, how to check the work. Leave out what was done, which Git tells, lists of changed files, general knowledge, and what no longer holds. An empty set is a good answer when nothing is worth keeping. Reply with the JSON object {\"topics\":[{\"slug\":\"...\",\"title\":\"...\",\"content\":\"...\"}]} and nothing else. A slug is lowercase words joined by dashes.")
