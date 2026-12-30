package discovery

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
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
)

const (
	ReviewOverview  = "review_overview"
	ReviewRemaining = "review_remaining"
	ReviewDiff      = "review_diff"
	ReviewImpact    = "review_impact"
	ReadArtifact    = "read_artifact"
	// reviewPageBytes fills one tool result, with room for the note on the
	// next page.
	reviewPageBytes = toolloop.MaxToolTextBytes - 256
)

func init() {
	prompt.Tools(ReviewOverview, ReviewRemaining, ReviewDiff, ReviewImpact, ReadArtifact)
}

var (
	reviewInstructions = prompt.New("coding/review_scope", "Use {{tool \"review_overview\"}} to see the scope, {{tool \"review_diff\"}} for changed lines and {{tool \"review_remaining\"}} to check progress. Inspect every outstanding change. When all files were previously approved, inspect an integration point. Explain the verified behavior in Findings with an exact inspected path. If unable to inspect, report blocked.")
	overviewDesc       = prompt.New("coding/tools/review_overview", "List the scoped patch files, their patch line ranges, current inspection and previous approvals, and the exact authorized artifact paths.")
	remainingDesc      = prompt.New("coding/tools/review_remaining", "List outstanding files with the first unread changed line in each. Inspect them with {{tool \"review_diff\"}} before approval.")
	diffDesc           = prompt.New("coding/tools/review_diff", "Read the scoped patch by changed path and optional hunk number or literal symbol. Offsets are patch line numbers starting at the first line. Omit all arguments to read the next outstanding page.")
	impactDesc         = prompt.New("coding/tools/review_impact", "Trace declarations, callers and tests affected by the scoped patch or a changed path.")
	artifactDesc       = prompt.New("coding/tools/read_artifact", "Read a supplied review artifact by exact path. Use offset and limit for a range of lines.")
)

type reviewFile struct {
	path       string
	first, end int
	prior      bool
	hunks      []int
}

type patchLine struct {
	text         string
	source       int
	change, seen bool
}

type review struct {
	mu        sync.Mutex
	files     []reviewFile
	lines     []patchLine
	patch     string
	page      int
	artifacts []string
	evidence  map[string]bool
}

func newReview(params ScoutParams, evidence map[string]bool) *review {
	r := &review{evidence: evidence, page: reviewPageBytes, lines: []patchLine{{}}}
	// agy gives its model a link instead of a longer result, so the changes in
	// one would count as read without having been shown.
	if spec.IsAntigravity(params.Model.Provider + "/" + params.Model.ID) {
		r.page = workflow.ReadMorePartBytes
	}
	for path, text := range params.ReviewFiles {
		r.artifacts = append(r.artifacts, path)
		if text != "" && text == params.Diff {
			r.patch = path
		}
	}
	slices.Sort(r.artifacts)
	source := 0
	for line := range strings.Lines(params.Diff) {
		n := len(r.lines)
		if strings.HasPrefix(line, "diff --git ") {
			path := strings.TrimSuffix(line, "\n")
			if names := DiffFiles(line); len(names) > 0 {
				path = names[0]
			}
			r.files = append(r.files, reviewFile{path: path, first: n, prior: params.Approved[path]})
			source = 0
		}
		if len(r.files) == 0 {
			continue
		}
		file := &r.files[len(r.files)-1]
		file.end = n + 1
		p := patchLine{text: line}
		switch {
		case strings.HasPrefix(line, "@@ "):
			file.hunks = append(file.hunks, n)
			source = hunkStart(line)
		case strings.HasPrefix(line, "+") && (len(file.hunks) > 0 || !strings.HasPrefix(line, "+++ ")), strings.HasPrefix(line, "-") && (len(file.hunks) > 0 || !strings.HasPrefix(line, "--- ")):
			p.change = true
		case strings.HasPrefix(line, "old mode "), strings.HasPrefix(line, "new mode "), strings.HasPrefix(line, "rename "), strings.HasPrefix(line, "Binary "):
			p.change = true
		}
		if source > 0 && (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "+")) {
			p.source = source
			source++
		}
		r.lines = append(r.lines, p)
	}
	for _, file := range r.files {
		if !slices.ContainsFunc(r.lines[file.first:file.end], func(l patchLine) bool { return l.change }) {
			r.lines[file.end-1].change = true
		}
	}
	return r
}

