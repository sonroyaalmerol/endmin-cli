// Package guard checks shell commands for tool alternatives and asks for approval when required.
package guard

import (
	"regexp"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
)

const (
	List         = "ls"
	Write        = "write"
	GitInspect   = "git_inspect"
	ProjectCheck = "project_check"
	EditFile     = "edit_file"
	GlobFiles    = "glob_files"
	GrepSearch   = "grep_search"
	ReadFile     = "read_file"
	RunScript    = "run_script"
	Background   = "background"
	WaitUntil    = "wait_until"

	Off    = "off"
	Warn   = "warn"
	Strict = "strict"

	maxShellGuardNotices = 3
	maxShellGuardSegment = 80
)

// Check names the tools that do better what a command does in the
// shell, and says whether mode refuses it for that. A command that cannot be
// read gets no notices: whether it may run is not decided here.
func Check(mode, command string) ([]string, bool) {
	normalized := strings.ToLower(strings.TrimSpace(mode))
	if normalized == Off {
		return nil, false
	}
	script, err := shell.Parse(shell.Sh, command)
	if err != nil {
		return nil, false
	}
	notices := shellGuardNotices(script)
	return notices, len(notices) > 0 && normalized == Strict
}

func shellGuardNotices(script *shell.Script) []string {
	notices := make([]string, 0, maxShellGuardNotices)
	if len(script.Calls) == 1 {
		if tool, ok := devToolFor(script.Calls[0]); ok {
			return append(notices, shellGuardNotice(script.Calls[0], tool))
		}
	}
	for _, call := range script.Calls {
		if len(notices) >= maxShellGuardNotices {
			break
		}
		if tool, ok := shellGuardTool(call); ok {
			notices = append(notices, shellGuardNotice(call, tool))
		}
	}
	return notices
}

func shellGuardNotice(call shell.Call, tool string) string {
	notice := "[shell-guard] `" + clipShellSegment(call.Text) + "`: use " + tool + " instead"
	if tool == RunScript {
		notice += ". Use short Go statements like b, err := os.ReadFile(\"a.go\"); fmt.Println(len(b), err). Read-only scripts read only paths inside the workspace. For Git, pass " + GitInspect + " inputs via os.Args[1:]."
	}
	return notice
}

func clipShellSegment(text string) string {
	runes := []rune(text)
	if len(runes) <= maxShellGuardSegment {
		return text
	}
	return string(runes[:maxShellGuardSegment]) + "…"
}

// writesFile says whether a call sends its output to a file.
func writesFile(call shell.Call) bool {
	return slices.ContainsFunc(call.Redirects, func(r shell.Redirect) bool {
		return r.Write && r.Text != "/dev/null" && !strings.EqualFold(r.Text, "nul") && !strings.EqualFold(r.Text, "$null")
	})
}

func callArgs(call shell.Call) []string {
	out := make([]string, len(call.Args))
	for i, arg := range call.Args {
		out[i] = arg.Text
	}
	return out
}

