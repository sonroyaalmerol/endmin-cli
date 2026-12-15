// Package readonly decides whether a shell command line only reads.
//
// It is deliberately strict: a command passes only when every part of it is
// something the package understands and knows to be read-only. Anything it
// cannot read with certainty, such as command substitution, subshells,
// background jobs or output redirection to a file, is refused with a reason
// the model can act on. Refusing a harmless command costs one retry;
// accepting a harmful one could cost a system.
package readonly

import (
	"errors"
	"fmt"
	"strings"
)

// Check returns nil when command only reads, or an error saying what is not
// allowed and how to proceed.
func Check(command string) error {
	segments, err := parse(command)
	if err != nil {
		return err
	}
	if len(segments) == 0 {
		return errors.New("the command is empty")
	}
	for _, words := range segments {
		if err := checkSegment(words); err != nil {
			return err
		}
	}
	return nil
}

// parse splits a command line into simple commands at |, ||, && and ; and
// returns each command's words with quotes removed. Only constructs it can
// read with certainty are accepted.
func parse(command string) ([][]string, error) {
	var (
		segments [][]string
		words    []string
		word     []rune
		inWord   bool
	)
	endWord := func() {
		if inWord {
			words = append(words, string(word))
			word = word[:0]
			inWord = false
		}
	}
	endSegment := func() error {
		endWord()
		if len(words) == 0 {
			return errors.New("a separator has no command on one side")
		}
		segments = append(segments, words)
		words = nil
		return nil
	}
	runes := []rune(command)
	for i := 0; i < len(runes); i++ {
		c := runes[i]
		switch {
		case c == '\\':
			if i+1 < len(runes) {
				i++
				if runes[i] != '\n' {
					word = append(word, runes[i])
					inWord = true
				}
			}
		case c == '\'':
			end := indexFrom(runes, i+1, '\'')
			if end < 0 {
				return nil, errors.New("a single quote is not closed")
			}
			word = append(word, runes[i+1:end]...)
			inWord = true
			i = end
		case c == '"':
			end, err := doubleQuoted(runes, i+1)
			if err != nil {
				return nil, err
			}
			word = append(word, []rune(unescapeDouble(string(runes[i+1:end])))...)
			inWord = true
			i = end
		case c == '`':
			return nil, errors.New("command substitution with backticks is not allowed; run the inner command on its own")
		case c == '$':
			if i+1 < len(runes) && runes[i+1] == '(' {
				return nil, errors.New("command substitution $( ) is not allowed; run the inner command on its own")
			}
			word = append(word, c)
			inWord = true
		case c == ' ' || c == '\t':
			endWord()
		case c == '#' && !inWord:
			for i < len(runes) && runes[i] != '\n' {
				i++
			}
			i--
		case c == '\n' || c == ';':
			endWord()
			if len(words) > 0 {
				if err := endSegment(); err != nil {
					return nil, err
				}
			}
		case c == '|':
			if i+1 < len(runes) && runes[i+1] == '|' {
				i++
			}
			if err := endSegment(); err != nil {
				return nil, err
			}
		case c == '&':
			if i+1 < len(runes) && runes[i+1] == '&' {
				i++
				if err := endSegment(); err != nil {
					return nil, err
				}
				continue
			}
			if i+1 < len(runes) && runes[i+1] == '>' {
				next, err := redirect(runes, i+2, true)
				if err != nil {
					return nil, err
				}
				i = next
				continue
			}
			return nil, errors.New("running a command in the background with & is not allowed")
		case c == '>':
			// A digit just before > is the descriptor (2>/dev/null), not a word.
			if inWord && (string(word) == "1" || string(word) == "2") {
				word = word[:0]
				inWord = false
			}
			next, err := redirect(runes, i+1, false)
			if err != nil {
				return nil, err
			}
			i = next
		case c == '<':
			if i+1 < len(runes) && (runes[i+1] == '<' || runes[i+1] == '(') {
				return nil, errors.New("heredocs and process substitution are not allowed")
			}
			endWord()
			// Reading a file into a command only reads; the file name
			// becomes an ordinary word.
		case c == '(' || c == ')':
			return nil, errors.New("subshells and grouping with ( ) are not allowed; run the commands one after another")
		case (c == '{' || c == '}') && !inWord:
			return nil, errors.New("command groups with { } are not allowed; run the commands one after another")
		default:
			word = append(word, c)
			inWord = true
		}
	}
	endWord()
	if len(words) > 0 {
		segments = append(segments, words)
	}
	return segments, nil
}

// redirect reads an output redirection target starting at i and returns the
// index of its last rune. Only discarding output or joining stderr to stdout
// is allowed.
func redirect(runes []rune, i int, both bool) (int, error) {
	if i < len(runes) && runes[i] == '>' {
		i++
	}
	if !both && i < len(runes) && runes[i] == '&' {
		if i+1 < len(runes) && (runes[i+1] == '1' || runes[i+1] == '2') {
			return i + 1, nil
		}
		return 0, errors.New("only 2>&1 and >&2 may redirect to a descriptor")
	}
	for i < len(runes) && (runes[i] == ' ' || runes[i] == '\t') {
		i++
	}
	start := i
	for i < len(runes) && !strings.ContainsRune(" \t\n;|&", runes[i]) {
		i++
	}
	if target := string(runes[start:i]); target != "/dev/null" {
		return 0, fmt.Errorf("writing output to %q is not allowed; only /dev/null may be a redirection target", target)
	}
	return i - 1, nil
}

func doubleQuoted(runes []rune, i int) (int, error) {
	for ; i < len(runes); i++ {
		switch runes[i] {
		case '\\':
			i++
		case '`':
			return 0, errors.New("command substitution with backticks is not allowed; run the inner command on its own")
		case '$':
			if i+1 < len(runes) && runes[i+1] == '(' {
				return 0, errors.New("command substitution $( ) is not allowed; run the inner command on its own")
			}
		case '"':
			return i, nil
		}
	}
	return 0, errors.New("a double quote is not closed")
}

func unescapeDouble(text string) string {
	replacer := strings.NewReplacer(`\"`, `"`, `\\`, `\`, `\$`, `$`, "\\`", "`")
	return replacer.Replace(text)
}

func indexFrom(runes []rune, i int, target rune) int {
	for ; i < len(runes); i++ {
		if runes[i] == target {
			return i
		}
	}
	return -1
}
