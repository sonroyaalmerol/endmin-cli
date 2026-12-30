package repeat

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets/scan"
)

const (
	repeatedFailures = 3
	maxArgBytes      = 200
	maxSigBytes      = 200
)

var (
	normalizeQuoted = regexp.MustCompile(`"[^"]*"|'[^']*'|` + "`[^`]*`")
	normalizePath   = regexp.MustCompile(`(?:~|\.{1,2})?/[\w.\-/]+|\w+(?:/[\w.\-]+)+`)
	normalizeID     = regexp.MustCompile(`\b(?:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[0-9a-f]{8,})\b`)
	normalizeDigits = regexp.MustCompile(`\d+`)
	normalizeSpaces = regexp.MustCompile(`\s+`)

	errorLineRe = regexp.MustCompile(`(?i)error|failed|denied|not found|no such|refused|panic`)

	mainArgFields = []string{"command", "path", "pattern", "file", "url", "query"}
)

func normalize(text string) string {
	text = strings.ToLower(text)
	text = normalizeQuoted.ReplaceAllString(text, "<s>")
	text = normalizePath.ReplaceAllString(text, "<path>")
	text = normalizeID.ReplaceAllString(text, "<id>")
	text = normalizeDigits.ReplaceAllString(text, "<n>")
	return strings.TrimSpace(normalizeSpaces.ReplaceAllString(text, " "))
}

func errorText(result string) string {
	first := ""
	for _, line := range strings.Split(result, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if errorLineRe.MatchString(line) {
			return line
		}
		if first == "" {
			first = line
		}
	}
	return first
}

func errorLine(result string) string {
	return base.Head(normalize(errorText(result)), maxSigBytes)
}

func mainArg(args json.RawMessage) string {
	var fields map[string]any
	if json.Unmarshal(args, &fields) == nil {
		for _, name := range mainArgFields {
			if s, ok := fields[name].(string); ok {
				if s = strings.TrimSpace(s); s != "" {
					return s
				}
			}
		}
	}
	var program struct {
		Argv []string `json:"argv"`
	}
	if json.Unmarshal(args, &program) == nil {
		if line := strings.TrimSpace(strings.Join(program.Argv, " ")); line != "" {
			return line
		}
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, args); err == nil {
		return base.Head(buf.String(), maxArgBytes)
	}
	return base.Head(string(args), maxArgBytes)
}

func containsPath(raw string) bool {
	return strings.ContainsAny(raw, `/\.`)
}

func argumentSignature(raw string) string {
	if containsPath(raw) {
		return raw
	}
	return normalize(raw)
}

func clean(text string) bool {
	return len(scan.Scan("repeat", text)) == 0
}
