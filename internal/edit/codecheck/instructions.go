package codecheck

import (
	"path"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
)

// quoted is how many words in a row of what the user said make a copy of it.
const quoted = 8

var (
	// agentFiles are files that coding agents read as instructions.
	agentFiles = map[string]bool{"agents.md": true, "claude.md": true, "claude.local.md": true, "gemini.md": true, ".cursorrules": true, ".windsurfrules": true, ".clinerules": true, "copilot-instructions.md": true}
	agentDirs  = base.LazyRegexp(`(^|/)(\.cursor/rules|\.github/instructions|\.clinerules|\.windsurf/rules)/`)
	reported   = base.LazyRegexp(`(?i)\b(the|this) (user|operator|requester)('s)? (asked|asks|wants|wanted|requested|requests|said|says|prefers|preferred|instructed|insisted|told)\b|\bas (requested|instructed|asked)( by)?\b|\bper (the )?(user|operator)'?s?\b|\b(user|operator) (request|instruction|preference)s?:`)
	wordOf     = base.LazyRegexp(`[\p{L}\p{N}]+`)
)

// Heard is what the user said, as runs of words a file must not repeat.
type Heard map[string]bool

// Hear takes what the user said.
func Hear(texts ...string) Heard {
	heard := Heard{}
	for _, text := range texts {
		for _, run := range shingles(text) {
			heard[run] = true
		}
	}
	return heard
}

func shingles(text string) []string {
	words := wordOf().FindAllString(strings.ToLower(text), -1)
	var runs []string
	for i := 0; i+quoted <= len(words); i++ {
		runs = append(runs, strings.Join(words[i:i+quoted], " "))
	}
	return runs
}

// instructions finds the user's instructions written into a file of the
// project: files that instruct agents, words that report what the user asked,
// and what the user said, copied. They belong to the harness's memory; in the
// project they go stale and tell every later reader what one request wanted.
func instructions(name, before, after string, heard Heard) []Finding {
	before, after = strings.ReplaceAll(before, "\r\n", "\n"), strings.ReplaceAll(after, "\r\n", "\n")
	if before == after || strings.Contains(after[:min(len(after), 8000)], "\x00") || skipped(name) {
		return nil
	}
	lines := strings.Split(after, "\n")
	var found []Finding
	slashed := filepath.ToSlash(name)
	agents := agentFiles[strings.ToLower(path.Base(slashed))] || agentDirs().MatchString(slashed)
	old := Hear(before)
	quoting, reporting := false, false
	for _, h := range edit.Lines(before, after) {
		if h.To == h.ToEnd {
			continue
		}
		if agents {
			found = append(found, Finding{Path: name, Line: h.To + 1, Rule: RuleInstruction, Text: "this file instructs coding agents; keep the user's instructions out of the project, the harness keeps durable ones in its memory"})
			agents = false
		}
		for i := h.To; i < h.ToEnd && !reporting; i++ {
			if match := reported().FindString(lines[i]); match != "" && !strings.Contains(before, lines[i]) {
				reporting = true
				found = append(found, Finding{Path: name, Line: i + 1, Rule: RuleInstruction, Text: "\"" + match + "\" reports what the user asked; say what the code does and why, not who wanted it"})
			}
		}
		if quoting || len(heard) == 0 {
			continue
		}
		for _, run := range shingles(strings.Join(lines[h.To:h.ToEnd], "\n")) {
			if heard[run] && !old[run] {
				quoting = true
				found = append(found, Finding{Path: name, Line: h.To + 1, Rule: RuleInstruction, Text: "this copies the user's words (\"" + run + "\"); the request is not part of the project, write what the change does in your own words or leave it out"})
				break
			}
		}
	}
	return found
}

// skipped says whether a path is no work of the project's own.
func skipped(name string) bool {
	for _, part := range strings.Split(filepath.ToSlash(name), "/") {
		if part == "vendor" || part == "node_modules" || part == "dist" || part == ".git" {
			return true
		}
	}
	return false
}
