// Package program turns an argument list into the command line the guards read.
package program

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
)

var (
	ErrArgv        = errors.New("argv needs a program, and no part of it, env or cwd may hold a NUL byte or invalid UTF-8")
	ErrEnvName     = errors.New("env names must be shell variable names")
	ErrInlineShell = errors.New("an inline shell script is not run here; write Go for " + guard.RunScript + " instead, where run(argv...) starts programs, or run a script file, such as sh ./script.sh")
)

var (
	envName   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	bareWord  = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)
	wordQuote = strings.NewReplacer("'", `'\''`)
)

func CommandLine(env map[string]string, argv []string) (string, error) {
	if len(argv) == 0 || argv[0] == "" || slices.ContainsFunc(argv, unreadable) {
		return "", ErrArgv
	}
	words := make([]string, 0, len(env)+len(argv))
	for _, name := range slices.Sorted(maps.Keys(env)) {
		if !envName.MatchString(name) {
			return "", fmt.Errorf("%w: %q", ErrEnvName, name)
		}
		if unreadable(env[name]) {
			return "", ErrArgv
		}
		words = append(words, name+"="+quote(env[name]))
	}
	words = append(words, quote(argv[0]))
	for _, arg := range argv[1:] {
		if bare := bareWord.MatchString(arg); bare {
			words = append(words, arg)
		} else {
			words = append(words, quote(arg))
		}
	}
	return strings.Join(words, " "), nil
}

func unreadable(word string) bool {
	return strings.IndexByte(word, 0) >= 0 || !utf8.ValidString(word)
}

func quote(word string) string {
	if !strings.ContainsFunc(word, unshown) {
		return "'" + wordQuote.Replace(word) + "'"
	}
	escaped := []byte("$'")
	for _, r := range word {
		switch {
		case r == '\\' || r == '\'':
			escaped = utf8.AppendRune(append(escaped, '\\'), r)
		case !unshown(r):
			escaped = utf8.AppendRune(escaped, r)
		case r > 0xffff:
			escaped = fmt.Appendf(escaped, `\U%08x`, r)
		default:
			escaped = fmt.Appendf(escaped, `\u%04x`, r)
		}
	}
	return string(append(escaped, '\''))
}

func unshown(r rune) bool {
	return r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r))
}

func Fed(line, stdin string) string {
	if stdin == "" {
		return line
	}
	return line + " <<< " + quote(strings.ToValidUTF8(strings.ReplaceAll(stdin, "\x00", ""), string(utf8.RuneError)))
}

func In(dir, line string) (string, error) {
	if unreadable(dir) {
		return "", ErrArgv
	}
	return "cd " + quote(dir) + " && " + line, nil
}

func RefuseInlineShell(argv []string) error {
	if len(argv) == 0 {
		return ErrArgv
	}
	named := slices.Clone(argv)
	named[0] = strings.ToLower(strings.ReplaceAll(named[0], `\`, "/"))
	line, err := CommandLine(nil, named)
	if err != nil {
		return err
	}
	script, err := shell.Parse(shell.Sh, line)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(script.Calls, shell.Call.RunsInlineScript) {
		return ErrInlineShell
	}
	return nil
}

func Environ(base []string, extra map[string]string) []string {
	if len(extra) == 0 {
		return base
	}
	if base == nil {
		base = os.Environ()
	}
	env := slices.Clip(base)
	for _, name := range slices.Sorted(maps.Keys(extra)) {
		env = append(env, name+"="+extra[name])
	}
	return env
}

func Line(arguments []byte) string {
	var call struct {
		Command string            `json:"command"`
		Argv    []string          `json:"argv"`
		Env     map[string]string `json:"env"`
	}
	if json.Unmarshal(arguments, &call) != nil {
		return ""
	}
	if call.Command != "" {
		return call.Command
	}
	line, err := CommandLine(call.Env, call.Argv)
	if err != nil {
		return ""
	}
	return line
}
