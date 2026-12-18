package tui

import (
	"path/filepath"
	"slices"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
)

// highlightLines syntax-highlights lines as one stream, lexed by the file
// name, and returns them split back per line. Unknown languages stay plain.
func highlightLines(path string, lines []string) []string {
	out := slices.Clone(lines)
	lexer := lexers.Match(filepath.Base(path))
	if lexer == nil {
		return out
	}
	tokens, err := chroma.Coalesce(lexer).Tokenise(nil, strings.Join(lines, "\n"))
	if err != nil {
		return out
	}
	current, row := "", 0
	flush := func() {
		if row < len(out) {
			out[row] = current
		}
		current = ""
		row++
	}
	for _, token := range tokens.Tokens() {
		style, plain := syntaxStyle(token.Type)
		for k, part := range strings.Split(token.Value, "\n") {
			if k > 0 {
				flush()
			}
			switch {
			case part == "":
			case plain:
				current += part
			default:
				current += style.Render(part)
			}
		}
	}
	if row < len(out) {
		flush()
	}
	return out
}

// syntaxStyle maps a token onto the shared syntax palette; plain is true for
// tokens rendered in the row's default color.
func syntaxStyle(t chroma.TokenType) (lipgloss.Style, bool) {
	color := func(hex string) (lipgloss.Style, bool) {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(hex)), false
	}
	switch {
	case t.InCategory(chroma.Comment):
		s, _ := color(HexCodeComment)
		return s.Italic(true), false
	case t == chroma.KeywordType || t.InSubCategory(chroma.NameBuiltin) || t == chroma.NameClass:
		return color(HexCodeType)
	case t.InCategory(chroma.Keyword):
		return color(HexCodeKeyword)
	case t.InSubCategory(chroma.NameFunction):
		return color(HexCodeFunc)
	case t.InSubCategory(chroma.LiteralString):
		return color(HexCodeString)
	case t.InSubCategory(chroma.LiteralNumber) || t == chroma.NameConstant:
		return color(HexCodeNumber)
	}
	return lipgloss.Style{}, true
}
