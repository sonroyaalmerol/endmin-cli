package prosecheck

import (
	"context"
	"errors"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

// Setting turns off the reviewer's rewrite of what models write, and the
// fixes before it.
const Setting = "workflow.unslop"

// Rewrite is a reviewer: it rewrites texts under rules, told what was found
// in each, keeps only rewrites that keep lets through, and gives back every
// text, rewritten or as it was. unchanged says that keep refused a rewrite
// only for fixing nothing.
type Rewrite func(ctx context.Context, rules prompt.Text, texts, notes []string, keep func(old, rewritten string) error, unchanged func(error) bool) ([]string, error)

// Revision is prose after the fixes that need no judgement and a reviewer's
// rewrites.
type Revision struct {
	Text string
	// Rewritten is how many passages the reviewer rewrote.
	Rewritten int
	// Left is what the reviewer left as it was.
	Left []Finding
}

// ReviseFile revises the lines a change adds to a document. Without a
// reviewer, or when it fails, only the fixes are made, and the error says
// why.
func ReviseFile(ctx context.Context, path, before, after string, rewrite Rewrite) (Revision, error) {
	if !Prose(path) || len(after) > maxSize {
		return Revision{Text: after}, nil
	}
	return revise(ctx, path, normalize(before), Fix(path, before, after), rewrite)
}

// ReviseText revises a whole text, such as a pull request's description.
func ReviseText(ctx context.Context, text string, rewrite Rewrite) (Revision, error) {
	return revise(ctx, "text.md", "", FixText(text), rewrite)
}

func revise(ctx context.Context, path, before, after string, rewrite Rewrite) (Revision, error) {
	passages := Passages(path, before, after)
	if len(passages) == 0 {
		return Revision{Text: after}, nil
	}
	texts, notes := make([]string, len(passages)), make([]string, len(passages))
	for i, p := range passages {
		texts[i], notes[i] = p.Text, p.Notes()
	}
	out, err := ask(ctx, rewrite, texts, notes, Kept)
	r := Revision{Text: Apply(after, passages, out)}
	for i, p := range passages {
		if out[i] == p.Text {
			r.Left = append(r.Left, p.Found...)
		} else {
			r.Rewritten++
		}
	}
	return r, err
}

// ReviseMessages revises one-line messages, such as commit subjects or a
// pull request's title. A conventional type and scope stay as they are.
func ReviseMessages(ctx context.Context, messages []string, rewrite Rewrite) ([]string, Revision, error) {
	out := make([]string, len(messages))
	var at []int
	var texts, notes []string
	var found [][]Finding
	for i, m := range messages {
		head, subject := MessageHead(m)
		subject = FixText(subject)
		out[i] = head + subject
		if f := CheckMessage(subject); len(f) > 0 {
			at, found = append(at, i), append(found, f)
			texts, notes = append(texts, subject), append(notes, Passage{Found: f}.Notes())
		}
	}
	var r Revision
	if len(texts) == 0 {
		return out, r, nil
	}
	rewritten, err := ask(ctx, rewrite, texts, notes, keptMessage)
	for k, i := range at {
		if rewritten[k] == texts[k] {
			r.Left = append(r.Left, found[k]...)
			continue
		}
		head, _ := MessageHead(out[i])
		out[i] = head + rewritten[k]
		r.Rewritten++
	}
	return out, r, err
}

func ask(ctx context.Context, rewrite Rewrite, texts, notes []string, keep func(old, rewritten string) error) ([]string, error) {
	if rewrite == nil {
		return texts, nil
	}
	out, err := rewrite(ctx, RewriteRules(), texts, notes, keep, Unchanged)
	if len(out) != len(texts) {
		return texts, err
	}
	return out, err
}

var conventionalHead = base.LazyRegexp(`^[a-z]+(\([^)]+\))?!?: `)

// MessageHead splits a conventional commit's type and scope, which is no
// prose, from its subject.
func MessageHead(message string) (head, subject string) {
	if loc := conventionalHead().FindStringIndex(message); loc != nil {
		return message[:loc[1]], message[loc[1]:]
	}
	return "", message
}

var errOneLine = errors.New("a message is one line")

// keptMessage keeps a rewritten message that stays one line.
func keptMessage(old, rewritten string) error {
	if strings.Contains(strings.TrimSpace(rewritten), "\n") {
		return errOneLine
	}
	return KeptMessage(old, rewritten)
}
