package remote

import (
	"encoding/base64"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"strings"
)

// Dialect is the shell language commands for a target are written in.
type Dialect string

const (
	// Sh is POSIX sh: every Unix-like target, whatever its login shell.
	Sh Dialect = "sh"
	// PowerShell is Windows PowerShell: every Windows target, whether its
	// ssh login shell is cmd or PowerShell.
	PowerShell Dialect = "powershell"
)

// Name is how the dialect is described to the model.
func (d Dialect) Name() string {
	if d == PowerShell {
		return "Windows PowerShell"
	}
	return "POSIX sh"
}

// interpreter is the program that reads a script on its standard input.
func (d Dialect) interpreter() []string {
	if d == PowerShell {
		return []string{"powershell", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", "-"}
	}
	return []string{"sh", "-s"}
}

// Quote quotes one argument for the dialect while leaving {{secret:NAME}}
// placeholders where they still bind.
func (d Dialect) Quote(value string) string {
	if d == PowerShell {
		return psQuote(value)
	}
	return Quote(value)
}

// Command quotes a program and its arguments into one command line.
func (d Dialect) Command(args ...string) string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = d.Quote(arg)
	}
	line := strings.Join(quoted, " ")
	if d == PowerShell {
		// A quoted program name is a string to PowerShell until & runs it.
		return "& " + line
	}
	return line
}

// literal quotes value with no placeholder handling: for values the
// executor itself puts in a script.
func (d Dialect) literal(value string) string {
	if d == PowerShell {
		return "'" + strings.ReplaceAll(value, "'", "''") + "'"
	}
	return shellQuote(value)
}

// psQuote single-quotes value, or double-quotes it with $, " and ` escaped
// when it holds a placeholder, so the placeholder's variable expands.
func psQuote(value string) string {
	if !placeholderRegex.MatchString(value) {
		return "'" + strings.ReplaceAll(value, "'", "''") + "'"
	}
	var out base.TextBuffer
	out.Add(`"`)
	last := 0
	escape := strings.NewReplacer("`", "``", `"`, "`\"", "$", "`$")
	for _, m := range placeholderRegex.FindAllStringIndex(value, -1) {
		out.Add(escape.Replace(value[last:m[0]]))
		out.Add(value[m[0]:m[1]])
		last = m[1]
	}
	out.Add(escape.Replace(value[last:]))
	out.Add(`"`)
	return out.String()
}

const shPath = "PATH=\"${PATH:+$PATH:}/usr/local/sbin:/usr/local/bin:/usr/sbin:/sbin:/usr/bin:/bin\"; export PATH\n"

// script is what the interpreter reads: the secret bindings, the prelude
// and the command, set up so the command cannot read the rest of the input
// or wait for a person.
func (d Dialect) script(bound []binding, prelude, command string) string {
	if d == PowerShell {
		return psScript(bound, command)
	}
	var script base.TextBuffer
	script.Add("export LC_ALL=C TERM=dumb NO_COLOR=1 PAGER=cat SYSTEMD_PAGER=cat GIT_PAGER=cat\n")
	// A non-login shell often lacks the directories admin tools live in.
	script.Add(shPath)
	for _, b := range bound {
		script.Add(b.variable + "=" + shellQuote(b.value) + "\n")
	}
	if prelude != "" {
		script.Add(prelude + "\n")
	}
	script.Add("{\n" + command + "\n} </dev/null\n")
	return script.String()
}

// psScript sends the whole script as one base64 line: PowerShell reading
// -Command - runs its input line by line, so a multi-line command could be
// split, and a program the command starts could read the lines after it.
func psScript(bound []binding, command string) string {
	var body base.TextBuffer
	body.Add("$ProgressPreference = 'SilentlyContinue'\n")
	for _, b := range bound {
		body.Add("${" + b.variable + "} = " + PowerShell.literal(b.value) + "\n")
	}
	body.Add("$global:LASTEXITCODE = 0\n" + command + "\n")
	encoded := base64.StdEncoding.EncodeToString([]byte(body.String()))
	return "$endminScript = [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('" + encoded + "')); " +
		"& ([ScriptBlock]::Create($endminScript)); $endminOK = $?; " +
		"if ($LASTEXITCODE) { exit $LASTEXITCODE }; if (-not $endminOK) { exit 1 }; exit 0\n"
}

// escapeRune is the character that escapes the next one outside single
// quotes.
func (d Dialect) escapeRune() byte {
	if d == PowerShell {
		return '`'
	}
	return '\\'
}
