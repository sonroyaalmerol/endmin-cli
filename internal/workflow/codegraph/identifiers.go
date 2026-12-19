package codegraph

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/odvcencio/gotreesitter"
)

// Identifier is a name in a source file, as its syntax shows it.
type Identifier struct {
	Name       string
	Start, End int
	// Member says it names a part of something, as y in x.y, whose
	// declaration syntax alone does not tell.
	Member bool
	// Shorthand says it is the name and the value of a part at once, as in
	// the JavaScript object {x}.
	Shorthand bool
}

// Identifiers reads the names in a source file of a language other than Go,
// and which of them it declares. Strings and comments are not among them. ok
// is false for a file of no language it knows.
func Identifiers(ctx context.Context, rel string, src []byte) (names []Identifier, declared []string, ok bool, err error) {
	lang, known := languageFor(rel)
	if !known || strings.HasSuffix(rel, ".go") {
		return nil, nil, false, nil
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			names, declared, err = nil, nil, fmt.Errorf("codegraph: parse %s: %v", rel, recovered)
		}
	}()
	handle, err := lang.open()
	if err != nil {
		return nil, nil, true, err
	}
	defer handle.close()
	parsed, err := parseSource(ctx, lang, handle, rel, src)
	if err != nil {
		return nil, nil, true, err
	}
	for _, d := range declsFromTS(rel, lang.name, parsed.decls) {
		declared = append(declared, d.Name)
	}
	binding := handle.binding
	tree, err := gotreesitter.NewParser(binding).Parse(src)
	if err != nil {
		return nil, nil, true, err
	}
	defer tree.Release()
	var walk func(node *gotreesitter.Node, parent string)
	walk = func(node *gotreesitter.Node, parent string) {
		kind := node.Type(binding)
		if node.ChildCount() == 0 && (strings.HasSuffix(kind, "identifier") || strings.HasSuffix(kind, "identifier_pattern") || kind == "name" || kind == "constant" || kind == "variable_name" && lang.name == "bash") {
			start, end := int(node.StartByte()), int(node.EndByte())
			names = append(names, Identifier{
				Name: string(src[start:end]), Start: start, End: end,
				Member:    kind == "property_identifier" || kind == "field_identifier" || slices.Contains([]string{"attribute", "keyword_argument"}, parent),
				Shorthand: strings.HasPrefix(kind, "shorthand_"),
			})
			return
		}
		for i := range node.ChildCount() {
			walk(node.Child(i), kind)
		}
	}
	walk(tree.RootNode(), "")
	return names, declared, true, nil
}
