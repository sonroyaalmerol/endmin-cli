package shell

import (
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
)

// Where is the machine and folder a script runs in.
type Where struct {
	// Root is the project on this machine, whose files the user can get back
	// with /undo. Without one, as on another machine, no place is safe.
	Root string
}

// place says what is at stake at a path, from nothing to everything.
type place int

const (
	nowhere   place = iota // /dev/null and the terminal
	temporary              // a file in a temporary folder
	project                // a file in the project
	outside                // any other file
	unknown                // known only while the script runs
	whole                  // a home, the whole project, a folder of the system
	device                 // a disk or another device
)

// maxFolders bounds how many folders a script may be in at once.
const maxFolders = 8

// folders are those a script may be in at some point. A path is judged from
// each of them, since a cd may fail or end with its subshell.
type folders struct {
	where Where
	at    []string
	lost  bool // set after a cd to who knows where
}

func newFolders(where Where, script *Script) *folders {
	f := &folders{where: where}
	if where.Root != "" {
		f.where.Root = fspath.ResolveLenient(filepath.Clean(where.Root))
		f.at = []string{f.where.Root}
	}
	for _, call := range script.Calls {
		switch call.Name {
		case "cd", "pushd", "set-location", "push-location":
			f.move(call)
		}
	}
	return f
}

func (f *folders) move(call Call) {
	if f.where.Root == "" {
		return
	}
	i, ok := firstArgument(call.Args)
	if !ok || call.Args[i].Open || call.Args[i].Text == "-" || len(f.at) >= maxFolders {
		f.lost = true
		return
	}
	for _, from := range slices.Clone(f.at) {
		to, ok := f.resolve(from, call.Args[i].Text)
		if !ok {
			f.lost = true
			return
		}
		if !slices.Contains(f.at, to) {
			f.at = append(f.at, to)
		}
	}
}

var drive = base.LazyRegexp(`^[A-Za-z]:`)

