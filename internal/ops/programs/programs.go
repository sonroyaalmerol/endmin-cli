// Package programs knows how to install the programs endmin runs, such as
// git, with whatever package manager a machine has: the ones of the Linux
// distributions, Homebrew and MacPorts, winget, scoop and Chocolatey, and
// pkg on FreeBSD. It only says how; asking and running are up to the caller.
package programs

import (
	"cmp"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
)

// Machine is what decides how something is installed.
type Machine struct {
	OS string
	// Has says whether a program is there to run.
	Has func(program string) bool
	// Root says this process may change the system itself: it runs as root, or
	// elevated on Windows.
	Root bool
	// Desktop says someone sits at it, whom the system can show a dialog.
	Desktop bool
	// Immutable says the system's own packages cannot be changed while it
	// runs, as on Fedora Silverblue.
	Immutable bool
}

// Here is this machine.
func Here() Machine {
	_, err := os.Stat("/run/ostree-booted")
	return Machine{OS: runtime.GOOS, Root: elevated(), Desktop: desktop(runtime.GOOS, os.Getenv), Immutable: err == nil, Has: func(program string) bool {
		_, err := exec.LookPath(program)
		return err == nil
	}}
}

// desktop says whether a dialog would be seen by who uses endmin.
func desktop(goos string, env func(string) string) bool {
	switch {
	case env("SSH_CONNECTION") != "" || env("SSH_TTY") != "":
		return false
	case goos == "windows" || goos == "darwin":
		return true
	}
	return env("DISPLAY") != "" || env("WAYLAND_DISPLAY") != ""
}

// manager is a package manager: the program that shows it is there, and how
// it installs a package without asking questions of its own.
type manager struct {
	name    string
	os      []string
	install []string // the package follows
	// refresh comes first where nothing is known of packages until it ran,
	// as in a container.
	refresh string
	// root says it takes administrator rights.
	root bool
	// system says it changes the system's own packages.
	system bool
}

const wingetCommand = "winget"

// managers in the order they are preferred in.
var managers = []manager{
	{name: "apt-get", os: []string{"linux"}, install: []string{"apt-get", "install", "-y"}, refresh: "apt-get update", root: true, system: true},
	{name: "dnf", os: []string{"linux"}, install: []string{"dnf", "install", "-y"}, root: true, system: true},
	{name: "yum", os: []string{"linux"}, install: []string{"yum", "install", "-y"}, root: true, system: true},
	{name: "pacman", os: []string{"linux"}, install: []string{"pacman", "-S", "--needed", "--noconfirm"}, root: true, system: true},
	{name: "zypper", os: []string{"linux"}, install: []string{"zypper", "--non-interactive", "install"}, root: true, system: true},
	{name: "apk", os: []string{"linux"}, install: []string{"apk", "add"}, root: true, system: true},
	{name: "xbps-install", os: []string{"linux"}, install: []string{"xbps-install", "-Sy"}, root: true, system: true},
	{name: "brew", os: []string{"darwin", "linux"}, install: []string{"brew", "install"}},
	{name: "port", os: []string{"darwin"}, install: []string{"port", "-N", "install"}, root: true},
	{name: "nix", os: []string{"linux", "darwin"}, install: []string{"nix", "--extra-experimental-features", "nix-command flakes", "profile", "install"}},
	{name: "winget", os: []string{"windows"}, install: []string{"winget", "install", "--exact", "--accept-source-agreements", "--accept-package-agreements", "--disable-interactivity", "--id"}},
	{name: "scoop", os: []string{"windows"}, install: []string{"scoop", "install"}},
	{name: "choco", os: []string{"windows"}, install: []string{"choco", "install", "-y"}, root: true},
	{name: "pkg", os: []string{"freebsd"}, install: []string{"pkg", "install", "-y"}, root: true},
}

// Program is one that endmin or a project's checks run.
type Program struct {
	Name string
	// Page is where people get it by hand.
	Page string
	// packages names its package by manager; "" is every other manager's, and
	// "-" says one has none that brings a program of this name.
	packages map[string]string
	// module is the Go package that builds it, for where no package manager
	// has it or may be used without an administrator.
	module string
}

