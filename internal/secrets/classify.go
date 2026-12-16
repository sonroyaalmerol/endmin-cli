package secrets

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode"

	"github.com/sonroyaalmerol/endmin-cli/internal/secrets/scan"
)

// Case is a flagged string as a classifier sees it: everything but the
// string.
type Case struct {
	ID                  int
	Kind, Source, Looks string
	Context             string
}

// Ruling is a classifier's answer about a case: "yes", "no" or "unsure".
type Ruling struct {
	ID     int
	Secret string
	Reason string
}

// Classifier is an operator that can have a model rule out strings that are
// plainly no secret. A string it calls a secret, or is unsure about, is put
// to the user as before; a known format of key never reaches it.
type Classifier interface {
	ClassifySecrets(ctx context.Context, cases []Case) ([]Ruling, error)
}

// classifying marks the context of a classifier's own request, which must not
// ask about secrets again.
type classifying struct{}

const (
	contextLines   = 4
	maxClassified  = 8
	theString      = "‹THE STRING›"
	anotherSuspect = "‹OTHER›"
)

// filter lets the classifier rule out what is plainly no secret, and returns
// the questions left for the user.
func (v *Keeper) filter(ctx context.Context, source string, questions []question) []question {
	classifier, ok := v.operator.(Classifier)
	if !ok {
		return questions
	}
	var guessed, rest []question
	for _, q := range questions {
		if q.guessed && q.window != "" {
			guessed = append(guessed, q)
		} else {
			rest = append(rest, q)
		}
	}
	ctx = context.WithValue(ctx, classifying{}, true)
	for start := 0; start < len(guessed); start += maxClassified {
		batch := guessed[start:min(start+maxClassified, len(guessed))]
		cases := make([]Case, len(batch))
		for i, q := range batch {
			cases[i] = Case{ID: i + 1, Kind: q.kind, Source: source, Looks: looks(q.entry.value), Context: q.window}
		}
		rulings, err := classifier.ClassifySecrets(ctx, cases)
		if err != nil {
			v.log.Debug("secrets: the classifier did not answer; the user is asked", "error", err)
			rest = append(rest, batch...)
			continue
		}
		cleared := map[int]bool{}
		for _, r := range rulings {
			if r.Secret == "no" {
				cleared[r.ID] = true
				v.log.Debug("secrets: the classifier ruled a string out", "kind", batch[r.ID-1].kind, "reason", r.Reason)
			}
		}
		for i, q := range batch {
			if cleared[i+1] {
				v.decideFor(notSecret, false, q)
				continue
			}
			rest = append(rest, q)
		}
	}
	return rest
}

// window is the text around a finding, with the finding and every other
// suspect in it masked, and the secrets already known hidden.
func (v *Keeper) window(text string, f scan.Finding) string {
	start := f.Start
	for range contextLines + 1 {
		if start = strings.LastIndexByte(text[:start], '\n'); start < 0 {
			start = 0
			break
		}
	}
	end := f.End
	for range contextLines {
		next := strings.IndexByte(text[end:], '\n')
		if next < 0 {
			end = len(text)
			break
		}
		end += next + 1
	}
	before, after := text[start:f.Start], text[f.End:end]
	masked := strings.ReplaceAll(before, f.Value, theString) + theString + strings.ReplaceAll(after, f.Value, theString)
	for _, other := range scanBackward(masked) {
		if masked[other.Start:other.End] != theString {
			masked = masked[:other.Start] + anotherSuspect + masked[other.End:]
		}
	}
	return strings.ToValidUTF8(v.Redact(masked), "")
}

func scanBackward(text string) []scan.Finding {
	found := scan.Scan("", text)
	for i, j := 0, len(found)-1; i < j; i, j = i+1, j-1 {
		found[i], found[j] = found[j], found[i]
	}
	return found
}

// looks describes a string without giving it away: its length, the kinds of
// characters in it and how random it is.
func looks(value string) string {
	var lower, upper, digits, other bool
	symbols := map[rune]bool{}
	for _, r := range value {
		switch {
		case unicode.IsLower(r):
			lower = true
		case unicode.IsUpper(r):
			upper = true
		case unicode.IsDigit(r):
			digits = true
		default:
			other = true
			if len(symbols) < 6 {
				symbols[r] = true
			}
		}
	}
	var kinds []string
	for _, k := range []struct {
		has  bool
		name string
	}{{lower, "lowercase letters"}, {upper, "uppercase letters"}, {digits, "digits"}} {
		if k.has {
			kinds = append(kinds, k.name)
		}
	}
	if other {
		var marks []string
		for r := range symbols {
			marks = append(marks, fmt.Sprintf("%q", r))
		}
		kinds = append(kinds, "other characters ("+strings.Join(slices.Sorted(slices.Values(marks)), " ")+")")
	}
	return fmt.Sprintf("%d characters: %s; %s", len([]rune(value)), strings.Join(kinds, ", "), randomness(value))
}

// randomness says in words how random a string is, by its entropy per
// character.
func randomness(value string) string {
	counts := map[rune]int{}
	n := 0
	for _, r := range value {
		counts[r]++
		n++
	}
	bits := 0.0
	for _, c := range counts {
		p := float64(c) / float64(n)
		bits -= p * math.Log2(p)
	}
	switch {
	case bits >= 4.5:
		return "looks random, as keys do"
	case bits >= 3.5:
		return "somewhat random"
	}
	return "not random, as words and names are"
}
