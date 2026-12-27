// Package edit carries edits made on an older version of a file over to the
// one there is now, compares texts and repairs tool arguments.
//
// A model edits the version in its conversation. The file may have moved on:
// the harness renamed a term or tidied what the model wrote, a formatter ran,
// another worker or the user was faster. Instead of failing, and having the
// model read the file again, a tool hands what the model sent to the ledger
// of its conversation, which does the edit on the version the model saw and
// brings it over to the one there is.
//
// Every tool that shows a model a file, or takes text from it that has to fit
// one, uses the ledger of its context: Note what the model saw or wrote, and
// Edit or Write what it sent. Whatever changes text in a way that can be
// looked up, such as a glossary, joins as a Translator.
//
// Lines and Diff compare texts by lines and words; Carry and Three carry an
// edit over to a changed file. Fit repairs tool arguments that models get
// slightly wrong by the tool's own schema.
package edit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
)

const (
	maxFiles    = 256
	maxVersions = 3
	// MaxVersionBytes is the largest file the ledger keeps for merging.
	MaxVersionBytes = 512 << 10
	clashLines      = 40
	clashDiff       = 4000

	ChangedSinceSeen = "changed since you saw it"
)

// Translator knows what something is called now.
type Translator interface {
	// Current brings text up to date for a file with content. changed lists
	// what it changed, for the model to learn.
	Current(text, content string) (current string, changed []string)
	// Hint says what the things named in text are called now, for a search
	// that found nothing; empty when it knows no better.
	Hint(text string) string
}

// Checker is a Translator that also says what is wrong with text a model
// wrote; empty for nothing.
type Checker interface {
	Check(before, after string) string
}

// Ledger is what one conversation saw of the files. A nil one knows nothing.
type Ledger struct {
	translators []Translator

	mu    sync.Mutex
	files map[string][]string // versions by path, the last seen last
	order []string
}

// New starts the ledger of a conversation.
func New(translators ...Translator) *Ledger {
	return &Ledger{translators: translators, files: map[string][]string{}}
}

type key struct{}

// With has the tools called with ctx use a ledger.
func With(ctx context.Context, l *Ledger) context.Context { return context.WithValue(ctx, key{}, l) }

// From is the ledger of the conversation a tool is called from.
func From(ctx context.Context) *Ledger {
	l, ok := ctx.Value(key{}).(*Ledger)
	if !ok {
		return nil
	}
	return l
}

// Note keeps text as what the model knows of the file at path: what it was
// shown, or what it wrote when the file came out different.
func (l *Ledger) Note(path, text string) {
	if l == nil || len(text) > MaxVersionBytes {
		return
	}
	text = lf(text)
	l.mu.Lock()
	defer l.mu.Unlock()
	versions, known := l.files[path]
	if !known {
		if len(l.order) == maxFiles {
			delete(l.files, l.order[0])
			l.order[0] = ""
			l.order = l.order[1:]
		}
		l.order = append(l.order, path)
	}
	// Readers take a snapshot under the same lock. Reuse the slots so an
	// evicted version cannot stay live ahead of a subslice.
	if i := slices.Index(versions, text); i >= 0 {
		versions = slices.Delete(versions, i, i+1)
	} else if len(versions) == maxVersions {
		versions = slices.Delete(versions, 0, 1)
	}
	l.files[path] = append(versions, text)
}

// Knows reports whether a write needs the current file for a possible merge.
func (l *Ledger) Knows(path string) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.files[path]) != 0
}

