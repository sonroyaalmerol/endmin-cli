package fastbreaker

import (
	"fmt"
	"maps"
	"path"
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
)

const (
	yellowFiles, redFiles                   = 6, 12
	yellowPackages, redPackages             = 4, 8
	yellowCallers, redCallers               = 20, 50
	yellowFailedChecks, redFailedChecks     = 1, 3
	yellowWorkerFailures, redWorkerFailures = 2, 3
	yellowFindings, redFindings             = 2, 3

	scopeReasonFmt = "%s: %d, at the %s limit of %d"
)

type Scope struct {
	ChangedFiles     int `json:"changedFiles,omitempty"`
	AffectedPackages int `json:"affectedPackages,omitempty"`
	AffectedCallers  int `json:"affectedCallers,omitempty"`
	FailedChecks     int `json:"failedChecks,omitempty"`
	WorkerFailures   int `json:"workerFailures,omitempty"`
	ReviewFindings   int `json:"reviewFindings,omitempty"`
}

func (b *Breaker) ChangedFiles(id string, st workflow.State) []string {
	window, err := b.readWindows(id)
	if err != nil {
		return slices.Sorted(slices.Values(st.FastTouched))
	}
	maps.DeleteFunc(window.Changed, func(_ string, classes []string) bool {
		return !slices.ContainsFunc(classes, func(class string) bool {
			return class == fastWindowEdit || class == fastWindowShell || class == fastWindowImplement
		})
	})
	return slices.Sorted(maps.Keys(window.Changed))
}

func (b *Breaker) observe(id string, st workflow.State) Scope {
	files := b.ChangedFiles(id, st)
	scope := Scope{
		ChangedFiles:   len(files),
		FailedChecks:   b.cfg.FailedChecks(id),
		WorkerFailures: st.WorkerFailures,
		ReviewFindings: b.cfg.Findings(st),
	}
	changed := map[string]bool{}
	packages := map[string]bool{}
	for _, file := range files {
		changed[file] = true
		packages[path.Dir(file)] = true
	}
	if graph := codegraph.Cached(b.cfg.Cwd(), b.cfg.GraphOptions()); graph != nil {
		for _, decl := range graph.Impact(files, nil).Decls {
			packages[path.Dir(decl.File)] = true
			if !changed[decl.File] && !decl.Test {
				scope.AffectedCallers++
			}
		}
	}
	scope.AffectedPackages = len(packages)
	return scope
}

func pressure(st workflow.State, cfg spec.FastBreaker, scope Scope) (workflow.FastLevel, string) {
	level, reason := workflow.FastPressure(st, cfg, st.FastWindow)
	for _, limit := range []struct {
		count, yellow, red int
		what               string
	}{
		{scope.ChangedFiles, yellowFiles, redFiles, "changed files"},
		{scope.AffectedPackages, yellowPackages, redPackages, "affected packages"},
		{scope.AffectedCallers, yellowCallers, redCallers, "affected callers"},
		{scope.FailedChecks, yellowFailedChecks, redFailedChecks, "new check failures"},
		{scope.WorkerFailures, yellowWorkerFailures, redWorkerFailures, "failed worker passes"},
		{scope.ReviewFindings, yellowFindings, redFindings, "reviews with findings"},
	} {
		candidate, at := workflow.FastNone, 0
		switch {
		case limit.count >= limit.red:
			candidate, at = workflow.FastRed, limit.red
		case limit.count >= limit.yellow:
			candidate, at = workflow.FastYellow, limit.yellow
		}
		if candidate > level {
			level, reason = candidate, fmt.Sprintf(scopeReasonFmt, limit.what, limit.count, candidate, at)
		}
	}
	return level, reason
}
