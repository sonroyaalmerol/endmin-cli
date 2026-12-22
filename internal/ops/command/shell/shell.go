// Package shell reads the command lines that models write. It parses a whole
// script into a syntax tree, walks every node of it, and turns it into the
// plain list of programs that it would run, also those inside of
// substitutions, loops, functions and other shells, and those started by
// sudo, xargs or find. Everything the harness decides about a command rests on
// that one list:
//
//   - ReadOnly says whether a script only reads, by strict rules
//   - Assess says how much is at stake, as the highest risk.Level of any part
//   - Programs says which manuals a script depends on
//
// What cannot be read with certainty, such as a program whose name is only
// known while the script runs, is never guessed at: it is refused as read-only
// and counts as high risk.
package shell

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// Dialect is the language of a script.
type Dialect string

const (
	// Sh is POSIX sh and bash.
	Sh Dialect = "sh"
	// PowerShell is Windows PowerShell and pwsh.
	PowerShell Dialect = "powershell"
	// Cmd is cmd.exe, whose scripts the package does not read.
	Cmd Dialect = "cmd"
)

const (
	maxScript     = 64 << 10
	maxDepth      = 8
	maxCalls      = 2000
	maxIterations = 256
)

// Errors of Parse.
var (
	ErrEmpty  = errors.New("the command is empty")
	errLong   = fmt.Errorf("the command is longer than %d KiB; put it into a script file", maxScript>>10)
	errNested = errors.New("commands are nested too deep to be read")
	errMany   = errors.New("the command runs more programs than can be read")
	errCmd    = errors.New("scripts for cmd.exe cannot be checked; use PowerShell")
)

// Word is one argument as the shell hands it on, without quotes.
type Word struct {
	Text string
	// Open is set when a part of it is only known while the script runs, such
	// as $(date) or a variable. Text then holds that part as it is written.
	Open bool
	// flag is set when what is open could turn the word into an option, or
	// into several words.
	flag bool
}

// Redirect is a file that a command reads from or writes to.
type Redirect struct {
	Word
	Write bool
}

// Call is one program that a script runs.
type Call struct {
	// Name is the program without its directory; empty for a redirection on
	// its own. PowerShell aliases are resolved and names are in lower case.
	Name string
	Args []Word
	// Text is how the script writes the command.
	Text string
	// Open is set when the name is only known while the script runs.
	Open bool
	// Path is the directory part of the name, if it was given one.
	Path      string
	Program   string // original program word, including directory and extension
	Redirects []Redirect
	// Elevated is set below sudo and the like.
	Elevated bool
	Steers   string
	// Piped is set when another command feeds this one, and Feeds are those
	// commands.
	Piped bool
	Feeds []string
	// Input is what the command reads, where the script spells it out.
	Input string
	// Given is set when the script gives the command its input as text.
	Given bool
	// Background is set when the script goes on without waiting for it.
	Background bool
	Detached   bool
	Dialect    Dialect
}

// Args as plain text.
func (c Call) words() []string {
	out := make([]string, len(c.Args))
	for i, arg := range c.Args {
		out[i] = arg.Text
	}
	return out
}

// Script is a command line that was read.
type Script struct {
	Dialect Dialect
	Calls   []Call
	// assigned are the variables it sets.
	assigned []string
	// notes are parts that are no call of a program and matter nonetheless.
	notes      []note
	iterations int
}

type noteKind int

const (
	noteLoop     noteKind = iota // a loop that may never end
	noteFunction                 // a function
	noteMethod                   // a method of an object of PowerShell
	noteFork                     // a function that starts itself again and again
	noteHidden                   // a script that cannot be read
)

type note struct {
	kind noteKind
	text string
}

// Parse reads a script. An error means it is malformed, or holds something
// that cannot be read; it must then not be taken for harmless.
func Parse(dialect Dialect, command string) (*Script, error) {
	script := &Script{Dialect: dialect}
	if err := script.parse(dialect, command, context{}); err != nil {
		return nil, err
	}
	return script, nil
}

// context is what a nested script takes over from where it is run.
type context struct {
	depth    int
	elevated bool
	piped    bool
	feeds    []string
}

func (s *Script) parse(dialect Dialect, command string, in context) error {
	switch {
	case strings.TrimSpace(command) == "":
		if in.depth > 0 {
			return nil
		}
		return ErrEmpty
	case len(command) > maxScript:
		return errLong
	case in.depth > maxDepth:
		return errNested
	}
	// A character that does not show could hide what a person is asked about.
	if i := strings.IndexFunc(command, hidden); i >= 0 {
		return fmt.Errorf("the command holds a character that does not show (%U)", []rune(command[i:])[0])
	}
	switch dialect {
	case PowerShell:
		return s.parsePowerShell(command, in)
	case Cmd:
		return errCmd
	}
	return s.parseSh(command, in)
}

func hidden(r rune) bool {
	switch {
	case r == '\n' || r == '\t' || r == '\r':
		return false
	case r < ' ' || r == 0x7f:
		return true
	}
	// Zero width characters and those that turn the direction of text.
	return r >= 0x200b && r <= 0x200f || r >= 0x202a && r <= 0x202e || r >= 0x2060 && r <= 0x2069 || r == 0xfeff
}

func (s *Script) note(kind noteKind, text string) {
	s.notes = append(s.notes, note{kind, base.Clip(text, clipped)})
}

func (s *Script) noted(kind noteKind) (string, bool) {
	i := slices.IndexFunc(s.notes, func(n note) bool { return n.kind == kind })
	if i < 0 {
		return "", false
	}
	return s.notes[i].text, true
}

const clipped = 100
