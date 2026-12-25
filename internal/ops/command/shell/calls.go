package shell

import (
	"encoding/base64"
	"encoding/binary"
	"path"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// Programs lists the programs a script runs, each once and in order, without
// those that need no manual. A script that cannot be read has none.
func Programs(dialect Dialect, command string) []string {
	return RequiredManuals(dialect, command, Where{})
}

// RequiredManuals omits executables invoked by path inside a local workspace.
func RequiredManuals(dialect Dialect, command string, where Where) []string {
	script, err := Parse(dialect, command)
	if err != nil {
		return nil
	}
	at := newFolders(where, script)
	var programs []string
	for _, call := range script.Calls {
		if call.Name == "" || call.Open || strings.HasPrefix(call.Name, "{{") || slices.Contains(trivial, strings.ToLower(call.Name)) || slices.Contains(programs, call.Name) {
			continue
		}
		if at.workspaceProgram(call) {
			continue
		}
		programs = append(programs, call.Name)
	}
	return programs
}

const watchProgram = "watch"

var waitPrograms = []string{"sleep", "start-sleep", watchProgram}

func IsWaitCall(call Call) bool {
	return slices.Contains(waitPrograms, strings.ToLower(call.Name))
}

func UsesWait(dialect Dialect, command string) bool {
	script, err := Parse(dialect, command)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(script.Calls, IsWaitCall)
}

// trivial are shell builtins and helpers whose use needs no manual.
var trivial = []string{"echo", "printf", "true", "false", "test", "[", "cd", "exit", "export", "declare", "readonly", "typeset", "set", "unset", "read", "sleep", ":", ".", "source", "local", "return", "write-output", "write-host", "wait", "shift", "break", "continue", "trap"}

func (s *Script) add(call Call) error {
	if len(s.Calls) >= maxCalls {
		return errMany
	}
	call.Text = base.Clip(call.Text, clipped)
	s.Calls = append(s.Calls, call)
	return nil
}

// run adds the call that words make, and everything which that runs in turn.
func (s *Script) run(call Call, words []Word, in context) error {
	if len(words) == 0 {
		return s.add(call)
	}
	call.Open = words[0].Open
	call.Program = words[0].Text
	call.Name, call.Path = programName(words[0].Text, call.Dialect)
	call.Args = words[1:]
	if in.depth > maxDepth {
		return errNested
	}
	in.depth++
	if call.Open {
		return s.add(call)
	}
	if wrap, ok := wrappers[call.Name]; ok {
		inner, ok := wrap(&call)
		if !ok {
			// The wrapper does something of its own.
			return s.add(call)
		}
		call.Detached = call.Detached || call.Name == "nohup" || call.Name == "setsid"
		if call.Name == watchProgram {
			if err := s.add(call); err != nil {
				return err
			}
		}
		return s.run(call, inner, in)
	}
	if err := s.add(call); err != nil {
		return err
	}
	last := &s.Calls[len(s.Calls)-1]
	switch call.Name {
	case "find", "fd", "fdfind":
		return s.runFound(call, in)
	case "eval", "invoke-expression":
		return s.inline(call, joined(call.Args), call.Dialect, in)
	case "sudo", "doas", "su":
		if i := slices.IndexFunc(call.Args, func(w Word) bool { return w.Text == "-c" || w.Text == "--command" }); i >= 0 && i+1 < len(call.Args) {
			call.Elevated = true
			return s.inline(call, call.Args[i+1], Sh, in)
		}
	}
	if interpreter(call) {
		return s.readInput(last, in)
	}
	if script, dialect, ok := inlineScript(call); ok {
		return s.inline(call, script, dialect, in)
	}
	return nil
}

// programName splits a program into its name and directory.
func programName(text string, dialect Dialect) (name, dir string) {
	slashed := text
	if dialect == PowerShell {
		slashed = strings.ReplaceAll(text, `\`, "/")
	}
	name = path.Base(slashed)
	if i := strings.LastIndexByte(slashed, '/'); i >= 0 {
		dir = slashed[:i+1]
	}
	lower := strings.ToLower(name)
	for _, suffix := range []string{".exe", ".cmd", ".bat"} {
		if stem, ok := strings.CutSuffix(lower, suffix); ok && stem != "" {
			return stem, dir
		}
	}
	if dialect != PowerShell {
		return name, dir
	}
	if alias, ok := psAliases[lower]; ok {
		return alias, dir
	}
	return lower, dir
}

func joined(args []Word) Word {
	var out Word
	for i, arg := range args {
		if i > 0 {
			out.Text += " "
		}
		out.Text += arg.Text
		out.Open = out.Open || arg.Open
	}
	return out
}

// inline reads a script that is an argument of a call.
func (s *Script) inline(call Call, script Word, dialect Dialect, in context) error {
	if script.Open {
		s.note(noteHidden, call.Text)
		return nil
	}
	in.elevated, in.piped, in.feeds = call.Elevated, call.Piped, call.Feeds
	if err := s.parse(dialect, script.Text, in); err != nil {
		if in.depth >= maxDepth {
			return err
		}
		s.note(noteHidden, call.Text)
	}
	return nil
}

var shells = []string{"sh", "bash", "dash", "zsh", "ksh", "ash", "mksh", "fish"}

var attachedValueShells = []string{"zsh", "ksh", "mksh", "fish"}

const shellLetterFlags = "abcefhiklmnoprstuvxBCDEHIOPTV"

var longShellFlags = []string{"-debugger", "-dump-po-strings", "-dump-strings", "-help", "-init-file", "-login", "-noediting", "-noprofile", "-norc", "-posix", "-pretty-print", "-rcfile", "-restricted", "-verbose", "-version", "-wordexp"}

var longFlagShells = []string{"sh", "bash"}

var startupFileFlags = []string{"-rcfile", "-init-file"}

type shellOptions struct {
	shell     string
	shortSeen bool
}

func (o *shellOptions) singleDashLong(flag string) bool {
	return !o.shortSeen && slices.Contains(longFlagShells, o.shell) && slices.Contains(longShellFlags, flag)
}

// interpreter says whether a call is a shell that reads its script from its
// input, as after a pipe.
func interpreter(call Call) bool {
	switch {
	case slices.Contains(shells, call.Name):
		_, script := shellArgument(&shellOptions{shell: call.Name}, call.Args)
		if slices.ContainsFunc(call.Args, func(w Word) bool { return w.Text == "-s" }) {
			return true
		}
		options := shellOptions{shell: call.Name}
		return !script && !slices.ContainsFunc(call.Args, func(w Word) bool {
			runs := options.commandFlag(w.Text) || w.Text == "--version"
			if startsOption(w.Text) {
				options.valueWords(w.Text, nil)
			}
			return runs
		})
	case call.Name == "powershell" || call.Name == "pwsh":
		return len(call.Args) > 0 && call.Args[len(call.Args)-1].Text == "-"
	}
	return false
}

func (c Call) RunsInlineScript() bool {
	if interpreter(c) || readsStdinAsFile(c) {
		return true
	}
	_, _, ok := inlineScript(c)
	return ok
}

func (o *shellOptions) valueWords(flag string, after []Word) int {
	long := o.singleDashLong(flag)
	o.shortSeen = o.shortSeen || !long && !strings.HasPrefix(flag, "--")
	if flag == "--rcfile" || flag == "--init-file" || long && slices.Contains(startupFileFlags, flag) {
		return 1
	}
	if len(flag) < 2 || flag[0] != '-' && flag[0] != '+' || flag[1] == '-' {
		return 0
	}
	letters := flag[1:]
	if slices.Contains(attachedValueShells, o.shell) {
		if strings.IndexByte(letters, 'o') == len(letters)-1 {
			return optionNames(after, 1)
		}
		return 0
	}
	if long || strings.Trim(letters, shellLetterFlags) != "" {
		return 0
	}
	return optionNames(after, strings.Count(letters, "o")+strings.Count(letters, "O"))
}

func optionNames(after []Word, most int) int {
	count := 0
	for count < most && count < len(after) && !startsOption(after[count].Text) {
		count++
	}
	return count
}

func startsOption(text string) bool {
	return strings.HasPrefix(text, "-") || strings.HasPrefix(text, "+")
}

func shellArgument(options *shellOptions, args []Word) (int, bool) {
	return argumentPast(args, options.valueWords)
}

var stdinFiles = []string{"-", "/dev/stdin", "/dev/fd/0", "/proc/self/fd/0"}

func readsStdinAsFile(c Call) bool {
	if !slices.Contains(shells, c.Name) {
		return false
	}
	at, ok := shellArgument(&shellOptions{shell: c.Name}, c.Args)
	return ok && slices.Contains(stdinFiles, c.Args[at].Text)
}

// readInput reads the script that a shell gets as its input.
func (s *Script) readInput(call *Call, in context) error {
	if call.Input == "" {
		return nil
	}
	dialect := Sh
	if !slices.Contains(shells, call.Name) {
		dialect = PowerShell
	}
	in.depth++
	return s.inline(*call, Word{Text: call.Input}, dialect, in)
}

// says is what a call prints, when the script spells it out.
func (c Call) says() (string, bool) {
	if c.Name != "echo" && c.Name != "printf" && c.Name != "cat" || len(c.Redirects) > 0 {
		return "", false
	}
	if c.Name == "cat" {
		return c.Input, c.Input != "" && len(c.Args) == 0
	}
	args := c.Args
	for len(args) > 0 && slices.Contains([]string{"-n", "-e", "-E", "-ne", "-en", "--"}, args[0].Text) {
		args = args[1:]
	}
	word := joined(args)
	if c.Name == "printf" {
		word.Text = strings.ReplaceAll(word.Text, `\n`, "\n")
		word.Open = word.Open || strings.Contains(word.Text, "%")
	}
	return word.Text, !word.Open && !strings.Contains(word.Text, `\`)
}

// commandFlag says whether an option of a shell is -c, also in -ec.
func (o *shellOptions) commandFlag(text string) bool {
	if o.singleDashLong(text) {
		return false
	}
	return len(text) > 1 && text[0] == '-' && text[1] != '-' && strings.Contains(text, "c") || text == "--command"
}

// inlineScript is the script that a shell gets with -c or the like.
func inlineScript(call Call) (Word, Dialect, bool) {
	switch {
	case slices.Contains(shells, call.Name):
		options := shellOptions{shell: call.Name}
		for i := 0; i < len(call.Args); i++ {
			switch text := call.Args[i].Text; {
			case options.commandFlag(text):
				i += options.valueWords(text, call.Args[i+1:])
				// Options may stand between -c and the script.
				rest := call.Args[min(i+1, len(call.Args)):]
				if at, ok := shellArgument(&options, rest); ok {
					return rest[at], Sh, true
				}
				return Word{}, "", false
			case startsOption(text):
				i += options.valueWords(text, call.Args[i+1:])
			default:
				return Word{}, "", false
			}
		}
	case call.Name == "powershell" || call.Name == "pwsh":
		for i, arg := range call.Args {
			flag := strings.ToLower(arg.Text)
			switch {
			case len(flag) > 1 && (strings.HasPrefix("-encodedcommand", flag) || flag == "-ec") && i+1 < len(call.Args):
				script, ok := decodeUTF16(call.Args[i+1].Text)
				return Word{Text: script, Open: !ok || call.Args[i+1].Open}, PowerShell, true
			case len(flag) > 1 && strings.HasPrefix("-command", flag):
				return joined(call.Args[i+1:]), PowerShell, true
			case len(flag) > 1 && strings.HasPrefix("-file", flag):
				return Word{}, "", false
			case !strings.HasPrefix(flag, "-") && (i == 0 || !slices.Contains([]string{"-executionpolicy", "-ep", "-ex", "-version", "-windowstyle", "-w", "-inputformat", "-outputformat", "-configurationname"}, strings.ToLower(call.Args[i-1].Text))):
				return joined(call.Args[i:]), PowerShell, call.Name == "powershell"
			}
		}
	case call.Name == "cmd":
		for i, arg := range call.Args {
			if flag := strings.ToLower(arg.Text); flag == "/c" || flag == "/k" {
				return joined(call.Args[i+1:]), Cmd, true
			}
		}
	}
	return Word{}, "", false
}

func decodeUTF16(text string) (string, bool) {
	raw, err := base64.StdEncoding.DecodeString(text)
	if err != nil || len(raw)%2 != 0 {
		return "", false
	}
	units := make([]uint16, len(raw)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(raw[2*i:])
	}
	return string(utf16.Decode(units)), true
}

// runFound adds what find starts for the files it finds. Instead of {} the
// places it searches stand in the command, as they bound what it can reach.
func (s *Script) runFound(call Call, in context) error {
	var places []Word
	for _, arg := range call.Args {
		if strings.HasPrefix(arg.Text, "-") || strings.HasPrefix(arg.Text, "(") || arg.Text == "!" {
			break
		}
		// What it finds lies below the place, not at it.
		places = append(places, below(arg))
	}
	if len(places) == 0 || call.Name != "find" {
		places = []Word{below(Word{Text: "."})}
	}
	for i := 0; i < len(call.Args); i++ {
		if !slices.Contains([]string{"-exec", "-execdir", "-ok", "-okdir", "-x", "--exec", "-X", "--exec-batch"}, call.Args[i].Text) {
			continue
		}
		var words []Word
		for i++; i < len(call.Args) && call.Args[i].Text != ";" && call.Args[i].Text != "+"; i++ {
			switch arg := call.Args[i]; {
			case arg.Text == "{}":
				words = append(words, places...)
			case strings.Contains(arg.Text, "{}"):
				words = append(words, Word{Text: arg.Text, Open: true})
			default:
				words = append(words, arg)
			}
		}
		started := Call{Text: call.Text, Elevated: call.Elevated, Dialect: call.Dialect}
		if err := s.run(started, words, in); err != nil {
			return err
		}
	}
	return nil
}

// below stands for any file that find may find in a place.
func below(place Word) Word {
	place.Text = strings.TrimSuffix(place.Text, "/") + "/{}/{}"
	return place
}

const (
	userFlag  = "--user"
	chdirFlag = "--chdir"
)

// wrappers are programs that run the command given to them. Each returns that
// command, or false when there is none, or when it does more than that.
var wrappers = map[string]func(*Call) ([]Word, bool){
	"sudo":   elevate("-u", userFlag, "-g", "--group", "-p", "--prompt", "-C", "-T", "-h", "--host", "-D", chdirFlag, "-r", "-t", "-c", "--login-class", "--close-from", "--command-timeout", "--role", "--type"),
	"doas":   elevate("-u", "-C"),
	"run0":   elevate("-u", userFlag, "-g", "--group", "-D", chdirFlag),
	"pkexec": elevate(userFlag),
	"env":    environment, "command": lookup, "builtin": inner(), "exec": inner("-a"), "nohup": inner(), "time": inner("-f", "-o", "--format", "--output"),
	"nice": inner("-n", "--adjustment"), "ionice": inner("-n", "-c", "--class", "--classdata"), "chrt": afterFirst(),
	"setsid": inner(), "stdbuf": inner("-i", "-o", "-e", "--input", "--output", "--error"), "unbuffer": inner(), "chronic": inner(),
	"timeout": afterFirst("-s", "--signal", "-k", "--kill-after"), "flock": afterFirst("-w", "--timeout", "-E"), "busybox": inner(), "toybox": inner(),
	watchProgram: inner("-n", "--interval"), "caffeinate": inner("-t", "-w"), "systemd-inhibit": inner(), "xvfb-run": inner("-n", "-s", "-e", "-f"), "dbus-run-session": inner(),
	"xargs": listed("-n", "-I", "-P", "-L", "-s", "-d", "-a", "-E", "--max-args", "--max-procs", "--replace", "--max-lines", "--delimiter", "--arg-file"),
}

// firstArgument is the index of the first word that is neither an option nor
// the value of one.
func firstArgument(args []Word, withValue ...string) (int, bool) {
	return argumentPast(args, func(flag string, _ []Word) int {
		if slices.Contains(withValue, flag) {
			return 1
		}
		return 0
	})
}

func argumentPast(args []Word, valueWords func(string, []Word) int) (int, bool) {
	for i := 0; i < len(args); i++ {
		text := args[i].Text
		switch {
		case text == "--":
			return i + 1, i+1 < len(args)
		case len(text) > 1 && (text[0] == '-' || text[0] == '+'):
			i += valueWords(text, args[i+1:])
		default:
			return i, true
		}
	}
	return 0, false
}

func inner(withValue ...string) func(*Call) ([]Word, bool) {
	return func(call *Call) ([]Word, bool) {
		at, ok := firstArgument(call.Args, withValue...)
		if !ok {
			return nil, false
		}
		return call.Args[at:], true
	}
}

// afterFirst is for wrappers with an argument of their own before the command.
func afterFirst(withValue ...string) func(*Call) ([]Word, bool) {
	return func(call *Call) ([]Word, bool) {
		at, ok := firstArgument(call.Args, withValue...)
		if !ok || at+1 >= len(call.Args) {
			return nil, false
		}
		return call.Args[at+1:], true
	}
}

// elevate refuses to look past options which open a shell or edit files.
func elevate(withValue ...string) func(*Call) ([]Word, bool) {
	return func(call *Call) ([]Word, bool) {
		at, ok := firstArgument(call.Args, withValue...)
		if !ok {
			return nil, false
		}
		for at < len(call.Args) && assignment.MatchString(call.Args[at].Text) {
			if name, _, _ := strings.Cut(call.Args[at].Text, "="); call.Steers == "" && steers.MatchString(name) {
				call.Steers = name
			}
			at++
		}
		for _, arg := range call.Args[:at] {
			if slices.Contains([]string{"-i", "--login", "-s", "--shell", "-e", "--edit", "-b", "--background", "-A", "--askpass", "-S", "--stdin"}, arg.Text) {
				return nil, false
			}
		}
		call.Elevated = true
		return call.Args[at:], at < len(call.Args)
	}
}

// environment reads env, which may hold assignments before the command.
func environment(call *Call) ([]Word, bool) {
	for i := 0; i < len(call.Args); i++ {
		text := call.Args[i].Text
		switch {
		case text == "-u" || text == "--unset" || text == "-C" || text == "--chdir":
			i++
		case strings.HasPrefix(text, "-S") || strings.HasPrefix(text, "--split-string"):
			return nil, false
		case strings.HasPrefix(text, "-") || assignment.MatchString(text):
			if name, _, _ := strings.Cut(text, "="); steers.MatchString(name) {
				return nil, false
			}
		default:
			return call.Args[i:], true
		}
	}
	return nil, false
}

// lookup reads command, which with -v only says where a program is.
func lookup(call *Call) ([]Word, bool) {
	if len(call.Args) == 0 || call.Args[0].Text == "-v" || call.Args[0].Text == "-V" {
		return nil, false
	}
	return inner()(call)
}

// listed is for xargs, which adds arguments nobody knows before it runs.
func listed(withValue ...string) func(*Call) ([]Word, bool) {
	return func(call *Call) ([]Word, bool) {
		words, ok := inner(withValue...)(call)
		if !ok {
			return nil, false
		}
		return append(slices.Clone(words), Word{Text: "{}", Open: true, flag: true}), true
	}
}
