package endmin

import (
	"encoding/json"
	"strings"
)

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
