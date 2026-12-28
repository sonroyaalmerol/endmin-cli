// Package results indexes screened tool observations for a running conversation.
package results

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

const (
	Search     = "history_search"
	Read       = "read_result"
	maxResults = 128
	maxBytes   = 8 << 20
	maxResult  = 1 << 20
	maxLines   = 200
	maxMatches = 25
	excerpt    = 240
	response   = 8000
	noMatches  = "No matching observations."
)

type Scope struct {
	Run     string
	Stage   string
	Allowed func(string) bool
}

type record struct {
	id, run, stage, tool, text string
	failed                     bool
}

type History struct {
	mu    sync.Mutex
	next  uint64
	size  int
	items []record
}

func (h *History) Add(scope Scope, tool, text string, failed bool) {
	if text == "" || scope.Run == "" || tool == Search || tool == Read {
		return
	}
	if len(text) > maxResult {
		text = base.Head(text, maxResult/2) + "\n[Middle omitted from history]\n" + text[len(base.Head(text, len(text)-maxResult/2)):]
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.next++
	h.items = append(h.items, record{id: "obs" + strconv.FormatUint(h.next, 10), run: scope.Run, stage: scope.Stage, tool: tool, text: strings.Clone(text), failed: failed})
	h.size += len(text)
	for h.size > maxBytes || len(h.items) > maxResults {
		h.size -= len(h.items[0].text)
		h.items[0] = record{}
		h.items = h.items[1:]
	}
}

func (h *History) visible(scope Scope) []record {
	h.mu.Lock()
	items := slices.Clone(h.items)
	h.mu.Unlock()
	return slices.DeleteFunc(items, func(r record) bool { return r.run != scope.Run || scope.Allowed == nil || !scope.Allowed(r.tool) })
}

var (
	errUnavailable    = errors.New("observation unavailable in this run")
	searchDescription = prompt.New("results/search", "Search recent tool output in this run before repeating an investigation. Filter by literal query, tool or failed status. Newest first. Pass an observation id to {{tool \"read_result\"}}. Earlier results may be stale.")
	readDescription   = prompt.New("results/read", "Read historical output by id from {{tool \"history_search\"}}. Use a start line, numbered as that search reports it, or tail, a literal query with surrounding context lines, or a top-level JSON field. Set logs to group repeated lines with counts and first and last occurrences. Optionally compare against an earlier observation id. For a timeline, supply an array of additional observation ids in timeline and an {{lit \"RFC3339\"}} window from through until. Only timestamped lines with a time zone are merged. This does not refresh evidence.")
)

func (h *History) Tools(scope func() Scope) []toolloop.Tool {
	return []toolloop.Tool{
		{ToolSpec: llm.ToolSpec{Name: Search, Description: searchDescription.Text(), Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"query":{"type":"string"},"tool":{"type":"string"},"failed":{"type":"boolean"},"limit":{"type":"integer","minimum":1,"maximum":25}}}`)}, Parallel: true, Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			var p struct {
				Query  string `json:"query"`
				Tool   string `json:"tool"`
				Failed *bool  `json:"failed"`
				Limit  int    `json:"limit"`
			}
			p.Limit = 10
			if err := toolloop.DecodeArgs(args, &p); err != nil {
				return "", err
			}
			if p.Limit < 1 || p.Limit > maxMatches {
				return "", errors.New("limit must be 1 to 25")
			}
			var out base.TextBuffer
			for _, r := range slices.Backward(h.visible(scope())) {
				if ctx.Err() != nil {
					return "", ctx.Err()
				}
				if p.Tool != "" && p.Tool != r.tool || p.Failed != nil && *p.Failed != r.failed {
					continue
				}
				pos := strings.Index(r.text, p.Query)
				if pos < 0 {
					continue
				}
				line := strings.Count(r.text[:pos], "\n") + 1
				out.Addf("%s %s %s failed=%t line=%d %s\n", r.id, r.stage, r.tool, r.failed, line, base.OneLine(base.ClipBytes(r.text[pos:], excerpt)))
				p.Limit--
				if p.Limit == 0 {
					break
				}
			}
			if out.String() == "" {
				return noMatches, nil
			}
			return base.ClipBytes(out.String(), response), nil
		}},
		{ToolSpec: llm.ToolSpec{Name: Read, Description: readDescription.Text(), Parameters: json.RawMessage(`{"type":"object","required":["id"],"additionalProperties":false,"properties":{"id":{"type":"string"},"start":{"type":"integer","minimum":1},"tail":{"type":"boolean"},"limit":{"type":"integer","minimum":1,"maximum":200},"query":{"type":"string"},"context":{"type":"integer","minimum":0,"maximum":10},"field":{"type":"string"},"logs":{"type":"boolean"},"compare":{"type":"string"},"timeline":{"type":"array","items":{"type":"string"},"minItems":1,"maxItems":15},"from":{"type":"string"},"until":{"type":"string"}}}`)}, Parallel: true, Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			p := selection{Limit: 50}
			if err := toolloop.DecodeArgs(args, &p); err != nil {
				return "", err
			}
			items := h.visible(scope())
			if p.Timeline != nil || p.From != "" || p.Until != "" {
				return p.timeline(ctx, items)
			}
			if p.Logs && p.ID != "" && p.ID != p.Compare {
				return p.logs(ctx, items)
			}
			if p.Compare != "" || p.ID == "" {
				return "", errors.New("supply an id and use compare only with logs and a different id")
			}
			for _, r := range items {
				if r.id == p.ID {
					return p.read(r.text)
				}
			}
			return "", errUnavailable
		}},
	}
}

type selection struct {
	Timeline []string `json:"timeline"`
	From     string   `json:"from"`
	Until    string   `json:"until"`
	Logs     bool     `json:"logs"`
	Compare  string   `json:"compare"`
	ID       string   `json:"id"`
	Start    *int     `json:"start"`
	Tail     bool     `json:"tail"`
	Limit    int      `json:"limit"`
	Query    string   `json:"query"`
	Context  int      `json:"context"`
	Field    string   `json:"field"`
}

func (p selection) read(text string) (string, error) {
	if p.Start != nil && *p.Start < 1 || p.Limit < 1 || p.Limit > maxLines || p.Context < 0 || p.Context > 10 || p.Context > 0 && p.Query == "" || p.Tail && p.Start != nil {
		return "", errors.New("invalid line selection")
	}
	if p.Field != "" {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal([]byte(text), &obj); err != nil || obj[p.Field] == nil {
			return "", errors.New("JSON field unavailable")
		}
		text = string(obj[p.Field])
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	start := 0
	if p.Start != nil {
		start = *p.Start - 1
	}
	if p.Tail {
		start = max(0, len(lines)-p.Limit)
	}
	if start >= len(lines) {
		return "", fmt.Errorf("only %d lines", len(lines))
	}
	var out base.TextBuffer
	size := 0
	next := start
	for i := start; i < len(lines); i++ {
		if !strings.Contains(lines[i], p.Query) {
			continue
		}
		for j := max(next, i-p.Context, i-p.Limit+1); j < min(len(lines), i+1+p.Context); j++ {
			value := lines[j]
			if pos := strings.Index(value, p.Query); pos > excerpt {
				value = "…" + value[len(base.Head(value, pos-excerpt)):]
			}
			width := response
			if j < i {
				width = excerpt
			}
			line := fmt.Sprintf("%d %s\n", j+1, base.ClipBytes(value, width))
			size += len(line)
			out.Add(line)
			next = j + 1
			p.Limit--
			if p.Limit == 0 || size >= response {
				return base.ClipBytes(out.String(), response), nil
			}
		}
	}
	if out.String() == "" {
		return noMatches, nil
	}
	return out.String(), nil
}
