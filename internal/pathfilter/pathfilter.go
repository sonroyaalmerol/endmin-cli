package pathfilter

import (
	"path/filepath"
	"regexp"
	"strings"
)

var secretPartRe = regexp.MustCompile(`(?i)^(?:node_modules|vendor|secrets?|credentials?|private[-_]?keys?)(?:[._-]|$)`)

func SkipPart(part string) bool {
	return strings.HasPrefix(part, ".") || secretPartRe.MatchString(part)
}

func Skip(path string) bool {
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		if part == "" {
			continue
		}
		if SkipPart(part) {
			return true
		}
	}
	return false
}
