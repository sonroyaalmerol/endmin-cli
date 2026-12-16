package risk

import "context"

// Asker is a user interface that offers a choice.
type Asker interface {
	Select(ctx context.Context, title string, options []string) (string, bool)
}

// Safer is the answer, beside yes and no, that refuses what a model wants to
// do and sends it to find a less risky way to the same goal.
const Safer = "Don't, but find a safer way"

// SaferWay is what a model is told after Safer.
const SaferWay = "The user did not approve this, and asks you to find a safer way to the same goal. " +
	"Do not run it again, in other words or in parts either. Work out what made it risky, then look for a way that touches less, " +
	"can be undone, or tries it on a copy or as a dry run first, and go on with that now; what is still risky is put to the user again. " +
	"Only when there is no safer way, say so, with what you looked at and what each way would cost."

// Verdict is the user's answer to whether a model may do something.
type Verdict int

const (
	Refused Verdict = iota
	Approved
	SaferWanted
)

// Ask puts to the user whether a model may do something of a level. No answer
// is a no.
func Ask(ctx context.Context, ui Asker, level Level, question, yes, no string) Verdict {
	answer, ok := ui.Select(With(ctx, level), question, []string{yes, no, Safer})
	switch {
	case ok && answer == yes:
		return Approved
	case ok && answer == Safer:
		return SaferWanted
	}
	return Refused
}

// Told is what the model hears of an answer that was no yes: refusal for a
// plain no.
func (v Verdict) Told(refusal string) string {
	if v == SaferWanted {
		return SaferWay
	}
	return refusal
}
