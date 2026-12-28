package coding

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/approved"
)

const (
	sinceCheck  = "check"
	sinceReview = "review"
	sinceCommit = "commit"

	schemaWorkflowDelta = `{"type":"object","additionalProperties":false,"properties":{"since":{"type":"string","enum":["check","review","commit"]},"diff":{"type":"boolean"}}}`

	deltaNoneFmt     = "Nothing changed since the last %s."
	deltaFilesFmt    = "%d files changed since the last %s:\n"
	deltaNoMark      = "(no recorded %s covers these, so they are compared with the last commit: %s)\n"
	deltaOutsideFmt  = "changed by no worker pass of this run, so by you, the user or another agent: %s\n"
	deltaNoCheck     = "verification: no check recorded yet"
	deltaSinceErr    = "since is check, review or commit"
	checkedFailedFmt = "Could not keep what the check saw, so changes since it will be compared with an earlier state: %v"
)

// changedOrTouched are the files that differ from the last commit since the run
// began, and those a pass changed that may have been changed back since.
func (e *Engine) changedOrTouched(ctx context.Context, run string) ([]string, error) {
	read := func() ([]string, error) { return e.runFiles(ctx, run) }
	if e.baseline(run) == nil {
		read = func() ([]string, error) { return e.changedFiles(ctx) }
	}
	files, err := read()
	if err != nil {
		return nil, err
	}
	return mergeSorted(files, slices.Collect(maps.Keys(e.touched(run)))), nil
}

func (e *Engine) lookAt(ctx context.Context, run string) (approved.Versions, error) {
	files, err := e.changedOrTouched(ctx, run)
	if err != nil {
		return nil, err
	}
	return approved.Read(e.host.Cwd(), files)
}

func (e *Engine) workflowDelta(ctx context.Context, raw json.RawMessage) (adapter.ToolResult, error) {
	params := struct {
		Since string `json:"since"`
		Diff  bool   `json:"diff"`
	}{Since: sinceCheck}
	if err := json.Unmarshal(raw, &params); err != nil {
		return adapter.ToolResult{}, err
	}
	marker, live := e.liveMarker()
	if !live {
		return adapter.ToolResult{}, errors.New(ErrNoActiveStage)
	}
	files, err := e.changedOrTouched(ctx, marker.ID)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	var diff string
	unseen := files
	mark := map[string]approved.Mark{sinceCheck: approved.Checked, sinceReview: approved.Reviewed}[params.Since]
	switch {
	case mark != "":
		now, err := approved.Read(e.host.Cwd(), files)
		if err != nil {
			return adapter.ToolResult{}, err
		}
		if diff, unseen, err = now.Diff(e.store, marker.ID, mark, files); err != nil {
			return adapter.ToolResult{}, err
		}
	case params.Since != sinceCommit:
		return adapter.ToolResult{}, errors.New(deltaSinceErr)
	}
	since, err := e.filesDiff(ctx, unseen)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	diff += since
	return adapter.ToolResult{Text: e.describeDelta(ctx, marker.ID, params.Since, diff, diffFiles(since), params.Diff)}, nil
}

func (e *Engine) describeDelta(ctx context.Context, run, since, diff string, unseen []string, whole bool) string {
	var out base.TextBuffer
	changed := diffFiles(diff)
	if len(changed) == 0 {
		out.Addf(deltaNoneFmt+"\n", since)
	} else {
		out.Addf(deltaFilesFmt, len(changed), since)
		out.Add(lineCounts(diff))
		if since != sinceCommit && len(unseen) > 0 {
			out.Addf(deltaNoMark, since, strings.Join(unseen, ", "))
		}
		if touched := e.touched(run); touched != nil {
			if outside := slices.DeleteFunc(slices.Clone(changed), func(file string) bool { return touched[file] }); len(outside) > 0 {
				out.Addf(deltaOutsideFmt, strings.Join(outside, ", "))
			}
		}
		if graph, err := codegraph.Build(ctx, e.host.Cwd(), e.codeGraphOptions()); err == nil {
			out.Add(codegraph.FormatImpact(graph.DiffImpact(diff)), "\n")
		}
	}
	if checks := e.evidence.Verification(ctx, run); len(checks) > 0 {
		out.Add("verification:\n- ", strings.Join(checks, "\n- "))
	} else {
		out.Add(deltaNoCheck)
	}
	if whole && diff != "" {
		out.Add("\n\n", diff)
	}
	return out.String()
}

func lineCounts(diff string) string {
	var out base.TextBuffer
	file, added, removed, body := "", 0, 0, false
	flush := func() {
		if file != "" {
			out.Addf("%s +%d -%d\n", file, added, removed)
		}
	}
	for line := range strings.Lines(diff) {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			flush()
			file, added, removed, body = "", 0, 0, false
			if names := diffFiles(line); len(names) == 1 {
				file = names[0]
			}
		case strings.HasPrefix(line, "@@"):
			body = true
		case body && line[0] == '+':
			added++
		case body && line[0] == '-':
			removed++
		}
	}
	flush()
	return out.String()
}
