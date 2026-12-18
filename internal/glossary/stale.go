package glossary

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// old are the swaps from every former name to the one a term has now.
func (g *Glossary) old() []Swap {
	var out []Swap
	for _, t := range g.Terms {
		for _, alias := range t.Aliases {
			out = append(out, NewSwap(alias, t.Canonical))
		}
	}
	return out
}

// Current brings names in text up to date that content, the file it is about,
// does not have. renamed lists them, each with its new name, as "Old is New".
func (g *Glossary) Current(text, content string) (current string, renamed []string) {
	swaps := g.old()
	if len(swaps) == 0 {
		return text, nil
	}
	current = identifier.ReplaceAllStringFunc(text, func(name string) string {
		next, changed := Replace(name, swaps...)
		// A name that is still there was left as it is on purpose.
		if !changed || has(content, name) || !has(content, next) {
			return name
		}
		if line := name + " is " + next; !slices.Contains(renamed, line) {
			renamed = append(renamed, line)
		}
		return next
	})
	return current, renamed
}

// has says whether content has name as a whole word.
func has(content, name string) bool {
	word := func(c byte) bool { return c == '_' || c >= '0' && c <= '9' || c|0x20 >= 'a' && c|0x20 <= 'z' }
	for at := 0; ; {
		i := strings.Index(content[at:], name)
		if i < 0 {
			return false
		}
		i += at
		if (i == 0 || !word(content[i-1])) && (i+len(name) == len(content) || !word(content[i+len(name)])) {
			return true
		}
		at = i + 1
	}
}

// Names is the glossary of the project Root is in, as what tells old names from new ones.
// It is read when it is asked, as it may change at any time.
type Names struct{ Root string }

func (n Names) load() (*Glossary, bool) {
	root := Root(n.Root)
	if !Exists(root) {
		return nil, false
	}
	g, err := Load(root)
	return g, err == nil
}

// Current brings the names in text up to date.
func (n Names) Current(text, content string) (string, []string) {
	g, ok := n.load()
	if !ok {
		return text, nil
	}
	return g.Current(text, content)
}

// Hint says what the names in text are now.
func (n Names) Hint(text string) string {
	g, ok := n.load()
	if !ok {
		return ""
	}
	var lines []string
	for _, name := range identifier.FindAllString(text, 8) {
		if next, changed := Replace(name, g.old()...); changed {
			lines = append(lines, name+" is "+next)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "\nNames changed in this project: " + strings.Join(slices.Compact(lines), ", ") + "."
}

// Exists says whether the project at root has a glossary.
func Exists(root string) bool {
	_, err := os.Stat(filepath.Join(root, File))
	return err == nil
}

const shownTerms = 60

// Prompt tells a model the terms of the project at root; empty when it has
// none.
func Prompt(root string) prompt.Text {
	root = Root(root)
	if !Exists(root) {
		return prompt.Text{}
	}
	g, err := Load(root)
	if err != nil || len(g.Terms) == 0 {
		return prompt.Text{}
	}
	out := ""
	for i, t := range g.Terms {
		if i == shownTerms {
			out += "- and more in " + File + "\n"
			break
		}
		out += "- " + t.Canonical
		if t.Definition != "" {
			out += ": " + t.Definition
		}
		if len(t.Aliases) > 0 {
			out += " (formerly " + strings.Join(t.Aliases, ", ") + ")"
		}
		out += "\n"
	}
	return termsPrompt.With(map[string]any{"Terms": out})
}

var termsPrompt = prompt.New("glossary/terms", "## Terms of this project\n\nName things by these in code and text. Former names are gone from the code, whatever older notes, plans or your memory say:\n{{.Terms}}", "Terms")
