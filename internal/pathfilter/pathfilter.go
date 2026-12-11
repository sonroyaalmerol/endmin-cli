package pathfilter

import (
	"path/filepath"
	"regexp"
	"strings"
)

var secretPartRe = regexp.MustCompile(`(?i)^(?:node_modules|vendor|secrets?|credentials?|private[-_]?keys?)(?:[._-]|$)`)

var pseudoRoots = []string{"/proc", "/sys", "/dev", "/run"}

func SkipPart(part string) bool {
	return strings.HasPrefix(part, ".") || secretPartRe.MatchString(part)
}

func Skip(path string) bool {
	for part := range strings.SplitSeq(filepath.ToSlash(path), "/") {
		if part == "" {
			continue
		}
		if SkipPart(part) {
			return true
		}
	}
	return false
}

func OutsideReadable(path string) bool {
	if Skip(path) {
		return false
	}
	cleaned := filepath.ToSlash(filepath.Clean(path))
	for _, root := range pseudoRoots {
		if cleaned == root || strings.HasPrefix(cleaned, root+"/") {
			return false
		}
	}
	return true
}
