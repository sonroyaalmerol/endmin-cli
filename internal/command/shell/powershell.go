package readonly

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
)

// CheckPowerShell returns nil when command, a Windows PowerShell command
// line, only reads. Script blocks, subexpressions, the call operator and
// output redirection are refused, because their contents could do anything.
func CheckPowerShell(command string) error {
	segments, err := parsePowerShell(command)
	if err != nil {
		return err
	}
	if len(segments) == 0 {
		return errors.New("the command is empty")
	}
	for _, words := range segments {
		if err := checkPowerShellSegment(words); err != nil {
			return err
		}
	}
	return nil
}

func parsePowerShell(command string) ([][]string, error) {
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
		case c == '`':
			if i+1 < len(runes) {
				i++
				if runes[i] != '\n' {
					word = append(word, runes[i])
					inWord = true
				}
			}
		case c == '\'':
			end := i + 1
			for ; end < len(runes); end++ {
				if runes[end] == '\'' {
					if end+1 < len(runes) && runes[end+1] == '\'' {
						word = append(word, '\'')
						end++
						continue
					}
					break
				}
				word = append(word, runes[end])
			}
			if end >= len(runes) {
				return nil, errors.New("a single quote is not closed")
			}
			inWord = true
			i = end
		case c == '"':
			end := i + 1
			for ; end < len(runes) && runes[end] != '"'; end++ {
				switch {
				case runes[end] == '`':
					end++
					if end < len(runes) {
						word = append(word, runes[end])
					}
				case runes[end] == '$' && end+1 < len(runes) && runes[end+1] == '(':
					return nil, errors.New("subexpressions $( ) are not allowed; run the inner command on its own")
				default:
					word = append(word, runes[end])
				}
			}
			if end >= len(runes) {
				return nil, errors.New("a double quote is not closed")
			}
			inWord = true
			i = end
		case (c == '$' || c == '@') && i+1 < len(runes) && (runes[i+1] == '(' || runes[i+1] == '{'):
			return nil, errors.New("subexpressions and script blocks are not allowed; run the inner command on its own")
		case c == '{' || c == '}':
			return nil, errors.New("script blocks { } are not allowed; use the simple form, as in Where-Object Status -eq Running")
		case c == '(' || c == ')':
			return nil, errors.New("parenthesised expressions are not allowed; run the inner command on its own")
		case c == '&':
			if i+1 < len(runes) && runes[i+1] == '&' {
				i++
				if err := endSegment(); err != nil {
					return nil, err
				}
				continue
			}
			return nil, errors.New("the call operator & and background jobs are not allowed")
		case c == '>':
			endWord()
			if strings.HasSuffix(strings.TrimSpace(string(runes[:i])), "2") {
				// 2>$null: the descriptor was read as a word; drop it.
				if n := len(words); n > 0 && words[n-1] == "2" {
					words = words[:n-1]
				}
			}
			rest := strings.TrimLeft(string(runes[i+1:]), "> \t")
			target, _, _ := strings.Cut(rest, " ")
			target, _, _ = strings.Cut(target, "|")
			target, _, _ = strings.Cut(target, ";")
			if target != "$null" && target != "&1" {
				return nil, fmt.Errorf("writing output to %q is not allowed; only $null may be a redirection target", target)
			}
			i = len(runes) - len(rest) + len(target) - 1
		case c == '<':
			return nil, errors.New("input redirection is not allowed")
		case c == ' ' || c == '\t' || c == '\r':
			endWord()
		case c == '#' && !inWord:
			for i < len(runes) && runes[i] != '\n' {
				i++
			}
			i--
		case c == '\n' || c == ';' || c == '|':
			if c == '|' && i+1 < len(runes) && runes[i+1] == '|' {
				i++
			}
			endWord()
			if len(words) > 0 || c == '|' {
				if err := endSegment(); err != nil {
					return nil, err
				}
			}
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

// psReadVerbs are the cmdlet verbs that only read or shape output.
var psReadVerbs = []string{"get", "test", "select", "where", "sort", "measure", "format", "group", "compare", "convertto", "convertfrom", "resolve", "find", "search"}

// psRefusedCmdlets read but wait for a person or reveal secrets.
var psRefusedCmdlets = []string{"get-credential", "read-host", "get-secret", "convertfrom-securestring"}

// psAliases maps the common read-only aliases to their cmdlets.
var psAliases = map[string]string{
	"dir": "get-childitem", "ls": "get-childitem", "gci": "get-childitem", "cat": "get-content", "gc": "get-content",
	"type": "get-content", "gps": "get-process", "ps": "get-process", "gsv": "get-service", "where": "where-object",
	"?": "where-object", "select": "select-object", "sort": "sort-object", "measure": "measure-object", "ft": "format-table",
	"fl": "format-list", "fw": "format-wide", "group": "group-object", "echo": "write-output", "write": "write-output",
	"gi": "get-item", "gp": "get-itemproperty", "gcm": "get-command", "gal": "get-alias", "gl": "get-location", "pwd": "get-location",
}

// psExtra are the other cmdlets that only read.
var psExtra = []string{"write-output", "write-host", "out-string", "out-host", "join-path", "split-path", "invoke-webrequest", "invoke-restmethod"}

func checkPowerShellSegment(words []string) error {
	if words[0] == "." {
		return errors.New("dot-sourcing a script is not allowed")
	}
	if strings.HasPrefix(words[0], "$") {
		if len(words) == 1 {
			return nil // printing a variable
		}
		return fmt.Errorf("assigning or calling %s is not allowed; read-only commands only", words[0])
	}
	name := strings.ToLower(words[0])
	if alias, ok := psAliases[name]; ok {
		name = alias
	}
	if verb, _, cmdlet := strings.Cut(name, "-"); cmdlet && !strings.ContainsAny(name, `\/.`) {
		switch {
		case slices.Contains(psRefusedCmdlets, name):
			return fmt.Errorf("%s waits for a person or reveals a secret", words[0])
		case name == "invoke-webrequest" || name == "invoke-restmethod":
			return webRequestRule(words[1:])
		case name == "get-content" && hasPowerShellFlag(words[1:], "-wait", "-tail"):
			if hasPowerShellFlag(words[1:], "-wait") {
				return errors.New("Get-Content -Wait never ends; use -Tail without -Wait")
			}
			return nil
		case slices.Contains(psReadVerbs, verb) || slices.Contains(psExtra, name):
			return nil
		}
		return fmt.Errorf("%s is not a read-only cmdlet; propose it as a step of change_plan instead", words[0])
	}
	return checkWindowsProgram(words)
}

func hasPowerShellFlag(args []string, flags ...string) bool {
	for _, arg := range args {
		name, _, _ := strings.Cut(strings.ToLower(arg), ":")
		if slices.Contains(flags, name) {
			return true
		}
	}
	return false
}

func webRequestRule(args []string) error {
	for i, arg := range args {
		name, value, _ := strings.Cut(strings.ToLower(arg), ":")
		switch name {
		case "-method":
			if value == "" && i+1 < len(args) {
				value = strings.ToLower(args[i+1])
			}
			if value != "get" && value != "head" {
				return fmt.Errorf("-Method %s would change something; propose it as a step of change_plan", value)
			}
		case "-body", "-infile", "-outfile", "-form", "-sessionvariable":
			return fmt.Errorf("%s sends data or writes a file; propose it as a step of change_plan", arg)
		}
	}
	return nil
}

// windowsPrograms are Windows programs and the arguments that keep them
// read-only.
var windowsPrograms = map[string]rule{
	"hostname": noArgs, "whoami": anyArgs, "systeminfo": anyArgs, "tasklist": anyArgs, "netstat": anyArgs,
	"nslookup": anyArgs, "tracert": anyArgs, "pathping": anyArgs, "getmac": anyArgs, "driverquery": anyArgs, "quser": anyArgs,
	"ver": noArgs, "where": anyArgs, "findstr": anyArgs, "more": anyArgs, "sort": anyArgs,
	"ping":     windowsRequire("-n", "/n"),
	"ipconfig": windowsOnly("/all", "/displaydns", "-all", "-displaydns"),
	"route":    windowsFirst("print"),
	"arp":      windowsOnly("-a", "/a", "-v"),
	"sc":       windowsFirst("query", "queryex", "qc", "qdescription", "qfailure", "qtriggerinfo", "getdisplayname", "getkeyname", "enumdepend", "sdshow"),
	"schtasks": windowsFirst("/query"),
	"reg":      windowsFirst("query"),
	"wevtutil": windowsFirst("qe", "query-events", "el", "enum-logs", "gl", "get-log", "gli", "get-loginfo"),
	"w32tm":    windowsFirst("/query", "/tz", "/stripchart"),
	"netsh":    windowsShow,
	"icacls":   windowsNoSwitches("/grant", "/deny", "/remove", "/setowner", "/reset", "/save", "/restore", "/setintegritylevel", "/inheritance"),
	"net":      windowsFirst("view", "statistics", "config", "accounts", "share", "session"),
}

func checkWindowsProgram(words []string) error {
	name := strings.ToLower(path.Base(strings.ReplaceAll(words[0], `\`, "/")))
	name = strings.TrimSuffix(name, ".exe")
	if check, ok := windowsPrograms[name]; ok {
		if err := check(words[1:]); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		return nil
	}
	// Cross-platform tools such as kubectl, docker, git and curl follow the
	// same rules as on Unix.
	if _, ok := rules[name]; ok && !slices.Contains([]string{"sort", "where", "hostname", "ping", "netstat"}, name) {
		return checkSegment(append([]string{name}, words[1:]...))
	}
	return fmt.Errorf("%s is not a command known to be read-only; propose it as a step of change_plan instead", words[0])
}

func windowsRequire(flags ...string) rule {
	return func(args []string) error {
		for _, arg := range args {
			if slices.Contains(flags, strings.ToLower(arg)) {
				return nil
			}
		}
		return fmt.Errorf("add %s so the command ends on its own", flags[0])
	}
}

func windowsOnly(allowed ...string) rule {
	return func(args []string) error {
		for _, arg := range args {
			if !slices.Contains(allowed, strings.ToLower(arg)) {
				return fmt.Errorf("%s would change the system; only %s are allowed", arg, strings.Join(allowed, " "))
			}
		}
		return nil
	}
}

func windowsFirst(allowed ...string) rule {
	return func(args []string) error {
		if len(args) == 0 {
			return fmt.Errorf("name one of %s", strings.Join(allowed, ", "))
		}
		if !slices.Contains(allowed, strings.ToLower(args[0])) {
			return fmt.Errorf("%s is not read-only; read-only ones are %s", args[0], strings.Join(allowed, ", "))
		}
		for _, arg := range args[1:] {
			if lower := strings.ToLower(arg); lower == "/delete" || lower == "/add" || lower == "/create" || lower == "/change" || lower == "/run" || lower == "/end" {
				return fmt.Errorf("%s would change the system", arg)
			}
		}
		return nil
	}
}

func windowsNoSwitches(refused ...string) rule {
	return func(args []string) error {
		for _, arg := range args {
			name, _, _ := strings.Cut(strings.ToLower(arg), ":")
			if slices.Contains(refused, name) {
				return fmt.Errorf("%s would change permissions", arg)
			}
		}
		return nil
	}
}

// netsh may only show: every word after the context must be show or a
// show target.
func windowsShow(args []string) error {
	for _, arg := range args {
		lower := strings.ToLower(arg)
		if slices.Contains([]string{"set", "add", "delete", "reset", "dump", "exec", "install", "uninstall", "import", "export", "start", "stop", "connect", "disconnect"}, lower) {
			return fmt.Errorf("netsh %s would change the system; only show is read-only", arg)
		}
	}
	if !slices.ContainsFunc(args, func(arg string) bool { return strings.EqualFold(arg, "show") }) {
		return errors.New("only netsh ... show is read-only")
	}
	return nil
}
