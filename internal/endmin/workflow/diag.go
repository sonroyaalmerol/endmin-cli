package workflow

import (
	"regexp"
	"strconv"
	"strings"
)

type Diag struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Col  int    `json:"col,omitempty"`
	Msg  string `json:"msg"`
}

var diagRe = regexp.MustCompile(`^(\S+?):(\d+):(\d+)?:? (.+)$`)

func ParseDiags(text, root string) []Diag {
	var out []Diag
	seen := make(map[string]bool)
	for line := range strings.SplitSeq(text, "\n") {
		match := diagRe.FindStringSubmatch(strings.TrimSpace(line))
		if len(match) != 5 {
			continue
		}
		file := match[1]
		if !strings.Contains(file, "/") && !strings.Contains(filepathBase(file), ".") {
			continue
		}
		number, err := strconv.Atoi(match[2])
		if err != nil || number <= 0 {
			continue
		}
		col := 0
		if match[3] != "" {
			if parsed, err := strconv.Atoi(match[3]); err == nil {
				col = parsed
			}
		}
		diag := Diag{File: relPath(root, file), Line: number, Col: col, Msg: strings.TrimSpace(match[4])}
		key := diag.File + ":" + strconv.Itoa(diag.Line) + ":" + diag.Msg
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, diag)
		if len(out) >= MaxCheckEntries {
			break
		}
	}
	return out
}

func filepathBase(path string) string {
	if index := strings.LastIndexByte(path, '/'); index >= 0 {
		return path[index+1:]
	}
	return path
}
