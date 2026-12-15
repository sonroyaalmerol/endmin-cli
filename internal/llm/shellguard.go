package llm

import (
	"slices"
	"strings"
)

const (
	ShellGuardOff    = "off"
	ShellGuardWarn   = "warn"
	ShellGuardStrict = "strict"

	maxShellGuardNotices = 3
	maxShellGuardSegment = 80
	maxShellGuardDepth   = 4
)

type shellSegment struct {
	text  string
	piped bool
}

type shellHeredoc struct {
	delim string
	strip bool
}

func ShellGuardCheck(mode, command string) ([]string, bool) {
	normalized := strings.ToLower(strings.TrimSpace(mode))
	if normalized == ShellGuardOff {
		return nil, false
	}
	notices := shellGuardNotices(command)
	if len(notices) == 0 {
		return nil, false
	}
	return notices, normalized == ShellGuardStrict
}

func shellGuardNotices(command string) []string {
	notices := make([]string, 0, maxShellGuardNotices)
	segments := splitShellSegments(command)
	if len(segments) == 1 {
		if tool, ok := devToolFor(segments[0]); ok {
			return append(notices, "[shell-guard] `"+clipShellSegment(segments[0].text)+"`: use "+tool+" instead")
		}
	}
	collectShellGuardNotices(segments, 0, &notices)
	return notices
}

func collectShellGuardNotices(segments []shellSegment, depth int, notices *[]string) {
	for _, segment := range segments {
		if len(*notices) >= maxShellGuardNotices {
			return
		}
		if tool, ok := shellGuardTool(segment); ok {
			*notices = append(*notices, "[shell-guard] `"+clipShellSegment(segment.text)+"`: use "+tool+" instead")
			continue
		}
		if depth >= maxShellGuardDepth {
			continue
		}
		collectShellGuardNotices(shellGuardInner(segment), depth+1, notices)
	}
}

func clipShellSegment(text string) string {
	runes := []rune(text)
	if len(runes) <= maxShellGuardSegment {
		return text
	}
	return string(runes[:maxShellGuardSegment])
}

func splitShellSegments(command string) []shellSegment {
	segments := make([]shellSegment, 0, 8)
	buffer := make([]byte, 0, 64)
	piped := false
	pending := make([]shellHeredoc, 0, 2)
	var quote byte
	flush := func(nextPiped bool) {
		text := strings.TrimSpace(string(buffer))
		if text != "" {
			segments = append(segments, shellSegment{text: text, piped: piped})
		}
		buffer = buffer[:0]
		piped = nextPiped
	}
	for index := 0; index < len(command); index++ {
		ch := command[index]
		if quote != 0 {
			if ch == '\\' && quote == '"' && index+1 < len(command) {
				buffer = append(buffer, ch)
				index++
				buffer = append(buffer, command[index])
				continue
			}
			if ch == quote {
				quote = 0
			}
			buffer = append(buffer, ch)
			continue
		}
		if ch == '<' && index+1 < len(command) && command[index+1] == '<' {
			if index+2 >= len(command) || command[index+2] != '<' {
				if doc, end, ok := parseShellHeredoc(command, index); ok {
					buffer = append(buffer, command[index:end]...)
					pending = append(pending, doc)
					index = end - 1
					continue
				}
			}
		}
		switch ch {
		case '\'', '"':
			quote = ch
			buffer = append(buffer, ch)
		case '\\':
			buffer = append(buffer, ch)
			if index+1 < len(command) {
				index++
				buffer = append(buffer, command[index])
			}
		case '\n':
			flush(false)
			if len(pending) > 0 {
				index = skipShellHeredocs(command, index, pending)
				pending = pending[:0]
			}
		case ';':
			flush(false)
		case '&':
			if index+1 < len(command) && command[index+1] == '&' {
				index++
				flush(false)
				continue
			}
			if index > 0 && command[index-1] == '>' || index+1 < len(command) && command[index+1] == '>' {
				buffer = append(buffer, ch)
				continue
			}
			flush(false)
		case '|':
			if index+1 < len(command) && command[index+1] == '|' {
				index++
				flush(false)
				continue
			}
			flush(true)
		case '$':
			if index+1 < len(command) && command[index+1] == '(' {
				flush(false)
				index++
				continue
			}
			buffer = append(buffer, ch)
		case ')', '`':
			flush(false)
		default:
			buffer = append(buffer, ch)
		}
	}
	flush(false)
	return segments
}

