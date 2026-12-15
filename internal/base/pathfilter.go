package base

import (
	"path/filepath"
	"regexp"
	"strings"
)

var secretPartRe = regexp.MustCompile(`(?i)^(?:node_modules|vendor|secrets?|credentials?|private[-_]?keys?)(?:[._-]|$)`)

var pseudoRoots = []string{"/proc", "/sys", "/dev", "/run"}

func SkipPathPart(part string) bool {
	return strings.HasPrefix(part, ".") || secretPartRe.MatchString(part)
}

func SkipPath(path string) bool {
	for part := range strings.SplitSeq(filepath.ToSlash(path), "/") {
		if part == "" {
			continue
		}
		if SkipPathPart(part) {
			return true
		}
	}
	return false
}

func OutsideReadable(path string) bool {
	if SkipPath(path) {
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
