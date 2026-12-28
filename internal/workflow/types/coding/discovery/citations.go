package discovery

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
)

var (
	sourcePathRe = regexp.MustCompile(`^[\w./+@ -]+$`)
	citationRe   = regexp.MustCompile(`([\w./+@-]+\.[\w]+):(\d+)(?:-(\d+))?`)
	hunkStartRe  = regexp.MustCompile(` \+(\d+)(?:,\d+)? @@`)
	evidenceRe   = regexp.MustCompile(`(?m)^([^:\n]+:\d+):`)
	spanRe       = regexp.MustCompile(`^([\w./+@-]+\.\w+):(\d+)-(\d+) `)
	outlineRe    = regexp.MustCompile(`^([\w./+@-]+\.\w+)$`)
	outlineRowRe = regexp.MustCompile(`^\s+L(\d+)-(\d+) `)
	bodyRowRe    = regexp.MustCompile(`^(\d+)\t`)
)

func SourcePath(path string) bool {
	if !sourcePathRe.MatchString(path) {
		return false
	}
	parts := strings.Split(path, "/")
	for _, part := range parts {
		if part == "" || fspath.SkipPathPart(part) {
			return false
		}
	}
	return codegraph.IsSourceFile(parts[len(parts)-1])
}

func VerifyCitations(text string, evidence map[string]bool) string {
	return citationRe.ReplaceAllStringFunc(text, func(citation string) string {
		groups := citationRe.FindStringSubmatch(citation)
		path, start, end := groups[1], groups[2], groups[3]
		if !evidence[path+":"+start] {
			return path + " (line unverified)"
		}
		if end != "" && !evidence[path+":"+end] {
			return path + ":" + start
		}
		return citation
	})
}

func DiffCitations(diff string) map[string]bool {
	evidence := map[string]bool{}
	path := ""
	number := 0
	for line := range strings.SplitSeq(diff, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			path = ""
			number = 0
		case number == 0 && strings.HasPrefix(line, "+++ b/"):
			path = strings.TrimRight(line[6:], whitespaceChars)
		case strings.HasPrefix(line, "@@ "):
			number = hunkStart(line)
		case path != "" && number > 0 && (strings.HasPrefix(line, "+") || strings.HasPrefix(line, " ")):
			evidence[fmt.Sprintf("%s:%d", path, number)] = true
			number++
		}
	}
	return evidence
}

const whitespaceChars = " \t\n\v\f\r\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff"

func hunkStart(line string) int {
	groups := hunkStartRe.FindStringSubmatch(line)
	if groups == nil {
		return 0
	}
	n, err := strconv.Atoi(groups[1])
	if err != nil {
		return 0
	}
	return n
}

// collectSpanEvidence notes the first and last line of each symbol the code
// tools show: `path:start-end kind name`, or a `path` outline of `Lstart-end`
// rows.
func collectSpanEvidence(text string, evidence map[string]bool) {
	outline, span := "", ""
	for line := range strings.Lines(text) {
		line = strings.TrimRight(line, "\r\n")
		if groups := spanRe.FindStringSubmatch(line); groups != nil {
			evidence[groups[1]+":"+groups[2]] = true
			evidence[groups[1]+":"+groups[3]] = true
			span, outline = groups[1], ""
			continue
		}
		if groups := outlineRe.FindStringSubmatch(line); groups != nil {
			outline, span = groups[1], ""
			continue
		}
		if groups := outlineRowRe.FindStringSubmatch(line); groups != nil && outline != "" {
			evidence[outline+":"+groups[1]] = true
			evidence[outline+":"+groups[2]] = true
			continue
		}
		if groups := bodyRowRe.FindStringSubmatch(line); groups != nil && span != "" {
			evidence[span+":"+groups[1]] = true
		}
	}
}

func collectEvidence(text string, evidence map[string]bool) {
	for _, groups := range evidenceRe.FindAllStringSubmatch(text, -1) {
		evidence[groups[1]] = true
	}
}

var (
	citationFileRe = regexp.MustCompile(`([\w./-]+\.(?:[a-z][a-z0-9]{0,5})):(\d+)(?:-\d+)?`)
	citationSymRe  = regexp.MustCompile(`\b[A-Za-z_]\w*\.[A-Z]\w*`)
)

func Unverified(ctx context.Context, cwd, markdown string, opts codegraph.Options) []string {
	files := citationFileRe.FindAllStringSubmatch(markdown, -1)
	symbols := citationSymRe.FindAllString(markdown, -1)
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
		graph, err := codegraph.Build(ctx, cwd, opts)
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
	return unverified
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

// DiffFiles are the files a diff changes, in its order.
func DiffFiles(diff string) []string {
	var files []string
	for line := range strings.Lines(diff) {
		if rest, ok := strings.CutPrefix(line, "diff --git "); ok {
			if _, file, found := strings.Cut(strings.TrimSuffix(rest, "\n"), " b/"); found {
				files = append(files, file)
			}
		}
	}
	return files
}
