package artifact

import (
	"bytes"
	"strings"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
)

var blocks = parser.NewParser(parser.WithBlockParsers(parser.DefaultBlockParsers()...))

type Heading struct {
	Level     int
	Title     string
	StartLine int
	EndLine   int

	from, to int
}

func Outline(source []byte) []Heading {
	document := blocks.Parse(text.NewReader(source))
	var headings []Heading
	line, counted := 1, 0
	for node := document.FirstChild(); node != nil; node = node.NextSibling() {
		heading, ok := node.(*ast.Heading)
		if !ok {
			continue
		}
		from := bytes.LastIndexByte(source[:heading.Pos()], '\n') + 1
		line += bytes.Count(source[counted:from], []byte{'\n'})
		counted = from
		headings = append(headings, Heading{Level: heading.Level, Title: title(heading, source), StartLine: line, from: from})
	}
	for i := range headings {
		end := len(source)
		for _, next := range headings[i+1:] {
			if next.Level <= headings[i].Level {
				end = next.from
				break
			}
		}
		section := source[headings[i].from:end]
		headings[i].to = end
		headings[i].EndLine = headings[i].StartLine + bytes.Count(bytes.TrimSuffix(section, []byte{'\n'}), []byte{'\n'})
	}
	return headings
}

func title(heading *ast.Heading, source []byte) string {
	lines := heading.Lines()
	parts := make([]string, 0, lines.Len())
	for i := range lines.Len() {
		segment := lines.At(i)
		parts = append(parts, string(bytes.TrimSpace(segment.Value(source))))
	}
	return strings.Join(parts, " ")
}

func section(source []byte, name string) ([]byte, bool) {
	for _, heading := range Outline(source) {
		if strings.EqualFold(heading.Title, name) {
			return source[heading.from:heading.to], true
		}
	}
	return nil, false
}
