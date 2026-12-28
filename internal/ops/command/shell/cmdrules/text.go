package cmdrules

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

func SedRule(args []string) error {
	if len(args) == 1 && args[0] == versionFlag {
		return nil
	}
	scripts := []string{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "-e" || arg == "--expression" {
			if i+1 >= len(args) {
				return errors.New("give sed a print script after -e")
			}
			i++
			scripts = append(scripts, args[i])
			continue
		}
		if expr, ok := strings.CutPrefix(arg, "--expression="); ok {
			scripts = append(scripts, expr)
			continue
		}
		if strings.HasPrefix(arg, "-e") && len(arg) > 2 {
			scripts = append(scripts, arg[2:])
			continue
		}
		if arg == "-n" || arg == "-E" || arg == "-r" || arg == "--quiet" || arg == "--silent" {
			continue
		}
		if strings.HasPrefix(arg, "-") {
			return fmt.Errorf("%s is not allowed; sed may only print, as in sed -n '10,40p'", arg)
		}
		if len(scripts) == 0 {
			scripts = append(scripts, arg)
		}
	}
	if len(scripts) == 0 {
		return errors.New("give sed a print script, as in sed -n '10,40p' or sed -n '/error/p'")
	}
	for _, script := range scripts {
		if err := sedScript(script); err != nil {
			return fmt.Errorf("the script %q %w", script, err)
		}
	}
	return nil
}

var errSedControlEscape = errors.New(`uses the \c escape`)

type sedParser struct {
	src string
	at  int
}

func (p *sedParser) done() bool { return p.at >= len(p.src) }

func (p *sedParser) peek() byte {
	if p.done() {
		return 0
	}
	return p.src[p.at]
}

func (p *sedParser) spaces() {
	for !p.done() && (p.src[p.at] == ' ' || p.src[p.at] == '\t') {
		p.at++
	}
}

func sedScript(script string) error {
	if strings.ContainsAny(script, "\r\n") {
		return errors.New("may not span lines")
	}
	p := sedParser{src: script}
	commands := 0
	for {
		p.spaces()
		if p.done() {
			break
		}
		if p.peek() == ';' {
			p.at++
			continue
		}
		if err := p.command(); err != nil {
			return err
		}
		commands++
		p.spaces()
		if p.done() {
			break
		}
		if p.peek() != ';' {
			return errors.New("must separate commands with ;")
		}
		p.at++
	}
	if commands == 0 {
		return errors.New("has no commands, as in sed -n '10,40p' or sed -n '/error/p'")
	}
	return nil
}

func (p *sedParser) command() error {
	if err := p.address(); err != nil {
		return err
	}
	p.spaces()
	switch p.peek() {
	case 'p':
		p.at++
		return nil
	case 's':
		p.at++
		return p.substitute()
	case 0:
		return errors.New("ends with an address and no command")
	}
	return fmt.Errorf("uses the %q command; only p and s may print", string(p.peek()))
}

func (p *sedParser) address() error {
	first, err := p.addressPart()
	if err != nil || !first {
		return err
	}
	p.spaces()
	if p.peek() != ',' {
		return nil
	}
	p.at++
	p.spaces()
	second, err := p.addressPart()
	if err != nil {
		return err
	}
	if !second {
		return errors.New("has a comma without a second address")
	}
	return nil
}

func (p *sedParser) addressPart() (bool, error) {
	switch c := p.peek(); {
	case c == '$':
		p.at++
		return true, nil
	case c >= '0' && c <= '9':
		for !p.done() && p.src[p.at] >= '0' && p.src[p.at] <= '9' {
			p.at++
		}
		return true, nil
	case c == '/':
		return true, p.regex('/')
	}
	return false, nil
}

func (p *sedParser) regex(delim byte) error {
	p.at++
	found, err := p.scan(delim, true)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("opens a %s regex that never closes", string(delim))
	}
	return nil
}

func (p *sedParser) scan(delim byte, brackets bool) (bool, error) {
	for !p.done() {
		switch c := p.src[p.at]; {
		case c == '\\':
			if p.at+1 >= len(p.src) {
				return false, errors.New("ends with a lone backslash")
			}
			if brackets && p.src[p.at+1] == 'c' {
				return false, errSedControlEscape
			}
			p.at += 2
		case c == delim:
			p.at++
			return true, nil
		case brackets && c == '[':
			if err := p.bracket(delim); err != nil {
				return false, err
			}
		default:
			p.at++
		}
	}
	return false, nil
}

