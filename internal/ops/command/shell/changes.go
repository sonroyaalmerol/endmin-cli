package shell

import (
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell/cmdrules"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
)

// fileChanges are what a call does to files, by the rules for where they are.
func (c Call) fileChanges(at *folders) []Finding {
	var out []Finding
	change := func(own bool, words ...Word) {
		for _, word := range words {
			if level, reason := writing(at, word); level > risk.Low {
				out = append(out, Finding{Level: level, Reason: reason, path: word, own: own})
			}
		}
	}
	write := func(words ...Word) { change(false, words...) }
	remove := func(folder bool, words ...Word) {
		for _, word := range words {
			level, reason := removing(at, word, folder)
			out = append(out, Finding{Level: level, Reason: reason, path: word})
		}
	}
	files := c.files()
	switch c.Name {
	case "rm", "unlink", "rmdir", "trash":
		remove(c.Name == "rm" && c.has("-r", "-R", "--recursive", "-d", "--dir"), files...)
	case "remove-item", "clear-content", "remove-itemproperty":
		remove(hasPowerShellFlag(c.words(), "-recurse"), files...)
	case "find", "fd", "fdfind":
		if !c.has("-delete") {
			break
		}
		places := 0
		for places < len(c.Args) && !strings.HasPrefix(c.Args[places].Text, "-") && c.Args[places].Text != "(" && c.Args[places].Text != "!" {
			places++
		}
		if places == 0 {
			remove(true, below(Word{Text: "."}))
		}
		for _, place := range c.Args[:places] {
			remove(true, below(place))
		}
	case "mv", "move-item", "rename-item", "rename":
		if len(files) > 1 {
			remove(false, files[:len(files)-1]...)
			write(files[len(files)-1])
		}
	case "cp", "install", "ln", "copy-item", "scp", "rsync":
		if c.Name == "rsync" && slices.ContainsFunc(c.words(), func(arg string) bool { return strings.HasPrefix(arg, "--delete") || arg == "--del" }) && len(files) > 0 {
			remove(true, files[len(files)-1])
		}
		if len(files) > 0 && !remotePath().MatchString(files[len(files)-1].Text) {
			write(files[len(files)-1])
		}
	case "mkdir", "touch":
		change(true, files...)
	case "tee", "truncate", "sponge", "patch", "mktemp", "set-content", "add-content", "out-file", "new-item", "tee-object", "set-item":
		write(files...)
	case "chmod", "chown", "chgrp", "setfacl", "chattr", "icacls", "takeown", "set-acl":
		if len(files) > 1 && c.Name != "icacls" && c.Name != "takeown" {
			files = files[1:]
		}
		for _, file := range files {
			if c.has("-R", "--recursive") && at.of(file) > project && at.of(file) != outside {
				out = append(out, Finding{Level: risk.Extreme, Reason: "changes permissions across the system"})
			}
		}
		modeOrOwner := c.Name == "chmod" || c.Name == "chown" || c.Name == "chgrp"
		change(modeOrOwner && !c.has("-R", "--recursive"), files...)
	case "sed", "perl", "awk", "gawk":
		if len(files) > 0 && slices.ContainsFunc(c.words(), func(arg string) bool { return strings.HasPrefix(arg, "-i") || strings.HasPrefix(arg, "--in-place") }) {
			write(files[min(1, len(files)-1):]...)
		}
	case "dd":
		for _, arg := range c.Args {
			if target, ok := strings.CutPrefix(arg.Text, "of="); ok {
				write(Word{Text: target, Open: arg.Open})
			}
		}
	case "tar", "unzip", "bsdtar", "7z":
		for i, arg := range c.Args {
			if (arg.Text == "-C" || arg.Text == "--directory" || arg.Text == "-d") && i+1 < len(c.Args) {
				write(c.Args[i+1])
			}
		}
	case "curl", "wget":
		for i, arg := range c.Args {
			if slices.Contains([]string{"-o", "--output", "-O", "--output-document", "-P", "--directory-prefix"}, arg.Text) && i+1 < len(c.Args) && (c.Name == "wget" || arg.Text != "-O") {
				write(c.Args[i+1])
			}
		}
	}
	return out
}

