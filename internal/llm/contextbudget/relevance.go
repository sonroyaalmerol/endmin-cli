package contextbudget

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
)

type fileInput struct {
	Path  string
	Edits []struct{ Path string }
}

func fileCall(call llm.ToolCall) (string, fileInput) {
	name, raw := mcp.Unwrapped(call.Name, json.RawMessage(call.Arguments))
	var in fileInput
	switch name {
	case "edit_file", "write", "edit", "read_file":
		if json.Unmarshal(raw, &in) == nil {
			return name, in
		}
	}
	return "", fileInput{}
}

func (p Policy) AfterEdits(history []llm.Message, calls []llm.ToolCall, results []llm.Message) []llm.Message {
	var changed map[string]bool
	for i, call := range calls {
		if i >= len(results) || results[i].Failed || results[i].Content == "cancelled" {
			continue
		}
		action, in := fileCall(call)
		if action == "" || action == "read_file" {
			continue
		}
		if changed == nil {
			changed = map[string]bool{}
		}
		if in.Path != "" {
			changed[filepath.Clean(in.Path)] = true
		}
		for _, e := range in.Edits {
			if e.Path != "" {
				changed[filepath.Clean(e.Path)] = true
			}
		}
	}
	if len(changed) == 0 {
		return history
	}
	c := compaction{policy: p, calls: map[string]llm.ToolCall{}}
	out := history
	for i, m := range history {
		for _, call := range m.ToolCalls {
			if action, in := fileCall(call); action == "read_file" && in.Path != "" && changed[filepath.Clean(in.Path)] {
				c.calls[call.ID] = call
			}
		}
		if m.Role != roleTool || m.Failed || len(m.Images) > 0 || len(m.Content) <= minCompactBytes || strings.HasPrefix(m.Content, CompactedOutput) || strings.Contains(m.Content, "<working-context") {
			continue
		}
		if _, ok := c.calls[m.ToolCallID]; !ok {
			continue
		}
		replacement := c.digest(m, routineOutput) + "\nFile edited since this read. Read again for current contents."
		if len(replacement) >= len(m.Content) {
			continue
		}
		if &out[0] == &history[0] {
			out = slices.Clone(history)
		}
		out[i].Content = replacement
	}
	return out
}

func (c *compaction) prioritize() {
	for _, m := range c.messages[c.recent:] {
		for _, call := range m.ToolCalls {
			_, in := fileCall(call)
			if in.Path != "" {
				c.active[in.Path] = true
			}
		}
	}
	for i := len(c.messages) - 1; i >= 0; i-- {
		if isUserMessage(c.messages[i]) {
			c.task = c.messages[i].Content
			break
		}
	}
}

func (c *compaction) relevant(i int) bool {
	m := c.messages[i]
	if strings.Contains(m.Content, "<working-context") {
		return true
	}
	call := c.calls[m.ToolCallID]
	action, in := fileCall(call)
	return action == "read_file" && in.Path != "" && (c.active[in.Path] || strings.Contains(c.task, in.Path))
}
