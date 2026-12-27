package mcp

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

const (
	maxQueryRunes   = 300
	maxMatches      = 10
	maxSummaryRunes = 200
	minPrefixBytes  = 4

	nameWeight        = 8
	labelWeight       = 6
	descriptionWeight = 4
	parameterWeight   = 3
	guidanceWeight    = 1
)

var fillerWords = []string{"a", "an", "and", "by", "for", "from", "in", "is", "it", "of", "on", "or", "that", "the", "this", "to", "tool", "with"}

type searchField struct {
	words  []string
	weight int
}

type schemaNode struct {
	Description          string                `json:"description"`
	Enum                 []string              `json:"enum"`
	Items                *schemaNode           `json:"items"`
	AdditionalProperties *schemaNode           `json:"additionalProperties"`
	Properties           map[string]schemaNode `json:"properties"`
	Defs                 map[string]schemaNode `json:"$defs"`
	AnyOf                []schemaNode          `json:"anyOf"`
	OneOf                []schemaNode          `json:"oneOf"`
}

type match struct {
	name  string
	score int
}

func (s DeferredSet) search(query string) Result {
	if utf8.RuneCountInString(query) > maxQueryRunes {
		return Result{IsError: true, Text: fmt.Sprintf("the query is longer than %d characters: name the capability in a few words", maxQueryRunes)}
	}
	wanted := slices.DeleteFunc(searchWords(query), func(word string) bool { return slices.Contains(fillerWords, word) })
	var matches []match
	for name, entry := range s.tools {
		if !s.permits(name) {
			continue
		}
		if score := entry.score(wanted); score > 0 {
			matches = append(matches, match{name: name, score: score})
		}
	}
	if len(matches) == 0 {
		return Result{Text: fmt.Sprintf("No tool matches %q. Try other words for what the tool does.", query)}
	}
	slices.SortFunc(matches, func(a, b match) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.name, b.name))
	})
	var out base.TextBuffer
	for _, found := range matches[:min(maxMatches, len(matches))] {
		out.Addf("%s\n  %s\n", found.name, base.Clip(s.tools[found.name].Description, maxSummaryRunes))
	}
	if more := len(matches) - maxMatches; more > 0 {
		out.Addf("More matches not shown: %d. Narrow the query to see them.\n", more)
	}
	out.Addf("Load a tool by name with %s before you run it.", LoadToolName)
	return Result{Text: out.String()}
}

func (e deferredEntry) score(wanted []string) int {
	names, texts := parameterText(e.InputSchema)
	fields := []searchField{
		{searchWords(e.Name), nameWeight},
		{searchWords(e.Label), labelWeight},
		{searchWords(e.Description), descriptionWeight},
		{searchWords(names), parameterWeight},
		{searchWords(texts), guidanceWeight},
		{searchWords(e.Prompt.String()), guidanceWeight},
	}
	total := 0
	for _, word := range wanted {
		best := 0
		for _, field := range fields {
			best = max(best, field.weight*closeness(word, field.words))
		}
		total += best
	}
	return total
}

func closeness(wanted string, words []string) int {
	const exact, partial = 2, 1
	if _, found := slices.BinarySearch(words, wanted); found {
		return exact
	}
	for _, word := range words {
		if min(len(word), len(wanted)) >= minPrefixBytes && (strings.HasPrefix(word, wanted) || strings.HasPrefix(wanted, word)) {
			return partial
		}
	}
	return 0
}

func searchWords(text string) []string {
	spaced := make([]rune, 0, len(text))
	var previous rune
	for _, r := range text {
		if unicode.IsUpper(r) && unicode.IsLower(previous) {
			spaced = append(spaced, ' ')
		}
		spaced = append(spaced, r)
		previous = r
	}
	words := strings.FieldsFunc(strings.ToLower(string(spaced)), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	for i, word := range words {
		words[i] = singular(word)
	}
	slices.Sort(words)
	return slices.Compact(words)
}

func singular(word string) string {
	if len(word) < minPrefixBytes || strings.HasSuffix(word, "ss") {
		return word
	}
	if stem, ok := strings.CutSuffix(word, "ies"); ok {
		return stem + "y"
	}
	return strings.TrimSuffix(word, "s")
}

func parameterText(schema json.RawMessage) (names, texts string) {
	var root schemaNode
	var mismatch *json.UnmarshalTypeError
	if err := json.Unmarshal(schema, &root); err != nil && !errors.As(err, &mismatch) {
		return "", ""
	}
	var named, described []string
	var walk func(node schemaNode)
	walk = func(node schemaNode) {
		described = append(described, node.Description)
		described = append(described, node.Enum...)
		for name, property := range node.Properties {
			named = append(named, name)
			walk(property)
		}
		for _, child := range slices.Concat(node.AnyOf, node.OneOf, slices.Collect(maps.Values(node.Defs))) {
			walk(child)
		}
		for _, child := range []*schemaNode{node.Items, node.AdditionalProperties} {
			if child != nil {
				walk(*child)
			}
		}
	}
	walk(root)
	return strings.Join(named, " "), strings.Join(described, " ")
}
