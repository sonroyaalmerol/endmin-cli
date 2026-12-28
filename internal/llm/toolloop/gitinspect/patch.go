package gitinspect

import (
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

const (
	gitOldSide = "a/"
	gitNewSide = "b/"
	gitSideSep = " b/"
)

func filterGitPatch(out string, allow func(string) bool) string {
	var b base.TextBuffer
	var section base.TextBuffer
	inSection, inHunk, hasPath, reject := false, false, false, false
	flush := func() {
		if inSection && hasPath && !reject {
			b.Add(section.String())
		}
		section = base.TextBuffer{}
		inSection, inHunk, hasPath, reject = false, false, false, false
	}
	checkPath := func(path string) {
		if path == "/dev/null" {
			return
		}
		hasPath = true
		if !allow(path) {
			reject = true
		}
	}
	addPath := func(raw, prefix string) {
		raw = strings.TrimRight(raw, "\r\n")
		raw = strings.TrimSuffix(raw, "\t")
		path, ok := unquoteGitPath(raw)
		if !ok {
			hasPath, reject = true, true
			return
		}
		checkPath(strings.TrimPrefix(path, prefix))
	}
	start := func(line string) {
		flush()
		inSection = true
		section.Add(line)
	}
	for line := range strings.Lines(out) {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			start(line)
			left, right, ok := splitDiffGitPaths(strings.TrimRight(line[len("diff --git "):], "\r\n"))
			if !ok || !strings.HasPrefix(left, gitOldSide) || !strings.HasPrefix(right, gitNewSide) {
				reject = true
				continue
			}
			checkPath(strings.TrimPrefix(left, gitOldSide))
			checkPath(strings.TrimPrefix(right, gitNewSide))
			continue
		case strings.HasPrefix(line, "diff --cc "):
			start(line)
			addPath(strings.TrimRight(line[len("diff --cc "):], "\r\n"), "")
			continue
		case strings.HasPrefix(line, "diff --combined "):
			start(line)
			addPath(strings.TrimRight(line[len("diff --combined "):], "\r\n"), "")
			continue
		}
		if !inSection {
			b.Add(line)
			continue
		}
		section.Add(line)
		if inHunk {
			continue
		}
		switch {
		case strings.HasPrefix(line, "@@ "), strings.HasPrefix(line, "@@@ "):
			inHunk = true
		case strings.HasPrefix(line, "--- "):
			addPath(line[len("--- "):], gitOldSide)
		case strings.HasPrefix(line, "+++ "):
			addPath(line[len("+++ "):], gitNewSide)
		case strings.HasPrefix(line, "rename from "):
			addPath(line[len("rename from "):], "")
		case strings.HasPrefix(line, "rename to "):
			addPath(line[len("rename to "):], "")
		}
	}
	flush()
	return b.String()
}

func unquoteGitPath(raw string) (string, bool) {
	if !strings.HasPrefix(raw, `"`) {
		return raw, true
	}
	value, tail, ok := cutGitQuoted(raw)
	if !ok || tail != "" {
		return "", false
	}
	return value, true
}

func cutGitQuoted(raw string) (string, string, bool) {
	for i := 1; i < len(raw); i++ {
		switch raw[i] {
		case '\\':
			i++
		case '"':
			value, err := strconv.Unquote(raw[:i+1])
			if err != nil {
				return "", "", false
			}
			return value, raw[i+1:], true
		}
	}
	return "", "", false
}

func splitDiffGitPaths(rest string) (string, string, bool) {
	if strings.HasPrefix(rest, `"`) {
		left, tail, ok := cutGitQuoted(rest)
		if !ok || !strings.HasPrefix(tail, " ") {
			return "", "", false
		}
		right := strings.TrimPrefix(tail, " ")
		if strings.HasPrefix(right, `"`) {
			value, remainder, ok := cutGitQuoted(right)
			if !ok || remainder != "" {
				return "", "", false
			}
			right = value
		}
		if right == "" {
			return "", "", false
		}
		return left, right, true
	}
	first, matches := -1, 0
	for offset := 0; offset < len(rest); {
		i := strings.Index(rest[offset:], gitSideSep)
		if i < 0 {
			break
		}
		i += offset
		left, right := rest[:i], rest[i+1:]
		if strings.HasPrefix(left, gitOldSide) && strings.HasPrefix(right, gitNewSide) {
			if first < 0 {
				first = i
			}
			matches++
			if left[2:] == right[2:] {
				return left, right, true
			}
		}
		offset = i + 1
	}
	if matches == 1 {
		return rest[:first], rest[first+1:], true
	}
	if i := strings.Index(rest, ` "`); i > 0 && strings.HasPrefix(rest[i+1:], `"`+gitNewSide) {
		right, tail, ok := cutGitQuoted(rest[i+1:])
		if ok && tail == "" {
			return rest[:i], right, true
		}
	}
	return "", "", false
}