func (r *review) outstanding(f reviewFile) int {
	if !f.prior {
		for i := f.first; i < f.end; i++ {
			if r.lines[i].change && !r.lines[i].seen {
				return i
			}
		}
	}
	return 0
}

func (r *review) check(output spec.StageOutput) error {
	if output.Outcome != spec.OutcomeApprove {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	report, err := output.ReportText()
	if err != nil {
		return err
	}
	inspected, explained := false, false
	for _, f := range r.files {
		if line := r.outstanding(f); line != 0 {
			return metrics.Because(metrics.RefusedUnread, fmt.Errorf("unread changes in %s at patch line %d. Call %s for the next page or report blocked", f.path, line, ReviewDiff))
		}
		if slices.ContainsFunc(r.lines[f.first:f.end], func(l patchLine) bool { return l.change && l.seen }) {
			inspected = true
			explained = explained || strings.Contains(report, f.path)
		}
	}
	if !inspected {
		return metrics.Because(metrics.RefusedUnread, errors.New("inspect a changed file with review_diff before approving, even if every pass was approved"))
	}
	if !explained {
		return metrics.Because(metrics.RefusedUnexplained, errors.New("explain the behavior verified in an inspected file and name its exact path in Findings"))
	}
	return nil
}

func (r *review) summary(remaining bool) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out base.TextBuffer
	unread, previous := 0, 0
	for _, f := range r.files {
		state := "inspected"
		if n := r.outstanding(f); n != 0 {
			state = fmt.Sprintf("next %d", n)
			unread++
		} else {
			if f.prior {
				state = "previously approved"
				previous++
			}
			if remaining {
				continue
			}
		}
		out.Addf("\n%s [%d-%d] %d hunks, %s", f.path, f.first, f.end-1, len(f.hunks), state)
	}
	if !remaining {
		out.Add("\nArtifacts\n" + strings.Join(r.artifacts, "\n"))
	}
	return fmt.Sprintf("%d files, %d previously approved, %d outstanding%s", len(r.files), previous, unread, out.String())
}

type reviewArgs struct {
	Path   string `json:"path"`
	Hunk   int    `json:"hunk"`
	Symbol string `json:"symbol"`
	Offset int    `json:"offset"`
	Limit  int    `json:"limit"`
}

func (r *review) read(a reviewArgs) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if a.Path == "" && a.Offset == 0 {
		for _, f := range r.files {
			if n := r.outstanding(f); n != 0 {
				a.Offset = n
				break
			}
		}
	}
	var out []byte
	shown := 0
	for _, f := range r.files {
		if a.Path != "" && f.path != a.Path {
			continue
		}
		start, end := f.first, f.end
		if a.Hunk > 0 {
			if a.Hunk > len(f.hunks) {
				continue
			}
			start = f.hunks[a.Hunk-1]
			if a.Hunk < len(f.hunks) {
				end = f.hunks[a.Hunk]
			}
		}
		if a.Symbol != "" {
			at := slices.IndexFunc(r.lines[max(start, min(a.Offset, end)):end], func(l patchLine) bool { return strings.Contains(l.text, a.Symbol) })
			if at < 0 {
				continue
			}
			start = max(start, max(start, a.Offset)+at-3)
		}
		for i := max(start, a.Offset); i < end; i++ {
			p := &r.lines[i]
			if (a.Limit > 0 && shown >= a.Limit) || (shown > 0 && len(out)+len(p.text)+len(f.path)+32 > r.page) {
				out = fmt.Appendf(out, "\n"+ScoutReadMoreFmt, i)
				return string(out), nil
			}
			if i == max(start, a.Offset) {
				out = fmt.Appendf(out, "\n%s\n", f.path)
			}
			out = fmt.Appendf(out, "%d\t%s", i, p.text)
			shown++
		}
	}
	if shown == 0 {
		return "", errors.New("no matching patch range. Check review_overview for paths and offsets")
	}
	return string(out), nil
}

