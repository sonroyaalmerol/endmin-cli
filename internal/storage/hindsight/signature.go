package hindsight

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets/scan"
)

const (
	repeatK      = 3
	fixWindow    = 3
	promoteN     = 2
	retireHits   = 5
	maxRules     = 200
	ringSize     = 8
	maxNoteBytes = 300
	maxSigBytes  = 200
)

var (
	normalizeQuoted = regexp.MustCompile(`"[^"]*"|'[^']*'|` + "`[^`]*`")
	normalizePath   = regexp.MustCompile(`(?:~|\.{1,2})?/[\w.\-/]+|\w+(?:/[\w.\-]+)+`)
	normalizeID     = regexp.MustCompile(`\b(?:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[0-9a-f]{8,})\b`)
	normalizeDigits = regexp.MustCompile(`\d+`)
	normalizeSpaces = regexp.MustCompile(`\s+`)

	errorLineRe     = regexp.MustCompile(`(?i)error|failed|denied|not found|no such|refused|panic`)
	placeholderForm = strings.NewReplacer("<path>", `\S+`, "<id>", `\S+`, "<n>", `\S+`, "<s>", `\S+`)

	mainArgFields = []string{"command", "path", "pattern", "file", "url", "query"}
)

func Normalize(text string) string {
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

func ErrorLine(result string) string {
	return base.Head(Normalize(errorText(result)), maxSigBytes)
}

func MainArg(_ string, args json.RawMessage) string {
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
		return base.Head(buf.String(), 200)
	}
	return base.Head(string(args), 200)
}

func containsPath(raw string) bool {
	return strings.ContainsAny(raw, `/\.`)
}

func argumentSignature(raw string) string {
	if containsPath(raw) {
		return raw
	}
	return Normalize(raw)
}

func ArgPattern(mainArg string) string {
	arg := regexp.QuoteMeta(argumentSignature(mainArg))
	if !containsPath(mainArg) {
		arg = placeholderForm.Replace(arg)
	}
	return "^" + arg + "$"
}

func Clean(text string) bool {
	return len(scan.Scan("hindsight", text)) == 0
}