func parseShellHeredoc(command string, start int) (shellHeredoc, int, bool) {
	index := start + 2
	strip := false
	if index < len(command) && command[index] == '-' {
		strip = true
		index++
	}
	for index < len(command) && (command[index] == ' ' || command[index] == '\t') {
		index++
	}
	if index >= len(command) {
		return shellHeredoc{}, 0, false
	}
	delimBytes := make([]byte, 0, 16)
	switch command[index] {
	case '\'', '"':
		closing := command[index]
		index++
		for index < len(command) && command[index] != closing {
			delimBytes = append(delimBytes, command[index])
			index++
		}
		if index >= len(command) {
			return shellHeredoc{}, 0, false
		}
		index++
	default:
		for index < len(command) {
			ch := command[index]
			if ch == ' ' || ch == '\t' || ch == '\n' || ch == ';' || ch == '|' || ch == '&' || ch == '<' || ch == '>' || ch == ')' || ch == '(' {
				break
			}
			delimBytes = append(delimBytes, ch)
			index++
		}
	}
	delim := string(delimBytes)
	if delim == "" {
		return shellHeredoc{}, 0, false
	}
	return shellHeredoc{delim: delim, strip: strip}, index, true
}

func skipShellHeredocs(command string, newline int, docs []shellHeredoc) int {
	position := newline + 1
	for _, doc := range docs {
		for position < len(command) {
			end := strings.IndexByte(command[position:], '\n')
			var line string
			if end < 0 {
				line = command[position:]
				position = len(command)
			} else {
				line = command[position : position+end]
				position += end + 1
			}
			if doc.strip {
				line = strings.TrimLeft(line, "\t")
			}
			if line == doc.delim {
				break
			}
		}
	}
	return position - 1
}