var all = []Program{
	{Name: "git", Page: "https://git-scm.com/downloads", packages: map[string]string{"": "git", "winget": "Git.Git"}},
	{Name: "ssh", Page: "https://www.openssh.com/portable.html", packages: map[string]string{"": "openssh", "apt-get": "openssh-client", "dnf": "openssh-clients", "yum": "openssh-clients", "zypper": "openssh-clients", "apk": "openssh-client", "winget": "Microsoft.OpenSSH.Preview", "pkg": "openssh-portable"}},
	{Name: "bash", Page: "https://www.gnu.org/software/bash/", packages: map[string]string{"": "bash", "winget": "Git.Git", "scoop": "git", "choco": "git"}},
	{Name: "go", Page: "https://go.dev/dl/", packages: map[string]string{"": "go", "apt-get": "golang-go", "dnf": "golang", "yum": "golang", "winget": "GoLang.Go", "choco": "golang"}},
	{Name: "golangci-lint", Page: "https://golangci-lint.run/docs/welcome/install/", module: "github.com/golangci/golangci-lint/v2/cmd/golangci-lint", packages: map[string]string{"pacman": "golangci-lint", "apk": "golangci-lint", "brew": "golangci-lint", "port": "golangci-lint", "nix": "golangci-lint", "winget": "GolangCI.golangci-lint", "scoop": "golangci-lint", "choco": "golangci-lint"}},
	{Name: "pytest", Page: "https://docs.pytest.org/", packages: map[string]string{"apt-get": "python3-pytest", "dnf": "python3-pytest", "pacman": "python-pytest", "apk": "py3-pytest", "nix": "python3Packages.pytest"}},
	{Name: "task", Page: "https://taskfile.dev/", module: "github.com/go-task/task/v3/cmd/task", packages: map[string]string{"brew": "go-task", "nix": "go-task", "winget": "Task.Task", "scoop": "task"}},
	{Name: "staticcheck", Page: "https://staticcheck.dev/docs/getting-started/", module: "honnef.co/go/tools/cmd/staticcheck", packages: map[string]string{"brew": "staticcheck"}},
	{Name: "govulncheck", Page: "https://go.dev/doc/security/vuln/", module: "golang.org/x/vuln/cmd/govulncheck", packages: map[string]string{"brew": "govulncheck"}},
	{Name: "goimports", Page: "https://pkg.go.dev/golang.org/x/tools/cmd/goimports", module: "golang.org/x/tools/cmd/goimports"},
	{Name: "gofumpt", Page: "https://github.com/mvdan/gofumpt", module: "mvdan.cc/gofumpt", packages: map[string]string{"brew": "gofumpt"}},
	{Name: "gosec", Page: "https://github.com/securego/gosec", module: "github.com/securego/gosec/v2/cmd/gosec", packages: map[string]string{"brew": "gosec"}},
	{Name: "goreleaser", Page: "https://goreleaser.com/install/", module: "github.com/goreleaser/goreleaser/v2", packages: map[string]string{"brew": "goreleaser", "scoop": "goreleaser"}},
	{Name: "jq", Page: "https://jqlang.org/download/", packages: map[string]string{"": "jq", "winget": "jqlang.jq"}},
	{Name: "rg", Page: "https://github.com/BurntSushi/ripgrep", packages: map[string]string{"": "ripgrep", "winget": "BurntSushi.ripgrep.MSVC"}},
	{Name: "node", Page: "https://nodejs.org/en/download", packages: nodePackages},
	{Name: "npm", Page: "https://nodejs.org/en/download", packages: npmPackages},
	{Name: "cargo", Page: "https://rustup.rs", packages: map[string]string{"": "cargo", "pacman": "rust", "brew": "rust", "port": "cargo", "winget": "Rustlang.Rustup", "scoop": "rustup", "choco": "rustup.install", "pkg": "rust"}},
	{Name: "make", Page: "https://www.gnu.org/software/make/", packages: map[string]string{"": "make", "brew": "-", "port": "-", "nix": "gnumake", "winget": "ezwinports.make", "pkg": "-"}},
	{Name: "xclip", Page: "https://github.com/astrand/xclip", packages: linuxOnly("xclip")},
	{Name: "wl-paste", Page: "https://github.com/bugaevc/wl-clipboard", packages: linuxOnly("wl-clipboard")},
}

