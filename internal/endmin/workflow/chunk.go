package workflow

import "strings"

const (
	chunkTarget = 800
	headingMax  = 3
)

type KnowledgeChunk struct {
	Run     string `json:"run"`
	Stage   string `json:"stage"`
	File    string `json:"file"`
	Heading string `json:"heading"`
	Ordinal int    `json:"ordinal"`
	Text    string `json:"text"`
}

func chunkMarkdown(file, stage, markdown string) []KnowledgeChunk {
	lines := strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n")
	var chunks []KnowledgeChunk
	var crumbs [headingMax]string
	var body []string
	flush := func() {
		heading := breadcrumb(crumbs)
		for _, piece := range splitBody(body, chunkTarget) {
			chunks = append(chunks, KnowledgeChunk{Stage: stage, File: file, Heading: heading, Text: piece})
		}
		body = nil
	}
	for _, line := range lines {
		if level, text, ok := headingLine(line); ok {
			flush()
			crumbs[level-1] = text
			for i := level; i < len(crumbs); i++ {
				crumbs[i] = ""
			}
			continue
		}
		body = append(body, line)
	}
	flush()
	return chunks
}

func headingLine(line string) (int, string, bool) {
	trimmed := strings.TrimSpace(line)
	level := 0
	for level < len(trimmed) && trimmed[level] == '#' {
		level++
	}
	if level == 0 || level > headingMax {
		return 0, "", false
	}
	if len(trimmed) > level && trimmed[level] != ' ' && trimmed[level] != '\t' {
		return 0, "", false
	}
	return level, strings.TrimSpace(trimmed[level:]), true
}

func breadcrumb(crumbs [headingMax]string) string {
	parts := make([]string, 0, len(crumbs))
	for _, crumb := range crumbs {
		if crumb != "" {
			parts = append(parts, crumb)
		}
	}
	return strings.Join(parts, " > ")
}

func splitBody(body []string, target int) []string {
	lines := trimBlankLines(body)
	if len(lines) == 0 {
		return nil
	}
	var out []string
	var cur []string
	size := 0
	flush := func() {
		if len(cur) == 0 {
			return
		}
		out = append(out, strings.Join(trimBlankLines(cur), "\n"))
		cur = nil
		size = 0
	}
	for _, line := range lines {
		next := len(line) + 1
		if len(cur) > 0 && size+next > target && (isBullet(line) || size >= target) {
			flush()
		}
		if len(cur) == 0 && strings.TrimSpace(line) == "" {
			continue
		}
		cur = append(cur, line)
		size += next
	}
	flush()
	return out
}

func isBullet(line string) bool {
	trimmed := strings.TrimSpace(line)
	if len(trimmed) < 2 {
		return false
	}
	switch trimmed[0] {
	case '-', '*', '+':
		return trimmed[1] == ' '
	}
	digits := 0
	for digits < len(trimmed) && trimmed[digits] >= '0' && trimmed[digits] <= '9' {
		digits++
	}
	return digits > 0 && digits+1 < len(trimmed) && trimmed[digits] == '.' && trimmed[digits+1] == ' '
}

func trimBlankLines(lines []string) []string {
	start := 0
	for start < len(lines) && strings.TrimSpace(lines[start]) == "" {
		start++
	}
	end := len(lines)
	for end > start && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	return lines[start:end]
}
