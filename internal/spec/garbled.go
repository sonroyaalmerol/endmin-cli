package spec

import (
	"fmt"
	"strings"
	"unicode"
)

// garbled says what in markdown reads as degenerate output, or nothing. A
// model that degenerates writes words that mix alphabets, which no person
// writes; repetition is left alone, since honest plans repeat their labels.
func garbled(markdown string) []string {
	for word := range strings.FieldsFuncSeq(markdown, func(r rune) bool { return !unicode.IsLetter(r) }) {
		latin, cyrillic := false, false
		for _, r := range word {
			latin = latin || unicode.Is(unicode.Latin, r)
			cyrillic = cyrillic || unicode.Is(unicode.Cyrillic, r)
		}
		if latin && cyrillic {
			return []string{fmt.Sprintf("the word %q mixes Latin and Cyrillic letters", word)}
		}
	}
	return nil
}
