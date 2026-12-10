package llm

import (
	"path"
	"strings"
)

const (
	ShellGuardOff    = "off"
	ShellGuardWarn   = "warn"
	ShellGuardStrict = "strict"

	maxShellGuardNotices = 3
	maxShellGuardSegment = 80
)

type shellSegment struct {
	text  string
	piped bool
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
	for _, segment := range splitShellSegments(command) {
		tool, ok := shellGuardTool(segment)
		if !ok {
			continue
		}
		notices = append(notices, "[shell-guard] `"+clipShellSegment(segment.text)+"`: use "+tool+" instead")
		if len(notices) >= maxShellGuardNotices {
			break
		}
	}
	return notices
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
	var builder strings.Builder
	piped := false
	var quote byte
	flush := func(nextPiped bool) {
		text := strings.TrimSpace(builder.String())
		if text != "" {
			segments = append(segments, shellSegment{text: text, piped: piped})
		}
		builder.Reset()
		piped = nextPiped
	}
	for index := 0; index < len(command); index++ {
		ch := command[index]
		if quote != 0 {
			if ch == '\\' && quote == '"' && index+1 < len(command) {
				builder.WriteByte(ch)
				index++
				builder.WriteByte(command[index])
				continue
			}
			if ch == quote {
				quote = 0
			}
			builder.WriteByte(ch)
			continue
		}
		switch ch {
		case '\'', '"':
			quote = ch
			builder.WriteByte(ch)
		case '\\':
			builder.WriteByte(ch)
			if index+1 < len(command) {
				index++
				builder.WriteByte(command[index])
			}
		case '\n', ';':
			flush(false)
		case '&':
			if index+1 < len(command) && command[index+1] == '&' {
				index++
				flush(false)
				continue
			}
			builder.WriteByte(ch)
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
			builder.WriteByte(ch)
		case ')', '`':
			flush(false)
		default:
			builder.WriteByte(ch)
		}
	}
	flush(false)
	return segments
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
		switch path.Base(token) {
		case "sudo", "env", "command", "time", "nohup", "exec":
			index++
			continue
		}
		break
	}
	if index >= len(fields) {
		return "", false
	}
	argv0 := path.Base(fields[index])
	args := fields[index+1:]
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
		if hasShellShortFlag(args, 'i') || hasShellFlag(args, "-i") || hasShellShortFlag(args, 'e') || hasShellFlag(args, "-e") {
			return "edit_file", true
		}
	case "awk":
		if hasShellShortFlag(args, 'i') && strings.Contains(strings.Join(args, " "), "inplace") {
			return "edit_file", true
		}
	case "python", "python3", "ruby", "node":
		if hasShellShortFlag(args, 'c') || hasShellShortFlag(args, 'e') || hasShellFlag(args, "-c") || hasShellFlag(args, "-e") {
			return "edit_file", true
		}
		if readsShellScriptFromStdin(args) {
			return "write", true
		}
	}
	return "", false
}

func shellFields(text string) []string {
	fields := make([]string, 0, 8)
	var builder strings.Builder
	var quote byte
	for index := 0; index < len(text); index++ {
		ch := text[index]
		if quote != 0 {
			if ch == '\\' && quote == '"' && index+1 < len(text) {
				index++
				builder.WriteByte(text[index])
				continue
			}
			if ch == quote {
				quote = 0
				continue
			}
			builder.WriteByte(ch)
			continue
		}
		switch ch {
		case '\'', '"':
			quote = ch
		case '\\':
			if index+1 < len(text) {
				index++
				builder.WriteByte(text[index])
			}
		case ' ', '\t', '\n', '\r':
			if builder.Len() > 0 {
				fields = append(fields, builder.String())
				builder.Reset()
			}
		default:
			builder.WriteByte(ch)
		}
	}
	if builder.Len() > 0 {
		fields = append(fields, builder.String())
	}
	return fields
}

func isShellAssignment(token string) bool {
	index := strings.IndexByte(token, '=')
	if index <= 0 {
		return false
	}
	for position := 0; position < index; position++ {
		ch := token[position]
		if ch == '_' || ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || position > 0 && ch >= '0' && ch <= '9' {
			continue
		}
		return false
	}
	return true
}

func hasShellFlag(args []string, name string) bool {
	for _, arg := range args {
		if arg == name {
			return true
		}
	}
	return false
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
	for index := 0; index < len(args); index++ {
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
		command := path.Base(args[index+1])
		switch command {
		case "rm", "chmod", "chown", "mv", "cp", "touch":
			mutating = true
		default:
			return false
		}
	}
	return mutating
}