// resolve returns the path a name means from a folder; false for one that
// begins with a variable or a home other than the user's.
func (f *folders) resolve(from, name string) (string, bool) {
	slashed := name
	if runtime.GOOS == "windows" || drive().MatchString(name) {
		slashed = strings.ReplaceAll(name, `\`, "/")
	}
	for _, variable := range []string{"~", "$HOME", "$home", "$env:USERPROFILE", "$Home"} {
		home := shellHome()
		if variable == "$env:USERPROFILE" {
			home = userHome()
		}
		if rest, ok := strings.CutPrefix(slashed, variable); ok && home != "" && (rest == "" || rest[0] == '/') {
			return filepath.Join(home, rest), true
		}
	}
	for _, variable := range []string{"$TMPDIR", "$env:TEMP", "$env:TMP", "$env:temp"} {
		if rest, ok := strings.CutPrefix(slashed, variable); ok && strings.HasPrefix(rest, "/") {
			return filepath.Join(os.TempDir(), rest), true
		}
	}
	if rest, ok := strings.CutPrefix(slashed, "$PWD"); ok && (rest == "" || rest[0] == '/') {
		return filepath.Join(from, rest), true
	}
	switch {
	case strings.HasPrefix(slashed, "$") || strings.HasPrefix(slashed, "~"):
		return "", false
	case strings.HasPrefix(slashed, "/") || drive().MatchString(slashed):
		return filepath.Clean(filepath.FromSlash(slashed)), true
	}
	return filepath.Join(from, filepath.FromSlash(slashed)), true
}

// onPath reports whether dir is a folder of this machine's PATH, whose
// programs the bare name runs anyway.
func (f *folders) onPath(dir string) bool {
	if f.where.Root == "" || !strings.ContainsAny(dir[:1], "/~$") && !drive().MatchString(dir) {
		return false
	}
	full, ok := f.resolve(f.where.Root, strings.TrimSuffix(dir, "/"))
	if !ok {
		return false
	}
	return slices.ContainsFunc(filepath.SplitList(os.Getenv("PATH")), func(entry string) bool {
		return filepath.IsAbs(entry) && fspath.Same(entry, full)
	})
}

// shellHome is the folder a shell expands ~ and $HOME to: HOME when set, as
// Git Bash sets it on Windows, else the user's profile.
func shellHome() string {
	if home := os.Getenv("HOME"); filepath.IsAbs(home) {
		return home
	}
	return userHome()
}

func userHome() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home
}

// of is the most that any meaning of a word puts at stake.
func (f *folders) of(word Word) place {
	name := word.Text
	switch {
	case name == "/dev/null" || name == "/dev/stdout" || name == "/dev/stderr" || name == "/dev/tty" || strings.HasPrefix(name, "/dev/fd/") || strings.EqualFold(name, "$null") || strings.EqualFold(name, "nul"):
		return nowhere
	case strings.HasPrefix(name, "/dev/shm/"):
		return temporary
	case strings.HasPrefix(name, "/dev/") || strings.HasPrefix(name, `\\.\`):
		return device
	case word.Open:
		return unknown
	}
	if f.where.Root == "" {
		return far(path.Clean(strings.ReplaceAll(name, `\`, "/")))
	}
	if f.lost && !filepath.IsAbs(name) && !strings.ContainsAny(name[:min(1, len(name))], "~$") {
		return unknown
	}
	most := nowhere
	for _, from := range f.at {
		full, ok := f.resolve(from, name)
		if !ok {
			return unknown
		}
		most = max(most, f.near(full))
	}
	return most
}

// near judges a path of this machine.
func (f *folders) near(full string) place {
	// A link in the project may lead anywhere.
	full = fspath.ResolveLenient(full)
	if rest, ok := fspath.Rel(f.where.Root, full); ok {
		if first, _, _ := strings.Cut(rest, "/"); rest == "" || rest == "*" || rest == ".*" || first == ".git" {
			return whole
		}
		return project
	}
	if _, above := fspath.Rel(full, f.where.Root); above {
		return whole
	}
	for _, home := range []string{shellHome(), userHome()} {
		if home == "" {
			continue
		}
		if rest, ok := fspath.Rel(fspath.ResolveLenient(home), full); ok {
			if rest == "" || rest == "*" || rest == ".*" {
				return whole
			}
			return outside
		}
	}
	for _, folder := range []string{os.TempDir(), "/tmp", "/var/tmp"} {
		if rest, ok := fspath.Rel(fspath.ResolveLenient(folder), full); ok && rest != "" && rest[0] != '*' {
			return temporary
		}
	}
	return far(filepath.ToSlash(full))
}

// far judges a path by its name alone.
func far(name string) place {
	if rest, ok := strings.CutPrefix(name, "/tmp/"); ok && rest != "" && rest[0] != '*' {
		return temporary
	}
	name = drive().ReplaceAllString(name, "")
	parts := strings.FieldsFunc(name, func(r rune) bool { return r == '/' })
	for len(parts) > 0 && strings.HasPrefix(parts[len(parts)-1], "*") {
		parts = parts[:len(parts)-1]
	}
	switch {
	case len(parts) == 0 || parts[0] == ".." || name == "." || len(parts) == 1 && (name[0] == '/' || strings.ContainsAny(parts[0][:1], "~$")):
		return whole
	case len(parts) == 2 && slices.Contains([]string{"home", "Users", "usr", "var"}, parts[0]):
		return whole
	}
	return outside
}

func (f *folders) workspaceProgram(c Call) bool {
	if f.where.Root == "" || c.Path == "" || c.Elevated {
		return false
	}
	name := c.Program
	if !filepath.IsAbs(name) {
		if f.lost || len(f.at) != 1 || !filepath.IsLocal(name) || strings.Contains(filepath.ToSlash(name), "/../") {
			return false
		}
		name = filepath.Join(f.where.Root, name)
	}
	resolved, err := filepath.EvalSymlinks(name)
	if err != nil || !fspath.Within(f.where.Root, resolved) {
		return false
	}
	info, err := os.Stat(resolved)
	return err == nil && info.Mode().IsRegular() && (info.Mode().Perm()&0111 != 0 || c.Dialect == PowerShell || (runtime.GOOS == "windows" && isWindowsExecutable(resolved)))
}

func isWindowsExecutable(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".exe", ".cmd", ".bat", ".ps1":
		return true
	}
	return false
}

// ReferencesSettings checks literal arguments and redirects from each possible working directory.
func (s *Script) ReferencesSettings(where Where, agentDir string) bool {
	file := filepath.Join(fspath.ResolveLenient(agentDir), "settings.db")
	at := newFolders(where, s)
	matches := func(arg string) bool {
		if strings.HasPrefix(arg, "-") {
			_, arg, _ = strings.Cut(arg, "=")
		}
		if arg == "" {
			return false
		}
		if rest, ok := strings.CutPrefix(arg, "$ENDMIN_DIR/"); ok {
			arg = filepath.Join(agentDir, rest)
		} else if rest, ok := strings.CutPrefix(arg, `$ENDMIN_DIR\`); ok {
			arg = filepath.Join(agentDir, rest)
		}
		for _, from := range at.at {
			name, ok := at.resolve(from, arg)
			if !ok {
				continue
			}
			resolved := fspath.ResolveLenient(name)
			base, _, hasDash := strings.Cut(filepath.Base(resolved), "-")
			if fspath.Same(resolved, file) || (hasDash && fspath.Same(filepath.Join(filepath.Dir(resolved), base), file)) {
				return true
			}
		}
		return false
	}
	for _, c := range s.Calls {
		for _, arg := range c.Args {
			if matches(arg.Text) {
				return true
			}
		}
		for _, redir := range c.Redirects {
			if matches(redir.Text) {
				return true
			}
		}
	}
	return false
}
