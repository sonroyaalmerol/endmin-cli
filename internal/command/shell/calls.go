package readonly

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

// trivial are shell builtins and helpers whose use needs no manual.
var trivial = []string{"echo", "printf", "true", "false", "test", "[", "cd", "exit", "export", "set", "unset", "read", "sleep", ":", ".", "source", "local", "return", "write-output", "write-host"}

var separators = regexp.MustCompile(`&&|\|\||[;|&\n()]`)

// Programs lists the programs command runs, each once, in order: the first
// word of every simple command after sudo, timeout, nice and variable
// assignments, without its directory or .exe. It is best effort for
// commands Check would refuse, so it suits deciding which manuals a command
// depends on, not whether it is safe.
func Programs(command string, powershell bool) []string {
	var segments [][]string
	var err error
	if powershell {
		segments, err = parsePowerShell(command)
	} else {
		segments, err = parse(command)
	}
	if err != nil {
		segments = nil
		for _, part := range separators.Split(stripHeredocs(command), -1) {
			if fields := strings.Fields(part); len(fields) > 0 {
				segments = append(segments, fields)
			}
		}
	}
	var programs []string
	for _, words := range segments {
		words = skipAssignments(words)
		if unwrapped, err := unwrap(words); err == nil {
			words = unwrapped
		}
		if len(words) == 0 || strings.HasPrefix(words[0], "$") || strings.HasPrefix(words[0], "{{") {
			continue
		}
		name := path.Base(strings.ReplaceAll(words[0], `\`, "/"))
		if powershell {
			name = strings.TrimSuffix(strings.ToLower(name), ".exe")
		}
		if !slices.Contains(trivial, strings.ToLower(name)) && !slices.Contains(programs, name) {
			programs = append(programs, name)
		}
	}
	return programs
}

var heredoc = regexp.MustCompile(`<<-?\s*['"]?([A-Za-z_][A-Za-z0-9_]*)['"]?`)

// stripHeredocs removes the bodies of here-documents, which are data, not
// commands.
func stripHeredocs(command string) string {
	lines := strings.Split(command, "\n")
	var kept []string
	for i := 0; i < len(lines); i++ {
		kept = append(kept, lines[i])
		for _, m := range heredoc.FindAllStringSubmatch(lines[i], -1) {
			for i+1 < len(lines) && strings.TrimSpace(lines[i+1]) != m[1] {
				i++
			}
			i++ // the delimiter line
		}
	}
	return strings.Join(kept, "\n")
}