func (p *sedParser) bracket(delim byte) error {
	p.at++
	if p.peek() == '^' {
		p.at++
	}
	first := true
	for !p.done() {
		c := p.src[p.at]
		if c == delim {
			return fmt.Errorf("uses the %s delimiter inside a [ bracket", string(delim))
		}
		switch {
		case c == ']' && !first:
			p.at++
			return nil
		case c == '\\':
			if p.at+1 >= len(p.src) {
				return errors.New("ends with a lone backslash")
			}
			if p.src[p.at+1] == 'c' {
				return errSedControlEscape
			}
			p.at += 2
		case c == '[' && p.at+1 < len(p.src) && strings.IndexByte(":.=", p.src[p.at+1]) >= 0:
			marker := p.src[p.at+1]
			rest := p.src[p.at+2:]
			end := string(marker) + "]"
			next := strings.Index(rest, end)
			if next < 0 {
				return errors.New("opens a [ bracket that never closes")
			}
			if strings.IndexByte(rest[:next], marker) >= 0 {
				return errors.New("has an ambiguous [ bracket")
			}
			if marker == delim || strings.IndexByte(rest[:next], delim) >= 0 {
				return fmt.Errorf("uses the %s delimiter inside a [ bracket", string(delim))
			}
			if strings.Contains(rest[:next], `\c`) {
				return errSedControlEscape
			}
			p.at += 2 + next + 2
		default:
			p.at++
		}
		first = false
	}
	return errors.New("opens a [ bracket that never closes")
}

func (p *sedParser) substitute() error {
	if p.done() {
		return errors.New("uses s without a delimiter")
	}
	delim := p.src[p.at]
	if delim < 0x21 || delim > 0x7e || delim == '\\' {
		return fmt.Errorf("uses %q as the s delimiter, which is not allowed", string(delim))
	}
	if err := p.regex(delim); err != nil {
		return err
	}
	found, err := p.scan(delim, false)
	if err != nil {
		return err
	}
	if !found {
		return errors.New("ends s before its replacement closes")
	}
	return p.substitutionFlags()
}

func (p *sedParser) substitutionFlags() error {
	counted := false
	for !p.done() {
		c := p.src[p.at]
		if c == ' ' || c == '\t' || c == ';' {
			return nil
		}
		if c >= '0' && c <= '9' {
			if counted {
				return errors.New("gives s more than one count")
			}
			start := p.at
			for !p.done() && p.src[p.at] >= '0' && p.src[p.at] <= '9' {
				p.at++
			}
			if strings.Trim(p.src[start:p.at], "0") == "" {
				return errors.New("gives s a count of zero")
			}
			counted = true
			continue
		}
		if strings.IndexByte("gpIi", c) < 0 {
			return fmt.Errorf("uses the s option %q; only g, p, I, i and a count may print", string(c))
		}
		p.at++
	}
	return nil
}

var (
	awkValueFlags   = []string{"-F", "--field-separator", "-v", "--assign"}
	awkRefusedFlags = []string{"-f", fileFlag, "-i", "--include", "-l", "--load", "-E", execFlag, "-o", "--pretty-print", "-d", "--dump-variables", "-p", "--profile"}
	awkRefusedWords = []string{"getline", "close(", "@include", "@load"}
	awkSystemCall   = base.LazyRegexp(`\bsystem\b`)
)

// awk programs may not run commands or write files.
func AwkRule(args []string) error {
	program := ""
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			if i+1 < len(args) {
				program = args[i+1]
			}
			break
		}
		if len(arg) > 1 && arg[0] == '-' {
			if err := awkFlag(arg, args, &i); err != nil {
				return err
			}
			continue
		}
		if program == "" {
			program = arg
		}
	}
	if program == "" {
		return nil
	}
	for _, bad := range awkRefusedWords {
		if strings.Contains(program, bad) {
			return fmt.Errorf("awk programs may not use %q", bad)
		}
	}
	if awkSystemCall().MatchString(program) {
		return fmt.Errorf("awk programs may not use %q", "system")
	}
	if awkRedirects(program) {
		return errors.New("awk print redirection or pipes are not allowed")
	}
	return nil
}