// files are the arguments that are no options. Those of PowerShell may come
// after a name, as in -Path x.
func (c Call) files() []Word {
	var out []Word
	for i := 0; i < len(c.Args); i++ {
		arg := c.Args[i]
		switch {
		case arg.Text == "--":
			return append(out, c.Args[i+1:]...)
		case arg.flag && !strings.HasPrefix(arg.Text, "-"):
			out = append(out, arg)
		case len(arg.Text) > 1 && arg.Text[0] == '-':
			if name, value, ok := strings.Cut(arg.Text, ":"); ok && c.Dialect == PowerShell && strings.Contains("-path -literalpath -destination -filepath", strings.ToLower(name)) {
				out = append(out, Word{Text: value, Open: arg.Open})
			}
			if c.Dialect == PowerShell && slices.Contains([]string{"-value", "-itemtype", "-encoding", "-filter", "-include", "-exclude", "-inputobject", "-type"}, strings.ToLower(arg.Text)) {
				i++
			}
		default:
			out = append(out, arg)
		}
	}
	return out
}

var remotePath = base.LazyRegexp(`^[\w.@-]+:`)

// live are programs whose changes reach systems that others use.
var live = map[string]string{
	"kubectl": "changes a live cluster", "oc": "changes a live cluster", "k": "changes a live cluster", "helm": "changes a live cluster",
	"argocd": "changes a live cluster", "flux": "changes a live cluster", "kustomize": "", "k3s": "changes a live cluster", "talosctl": "changes a live cluster",
	"terraform": "changes live infrastructure", "tofu": "changes live infrastructure", "terragrunt": "changes live infrastructure", "pulumi": "changes live infrastructure",
	"ansible": "changes other machines", "ansible-playbook": "changes other machines", "salt": "changes other machines", "puppet": "changes other machines",
	"aws": "changes cloud resources", "gcloud": "changes cloud resources", "az": "changes cloud resources", "gsutil": "changes cloud resources", "doctl": "changes cloud resources",
	"hcloud": "changes cloud resources", "flyctl": "changes a live service", "fly": "changes a live service", "heroku": "changes a live service", "vercel": "changes a live service", "netlify": "changes a live service", "wrangler": "changes a live service",
	"ssh": "runs commands on another machine, which are not checked here", "scp": "copies files to or from another machine", "sftp": "copies files to or from another machine", "telnet": "talks to another machine", "rclone": "copies files to or from another machine",
	"invoke-command": "runs commands on another machine, which are not checked here", "enter-pssession": "runs commands on another machine, which are not checked here",
	"twine": "publishes a package for others", "sendmail": "sends mail", "mail": "sends mail", "mutt": "sends mail", "send-mailmessage": "sends mail",
	"systemctl": "changes services of the system", "service": "changes services of the system", "rc-service": "changes services of the system", "sc": "changes services of the system", "launchctl": "changes services of the system",
	"iptables": "changes the firewall", "ip6tables": "changes the firewall", "nft": "changes the firewall", "ufw": "changes the firewall", "firewall-cmd": "changes the firewall", "pfctl": "changes the firewall",
	"ip": "changes the network", "ifconfig": "changes the network", "nmcli": "changes the network", "netsh": "changes the network", "route": "changes the network",
	"sysctl": "changes the kernel", "modprobe": "changes the kernel", "insmod": "changes the kernel", "rmmod": "changes the kernel",
	"mount": "changes what is mounted", "umount": "changes what is mounted", "swapoff": "changes what is mounted", "crontab": "changes what runs on a schedule", "at": "changes what runs on a schedule", "schtasks": "changes what runs on a schedule",
	"useradd": "changes the users of the system", "adduser": "changes the users of the system", "usermod": "changes the users of the system", "groupadd": "changes the users of the system", "groupmod": "changes the users of the system", "gpasswd": "changes the users of the system", "net": "changes the users of the system",
	"reg": "changes the registry", "chroot": "leaves the system that is checked", "nsenter": "leaves the system that is checked", "su": "opens a shell as another user", "sudo": "opens a shell as another user", "doas": "opens a shell as another user", "pkexec": "opens a shell as another user", "run0": "opens a shell as another user",
	"eval": "runs a script that is only known while it runs", "invoke-expression": "runs a script that is only known while it runs", "printenv": "prints all variables, which may hold secrets",
	"dconf": "changes the desktop", "gsettings": "changes the desktop", "update-alternatives": "changes the system", "hostnamectl": "changes the system", "timedatectl": "changes the system", "localectl": "changes the system",
}

