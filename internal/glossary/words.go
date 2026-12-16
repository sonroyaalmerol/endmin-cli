// Package glossary keeps the terms of a project, and changes them everywhere
// at once. A term is a symbol: renaming it rewrites the names that are made of
// its words, whatever their casing, and nothing is written before the result
// is known to compile and to mean what it did.
package glossary

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// piece is a word of a name or a text.
type piece struct {
	text       string
	start, end int // bytes
}

// tokens splits text at case changes and at what is neither letter nor digit:
// "parseHTTPJobs_v2" is parse, HTTP, Jobs and v2.
func tokens(text string) []piece {
	var out []piece
	start := -1
	var last rune
	flush := func(end int) {
		if start >= 0 {
			out = append(out, piece{text[start:end], start, end})
		}
		start = -1
	}
	for i, r := range text {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush(i)
			last = 0
			continue
		}
		if start >= 0 && unicode.IsUpper(r) {
			after, _ := utf8.DecodeRuneInString(text[i+utf8.RuneLen(r):])
			if !unicode.IsUpper(last) || unicode.IsLower(after) && !pluralEnd(text[i+utf8.RuneLen(r):]) {
				flush(i)
			}
		}
		if start < 0 {
			start = i
		}
		last = r
	}
	flush(len(text))
	return out
}

// pluralEnd says whether an s that ends the word follows, as in URLs.
func pluralEnd(rest string) bool {
	if !strings.HasPrefix(rest, "s") {
		return false
	}
	next, _ := utf8.DecodeRuneInString(rest[1:])
	return len(rest) == 1 || !unicode.IsLower(next)
}

// Words are the words of a term, however it is written: "JobStream",
// "job_stream" and "job stream" are all job and stream.
func Words(term string) []string {
	found := tokens(term)
	out := make([]string, len(found))
	for i, t := range found {
		out[i] = t.text
	}
	return out
}

// Key is a term without its casing and separators.
func Key(term string) string { return strings.ToLower(strings.Join(Words(term), " ")) }

// Swap puts the words To where the words From are.
type Swap struct{ From, To []string }

// NewSwap makes a swap of two terms.
func NewSwap(from, to string) Swap { return Swap{From: Words(from), To: Words(to)} }

// match says whether from is at found[at], in the singular or the plural.
func match(text string, found []piece, at int, from []string) (plural string, ok bool) {
	if len(from) == 0 || at+len(from) > len(found) {
		return "", false
	}
	gap := ""
	for i, word := range from {
		t := found[at+i]
		if i > 0 {
			between := text[found[at+i-1].end:t.start]
			if len(between) > 1 || between != "" && !strings.Contains("_- ", between) || i > 1 && between != gap {
				return "", false
			}
			gap = between
		}
		if strings.EqualFold(t.text, word) {
			continue
		}
		if i == len(from)-1 && len(t.text) > len(word) && strings.EqualFold(t.text[:len(word)], word) {
			if end := strings.ToLower(t.text[len(word):]); end == "s" || end == "es" && hisses(word) {
				plural = end
				continue
			}
		}
		return "", false
	}
	return plural, true
}

// hisses says whether the plural of a word ends in es: buses, boxes, matches.
func hisses(word string) bool {
	word = strings.ToLower(word)
	for _, end := range []string{"s", "x", "z", "ch", "sh"} {
		if strings.HasSuffix(word, end) {
			return true
		}
	}
	return false
}

// found is a place in a text where the words of a swap are.
type found struct {
	start, end int
	text       string // what goes there
	swap       int
}

// find lists where swaps apply in text, the longest at each place, and what
// each place becomes. prose says that text is written language, where the
// words of a term are apart.
func find(text string, swaps []Swap, prose bool) []found {
	list := tokens(text)
	var out []found
	for at := 0; at < len(list); {
		best, plural := -1, ""
		for i, s := range swaps {
			if end, ok := match(text, list, at, s.From); ok && (best < 0 || len(s.From) > len(swaps[best].From)) {
				best, plural = i, end
			}
		}
		if best < 0 {
			at++
			continue
		}
		n := len(swaps[best].From)
		out = append(out, found{start: list[at].start, end: list[at+n-1].end, text: written(text, list, at, n, swaps[best].To, plural, prose), swap: best})
		at += n
	}
	return out
}

// Replace applies swaps to a name.
func Replace(name string, swaps ...Swap) (string, bool) {
	places := find(name, swaps, false)
	if len(places) == 0 {
		return name, false
	}
	out := make([]byte, 0, len(name)+16)
	last := 0
	for _, p := range places {
		out = append(append(out, name[last:p.start]...), p.text...)
		last = p.end
	}
	return string(append(out, name[last:]...)), true
}

// written is to in the casing of the n words at list[at].
func written(text string, list []piece, at, n int, to []string, plural string, prose bool) string {
	first, last := list[at], list[at+n-1]
	gap := ""
	switch {
	case n > 1:
		gap = text[first.end:list[at+1].start]
	case !prose && strings.Contains(text, "_"):
		gap = "_"
	case !prose && strings.Contains(text, "-"):
		gap = "-"
	case prose:
		gap = " "
	}
	whole := text
	if prose {
		whole = text[first.start:last.end]
	}
	upper := len(whole) > 1 && strings.ToUpper(whole) == whole && strings.ToLower(whole) != whole
	capital := startsUpper(first.text)
	// "Job stream" starts a sentence, "Job Stream" is a title.
	title := capital && (gap != " " || n > 1 && startsUpper(list[at+1].text))
	out := ""
	for i, word := range to {
		if i > 0 {
			out += gap
		}
		switch {
		case upper:
			word = strings.ToUpper(word)
		case i == 0 && !capital, i > 0 && !title && gap != "":
			if i > 0 && gap == " " && acronym(word) {
				break
			}
			word = strings.ToLower(word)
		case !acronym(word):
			word = strings.ToUpper(word[:1]) + strings.ToLower(word[1:])
		}
		out += word
	}
	if plural != "" {
		s := map[bool]string{true: "es", false: "s"}[hisses(to[len(to)-1])]
		if upper {
			s = strings.ToUpper(s)
		}
		out += s
	}
	return out
}

func startsUpper(word string) bool {
	r, _ := utf8.DecodeRuneInString(word)
	return unicode.IsUpper(r)
}

// acronym says whether a word is written in capitals by itself, as in URL.
func acronym(word string) bool { return len(word) > 1 && strings.ToUpper(word) == word }