func (r *review) delivered(call llm.ToolCall, text string) {
	switch call.Name {
	case ReviewDiff:
	case ReadArtifact, toolloop.ReadFileToolName:
		var arg struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal([]byte(call.Arguments), &arg); err != nil || arg.Path == "" || arg.Path != r.patch {
			return
		}
	default:
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	file := 0
	for line := range strings.Lines(text) {
		label, _, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		n, err := strconv.Atoi(label)
		if err != nil || n < 1 || n >= len(r.lines) {
			continue
		}
		for file < len(r.files) && r.files[file].end <= n {
			file++
		}
		if file == len(r.files) || n < r.files[file].first {
			continue
		}
		p := &r.lines[n]
		p.seen = true
		if p.source > 0 {
			r.evidence[fmt.Sprintf("%s:%d", r.files[file].path, p.source)] = true
		}
	}
}

func (r *review) impact(ctx context.Context, cwd string, env []string, path string) (string, error) {
	var diff base.TextBuffer
	for _, f := range r.files {
		if path == "" || path == f.path {
			for i := f.first; i < f.end; i++ {
				diff.Add(r.lines[i].text)
			}
		}
	}
	text := diff.String()
	if text == "" {
		return "", errors.New("path outside the scoped patch")
	}
	graph, err := codegraph.Build(ctx, cwd, codegraph.Options{Env: env})
	if err != nil {
		return "", err
	}
	impact := graph.DiffImpact(text)
	return codegraph.FormatDecls(impact.Decls) + "\nTests\n" + codegraph.FormatDecls(impact.Tests), nil
}

func (r *review) tools(cwd string, env []string, files map[string]string) []toolloop.Tool {
	artifact := toolloop.InputReader(files, nil)
	artifact.Name = ReadArtifact
	artifact.Description = artifactDesc.Text()
	reader := artifact.Run
	artifact.Run = func(ctx context.Context, raw json.RawMessage) (string, error) {
		var arg struct{ Path string }
		if err := json.Unmarshal(raw, &arg); err != nil {
			return "", err
		}
		if arg.Path == r.patch && r.patch != "" {
			return toolloop.InputReader(nil, func(_ string, line, limit int) (string, error) { return r.read(reviewArgs{Offset: line, Limit: limit}) }).Run(ctx, raw)
		}
		return reader(ctx, raw)
	}
	empty := json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{}}`)
	return []toolloop.Tool{
		artifact,
		{Name: ReviewOverview, Parallel: true, Description: overviewDesc.Text(), Parameters: empty, Run: func(context.Context, json.RawMessage) (string, error) { return r.summary(false), nil }},
		{Name: ReviewRemaining, Parallel: true, Description: remainingDesc.Text(), Parameters: empty, Run: func(context.Context, json.RawMessage) (string, error) { return r.summary(true), nil }},
		{Name: ReviewDiff, Parallel: true, Description: diffDesc.Text(), Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"path":{"type":"string"},"hunk":{"type":"integer","minimum":1},"symbol":{"type":"string"},"offset":{"type":"integer","minimum":1},"limit":{"type":"integer","minimum":1}}}`), Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var arg reviewArgs
			if err := toolloop.DecodeArgs(raw, &arg); err != nil {
				return "", err
			}
			return r.read(arg)
		}},
		{Name: ReviewImpact, Parallel: true, Description: impactDesc.Text(), Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"path":{"type":"string"}}}`), Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var arg struct {
				Path string `json:"path"`
			}
			if err := toolloop.DecodeArgs(raw, &arg); err != nil {
				return "", err
			}
			return r.impact(ctx, cwd, env, arg.Path)
		}},
	}
}
