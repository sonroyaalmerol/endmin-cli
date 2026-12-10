package worker

import (
	"encoding/json"
	"slices"
	"strings"
)

type piCollector struct {
	seen          bool
	editTools     []string
	evidenceTools []string
	message       map[string]any
	edits         int
	evidence      map[string]bool
}

func newPiCollector(evidence map[string]bool) *piCollector {
	if evidence == nil {
		evidence = map[string]bool{}
	}
	return &piCollector{
		editTools:     []string{"edit", "write"},
		evidenceTools: []string{"scout_search", "scout_read", "scout_remote"},
		evidence:      evidence,
	}
}

func (c *piCollector) line(line string) {
	c.seen = true
	if !strings.HasPrefix(line, "{") {
		return
	}
	var event map[string]any
	if err := json.Unmarshal([]byte(line), &event); err != nil {
		return
	}
	if event["type"] == "message_end" {
		if candidate, ok := event["message"].(map[string]any); ok && candidate["role"] == "assistant" {
			c.message = candidate
		}
	}
	isError, _ := event["isError"].(bool)
	if event["type"] != "tool_execution_end" || isError {
		return
	}
	toolName := str(event["toolName"])
	if slices.Contains(c.editTools, toolName) {
		c.edits++
	}
	if slices.Contains(c.evidenceTools, toolName) {
		c.collectEvidence(event)
	}
}

func (c *piCollector) collectEvidence(event map[string]any) {
	toolResult, _ := event["result"].(map[string]any)
	blocks, _ := toolResult["content"].([]any)
	for _, raw := range blocks {
		block, _ := raw.(map[string]any)
		if block["type"] != "text" {
			continue
		}
		text, _ := block["text"].(string)
		for _, groups := range evidenceRe.FindAllStringSubmatch(text, -1) {
			c.evidence[groups[1]] = true
		}
	}
}

func (c *piCollector) fromStdout(stdout string) {
	if c.seen {
		return
	}
	for line := range strings.SplitSeq(stdout, "\n") {
		c.line(line)
	}
}

type agyCollector struct {
	seen      bool
	final     map[string]any
	edits     int
	malformed bool
}

func (c *agyCollector) line(line string) {
	c.seen = true
	if !strings.HasPrefix(line, "{") {
		return
	}
	var event map[string]any
	if err := json.Unmarshal([]byte(line), &event); err != nil {
		c.malformed = true
		return
	}
	if event["event"] == "result" {
		c.final, _ = event["result"].(map[string]any)
	}
	step, _ := event["step_update"].(map[string]any)
	if step != nil && step["step_type"] == "tool" && step["state"] == "DONE" && implementerEditRe.MatchString(str(step["tool_name"])) {
		c.edits++
	}
}

func (c *agyCollector) fromStdout(stdout string) {
	if c.seen {
		return
	}
	for line := range strings.SplitSeq(stdout, "\n") {
		c.line(line)
	}
}

func teeLines(fns ...func(string)) func(string) {
	return func(line string) {
		for _, fn := range fns {
			if fn != nil {
				fn(line)
			}
		}
	}
}