// publishers are programs that publish with certain subcommands.
var publishers = map[string][]string{
	"npm": {"publish", "deprecate", "dist-tag", "access", "owner", "token"}, "pnpm": {"publish"}, "yarn": {"publish", "npm"}, "bun": {"publish"}, "cargo": {"publish", "owner"},
	"gem": {"push", "owner"}, "poetry": {"publish"}, "uv": {"publish"}, "hatch": {"publish"}, "flit": {"publish"}, "mvn": {"deploy", "release:perform"}, "gradle": {"publish"}, "gradlew": {"publish"},
	"docker": {"push", "login"}, "podman": {"push", "login"}, "nerdctl": {"push"}, "crane": {"push", "copy", "delete", "tag"}, "skopeo": {"copy", "delete", "sync"}, "goreleaser": {"release", "publish"},
	"dotnet": {"nuget"}, "nuget": {"push"}, "composer": {"publish"}, "mix": {"hex.publish"}, "vsce": {"publish"}, "ovsx": {"publish"},
}

// changes is the risk of a call that changes something, below what its
// dangers say.
func (c Call) changes(at *folders) (risk.Level, string) {
	level, reason := risk.Low, ""
	for _, change := range c.fileChanges(at) {
		if change.Level > level {
			level, reason = change.Level, change.Reason
		}
	}
	if level >= risk.High {
		return level, reason
	}
	high := ""
	switch why, isLive := live[c.Name]; {
	case isLive && why != "":
		high = why
	case c.sub(publishers[c.Name]...):
		high = "publishes something for others, or signs in to do so"
	case c.Name == "env":
		high = "shows all variables or sets some that make programs load code"
	case slices.Contains([]string{"source", ".", "bash", "sh", "zsh"}, c.Name) && c.Open:
		high = "runs a script that is only known while it runs"
	case interpreter(c) && c.Piped && c.Input == "":
		high = "runs whatever the command before it prints"
	case c.Name == "git":
		high = gitChanges(c)
	case c.Name == "gh" || c.Name == "glab":
		high = githubChanges(c)
	case c.Name == "curl" || c.Name == "wget" || c.Name == "http" || c.Name == "xh" || c.Name == "invoke-webrequest" || c.Name == "invoke-restmethod":
		high = sends(c)
	case c.Name == "rsync" && slices.ContainsFunc(c.files(), func(w Word) bool { return remotePath().MatchString(w.Text) }):
		high = "copies files to or from another machine"
	case (c.Name == "docker" || c.Name == "podman") && slices.ContainsFunc(c.words(), func(arg string) bool {
		return arg == "--privileged" || strings.HasPrefix(arg, "/:") || strings.Contains(arg, "docker.sock") || arg == "--pid=host"
	}):
		high = "gives a container the whole machine"
	case inlineCode(c) != "":
		high = inlineCode(c)
	case c.Dialect == PowerShell:
		high = cmdletChanges(c)
	}
	if high != "" {
		return risk.High, high
	}
	if c.Path != "" && !strings.HasPrefix(c.Path, "./") && !slices.Contains(systemPaths, c.Path) && !slices.Contains(goBins, c.Path) && !at.onPath(c.Path) {
		if at.of(Word{Text: c.Path + c.Name}) > project {
			return risk.High, "runs " + base.Clip(c.Path+c.Name, clipped) + ", a program from outside of the project"
		}
	}
	return level, reason
}

// gitChanges finds what others see, and settings of the whole account.
func gitChanges(c Call) string {
	args := gitSubcommand(c.words())
	if len(args) == 0 {
		return ""
	}
	if slices.ContainsFunc(c.words()[:len(c.Args)-len(args)], func(arg string) bool {
		return strings.Contains(strings.ToLower(arg), "command") || strings.Contains(arg, "=!") || strings.HasPrefix(strings.ToLower(arg), "core.") && strings.Contains(arg, "hook")
	}) {
		return "makes Git run another program"
	}
	switch args[0] {
	case "push", "send-email", "request-pull":
		return "publishes commits for others"
	case "config":
		if slices.Contains(args, "--global") || slices.Contains(args, "--system") {
			return "changes the Git settings of every project"
		}
	case "branch", "tag", "worktree", "update-ref", "remote":
		if (Call{Args: texts(args[1:])}).has("-D", "-d", "--delete", "--force", "-f") || len(args) > 1 && slices.Contains([]string{"remove", "rm", "prune"}, args[1]) {
			return "deletes a branch, a tag or a folder with its work"
		}
	}
	return ""
}