// NoteFile is Note with the file as it is on disk.
func (l *Ledger) NoteFile(path string) {
	if l == nil {
		return
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() > MaxVersionBytes {
		return
	}
	if data, err := os.ReadFile(path); err == nil {
		l.Note(path, borrow.View(data))
	}
}

func lf(text string) string { return strings.ReplaceAll(text, "\r\n", "\n") }

func UsesCRLF(content string) bool {
	index := strings.IndexByte(content, '\n')
	return index > 0 && content[index-1] == '\r'
}

// versions are what the model saw of a file, the last first.
func (l *Ledger) versions(path string) []string {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	out := slices.Clone(l.files[path])
	slices.Reverse(out)
	return out
}

// Result is what a model sent, as it fits the file there is.
type Result struct {
	Text string // the whole file
	Note string // what the model has to know; empty when nothing was different
}

// ErrUnknown says the text fits no version the model saw either.
var ErrUnknown = errors.New("edit: the text is in no version of the file")

// Edit replaces old with new in content, the file at path, where old is not
// in it: in the version the model saw, or after names were brought up to
// date. An edit that clashes fails with the lines as they are now.
func (l *Ledger) Edit(path, shown, content, old, new string) (Result, error) {
	result, err := l.Reconcile(path, shown, content, old, new)
	if errors.Is(err, ErrClash) {
		l.Note(path, content)
	}
	return result, err
}

type clashError struct{ message string }

func (e *clashError) Error() string { return e.message }
func (e *clashError) Unwrap() error { return ErrClash }

func (l *Ledger) Reconcile(path, shown, content, old, new string) (Result, error) {
	if l == nil {
		return Result{}, ErrUnknown
	}
	current, changed := l.translate(old, content)
	if len(changed) > 0 && strings.Count(content, current) == 1 {
		next, more := l.translate(new, content)
		return Result{strings.Replace(content, current, next, 1), renamedNote(changed, more)}, nil
	}
	for _, version := range l.versions(path) {
		if version == content {
			continue
		}
		next, more := l.translate(new, content)
		for _, try := range []struct{ seen, old, new, note string }{
			{version, old, new, "\nThe file had changed since you saw it. Your edit was merged with that; the diff shows how it is now."},
			// The same with both sides in today's names.
			{first(l.translate(version, content)), current, next, renamedNote(changed, more)},
		} {
			carried, err := Carry(try.seen, content, try.old, try.new)
			if err == nil {
				return Result{carried.Text, try.note}, nil
			}
			if errors.Is(err, ErrClash) && try.seen != version || errors.Is(err, ErrClash) && len(changed) == 0 {
				return Result{}, &clashError{fmt.Sprintf("%s "+ChangedSinceSeen+", in the very words you edit. Nothing was written. It says now, so there is no need to read it again:\n%s", shown, window(content, carried.Line, carried.Lines))}
			}
		}
	}
	return Result{}, ErrUnknown
}

func first(text string, _ []string) string { return text }

func renamedNote(lists ...[]string) string {
	var all []string
	for _, line := range slices.Concat(lists...) {
		if !slices.Contains(all, line) {
			all = append(all, line)
		}
	}
	if len(all) == 0 {
		return "\nThe file had changed since you saw it. Your edit was merged with that; the diff shows how it is now."
	}
	return "\nNames changed since you saw this file, and your edit was done with the new ones: " + strings.Join(all, ", ") + "."
}

// Write merges a whole file the model wrote with what happened to content,
// the file at path, since the model saw it.
func (l *Ledger) Write(path, shown, content, next string) (Result, error) {
	versions := l.versions(path)
	content = lf(content)
	if len(versions) == 0 || versions[0] == content || content == lf(next) {
		return Result{Text: next}, nil
	}
	for _, try := range [][2]string{{versions[0], lf(next)}, {first(l.translate(versions[0], content)), first(l.translate(lf(next), content))}} {
		if merged, ok := Three(try[0], content, try[1]); ok {
			return Result{merged, "\nThe file had changed since you saw it, and that was kept beside what you wrote."}, nil
		}
	}
	l.Note(path, content)
	return Result{}, fmt.Errorf("%s "+ChangedSinceSeen+", where you change it too. Nothing was written. This is what happened to it, for your version to keep:\n%s", shown, changes(versions[0], content))
}

// Hint says what the names in text are called now, for a search that found
// nothing.
func (l *Ledger) Hint(text string) string {
	if l == nil {
		return ""
	}
	out := ""
	for _, t := range l.translators {
		out += t.Hint(text)
	}
	return out
}

// Check says what is wrong with what a model changed, for the model to put
// right; empty for nothing.
func (l *Ledger) Check(before, after string) string {
	if l == nil {
		return ""
	}
	out := ""
	for _, t := range l.translators {
		if c, ok := t.(Checker); ok {
			out += c.Check(before, after)
		}
	}
	return out
}

func (l *Ledger) translate(text, content string) (string, []string) {
	var changed []string
	for _, t := range l.translators {
		var more []string
		text, more = t.Current(text, content)
		changed = append(changed, more...)
	}
	return text, changed
}

// window is the lines around a place, with their numbers.
func window(content string, line, count int) string {
	lines := strings.Split(content, "\n")
	from := min(max(line-3, 1), len(lines))
	to := min(line+max(count, 1)+2, len(lines), from+clashLines)
	var out base.TextBuffer
	for n := from; n <= to; n++ {
		out.Addf("%d\t%s\n", n, lines[n-1])
	}
	return out.String()
}

// changes lists the lines that differ.
func changes(before, after string) string {
	a, b := strings.Split(before, "\n"), strings.Split(after, "\n")
	var out base.TextBuffer
	size := 0
	for _, h := range Lines(before, after) {
		out.Addf("line %d:\n", h.To+1)
		for _, side := range []struct {
			mark  string
			lines []string
		}{{"-", a[h.From:h.FromEnd]}, {"+", b[h.To:h.ToEnd]}} {
			for _, line := range side.lines {
				if size += len(line) + 2; size > clashDiff {
					out.Add("[cut short]\n")
					return out.String()
				}
				out.Add(side.mark + line + "\n")
			}
		}
	}
	return out.String()
}
