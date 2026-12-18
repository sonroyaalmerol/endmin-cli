package remote

import (
	"cmp"
	"context"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"os"
	"path"
	"runtime"
	"slices"
	"strings"
	"time"
)

// Sudo modes a profile reports.
const (
	SudoRoot         = "root"         // the user is root and needs no sudo
	SudoPasswordless = "passwordless" // sudo runs without a password
	SudoPassword     = "password"     // sudo asks for the user's password
	SudoNone         = "none"         // sudo is not installed or not allowed
)

// Profile is what the executor learned about a target before running
// anything on it, so the model writes commands for what is really there.
type Profile struct {
	Target     string
	OS         string // linux, darwin, freebsd, windows, ...
	Release    string // such as "Ubuntu 24.04.1 LTS" or "Windows Server 2022 Datacenter"
	Arch       string
	User       string
	LoginShell string  // the shell ssh starts: bash, zsh, fish, cmd, powershell, ...
	Dialect    Dialect // the language commands are run in
	Sudo       string  // one of the Sudo constants; empty on Windows
	Tools      []string
	// Appliance is true for a firewall, router or switch: a system whose
	// configuration is generated from a store of its own.
	Appliance bool
}

// Platform is the kind of system a target is, which decides who works on it.
type Platform string

const (
	PlatformLinux   Platform = "linux" // and the other Unix systems
	PlatformWindows Platform = "windows"
	PlatformNetwork Platform = "network"
)

// Platform is the kind of system p describes.
func (p Profile) Platform() Platform {
	switch {
	case p.Dialect == PowerShell:
		return PlatformWindows
	case p.Appliance:
		return PlatformNetwork
	}
	return PlatformLinux
}

// Summary is the profile in one line, as the model sees it.
func (p Profile) Summary() string {
	var b base.TextBuffer
	b.Add(p.Target + ": ")
	if p.Release != "" {
		b.Add(p.Release + " ")
	}
	b.Addf("(%s %s)", p.OS, p.Arch)
	if p.Appliance {
		b.Add(", a network appliance")
	}
	if p.User != "" {
		b.Add(", user " + p.User)
	}
	if p.LoginShell != "" {
		b.Add(", login shell " + p.LoginShell)
	}
	b.Add(". Commands run in " + p.Dialect.Name())
	if p.Dialect == Sh && p.LoginShell != "" && !slices.Contains([]string{"sh", "dash", "ash"}, p.LoginShell) {
		b.Add(", not " + p.LoginShell)
	}
	b.Add(".")
	switch p.Sudo {
	case SudoRoot:
		b.Add(" Already root.")
	case SudoPasswordless:
		b.Add(" sudo needs no password.")
	case SudoPassword:
		b.Add(" sudo needs a password; the harness asks the user for it.")
	case SudoNone:
		b.Add(" No sudo.")
	}
	if len(p.Tools) > 0 {
		b.Add(" Installed: " + strings.Join(p.Tools, " ") + ".")
	} else {
		b.Add(" None of the usual admin tools were found.")
	}
	return b.String()
}

// probedTools are the programs a profile reports when installed.
var probedTools = []string{
	"systemctl", "journalctl", "service", "docker", "podman", "kubectl", "helm", "argocd", "flux", "kustomize", "crictl", "k3s",
	"nginx", "apachectl", "haproxy", "caddy", "psql", "mysql", "redis-cli", "git", "curl", "wget",
	"ss", "netstat", "ip", "iptables", "nft", "ufw", "firewall-cmd", "apt", "dnf", "yum", "apk", "pacman", "zypper",
	"pfctl", "sockstat", "ifconfig", "sysrc", "pkg", "configctl", "pluginctl", "uci", "vtysh", "nv",
	"terraform", "ansible", "aws", "gcloud", "az", "zfs", "lvm", "mdadm", "jq",
}

// probeMarker prefixes the line the shell probe prints.
const probeMarker = "endmin-probe:"

// shellProbe is sent as the ssh command itself, so the login shell reads
// it. It prints differently in each family:
//
//	POSIX shells, fish, csh:  endmin-probe:%OS%:/usr/bin/fish
//	cmd.exe:                  endmin-probe:Windows_NT:$SHELL
//	PowerShell:               endmin-probe:%OS%:
const shellProbe = `echo ` + probeMarker + `%OS%:$SHELL`

// shFacts and psFacts print key=value lines describing the target.
var shFacts = `echo "os=$(uname -s | tr 'A-Z' 'a-z')"
echo "arch=$(uname -m)"
echo "user=$(id -un 2>/dev/null || whoami)"
ID=
if command -v opnsense-version >/dev/null 2>&1; then echo "release=$(opnsense-version) on $(uname -sr)"; elif [ -r /etc/os-release ]; then . /etc/os-release; echo "release=$PRETTY_NAME"; elif command -v sw_vers >/dev/null 2>&1; then echo "release=macOS $(sw_vers -productVersion)"; else echo "release=$(uname -sr)"; fi
if [ "$(id -u)" = 0 ]; then echo sudo=root; elif ! command -v sudo >/dev/null 2>&1; then echo sudo=none; elif sudo -n true 2>/dev/null; then echo sudo=passwordless; elif sudo -n -l >/dev/null 2>&1 || sudo -n true 2>&1 | grep -qi password; then echo sudo=password; else echo sudo=none; fi
case "$ID" in openwrt|vyos|cumulus-linux) appliance=yes;; *) appliance=no;; esac
if command -v opnsense-version >/dev/null 2>&1 || [ -e /usr/local/sbin/pfSsh.php ] || [ -d /opt/vyatta ] || [ -d /etc/sonic ]; then appliance=yes; fi
echo "appliance=$appliance"
printf 'tools='; for t in ` + strings.Join(probedTools, " ") + `; do command -v "$t" >/dev/null 2>&1 && printf '%s ' "$t"; done; echo`