var (
	nodePackages = map[string]string{"": "nodejs", "brew": "node", "port": "nodejs22", "winget": "OpenJS.NodeJS.LTS", "scoop": "nodejs-lts", "choco": "nodejs-lts", "pkg": "node"}
	npmPackages  = map[string]string{"": "npm", "xbps-install": "nodejs", "zypper": "npm-default", "brew": "node", "port": "npm10", "nix": "nodejs", "winget": "OpenJS.NodeJS.LTS", "scoop": "nodejs-lts", "choco": "nodejs-lts"}
)

func linuxOnly(name string) map[string]string {
	return map[string]string{"": name, "winget": "-", "scoop": "-", "choco": "-", "brew": "-", "port": "-"}
}

// Find is the program called name, with or without .exe.
func Find(name string) (Program, bool) {
	name = strings.TrimSuffix(strings.ToLower(name), ".exe")
	if name == "gofmt" {
		name = "go"
	}
	i := slices.IndexFunc(all, func(p Program) bool { return p.Name == name })
	if i < 0 {
		return Program{Name: name}, false
	}
	return all[i], true
}

// Elevation is how a command gets administrator rights.
type Elevation int

// The ways a system asks for administrator rights.
const (
	// Own needs none, or has them, or asks for them itself, as winget does.
	Own Elevation = iota
	// Sudo asks for a password in the terminal.
	Sudo
	// Polkit is the dialog of a Linux desktop.
	Polkit
	// UAC is the question Windows asks on a screen of its own.
	UAC
	// MacDialog is the password dialog of macOS.
	MacDialog
)

// Command installs something.
type Command struct {
	Argv      []string
	Elevation Elevation
}

// String is the command as a person reads it.
func (c Command) String() string {
	words := make([]string, len(c.Argv))
	for i, word := range c.Argv {
		if strings.ContainsAny(word, " \t;") {
			word = `"` + word + `"`
		}
		words[i] = word
	}
	text := strings.Join(words, " ")
	if c.Elevation == Sudo {
		return "sudo " + text
	}
	return text
}

// Asks says how the system will ask for administrator rights; empty when it
// does not.
func (c Command) Asks() string {
	switch c.Elevation {
	case Sudo:
		return "It needs administrator rights, so sudo may ask for your password."
	case Polkit:
		return "It needs administrator rights; your desktop asks for your password."
	case UAC:
		return "It needs administrator rights; Windows asks whether to allow it, and shows the install in a window of its own."
	case MacDialog:
		return "It needs administrator rights; macOS asks for your password."
	}
	if len(c.Argv) > 0 && c.Argv[0] == wingetCommand {
		return "Windows may ask whether to allow changes to this device."
	}
	return ""
}

// Run is what to run to have the command run with its rights.
func (c Command) Run() []string {
	switch c.Elevation {
	case Sudo:
		return append([]string{"sudo"}, c.Argv...)
	case Polkit:
		return append([]string{"pkexec"}, c.Argv...)
	case UAC:
		quoted := make([]string, len(c.Argv))
		for i, word := range c.Argv {
			quoted[i] = "'" + strings.ReplaceAll(word, "'", "''") + "'"
		}
		script := "$ErrorActionPreference = 'Stop'; $p = Start-Process -FilePath " + quoted[0] +
			" -ArgumentList " + strings.Join(quoted[1:], ",") + " -Verb RunAs -Wait -PassThru; exit $p.ExitCode"
		return []string{"powershell", "-NoProfile", "-NonInteractive", "-Command", script}
	case MacDialog:
		quoted := make([]string, len(c.Argv))
		for i, word := range c.Argv {
			quoted[i] = "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
		}
		script := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(strings.Join(quoted, " "))
		return []string{"osascript", "-e", `do shell script "` + script + `" with prompt "endmin wants to install a program." with administrator privileges`}
	}
	return c.Argv
}

// elevation is how a command gets administrator rights on m, if it can.
func (m Machine) elevation() (Elevation, bool) {
	switch {
	case m.Root:
		return Own, true
	case m.OS == "windows":
		return UAC, m.Desktop
	case m.OS == "darwin" && m.Desktop:
		return MacDialog, true
	case m.Has("sudo"):
		return Sudo, true
	case m.Desktop && m.Has("pkexec"):
		return Polkit, true
	}
	return Own, false
}

