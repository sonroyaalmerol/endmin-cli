package engine

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/codegraph"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
)

var (
	citationFileRe = regexp.MustCompile(`([\w./-]+\.(?:[a-z][a-z0-9]{0,5})):(\d+)(?:-\d+)?`)
	citationSymRe  = regexp.MustCompile(`\b[A-Za-z_]\w*\.[A-Z]\w*`)
)

func (e *Engine) verifyCitations(ctx context.Context, marker ports.Marker, markdown string) {
	files := citationFileRe.FindAllStringSubmatch(markdown, -1)
	symbols := citationSymRe.FindAllString(markdown, -1)
	if len(files) == 0 && len(symbols) == 0 {
		return
	}
	cwd, err := e.runCwd(marker.ID)
	if err != nil || strings.TrimSpace(cwd) == "" {
		return
	}
	cwd = strings.TrimSpace(cwd)
	unverified := make([]string, 0, 4)
	seen := map[string]bool{}
	add := func(text string) {
		if seen[text] || len(unverified) >= 8 {
			return
		}
		seen[text] = true
		unverified = append(unverified, text)
	}
	for _, match := range files {
		citation := match[0]
		path := match[1]
		line, err := strconv.Atoi(match[2])
		if err != nil {
			continue
		}
		if !citationPathSafe(path) {
			continue
		}
		if !citationFileHasLine(cwd, path, line) {
			add(citation)
		}
	}
	if len(symbols) > 0 {
		graph, err := codegraph.Build(ctx, cwd, e.codeGraphOptions())
		if err == nil {
			for _, symbol := range symbols {
				qual, name, ok := strings.Cut(symbol, ".")
				if !ok || !graph.HasQualifier(qual) {
					continue
				}
				if !graph.HasQualified(qual, name) {
					add(symbol)
				}
			}
		}
	}
	if len(unverified) == 0 {
		return
	}
	e.emit(EventEvidence, EvidenceReportData{Stage: stageName(marker.Stage), Unverified: unverified})
}

func citationPathSafe(path string) bool {
	if path == "" || strings.Contains(path, "://") {
		return false
	}
	clean := filepath.Clean(path)
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
		return false
	}
	return true
}

func citationFileHasLine(cwd, path string, line int) bool {
	data, err := os.ReadFile(filepath.Join(cwd, filepath.FromSlash(path)))
	if err != nil {
		return false
	}
	lines := bytes.Count(data, []byte("\n"))
	if len(data) > 0 && data[len(data)-1] != '\n' {
		lines++
	}
	return line >= 1 && line <= lines
}
