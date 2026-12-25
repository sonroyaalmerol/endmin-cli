package opstools

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// ManualName is the manual lookup tool.
const ManualName = "ops_manual"

const (
	manualHeadLines = 200
	topicContext    = 2
	maxTopicLines   = 160
	// notInstalled is the exit code the manual scripts use when the program
	// is missing.
	notInstalled = 3
)

var commandWord = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)

// badUsage matches the errors programs print for flags they do not have.
var badUsage = regexp.MustCompile(`(?i)unknown (option|flag|command|shorthand)|unrecognized (option|arguments?)|invalid option|illegal option|no such option|flag provided but not defined|is not recognized as|parameter cannot be found`)

var manualDescription = prompt.New("tools/opstools/manual/description", "Read the manual of a command as installed on a target: man, --help or git help on Unix-like hosts, Get-Help or /? on Windows. "+
	"Versions differ between hosts, so look up every flag and subcommand you are not certain of on that target before using it; "+
	"{{tool \"ops_exec\"}} refuses changes whose programs were not looked up on their target, except local workspace executables invoked by path. Give topic to get only the lines about a flag or word.")

var manualSpec = adapter.Register(adapter.ToolSpec{
	Name:          ManualName,
	ExecutionMode: adapter.ExecutionParallel,
	Label:         "Read a command's manual",
	Description:   manualDescription.Text(),
	Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["command"],"properties":{` + targetProperty + `,` +
		`"command":{"type":"string","description":"The program and up to two subcommands, such as \"ss\", \"kubectl rollout\" or \"Get-Service\""},` +
		`"topic":{"type":"string","description":"A flag or word to find, such as --since or restart"}}}`),
})

func (k *kit) manual() toolkit.Tool {
	return toolkit.Tool{
		Spec: manualSpec,
		Run: func(ctx context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			var args struct {
				Target  string `json:"target"`
				Command string `json:"command"`
				Topic   string `json:"topic"`
			}
			if err := toolkit.Decode(params, &args); err != nil {
				return toolkit.Fail("%v", err), nil
			}
			words := strings.Fields(args.Command)
			if len(words) == 0 || len(words) > 3 {
				return toolkit.Fail("give a program and at most two subcommands"), nil
			}
			for _, word := range words {
				if !commandWord.MatchString(word) {
					return toolkit.Fail("%q is not a command name", word), nil
				}
			}
			target, profile, intro, err := k.target(ctx, args.Target)
			if err != nil {
				return toolkit.Fail("%v", err), nil
			}
			result, err := k.deps.Exec.Run(ctx, target, manualScript(profile.Dialect, words), 60*time.Second)
			if err != nil {
				return toolkit.Fail("%s%v", intro, err), nil
			}
			if result.Code == notInstalled {
				return toolkit.Fail("%s%s is not installed on %s", intro, words[0], target), nil
			}
			text := strings.TrimSpace(result.Stdout)
			if result.Code != 0 || text == "" {
				// Asking again cannot help, so this counts as looked up.
				k.consult(target, profile.Dialect, words[0])
				return toolkit.Text(fmt.Sprintf("%s%s has no manual or help text on %s. Use only forms you can confirm another way, such as web_search for this OS and version.", intro, args.Command, target)), nil
			}
			k.consult(target, profile.Dialect, words[0])
			return toolkit.Text(intro + excerpt(text, args.Topic)), nil
		},
	}
}

// manualScript prints the best documentation the target has for words.
func manualScript(dialect remote.Dialect, words []string) string {
	if dialect == remote.PowerShell {
		program := dialect.Quote(words[0])
		rest := ""
		for _, word := range words[1:] {
			rest += " " + dialect.Quote(word)
		}
		return fmt.Sprintf(`$c = Get-Command %s -ErrorAction SilentlyContinue
if (-not $c) { exit %d }
if ($c.CommandType -in 'Cmdlet','Function','Alias' -and -not '%s') { Get-Help %s -Full | Out-String -Width 120; exit 0 }
$o = & %s%s /? 2>&1 | Out-String
if ($o -notmatch '(?i)usage|syntax|options|parameters') { $o = & %s%s --help 2>&1 | Out-String }
$o`, program, notInstalled, strings.Join(words[1:], ""), program, program, rest, program, rest)
	}
	quoted := remote.Sh.Command(words...)
	program := remote.Quote(words[0])
	script := `export MANPAGER=cat MANWIDTH=110 PAGER=cat
command -v ` + program + ` >/dev/null 2>&1 || exit ` + fmt.Sprint(notInstalled) + `
show() { out=$("$@" 2>&1); code=$?; case "$out" in "") return 1;; esac
  if [ $code = 0 ] || printf '%s' "$out" | grep -qiE 'usage|options|synopsis|commands'; then printf '%s\n' "$out"; exit 0; fi; return 1; }
