// Package inspect answers what a run's model asks about its workspace: the
// code graph, the language server and what changed since a mark.
package inspect

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/approved"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/discovery"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding/kept"
)

const (
	sinceCheck  = "check"
	sinceReview = "review"
	sinceCommit = "commit"

	DeltaSchema = `{"type":"object","additionalProperties":false,"properties":{"since":{"type":"string","enum":["check","review","commit"]},"diff":{"type":"boolean"}}}`

	deltaNoneFmt    = "Nothing changed since the last %s."
	deltaFilesFmt   = "%d files changed since the last %s:\n"
	deltaNoMark     = "(no recorded %s covers these, so they are compared with the last commit: %s)\n"
	deltaOutsideFmt = "changed by no worker pass of this run, so by you, the user or another agent: %s\n"
	deltaNoCheck    = "verification: no check recorded yet"
	deltaSinceErr   = "since is check, review or commit"
)

type Delta struct {
	Store        workflow.Store
	Cwd          string
	Kept         kept.Keeper
	GraphOptions codegraph.Options
	LiveRun      func() (string, bool)
	NoStage      string
	Changed      func(ctx context.Context, run string) ([]string, error)
	FilesDiff    func(ctx context.Context, files []string) (string, error)
	Checks       func(ctx context.Context, run string) []string
}

func (d Delta) Run(ctx context.Context, raw json.RawMessage) (adapter.ToolResult, error) {
	params := struct {
		Since string `json:"since"`
		Diff  bool   `json:"diff"`
	}{Since: sinceCheck}
	if err := json.Unmarshal(raw, &params); err != nil {
		return adapter.ToolResult{}, err
	}
	run, live := d.LiveRun()
	if !live {
		return adapter.ToolResult{}, errors.New(d.NoStage)
	}
	files, err := d.Changed(ctx, run)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	var diff string
	unseen := files
	mark := map[string]approved.Mark{sinceCheck: approved.Checked, sinceReview: approved.Reviewed}[params.Since]
	switch {
	case mark != "":
		now, err := approved.Read(d.Cwd, files)
		if err != nil {
			return adapter.ToolResult{}, err
		}
		if diff, unseen, err = now.Diff(d.Store, run, mark, files); err != nil {
			return adapter.ToolResult{}, err
		}
	case params.Since != sinceCommit:
		return adapter.ToolResult{}, errors.New(deltaSinceErr)
	}
	since, err := d.FilesDiff(ctx, unseen)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	diff += since
	return adapter.ToolResult{Text: d.describe(ctx, run, params.Since, diff, discovery.DiffFiles(since), params.Diff)}, nil
}

func (d Delta) describe(ctx context.Context, run, since, diff string, unseen []string, whole bool) string {
	var out base.TextBuffer
	changed := discovery.DiffFiles(diff)
	if len(changed) == 0 {
		out.Addf(deltaNoneFmt+"\n", since)
	} else {
		out.Addf(deltaFilesFmt, len(changed), since)
		out.Add(lineCounts(diff))
		if since != sinceCommit && len(unseen) > 0 {
			out.Addf(deltaNoMark, since, strings.Join(unseen, ", "))
		}
		if touched := d.Kept.Touched(run); touched != nil {
			if outside := slices.DeleteFunc(slices.Clone(changed), func(file string) bool { return touched[file] }); len(outside) > 0 {
				out.Addf(deltaOutsideFmt, strings.Join(outside, ", "))
			}
		}
		if graph, err := codegraph.Build(ctx, d.Cwd, d.GraphOptions); err == nil {
			out.Add(codegraph.FormatImpact(graph.DiffImpact(diff)), "\n")
		}
	}
	if checks := d.Checks(ctx, run); len(checks) > 0 {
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
			if names := discovery.DiffFiles(line); len(names) == 1 {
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