func shellGuardTool(call shell.Call) (string, bool) {
	if call.Name == "" || call.Open {
		return "", false
	}
	if shell.IsWaitCall(call) {
		return WaitUntil, true
	}
	argv0 := windowsAliasCommand(strings.ToLower(call.Name))
	args := callArgs(call)
	if strings.HasPrefix(argv0, "python") && pythonName.MatchString(argv0) && inlinePython(args, call.Given) && !referencesOutsideWorkspace(call) {
		return RunScript, true
	}
	switch argv0 {
	case "git", "go", "make", "task", "npm", "pnpm", "yarn", "cargo", "gofmt", "staticcheck", "golangci-lint", "echo", "printf":
		return "", false
	}
	switch argv0 {
	case "cat", "tee":
		if writesFile(call) || argv0 == "tee" && hasShellFileArg(args) {
			return Write, true
		}
		if argv0 == "cat" && !call.Piped && hasShellFileArg(args) {
			return ReadFile, true
		}
	case "head", "tail", "less", "more", "nl", "bat":
		if !call.Piped && hasShellFileArg(args) {
			return ReadFile, true
		}
	case "grep", "egrep", "fgrep":
		if !call.Piped && (hasShellShortFlag(args, 'r') || hasShellShortFlag(args, 'R') || hasShellFlag(args, "--recursive") || hasShellPathArg(args)) {
			return GrepSearch, true
		}
	case "rg", "ag", "ack":
		if !call.Piped {
			return GrepSearch, true
		}
	case "find", "fd", "tree":
		if argv0 == "find" && onlyMutatingFind(args) {
			return "", false
		}
		if argv0 == "tree" && call.Piped {
			return "", false
		}
		return GlobFiles, true
	case "ls":
		if hasShellShortFlag(args, 'R') || hasShellFlag(args, "--recursive") {
			return GlobFiles, true
		}
	case "sed":
		if hasShellFlag(args, "--in-place") || hasShellShortFlag(args, 'i') {
			return EditFile, true
		}
	case "awk":
		if hasShellShortFlag(args, 'i') && strings.Contains(strings.Join(args, " "), "inplace") {
			return EditFile, true
		}
	case "ruby", "node", "perl":
		flags := leadingShellFlags(args)
		if argv0 == "perl" && hasShellShortFlag(flags, 'i') {
			return EditFile, true
		}
		inline := hasShellShortFlag(flags, 'e')
		if argv0 == "node" {
			inline = inline || hasShellShortFlag(flags, 'p') || hasShellFlag(flags, "--eval") || hasShellFlag(flags, "--print")
		}
		if (inline || (len(args) > len(flags) && args[len(flags)] == "-" && call.Given)) && !referencesOutsideWorkspace(call) {
			return RunScript, true
		}
	case "get-content":
		if !call.Piped && hasShellFileArg(args) {
			return ReadFile, true
		}
	case "get-childitem":
		return GlobFiles, true
	case "select-string":
		if !call.Piped {
			return GrepSearch, true
		}
	case "set-content":
		return Write, true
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

func hasShellFlag(args []string, name string) bool {
	return slices.Contains(args, name)
}

var pythonName = regexp.MustCompile(`^python([23](\.[0-9]+)?)?(\.exe)?$`)

var outsideWorkspacePath = regexp.MustCompile("(?:^|[\\s'\"`])(?:/(?:home|tmp|var|etc|proc|sys|opt|usr|root|run|mnt|srv|Users)(?:/|[\\s'\"]|$)|[A-Za-z]:[\\\\/])")

var homePath = regexp.MustCompile("(?:^|[\\s'\"`])~/")

var parentBackslash = regexp.MustCompile("(?:^|[\\s'\"`/\\\\])\\.\\.\\\\")

var outsideWorkspaceEnv = []string{
	"%userprofile%", "%localappdata%", "%appdata%",
	"$env:userprofile", "$env:localappdata", "$env:appdata",
}

func referencesOutsideWorkspace(call shell.Call) bool {
	texts := make([]string, 0, len(call.Args)+len(call.Redirects)+1)
	for _, arg := range call.Args {
		texts = append(texts, arg.Text)
	}
	if call.Given {
		texts = append(texts, call.Input)
	}
	for _, r := range call.Redirects {
		texts = append(texts, r.Text)
	}
	for _, text := range texts {
		if homePath.MatchString(text) || strings.Contains(text, "$HOME") || strings.Contains(text, "${HOME}") || strings.Contains(text, "expanduser") || strings.Contains(text, "Path.home()") {
			return true
		}
		if strings.Contains(text, "../") || parentBackslash.MatchString(text) || outsideWorkspacePath.MatchString(text) {
			return true
		}
		lower := strings.ToLower(text)
		if slices.ContainsFunc(outsideWorkspaceEnv, func(marker string) bool { return strings.Contains(lower, marker) }) {
			return true
		}
	}
	return false
}

// Stop at the script or module. Its arguments and stdin belong to the project.
func inlinePython(args []string, given bool) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-":
			return given
		case arg == "--":
			return given && (i+1 == len(args) || args[i+1] == "-")
		case !strings.HasPrefix(arg, "-"):
			return false
		case arg == "--check-hash-based-pycs":
			i++
			continue
		case strings.HasPrefix(arg, "--"):
			continue
		}
	flags:
		for j := 1; j < len(arg); j++ {
			switch arg[j] {
			case 'm':
				return false
			case 'c':
				return true
			case 'W', 'X':
				if j+1 == len(arg) {
					i++
				}
				break flags
			}
		}
	}
	return given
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

func hasShellFileArg(args []string) bool {
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "-" || strings.HasPrefix(arg, "-") {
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
		command := strings.ToLower(args[index+1])
		if i := strings.LastIndexAny(command, `/\`); i >= 0 {
			command = command[i+1:]
		}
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
// inspection or a project check the tool can express exactly. Pipelines, compound
// commands and flags the tool lacks (-tags, --name-only) are left to bash.
func devToolFor(call shell.Call) (string, bool) {
	if call.Piped || call.Open || len(call.Args) == 0 || len(call.Redirects) > 0 {
		return "", false
	}
	argv0, args := call.Name, callArgs(call)
	switch argv0 {
	case "git":
		switch args[0] {
		case "status", "diff", "log", "show":
			return GitInspect, onlyFlags(args[1:], "--short", "-s", "--branch", "-b", "--cached", "--staged", "--stat", "--oneline", "-n", "--")
		}
	case "node":
		return ProjectCheck, len(args) == 1 && args[0] == "--test"
	case "go":
		switch args[0] {
		case "build", "vet", "test":
			return ProjectCheck, onlyFlags(args[1:], "-run", "-count=1", "-v", "-race")
		}
	case "golangci-lint":
		return ProjectCheck, len(args) > 0 && args[0] == "run" && onlyFlags(args[1:])
	case "gofmt":
		// Listing and diffing are what project_check fmt does; -w rewrites files.
		return ProjectCheck, onlyFlags(args, "-l", "-d") && slices.ContainsFunc(args, func(arg string) bool { return arg == "-l" || arg == "-d" })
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

func Detaches(command string) bool {
	script, err := shell.Parse(shell.Sh, command)
	if err != nil {
		return false
	}
	waits := slices.ContainsFunc(script.Calls, func(call shell.Call) bool { return call.Name == "wait" })
	return slices.ContainsFunc(script.Calls, func(call shell.Call) bool {
		return call.Detached || call.Name == "disown" || call.Background && !waits
	})
}
