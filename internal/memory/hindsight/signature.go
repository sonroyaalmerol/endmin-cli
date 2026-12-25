// Package hindsight learns warn rules from tool-call outcomes without a model.
package hindsight

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets/scan"
)

// Limits of the learned-rule store and of the signatures it keeps.
const (
	repeatK      = 3   // identical failures in a row before the breaker warns
	fixWindow    = 3   // earlier failures a success looks back over
	promoteN     = 2   // times a candidate must be seen before it is enabled
	retireHits   = 5   // matches without help before an auto rule retires
	maxRules     = 200 // rules kept per repository
	ringSize     = 8   // recent calls remembered per session
	maxNoteBytes = 300 // budget of one note shown to the model
	maxSigBytes  = 200 // budget of one error signature
)

var (
	normalizeQuoted = regexp.MustCompile(`"[^"]*"|'[^']*'|` + "`[^`]*`")
	// One expression for absolute and relative paths together, so that the
	// leading directory of a relative path is folded with it.
	normalizePath   = regexp.MustCompile(`(?:~|\.{1,2})?/[\w.\-/]+|\w+(?:/[\w.\-]+)+`)
	normalizeID     = regexp.MustCompile(`\b(?:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[0-9a-f]{8,})\b`)
	normalizeDigits = regexp.MustCompile(`\d+`)
	normalizeSpaces = regexp.MustCompile(`\s+`)

	errorLineRe     = regexp.MustCompile(`(?i)error|failed|denied|not found|no such|refused|panic`)
	placeholderForm = strings.NewReplacer("<path>", `\S+`, "<id>", `\S+`, "<n>", `\S+`, "<s>", `\S+`)

	mainArgFields = []string{"command", "path", "pattern", "file", "url", "query"}
)

// Normalize folds the details of a tool argument or error line that change
// between otherwise identical calls: quoting, paths, ids, numbers and spacing.
func Normalize(text string) string {
	text = strings.ToLower(text)
	text = normalizeQuoted.ReplaceAllString(text, "<s>")
	text = normalizePath.ReplaceAllString(text, "<path>")
	text = normalizeID.ReplaceAllString(text, "<id>")
	text = normalizeDigits.ReplaceAllString(text, "<n>")
	return strings.TrimSpace(normalizeSpaces.ReplaceAllString(text, " "))
}

// errorText picks the raw line that says why a call failed. The secret gate
// reads it before normalization lowers the case a token shape relies on.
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

// ErrorLine picks the line that says why a call failed and returns its
// normalized signature, capped at maxSigBytes.
func ErrorLine(result string) string {
	return base.Head(Normalize(errorText(result)), maxSigBytes)
}

// MainArg returns the argument that says what a tool call does, falling back
// to the compact JSON of the args.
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

// ArgPattern turns a normalised argument into an anchored pattern that matches
// calls of the same shape, with any placeholder left as a single token.
func ArgPattern(mainArg string) string {
	arg := regexp.QuoteMeta(argumentSignature(mainArg))
	if !containsPath(mainArg) {
		arg = placeholderForm.Replace(arg)
	}
	return "^" + arg + "$"
}

// Clean reports whether text holds no suspected secret and may be kept in a
// rule.
func Clean(text string) bool {
	return len(scan.Scan("hindsight", text)) == 0
}
