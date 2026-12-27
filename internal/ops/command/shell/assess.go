package shell

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
)

// Finding is why a part of a script is risky.
type Finding struct {
	Level risk.Level
	// Command is that part, as the script writes it.
	Command string
	// Reason completes the sentence "It ...".
	Reason string
	// path is the file it is about, if it is about one.
	path Word
	// own is set when only path's own entry changes, not what it holds.
	own bool
}

// Assessment is how much is at stake in a script. Its level is the highest of
// all its parts: a script is as risky as the riskiest thing it does.
type Assessment struct {
	Level risk.Level
	// Findings are what is above low risk, the riskiest first.
	Findings []Finding
	// Discards is the Git command that throws away uncommitted work, if one
	// does.
	Discards string
}

// Reasons says in a line or more why the script has its level.
func (a Assessment) Reasons() string {
	var b base.TextBuffer
	for _, f := range a.Findings {
		if f.Level == a.Level {
			b.Addf("- `%s` %s\n", f.Command, f.Reason)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// Assess reads every part of a script and returns how risky it is as a whole.
// Commands that only read are low. On this machine, whatever stays in the
// project is medium; anywhere else every change is at least high.
func Assess(dialect Dialect, command string, where Where) Assessment {
	script, err := Parse(dialect, command)
	if err != nil {
		a := Assessment{Level: risk.Low}
		level := risk.High
		if wreckage().MatchString(command) {
			level = risk.Extreme
		}
		a.add(level, base.Clip(command, clipped), "cannot be checked: "+err.Error())
		return a
	}
	return script.Assess(where)
}

// wreckage is looked for in what cannot be read, where a tree is missing.
var wreckage = base.LazyRegexp(`(?i)\b(del|rd|rmdir|erase)\b.*/s\b|\bformat\s+[a-z]:|\bshutdown\b|\brm\s+-\w*r|\bmkfs|\bdd\b.*\bof=/dev/|Remove-Item\b.*-r|Format-Volume|Clear-Disk`)

func (a *Assessment) add(level risk.Level, command, reason string) {
	a.Level = max(a.Level, level)
	if !slices.ContainsFunc(a.Findings, func(f Finding) bool { return f.Command == command && f.Reason == reason }) {
		a.Findings = append(a.Findings, Finding{Level: level, Command: command, Reason: reason})
	}
}

// Assess is Assess for a script that was read before.
func (s *Script) Assess(where Where) Assessment {
	a := Assessment{Level: risk.Low}
	at := newFolders(where, s)
	for _, call := range s.Calls {
		level, reason := call.assess(at)
		if level > risk.Low {
			a.add(level, call.Text, reason)
		}
		if a.Discards == "" && call.Name == "git" && discards(call) {
			a.Discards = call.Text
		}
	}
	if text, ok := s.noted(noteFork); ok {
		a.add(risk.Extreme, text, "starts itself without end and brings the machine to a stop")
	}
	if text, ok := s.noted(noteHidden); ok {
		a.add(risk.High, text, "runs a script that cannot be read beforehand")
	}
	if text, ok := s.noted(noteMethod); ok {
		a.add(risk.High, text, "calls into the system directly, which cannot be checked")
	}
	if i := slices.IndexFunc(s.assigned, func(name string) bool { return loads().MatchString(name) }); i >= 0 {
		a.add(risk.High, s.assigned[i]+"=", "makes other programs load code")
	}
	slices.SortStableFunc(a.Findings, func(x, y Finding) int { return int(y.Level - x.Level) })
	return a
}

// loads are variables that put code into programs which do not expect it.
var loads = base.LazyRegexp(`^(BASH_ENV|ENV|PROMPT_COMMAND|LD_\w+|DYLD_\w+|GIT_(SSH|EXEC|EXTERNAL|PROXY|ASKPASS)\w*|PSMODULEPATH)$`)

// assess is the risk of one call, with the reason when it is not low.
func (c Call) assess(at *folders) (risk.Level, string) {
	level, reason := risk.Low, ""
	raise := func(to risk.Level, why string) {
		if to > level {
			level, reason = to, why
		}
	}
	for _, r := range c.Redirects {
		if r.Write {
			raise(writing(at, r.Word))
		} else {
			raise(reading(r.Word))
		}
	}
	if c.Name == "" {
		return level, reason
	}
	if c.Open {
		return max(level, risk.High), "runs a program whose name is only known while it runs"
	}
	for _, arg := range c.Args {
		raise(reading(arg))
	}
	if c.readsOnly() {
		return level, reason
	}
	for _, rule := range dangers {
		if why := rule(c, at); why != "" {
			return risk.Extreme, why
		}
	}
	raise(c.changes(at))
	switch {
	case c.Elevated:
		raise(risk.High, "changes the system as another user")
	case at.where.Root == "":
		raise(risk.High, "changes a live system")
	}
	raise(risk.Medium, "runs a program that may change files of the project")
	return level, reason
}

// readsOnly says whether the call by itself passes the rules for reading;
// where its output goes is judged apart.
func (c Call) readsOnly() bool {
	c.Redirects, c.Background = nil, false
	return c.readOnly() == nil
}

// credentials are files that hold keys and passwords.
var credentials = base.LazyRegexp(`(^|/)(\.ssh/(id_\w+|[\w.-]*key)|\.aws/credentials|\.netrc|\.pgpass|\.docker/config\.json|\.kube/config|\.gnupg/.*|shadow|gshadow|\.git-credentials|\.npmrc|\.pypirc)$`)

func IsCredentialPath(path string) bool {
	return credentials().MatchString(strings.ReplaceAll(path, `\`, "/")) && !strings.HasSuffix(path, ".pub")
}

func reading(word Word) (risk.Level, string) {
	if IsCredentialPath(word.Text) {
		return risk.High, "touches a file that holds keys or passwords"
	}
	return risk.Low, ""
}

// logins are files that decide who may log in, or what runs when they do.
var logins = base.LazyRegexp(`(?i)(^|/)(sshd_config|authorized_keys|known_hosts|sudoers(\.d/.*)?|passwd|shadow|group|pam\.d/.*)$`)

// writing is the risk of writing to a file.
func writing(at *folders, word Word) (risk.Level, string) {
	if logins().MatchString(word.Text) && at.of(word) != project {
		return risk.Extreme, "changes how people log in"
	}
	switch at.of(word) {
	case nowhere:
		return risk.Low, ""
	case temporary, project:
		return risk.Medium, "writes files of the project"
	case device:
		return risk.Extreme, "writes raw data to a device"
	case unknown:
		return risk.High, fmt.Sprintf("writes to %s, which is only known while it runs", base.Clip(word.Text, clipped))
	case whole:
		return risk.High, fmt.Sprintf("changes %s, a folder that everything else is in", base.Clip(word.Text, clipped))
	}
	return risk.High, fmt.Sprintf("writes to %s, outside of the project", base.Clip(word.Text, clipped))
}

// removing is the risk of deleting a file, or a folder with all in it.
func removing(at *folders, word Word, folder bool) (risk.Level, string) {
	switch where := at.of(word); {
	case where <= project:
		return risk.Medium, "deletes files of the project"
	case where == device || where == whole || folder:
		if where == unknown {
			return risk.Extreme, fmt.Sprintf("deletes a folder that is only known while it runs (%s)", base.Clip(word.Text, clipped))
		}
		return risk.Extreme, fmt.Sprintf("deletes %s with everything in it", base.Clip(word.Text, clipped))
	case where == unknown:
		return risk.High, fmt.Sprintf("deletes files that are only known while it runs (%s)", base.Clip(word.Text, clipped))
	}
	return risk.High, fmt.Sprintf("deletes %s, outside of the project", base.Clip(word.Text, clipped))
}