func awkFlag(arg string, args []string, i *int) error {
	name, _, assigned := strings.Cut(arg, "=")
	if slices.Contains(awkValueFlags, name) {
		if !assigned {
			*i++
		}
		return nil
	}
	if len(name) > 2 && name[0] == '-' && name[1] != '-' {
		if name[1] == 'F' || name[1] == 'v' {
			return nil
		}
		if strings.ContainsRune("filEodp", rune(name[1])) {
			return fmt.Errorf("%s reads or writes more than the program; give awk only its text", arg)
		}
	}
	if slices.Contains(awkRefusedFlags, name) || strings.HasPrefix(name, "--") && slices.ContainsFunc(awkRefusedFlags, func(flag string) bool { return strings.HasPrefix(flag, "--") && strings.HasPrefix(flag, name) }) {
		return fmt.Errorf("%s reads or writes more than the program; give awk only its text", arg)
	}
	if strings.HasPrefix(name, "-") {
		return fmt.Errorf("%s is not an awk option known to be read-only; give awk only its text", arg)
	}
	return nil
}

func awkRedirects(program string) bool {
	printing := false
	paren, bracket := 0, 0
	var quote byte
	regex := false
	prev := byte(0)
	prevWord := ""
	word := ""
	for i := 0; i < len(program); i++ {
		c := program[i]
		if quote != 0 {
			if c == '\\' && quote == '"' && i+1 < len(program) {
				i++
			} else if c == quote {
				quote = 0
			}
			continue
		}
		if regex {
			if c == '\\' && i+1 < len(program) {
				i++
			} else if c == '/' {
				regex = false
			}
			continue
		}
		if c == '\\' && i+1 < len(program) {
			if program[i+1] == '\n' {
				i++
				continue
			}
			if program[i+1] == '\r' && i+2 < len(program) && program[i+2] == '\n' {
				i += 2
				continue
			}
		}
		if isAwkIdent(c) {
			word += string(c)
			prev = c
			continue
		}
		if word != "" {
			if word == "print" || word == "printf" {
				printing = true
			}
			prevWord = word
			word = ""
		}
		if c == '"' {
			quote = c
			prev = c
			continue
		}
		if c == '/' && (awkRegexStart(prev) || awkRegexWord(prevWord)) && strings.ContainsRune(program[i+1:], '/') {
			regex = true
			prev = c
			prevWord = ""
			continue
		}
		switch c {
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case '[':
			bracket++
		case ']':
			if bracket > 0 {
				bracket--
			}
		case ';', '{', '}', '\n':
			if paren == 0 && bracket == 0 {
				printing = false
			}
		case '>', '|':
			if printing && paren == 0 && bracket == 0 {
				return true
			}
		}
		if c != ' ' && c != '\t' && c != '\r' {
			prev = c
			prevWord = ""
		}
	}
	return false
}

func isAwkIdent(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
}

func awkRegexStart(prev byte) bool {
	return prev == 0 || strings.ContainsRune("(,;{}[~!=&|?:\n", rune(prev))
}

func awkRegexWord(word string) bool {
	switch word {
	case "print", "printf", "return", "in", "case", "do", "else":
		return true
	}
	return false
}

func UniqRule(args []string) error {
	if len(Positionals(args, "-f", "-s", "-w", "--skip-fields", "--skip-chars", "--check-chars")) > 1 {
		return errors.New("a second file argument would be written; give uniq at most one input")
	}
	return nil
}

func DateRule(args []string) error {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			if i+1 < len(args) {
				return fmt.Errorf("%q would set the clock", args[i+1])
			}
			return nil
		}
		if strings.HasPrefix(arg, "+") {
			continue
		}
		if strings.HasPrefix(arg, "--") {
			name, _, assigned := strings.Cut(arg, "=")
			switch name {
			case "--date", "--reference", fileFlag, "--rfc-3339":
				if !assigned {
					i++
				}
			case "--iso-8601", "--utc", "--universal", "--rfc-email", "--rfc-2822", "--debug", verboseFlag, helpFlag, versionFlag:
			default:
				if strings.HasPrefix(arg, "--set") {
					return fmt.Errorf("%q would set the clock", arg)
				}
				return fmt.Errorf("%s is not an option known to be read-only; date may only show the date", arg)
			}
			continue
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if err := dateShort(arg, &i); err != nil {
				return err
			}
			continue
		}
		return fmt.Errorf("%q would set the clock", arg)
	}
	return nil
}

func dateShort(arg string, i *int) error {
	for j := 1; j < len(arg); j++ {
		switch arg[j] {
		case 'd', 'r', 'f', 'v':
			if j == len(arg)-1 {
				*i++
			}
			return nil
		case 'I':
			return nil
		case 's':
			return fmt.Errorf("%q would set the clock", arg)
		case 'u', 'R', 'j', 'n':
		default:
			return fmt.Errorf("-%c is not an option known to be read-only; date may only show the date", arg[j])
		}
	}
	return nil
}
