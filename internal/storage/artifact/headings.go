package artifact

import (
	"bytes"
	"slices"
	"strings"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
)

var blocks = parser.NewParser(parser.WithBlockParsers(parser.DefaultBlockParsers()...))

type Heading struct {
	Level      int
	Title      string
	StartLine  int
	EndLine    int
	Occurrence int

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
		name := title(heading, source)
		occurrence := 1
		for _, earlier := range headings {
			if strings.EqualFold(earlier.Title, name) {
				occurrence++
			}
		}
		headings = append(headings, Heading{Level: heading.Level, Title: name, StartLine: line, Occurrence: occurrence, from: from})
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

func titled(headings []Heading, name string) []Heading {
	return slices.DeleteFunc(headings, func(heading Heading) bool { return !strings.EqualFold(heading.Title, name) })
}
