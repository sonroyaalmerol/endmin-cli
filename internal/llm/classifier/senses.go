package classifier

import (
	"context"
	"fmt"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
)

// Sense is a concept a word can stand for.
type Sense struct{ Name, Definition string }

// SenseCase is a place where the word is used.
type SenseCase struct {
	What  string // the name or the line
	Where string // its file, and what else tells
}

// SenseRuling says which sense a case has.
type SenseRuling struct {
	// Sense counts from 0; it is -1 for none of them.
	Sense int
	// Sure is the probability of it.
	Sure float64
}

const (
	sensesAtOnce = 24
	otherSense   = "other"
)

// Senses tells what a word stands for in each case. The word of a concept is
// often a plain word as well: run is what a program does and a record in its
// history.
func (c *ScopeChecker) Senses(ctx context.Context, word string, senses []Sense, cases []SenseCase) ([]SenseRuling, error) {
	options := make([][2]string, 0, len(senses)+1)
	for i, s := range senses {
		about := s.Definition
		if about == "" {
			about = "The concept itself: the thing the project calls so."
		}
		options = append(options, [2]string{fmt.Sprintf("sense_%d", i+1), s.Name + ": " + about})
	}
	options = append(options, [2]string{otherSense, "Something else: the plain word, such as a verb for what the code does, another thing that shares the word, or part of a fixed expression."})
	var asked []Case
	for start := 0; start < len(cases); start += sensesAtOnce {
		var state base.TextBuffer
		state.Addf("The word %q in the code and texts of a software project.\n", word)
		var questions []llm.DecideQuestion
		for i, one := range cases[start:min(start+sensesAtOnce, len(cases))] {
			state.Addf("\nCase %d: %s\n   %s\n", i+1, one.What, one.Where)
			questions = append(questions, llm.DecideQuestion{
				Name: fmt.Sprintf("case_%d", i+1), Type: llm.DecideChoice, Options: options,
				Instructions: fmt.Sprintf("What does %q stand for in case %d?", word, i+1),
			})
		}
		asked = append(asked, Case{State: state.String(), Questions: questions})
	}
	answers, err := c.AnswerAll(ctx, asked)
	if err != nil {
		return nil, err
	}
	out := make([]SenseRuling, 0, len(cases))
	for _, some := range answers {
		for _, a := range some {
			ruling := SenseRuling{Sense: -1, Sure: a.Probabilities[a.Choice]}
			for n := range senses {
				if a.Choice == options[n][0] {
					ruling.Sense = n
				}
			}
			out = append(out, ruling)
		}
	}
	return out, nil
}
