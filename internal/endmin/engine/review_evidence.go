package engine

import (
	"context"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/checks"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/codegraph"
)

const (
	reviewEvidenceCap     = 4 << 10
	reviewEvidenceDeclCap = 12
	reviewEvidenceTestCap = 8
)

func (e *Engine) reviewEvidenceFor(ctx context.Context, runID string) string {
	if runID == "" {
		if marker, ok := e.liveMarker(); ok {
			runID = marker.ID
		}
	}
	if runID == "" {
		return ""
	}
	cwd, err := e.runCwd(runID)
	if err != nil || strings.TrimSpace(cwd) == "" {
		return ""
	}
	cwd = strings.TrimSpace(cwd)
	var lines []string
	if diff, err := e.pendingDiff(ctx, cwd); err == nil && strings.TrimSpace(diff) != "" {
		if graph, err := codegraph.Build(ctx, cwd, e.codeGraphOptions()); err == nil {
			impact := graph.DiffImpact(diff)
			lines = appendEvidenceDecls(lines, "Impacted declarations", impact.Decls, reviewEvidenceDeclCap)
			lines = appendEvidenceDecls(lines, "Reached tests", impact.Tests, reviewEvidenceTestCap)
		}
	}
	if record, ok := e.latestCheckRecord(runID); ok {
		if record.Delta != nil {
			lines = append(lines, "Check delta: "+record.Delta.Summary())
		}
		if record.Coverage != nil && len(record.Coverage.UncoveredDecls) > 0 {
			lines = appendCoverageDecls(lines, record.Coverage.UncoveredDecls)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return clipText(strings.Join(lines, "\n"), reviewEvidenceCap)
}

func appendEvidenceDecls(lines []string, title string, decls []codegraph.Decl, limit int) []string {
	if len(decls) == 0 {
		return lines
	}
	lines = append(lines, title+":")
	for i, decl := range decls {
		if i >= limit {
			lines = append(lines, fmt.Sprintf("- and %d more", len(decls)-limit))
			break
		}
		lines = append(lines, fmt.Sprintf("- %s:%d %s", decl.File, decl.Line, decl.ID))
	}
	return lines
}

func appendCoverageDecls(lines []string, decls []checks.CoverageDecl) []string {
	lines = append(lines, "Uncovered changed declarations:")
	for i, decl := range decls {
		if i >= reviewEvidenceDeclCap {
			lines = append(lines, fmt.Sprintf("- and %d more", len(decls)-reviewEvidenceDeclCap))
			break
		}
		lines = append(lines, fmt.Sprintf("- %s:%d %s", decl.File, decl.Line, decl.ID))
	}
	return lines
}