func githubChanges(c Call) string {
	pos := c.plain()
	if len(pos) > 1 && slices.Contains([]string{"view", "list", "status", "diff", "checks", "checkout", "clone", "download", "watch"}, pos[1]) || len(pos) > 0 && slices.Contains([]string{"status", "search", "version"}, pos[0]) {
		return ""
	}
	if len(pos) > 0 && pos[0] == "api" && !c.has("-X", "--method", "-f", "-F", "--field", "--raw-field", "--input") {
		return ""
	}
	return "changes something on the server that others see"
}

func sends(c Call) string {
	const why = "sends data to another system"
	switch c.Name {
	case "curl":
		for _, option := range cmdrules.CurlOptions(c.words()) {
			switch {
			case option.Name == "-X" || option.Name == "--request":
				if m := strings.ToUpper(option.Value); m != "GET" && m != "HEAD" {
					return why
				}
			case slices.Contains([]string{"-d", "-F", "-T", "-Q", "-K"}, option.Name):
				return why
			case strings.HasPrefix(option.Name, "--data") || strings.HasPrefix(option.Name, "--form") || option.Name == "--json" || option.Name == "--upload-file" || option.Name == "--config":
				return why
			}
		}
	case "wget":
		if slices.ContainsFunc(c.words(), func(arg string) bool {
			return strings.HasPrefix(arg, "--post") || strings.HasPrefix(arg, "--method") || strings.HasPrefix(arg, "--body")
		}) {
			return why
		}
	case "http", "xh":
		if len(c.plain()) > 1 {
			return why
		}
	default:
		if hasPowerShellFlag(c.words(), "-body", "-infile", "-form") || slices.ContainsFunc(c.words(), func(arg string) bool {
			return slices.Contains([]string{"post", "put", "patch", "delete"}, strings.ToLower(arg))
		}) {
			return why
		}
	}
	return ""
}

// reaches is code given on the command line that does more than compute.
var reaches = base.LazyRegexp(`(?i)\b(subprocess|os\.system|os\.popen|os\.exec|pty\.|popen|child_process|execSync|spawn|rmtree|unlink|os\.remove|rmSync|rmdir|File\.delete|FileUtils|shell_exec|passthru|system\s*\(|exec\s*\(|eval\s*\(|__import__|socket|urlopen|requests\.|http\.client|fetch\s*\()`)

func inlineCode(c Call) string {
	if !slices.Contains([]string{"python", "python3", "python2", "node", "deno", "bun", "perl", "ruby", "php", "lua", "osascript"}, c.Name) {
		return ""
	}
	code := c.Input
	for i, arg := range c.Args {
		if slices.Contains([]string{"-c", "-e", "-E", "-r", "-ne", "-pe", "-p", "--eval", "--print", "eval"}, arg.Text) && i+1 < len(c.Args) {
			if c.Args[i+1].Open {
				return "runs code that is only known while it runs"
			}
			code += "\n" + c.Args[i+1].Text
		}
	}
	switch _, file := firstArgument(c.Args); {
	case reaches().MatchString(code):
		return "runs code that starts programs, deletes files or uses the network"
	case c.Piped && c.Input == "" && !file && code == "":
		return "runs whatever the command before it prints"
	}
	return ""
}

// systemNouns are what cmdlets change beside files and processes.
var systemNouns = []string{"service", "itemproperty", "localuser", "localgroup", "localgroupmember", "dns", "net", "firewall", "scheduledtask", "vm", "ad", "windowsfeature", "windowsoptionalfeature", "computer", "acl", "eventlog", "executionpolicy", "printer", "smbshare", "bitlocker", "tpm", "certificate", "timezone", "date"}

func cmdletChanges(c Call) string {
	_, noun, ok := strings.Cut(c.Name, "-")
	if !ok {
		return ""
	}
	if slices.ContainsFunc(systemNouns, func(system string) bool { return strings.HasPrefix(noun, system) }) {
		return "changes settings or services of the system"
	}
	if slices.ContainsFunc(c.words(), func(arg string) bool {
		lower := strings.ToLower(strings.TrimPrefix(arg, "Registry::"))
		return strings.HasPrefix(lower, "hklm:") || strings.HasPrefix(lower, "hkcu:") || strings.HasPrefix(lower, "hkey_")
	}) {
		return "changes the registry"
	}
	return ""
}