// Install is the command that installs the program on m; ok is false when it
// takes a human.
func (p Program) Install(m Machine) (Command, bool) {
	command, ok := p.managed(m)
	if p.module != "" && m.Has("go") && (!ok || command.Elevation != Own) {
		return Command{Argv: []string{"go", "install", p.module + "@latest"}}, true
	}
	return command, ok
}

func (p Program) managed(m Machine) (Command, bool) {
	for _, manager := range managers {
		if !slices.Contains(manager.os, m.OS) || !m.Has(manager.name) || manager.system && m.Immutable {
			continue
		}
		name := cmp.Or(p.packages[manager.name], p.packages[""])
		if name == "" || name == "-" {
			continue
		}
		if manager.name == "nix" {
			name = "nixpkgs#" + name
		}
		command := Command{Argv: append(slices.Clone(manager.install), name)}
		if manager.refresh != "" {
			command.Argv = []string{"sh", "-c", manager.refresh + "; " + strings.Join(command.Argv, " ")}
		}
		if manager.root {
			how, ok := m.elevation()
			if !ok {
				continue
			}
			command.Elevation = how
		}
		return command, true
	}
	if m.OS == "darwin" && p.Name == "git" {
		return Command{Argv: []string{"xcode-select", "--install"}}, true
	}
	return Command{}, false
}

// binDirs are where installers put programs that a process started before
// does not look in yet.
func binDirs(goos string, env func(string) string) []string {
	home := env("HOME")
	if goos == "windows" {
		home = env("USERPROFILE")
	}
	golang := []string{env("GOBIN"), filepath.Join(env("GOPATH"), "bin"), filepath.Join(home, "go", "bin")}
	if goos == "windows" {
		files, local := env("ProgramFiles"), env("LOCALAPPDATA")
		return append(golang,
			filepath.Join(files, "Git", "cmd"), filepath.Join(local, "Programs", "Git", "cmd"), filepath.Join(files, "Git", "bin"),
			filepath.Join(files, "OpenSSH"), filepath.Join(env("SystemRoot"), "System32", "OpenSSH"),
			filepath.Join(files, "nodejs"), filepath.Join(files, "Go", "bin"), filepath.Join(home, ".cargo", "bin"),
			filepath.Join(local, "Microsoft", "WinGet", "Links"), filepath.Join(home, "scoop", "shims"), filepath.Join(env("ProgramData"), "chocolatey", "bin"),
		)
	}
	return append(golang,
		"/opt/homebrew/bin", "/usr/local/bin", "/opt/local/bin", "/home/linuxbrew/.linuxbrew/bin",
		filepath.Join(home, ".nix-profile", "bin"), filepath.Join(home, ".cargo", "bin"), filepath.Join(home, ".local", "bin"),
	)
}

const pathEnv = "PATH"

var locateMu sync.Mutex

// Locate says whether name can be run. One that was installed where this
// process does not look yet is made findable, for it and all it starts.
func Locate(name string) bool {
	locateMu.Lock()
	defer locateMu.Unlock()
	if _, err := exec.LookPath(name); err == nil {
		return !stub(name)
	}
	for _, dir := range binDirs(runtime.GOOS, os.Getenv) {
		if !filepath.IsAbs(dir) {
			continue
		}
		if _, err := exec.LookPath(filepath.Join(dir, name)); err != nil {
			continue
		}
		if slices.ContainsFunc(filepath.SplitList(os.Getenv(pathEnv)), func(entry string) bool {
			return filepath.Clean(entry) == filepath.Clean(dir)
		}) {
			return true
		}
		return os.Setenv(pathEnv, os.Getenv(pathEnv)+string(os.PathListSeparator)+dir) == nil
	}
	return false
}

// stub says whether name is only Apple's placeholder, which offers to install
// the real one and fails.
func stub(name string) bool {
	if runtime.GOOS != "darwin" || name != "git" {
		return false
	}
	if path, err := exec.LookPath(name); err != nil || path != "/usr/bin/git" {
		return false
	}
	return exec.Command("xcode-select", "-p").Run() != nil
}