var psFacts = `'os=windows'
'arch=' + $env:PROCESSOR_ARCHITECTURE
'user=' + $env:USERNAME
'release=' + (Get-CimInstance Win32_OperatingSystem).Caption
'tools=' + ((@('kubectl','helm','docker','podman','git','curl.exe','ssh','terraform','az','aws','gcloud','choco','winget','wsl') | Where-Object { Get-Command $_ -ErrorAction SilentlyContinue }) -join ' ')`

// Profile probes target once per session and caches what it found.
func (e *Executor) Profile(ctx context.Context, target Target) (Profile, error) {
	auth := e.state(target)
	auth.mu.Lock()
	defer auth.mu.Unlock()
	if auth.profile != nil {
		return *auth.profile, nil
	}
	profile, err := e.probe(ctx, target)
	if err != nil {
		return Profile{}, err
	}
	auth.profile = &profile
	return profile, nil
}

func (e *Executor) probe(ctx context.Context, target Target) (Profile, error) {
	profile := Profile{Target: target.String()}
	candidates := []Dialect{Sh, PowerShell}
	if target.Host == "" {
		goos := cmp.Or(e.LocalOS, runtime.GOOS)
		profile.LoginShell = localLoginShell(goos)
		candidates = []Dialect{Sh}
		if goos == "windows" {
			candidates = []Dialect{PowerShell}
		}
	} else {
		result, err := e.exchange(ctx, target, shellProbe, "", probeTimeout)
		if err != nil {
			return Profile{}, err
		}
		if result.Code == 255 {
			return Profile{}, fmt.Errorf("remote: cannot reach %s: %s", target, lastLine(result.Stderr))
		}
		shell, dialect, known := parseShellProbe(result.Stdout)
		profile.LoginShell = shell
		if known {
			candidates = []Dialect{dialect}
		}
	}
	var failures []string
	for _, dialect := range candidates {
		facts, err := e.runScript(ctx, target, dialect, dialect.factsScript(), probeTimeout)
		if err != nil {
			return Profile{}, err
		}
		if parseFacts(&profile, facts.Stdout) {
			profile.Dialect = dialect
			if profile.LoginShell == "" && dialect == PowerShell {
				profile.LoginShell = "powershell"
			}
			return profile, nil
		}
		failures = append(failures, fmt.Sprintf("%s: %s", dialect.Name(), firstLine(facts.Stderr+facts.Stdout)))
	}
	return Profile{}, fmt.Errorf("remote: %s runs neither POSIX sh nor PowerShell (%s)", target, strings.Join(failures, "; "))
}

const probeTimeout = 30 * time.Second

func (d Dialect) factsScript() string {
	if d == PowerShell {
		return d.script(nil, "", psFacts)
	}
	return d.script(nil, "", shFacts)
}

// parseShellProbe reads the login shell from the probe's output; known is
// false when the output does not settle which dialect to use.
func parseShellProbe(stdout string) (shell string, dialect Dialect, known bool) {
	for line := range strings.SplitSeq(stdout, "\n") {
		line = strings.TrimSpace(line)
		rest, ok := strings.CutPrefix(line, probeMarker)
		if !ok {
			continue
		}
		osPart, shellPart, _ := strings.Cut(rest, ":")
		switch {
		case osPart == "Windows_NT":
			return "cmd", PowerShell, true
		case shellPart == "":
			// PowerShell, or a Unix shell with SHELL unset: the facts
			// scripts tell them apart.
			return "", "", false
		default:
			return path.Base(strings.TrimSuffix(strings.TrimSuffix(shellPart, ".exe"), "/")), Sh, true
		}
	}
	return "", "", false
}

// parseFacts fills profile from key=value lines and says whether they came
// from a script that really ran.
func parseFacts(profile *Profile, stdout string) bool {
	seen := false
	for line := range strings.SplitSeq(stdout, "\n") {
		key, value, ok := strings.Cut(strings.TrimRight(line, "\r"), "=")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch key {
		case "os":
			profile.OS, seen = value, value != ""
		case "arch":
			profile.Arch = strings.ToLower(value)
		case "user":
			profile.User = value
		case "release":
			profile.Release = value
		case "sudo":
			profile.Sudo = value
		case "appliance":
			profile.Appliance = value == "yes"
		case "tools":
			profile.Tools = strings.Fields(value)
		}
	}
	return seen
}

func localLoginShell(goos string) string {
	if goos == "windows" {
		return "powershell"
	}
	if shell := os.Getenv("SHELL"); shell != "" {
		return path.Base(shell)
	}
	return "sh"
}

// firstLine trims the text and the line and returns "no output" when empty,
// unlike base.FirstLine.
func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	if line == "" {
		return "no output"
	}
	return line
}