// shellBaseName returns the command name of a token with both separator styles
// stripped and any Windows executable suffix removed, so `C:\bin\cat.exe`,
// `./cat` and `cat` all normalize to `cat`. The lowercased name is what the
// switch tables match against.
func shellBaseName(token string) string {
	trimmed := token
	if index := strings.LastIndexAny(trimmed, `/\`); index >= 0 {
		trimmed = trimmed[index+1:]
	}
	lower := strings.ToLower(trimmed)
	for _, suffix := range []string{".exe", ".cmd", ".bat", ".ps1"} {
		if strings.HasSuffix(lower, suffix) {
			return strings.TrimSuffix(lower, suffix)
		}
	}
	return lower
}

func shellGuardTool(segment shellSegment) (string, bool) {
	fields := shellFields(segment.text)
	index := 0
	for index < len(fields) {
		token := fields[index]
		if isShellAssignment(token) {
			index++
			continue
		}
		switch shellBaseName(token) {
		case "sudo", "env", "command", "time", "nohup", "exec":
			index++
			continue
		}
		break
	}
	if index >= len(fields) {
		return "", false
	}
	argv0 := shellBaseName(fields[index])
	args := fields[index+1:]
	argv0 = windowsAliasCommand(argv0)
	switch argv0 {
	case "git", "go", "make", "task", "npm", "pnpm", "yarn", "cargo", "gofmt", "staticcheck", "golangci-lint", "echo", "printf":
		return "", false
	}
	switch argv0 {
	case "cat", "tee":
		if hasShellOutputFile(args) {
			return "write", true
		}
		if argv0 == "cat" && !segment.piped && hasShellFileArg(args) {
			return "read_file", true
		}
	case "head", "tail", "less", "more", "nl", "bat":
		if !segment.piped && hasShellFileArg(args) {
			return "read_file", true
		}
	case "grep", "egrep", "fgrep":
		if !segment.piped && (hasShellShortFlag(args, 'r') || hasShellShortFlag(args, 'R') || hasShellFlag(args, "--recursive") || hasShellPathArg(args)) {
			return "grep_search", true
		}
	case "rg", "ag", "ack":
		if !segment.piped {
			return "grep_search", true
		}
	case "find", "fd", "tree":
		if argv0 == "find" && onlyMutatingFind(args) {
			return "", false
		}
		return "glob_files", true
	case "ls":
		if hasShellShortFlag(args, 'R') || hasShellFlag(args, "--recursive") {
			return "glob_files", true
		}
	case "sed":
		if hasShellFlag(args, "--in-place") || hasShellShortFlag(args, 'i') {
			return "edit_file", true
		}
	case "perl":
		flags := leadingShellFlags(args)
		if hasShellShortFlag(flags, 'i') || hasShellFlag(flags, "-i") || hasShellShortFlag(flags, 'e') || hasShellFlag(flags, "-e") {
			return "edit_file", true
		}
	case "awk":
		if hasShellShortFlag(args, 'i') && strings.Contains(strings.Join(args, " "), "inplace") {
			return "edit_file", true
		}
	case "python", "python3", "ruby", "node":
		flags := leadingShellFlags(args)
		if hasShellShortFlag(flags, 'c') || hasShellShortFlag(flags, 'e') || hasShellFlag(flags, "-c") || hasShellFlag(flags, "-e") {
			return "edit_file", true
		}
		if readsShellScriptFromStdin(args) {
			return "write", true
		}
	case "get-content":
		if !segment.piped && hasShellFileArg(args) {
			return "read_file", true
		}
	case "get-childitem":
		return "glob_files", true
	case "select-string":
		if !segment.piped {
			return "grep_search", true
		}
	case "set-content":
		return "write", true
	}
	return "", false
}

// windowsAliasCommand folds the PowerShell aliases and cmd.exe built-ins that
// shadow the Unix commands the guard already recognizes onto their canonical
// cmdlet names. `gc`, `gci`, `sls` and `sc` are the default PowerShell
// aliases; `type`, `dir` and `findstr` are the cmd.exe equivalents.
func windowsAliasCommand(name string) string {
	switch name {
	case "gc":
		return "get-content"
	case "gci":
		return "get-childitem"
	case "sls":
		return "select-string"
	case "sc":
		return "set-content"
	case "type":
		return "get-content"
	case "dir":
		return "get-childitem"
	case "findstr":
		return "select-string"
	}
	return name
}

func shellGuardInner(segment shellSegment) []shellSegment {
	fields := shellFields(segment.text)
	index := 0
	for index < len(fields) {
		token := fields[index]
		if isShellAssignment(token) {
			index++
			continue
		}
		switch shellBaseName(token) {
		case "sudo", "env", "command", "time", "nohup", "exec":
			index++
			continue
		}
		break
	}
	if index >= len(fields) {
		return nil
	}
	argv0 := shellBaseName(fields[index])
	args := fields[index+1:]
	argv0 = windowsAliasCommand(argv0)
	switch argv0 {
	case "eval":
		if len(args) == 0 {
			return nil
		}
		return wrapShellSegments(strings.Join(args, " "), segment.piped)
	case "bash", "sh", "zsh", "dash", "ksh":
		flags := leadingShellFlags(args)
		if !hasShellShortFlag(flags, 'c') && !hasShellFlag(flags, "--command") {
			return nil
		}
		rest := args[len(flags):]
		if len(rest) == 0 {
			return nil
		}
		return wrapShellSegments(rest[0], segment.piped)
	case "powershell", "pwsh", "cmd":
		inner, ok := windowsWrapperCommand(argv0, args)
		if !ok {
			return nil
		}
		return wrapShellSegments(inner, segment.piped)
	case "xargs":
		rest := shellXargsCommand(args)
		if len(rest) == 0 {
			return nil
		}
		return wrapShellSegments(strings.Join(rest, " "), true)
	case "timeout":
		rest := shellTimeoutCommand(args)
		if len(rest) == 0 {
			return nil
		}
		return wrapShellSegments(strings.Join(rest, " "), segment.piped)
	case "nice":
		rest := shellNiceCommand(args)
		if len(rest) == 0 {
			return nil
		}
		return wrapShellSegments(strings.Join(rest, " "), segment.piped)
	case "stdbuf":
		rest := skipShellFlags(args)
		if len(rest) == 0 {
			return nil
		}
		return wrapShellSegments(strings.Join(rest, " "), segment.piped)
	}
	return nil
}

// windowsWrapperCommand returns the script a PowerShell or cmd.exe wrapper was
// asked to run. Both accept their command after a short or long flag, and
// PowerShell also accepts the whole script as the first bare argument.
func windowsWrapperCommand(argv0 string, args []string) (string, bool) {
	switch argv0 {
	case "cmd":
		index := 0
		for index < len(args) && strings.HasPrefix(args[index], "/") && len(args[index]) == 2 {
			index++
		}
		if index >= len(args) {
			return "", false
		}
		return strings.Join(args[index:], " "), true
	default:
		index := 0
		for index < len(args) {
			arg := strings.ToLower(args[index])
			switch arg {
			case "-c", "-command", "--command", "-encodedcommand", "-ec":
				index++
				if index >= len(args) {
					return "", false
				}
				return args[index], true
			case "-noprofile", "-noninteractive", "-nologo", "-noexit", "-sta", "-mta":
				index++
			default:
				return args[index], true
			}
		}
		return "", false
	}
}

func wrapShellSegments(command string, piped bool) []shellSegment {
	segments := splitShellSegments(command)
	if !piped {
		return segments
	}
	for index := range segments {
		segments[index].piped = true
	}
	return segments
}

func skipShellFlags(args []string) []string {
	index := 0
	for index < len(args) {
		arg := args[index]
		if arg == "--" {
			index++
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			break
		}
		index++
	}
	if index >= len(args) {
		return nil
	}
	return args[index:]
}

func shellNiceCommand(args []string) []string {
	index := 0
	for index < len(args) {
		arg := args[index]
		if arg == "--" {
			index++
			break
		}
		if arg == "-n" {
			index += 2
			continue
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			break
		}
		index++
	}
	if index >= len(args) {
		return nil
	}
	return args[index:]
}

func shellTimeoutCommand(args []string) []string {
	index := 0
	for index < len(args) {
		arg := args[index]
		if arg == "--" {
			index++
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			break
		}
		switch arg {
		case "-s", "--signal", "-k", "--kill-after":
			index += 2
		default:
			index++
		}
	}
	index++
	if index >= len(args) {
		return nil
	}
	return args[index:]
}

func shellXargsCommand(args []string) []string {
	index := 0
	for index < len(args) {
		arg := args[index]
		if arg == "--" {
			index++
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			break
		}
		if len(arg) == 2 && strings.ContainsRune("nIPLsdaEe", rune(arg[1])) {
			index += 2
			continue
		}
		index++
	}
	if index >= len(args) {
		return nil
	}
	return args[index:]
}

func shellFields(text string) []string {
	fields := make([]string, 0, 8)
	field := make([]byte, 0, 32)
	var quote byte
	for index := 0; index < len(text); index++ {
		ch := text[index]
		if quote != 0 {
			if ch == '\\' && quote == '"' && index+1 < len(text) {
				index++
				field = append(field, text[index])
				continue
			}
			if ch == quote {
				quote = 0
				continue
			}
			field = append(field, ch)
			continue
		}
		switch ch {
		case '\'', '"':
			quote = ch
		case '\\':
			if index+1 < len(text) {
				index++
				field = append(field, text[index])
			}
		case ' ', '\t', '\n', '\r':
			if len(field) > 0 {
				fields = append(fields, string(field))
				field = field[:0]
			}
		default:
			field = append(field, ch)
		}
	}
	if len(field) > 0 {
		fields = append(fields, string(field))
	}
	return fields
}

func isShellAssignment(token string) bool {
	index := strings.IndexByte(token, '=')
	if index <= 0 {
		return false
	}
	for position := range index {
		ch := token[position]
		if ch == '_' || ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || position > 0 && ch >= '0' && ch <= '9' {
			continue
		}
		return false
	}
	return true
}

func hasShellFlag(args []string, name string) bool {
	return slices.Contains(args, name)
}

func leadingShellFlags(args []string) []string {
	flags := make([]string, 0, len(args))
	for _, arg := range args {
		if arg == "-" || arg == "--" || arg == "-m" || !strings.HasPrefix(arg, "-") {
			break
		}
		flags = append(flags, arg)
	}
	return flags
}

func hasShellShortFlag(args []string, flag byte) bool {
	for _, arg := range args {
		if len(arg) < 2 || arg[0] != '-' || arg[1] == '-' {
			continue
		}
		if arg[1] == flag {
			return true
		}
		body := arg[1:]
		letters := true
		for index := 0; index < len(body); index++ {
			ch := body[index]
			if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z') {
				letters = false
				break
			}
		}
		if letters && strings.ContainsRune(body, rune(flag)) {
			return true
		}
	}
	return false
}

func hasShellOutputFile(args []string) bool {
	for index, arg := range args {
		if strings.HasPrefix(arg, "<<") {
			continue
		}
		position := strings.IndexByte(arg, '>')
		if position < 0 {
			continue
		}
		target := strings.TrimLeft(arg[position:], ">")
		if target == "" && index+1 < len(args) {
			target = args[index+1]
		}
		if target == "" || target == "/dev/null" || strings.HasPrefix(target, "&") {
			continue
		}
		return true
	}
	return false
}

func hasShellFileArg(args []string) bool {
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "-" || strings.HasPrefix(arg, "-") {
			continue
		}
		if strings.HasPrefix(arg, "<<") {
			if arg == "<<" {
				index++
			}
			continue
		}
		if strings.Contains(arg, ">") || strings.Contains(arg, "<") {
			if index+1 < len(args) && (arg == ">" || arg == ">>" || arg == "<") {
				index++
			}
			continue
		}
		return true
	}
	return false
}

func hasShellPathArg(args []string) bool {
	values := make([]string, 0, len(args))
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			continue
		}
		values = append(values, arg)
	}
	return len(values) >= 2
}

func readsShellScriptFromStdin(args []string) bool {
	stdin := false
	heredoc := false
	for _, arg := range args {
		if arg == "-" {
			stdin = true
		}
		if arg == "<<" || strings.HasPrefix(arg, "<<") {
			heredoc = true
		}
	}
	return stdin && heredoc
}

func onlyMutatingFind(args []string) bool {
	mutating := false
	for index := range args {
		arg := args[index]
		if arg == "-delete" {
			mutating = true
			continue
		}
		if arg != "-exec" && arg != "-execdir" {
			continue
		}
		if index+1 >= len(args) {
			return false
		}
		command := shellBaseName(args[index+1])
		switch command {
		case "rm", "chmod", "chown", "mv", "cp", "touch":
			mutating = true
		default:
			return false
		}
	}
	return mutating
}

// devToolFor names the dedicated tool for a command that is only a git
// inspection or a Go check the tool can express exactly. Pipelines, compound
// commands and flags the tool lacks (-tags, --name-only) are left to bash.
func devToolFor(segment shellSegment) (string, bool) {
	fields := shellFields(segment.text)
	if segment.piped || len(fields) < 2 {
		return "", false
	}
	argv0, args := shellBaseName(fields[0]), fields[1:]
	switch argv0 {
	case "git":
		switch args[0] {
		case "status", "diff", "log", "show":
			return GitInspectToolName, onlyFlags(args[1:], "--short", "-s", "--branch", "-b", "--cached", "--staged", "--stat", "--oneline", "-n", "--")
		}
	case "go":
		switch args[0] {
		case "build", "vet", "test":
			return GoCheckToolName, onlyFlags(args[1:], "-run", "-count=1", "-v", "-race")
		}
	case "gofmt":
		// Listing and diffing are what go_check fmt does; -w rewrites files.
		return GoCheckToolName, onlyFlags(args, "-l", "-d") && slices.ContainsFunc(args, func(arg string) bool { return arg == "-l" || arg == "-d" })
	}
	return "", false
}

// onlyFlags reports whether every flag in args is one of allowed. -n and -run
// take a value, which is not itself checked as a flag.
func onlyFlags(args []string, allowed ...string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") {
			continue
		}
		if !slices.Contains(allowed, arg) {
			return false
		}
		if arg == "-n" || arg == "-run" {
			i++
		}
	}
	return true
}