strip() { if command -v col >/dev/null 2>&1; then col -bx; else cat; fi; }
`
	if len(words) == 1 {
		script += `if command -v man >/dev/null 2>&1; then out=$(man ` + program + ` 2>/dev/null | strip); [ -n "$out" ] && { printf '%s\n' "$out"; exit 0; }; fi
`
	} else if words[0] == "git" {
		script += `out=$(git help ` + remote.Quote(words[1]) + ` 2>/dev/null | strip); [ -n "$out" ] && { printf '%s\n' "$out"; exit 0; }
`
	}
	script += `show ` + quoted + ` --help
show ` + quoted + ` -h
exit 1`
	return script
}

// excerpt is the manual's start, or with a topic, the lines that mention it
// with a little context.
func excerpt(text, topic string) string {
	lines := strings.Split(text, "\n")
	if topic = strings.TrimSpace(topic); topic == "" {
		if len(lines) <= manualHeadLines {
			return text
		}
		return strings.Join(lines[:manualHeadLines], "\n") +
			fmt.Sprintf("\n… %d more lines; ask again with a topic to find a flag or word", len(lines)-manualHeadLines)
	}
	needle := strings.ToLower(topic)
	keep := make([]bool, len(lines))
	matches := 0
	for i, line := range lines {
		if strings.Contains(strings.ToLower(line), needle) {
			matches++
			for j := max(i-topicContext, 0); j <= min(i+topicContext, len(lines)-1); j++ {
				keep[j] = true
			}
		}
	}
	if matches == 0 {
		head := lines[:min(len(lines), 30)]
		return fmt.Sprintf("No line of the manual mentions %q, so this version likely has no such flag or subcommand. Its start:\n%s", topic, strings.Join(head, "\n"))
	}
	var out []string
	last := -2
	for i, kept := range keep {
		if !kept {
			continue
		}
		if i != last+1 && len(out) > 0 {
			out = append(out, "…")
		}
		out = append(out, lines[i])
		last = i
		if len(out) >= maxTopicLines {
			out = append(out, "… more matches; narrow the topic")
			break
		}
	}
	return fmt.Sprintf("%d lines mention %q:\n%s", matches, topic, strings.Join(out, "\n"))
}

// consult records that the manual of program was read on target.
func (k *kit) consult(target remote.Target, dialect remote.Dialect, program string) {
	k.consulted.mu.Lock()
	defer k.consulted.mu.Unlock()
	k.consulted.read[manualKey(target, dialect, program)] = true
}

// Consulted says whether the manual of program was read on target in this
// session.
func (k *kit) Consulted(target remote.Target, dialect remote.Dialect, program string) bool {
	k.consulted.mu.Lock()
	defer k.consulted.mu.Unlock()
	return k.consulted.read[manualKey(target, dialect, program)]
}

func manualKey(target remote.Target, dialect remote.Dialect, program string) string {
	if dialect == remote.PowerShell {
		program = strings.TrimSuffix(strings.ToLower(program), ".exe")
	}
	return target.String() + "\x00" + program
}
