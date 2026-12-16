package rfc

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Hit is an RFC that a search found.
type Hit struct {
	Entry *Entry
	Score float64
}

var stopWords = map[string]bool{
	"a": true, "an": true, "and": true, "are": true, "as": true, "at": true, "be": true, "by": true, "for": true,
	"from": true, "in": true, "is": true, "it": true, "of": true, "on": true, "or": true, "that": true, "the": true,
	"this": true, "to": true, "with": true, "rfc": true, "rfcs": true, "document": true, "memo": true,
}

// words are the distinct search words of s, sorted.
func words(s string) []string {
	var out []string
	for _, field := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if stopWords[field] {
			continue
		}
		out = append(out, stem(field))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// stem folds the plural of a word into it.
func stem(word string) string {
	switch {
	case len(word) > 4 && strings.HasSuffix(word, "ies"):
		return word[:len(word)-3] + "y"
	case len(word) > 3 && strings.HasSuffix(word, "s") && !strings.HasSuffix(word, "ss") && !strings.HasSuffix(word, "us"):
		return word[:len(word)-1]
	}
	return word
}

func has(sorted []string, word string) bool {
	_, ok := slices.BinarySearch(sorted, word)
	return ok
}

// Search finds the RFCs about query, best first. A query that names an RFC,
// BCP, STD or FYI, such as "RFC 9110" or "BCP 14", finds just those.
func (x *Index) Search(query string, limit int) []Hit {
	if named := x.Named(query); named != nil {
		hits := make([]Hit, 0, len(named))
		for _, n := range named {
			if e, ok := x.entries[n]; ok {
				hits = append(hits, Hit{Entry: e, Score: 1})
			}
		}
		return hits
	}
	terms := words(query)
	if len(terms) == 0 {
		return nil
	}
	phrase := strings.Join(strings.Fields(strings.ToLower(query)), " ")
	var hits []Hit
	for _, e := range x.ordered {
		score, matched := 0.0, 0
		for _, term := range terms {
			got := 0.0
			if has(e.titleWords, term) {
				got += 6
			}
			if has(e.keywordWords, term) {
				got += 4
			}
			if has(e.abstractWords, term) {
				got++
			}
			if got > 0 {
				matched++
			}
			score += got
		}
		if matched == 0 {
			continue
		}
		// Every word of the query counts: a hit on half of them is worth a
		// quarter.
		score *= math.Pow(float64(matched)/float64(len(terms)), 2)
		if len(terms) > 1 && strings.Contains(strings.ToLower(e.Title), phrase) {
			score += 10
		}
		switch {
		case len(e.ObsoletedBy) > 0:
			score *= 0.4
		case strings.EqualFold(e.Status, "HISTORIC"):
			score *= 0.6
		}
		hits = append(hits, Hit{Entry: e, Score: score})
	}
	slices.SortFunc(hits, func(a, b Hit) int {
		if c := cmp.Compare(b.Score, a.Score); c != 0 {
			return c
		}
		return cmp.Compare(b.Entry.Number, a.Entry.Number)
	})
	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}
	return hits
}

// Named reads a query that is only a name, such as "9110", "RFC 9110" or
// "BCP 14", as the RFCs it names; nil for one that is not a name.
func (x *Index) Named(query string) []int {
	fields := strings.Fields(strings.ToUpper(query))
	if len(fields) == 0 || len(fields) > 2 {
		return nil
	}
	joined := strings.Join(fields, "")
	for _, kind := range []string{"BCP", "STD", "FYI"} {
		if rest, ok := strings.CutPrefix(joined, kind); ok {
			if _, err := strconv.Atoi(rest); err == nil {
				return append([]int{}, x.groups[kind+strings.TrimLeft(rest, "0")]...)
			}
		}
	}
	if n, ok := Number(joined); ok {
		return []int{n}
	}
	return nil
}
