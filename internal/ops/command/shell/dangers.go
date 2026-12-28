package shell

import (
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell/cmdrules"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
)

// danger finds calls that may lose data or access for good. It returns why,
// or nothing.
type danger func(c Call, at *folders) string

// named is a danger of certain programs.
func named(reason string, match func(c Call) bool, names ...string) danger {
	return func(c Call, _ *folders) string {
		if slices.Contains(names, c.Name) && (match == nil || match(c)) {
			return reason
		}
		return ""
	}
}

var databases = base.LazyRegexp(`(?i)\b(drop|truncate)\s+(database|schema|table|user|role)\b|\btruncate\s+\w|\bdelete\s+from\s+[\w."` + "`" + `]+\s*(;|$|["'])|\bflush(all|db)\b|\bdropdatabase\b|\.drop\(`)

var dangers = []danger{
	named("rewrites disks or partitions", nil, "wipefs", "fdisk", "sfdisk", "cfdisk", "parted", "sgdisk", "gdisk", "blkdiscard", "mkswap", "cryptsetup", "badblocks", "format-volume", "clear-disk", "remove-partition", "initialize-disk", "format", "diskpart"),
	func(c Call, _ *folders) string {
		if strings.HasPrefix(c.Name, "mkfs") {
			return "rewrites disks or partitions"
		}
		return ""
	},
	named("overwrites files so that they cannot be brought back", nil, "shred", "srm", "wipe"),
	named("reboots or powers off a machine", nil, "shutdown", "reboot", "poweroff", "halt", "kexec", "restart-computer", "stop-computer"),
	named("reboots or powers off a machine", func(c Call) bool { return c.sub("0", "6") }, "init", "telinit"),
	named("reboots or powers off a machine", func(c Call) bool { return c.sub("reboot", "poweroff", "halt", "kexec", "rescue", "emergency") }, "systemctl"),
	named("changes how people log in", func(c Call) bool {
		return c.sub("stop", "disable", "mask") && c.names("ssh", "sshd", "ssh.service", "sshd.service", "ssh.socket")
	}, "systemctl"),
	named("changes how people log in", nil, "passwd", "chpasswd", "userdel", "deluser", "visudo", "vipw", "chsh", "remove-localuser", "disable-localuser"),
	named("changes how people log in", func(c Call) bool { return c.has("-L", "--lock", "-e", "--expiredate") }, "usermod"),
	named("deletes database data", nil, "dropdb", "dropuser"),
	named("deletes database data", func(c Call) bool {
		return databases().MatchString(strings.Join(c.words(), " ") + "\n" + c.Input)
	}, "psql", "mysql", "mariadb", "sqlite3", "mongosh", "mongo", "redis-cli", "valkey-cli", "clickhouse-client", "clickhouse", "sqlcmd", "cqlsh", "duckdb", "invoke-sqlcmd"),
	named("removes cluster-wide or storage resources, or drains a node", func(c Call) bool {
		return c.sub("drain", "cordon", "taint") || c.sub("delete") && (c.has("--all", "-A", "--all-namespaces") || c.kinds("namespace", "ns", "node", "no", "pv", "persistentvolume", "pvc", "persistentvolumeclaim", "crd", "customresourcedefinition"))
	}, "kubectl", "oc", "k"),
	named("deletes a GitOps object, which can delete everything it manages", func(c Call) bool {
		return c.sub("delete") && c.kinds("application", "app", "applicationset", "appset", "appproject", "kustomization", "ks", "helmrelease", "hr", "helmchart")
	}, "kubectl", "oc", "k"),
	named("uninstalls a release", func(c Call) bool { return c.sub("uninstall", "delete", "del", "un") }, "helm"),
	named("deletes a GitOps object, which can delete everything it manages", func(c Call) bool {
		pos := c.plain()
		return len(pos) > 1 && slices.Contains([]string{"app", "appset", "proj", "cluster"}, pos[0]) && slices.Contains([]string{"delete", "rm"}, pos[1])
	}, "argocd"),
	named("syncs in a way that deletes or recreates objects", func(c Call) bool {
		return slices.Contains(c.plain(), "sync") && c.has("--prune", "--force", "--replace")
	}, "argocd"),
	named("deletes a GitOps object, which can delete everything it manages", func(c Call) bool { return c.sub("uninstall", "delete") }, "flux"),
	named("destroys infrastructure or rewrites its state", func(c Call) bool {
		return c.sub("destroy") || c.has("-destroy", "--destroy") || c.sub("state") && c.names("rm", "mv", "push", "delete") || c.sub("workspace") && c.names("delete")
	}, "terraform", "tofu", "terragrunt", "pulumi"),
	named("can cut off network access", func(c Call) bool {
		return c.has("-F", "--flush", "-X", "--delete-chain") || c.has("-P", "--policy") && c.names("DROP", "REJECT")
	}, "iptables", "ip6tables"),
	named("can cut off network access", func(c Call) bool { return c.sub("flush", "delete", "destroy") }, "nft"),
	named("can cut off network access", func(c Call) bool { return c.sub("enable", "reset", "default") }, "ufw"),
	named("can cut off network access", func(c Call) bool { return c.has("--panic-on", "--set-default-zone") }, "firewall-cmd"),
	named("can cut off network access", func(c Call) bool {
		return c.names("down") || c.sub("link", "route", "addr", "r", "a", "l") && c.names("flush", "del", "delete")
	}, "ip", "ifconfig", "nmcli"),
	named("can cut off network access", func(c Call) bool { return c.has("-F", "-d", "-f") }, "pfctl"),
	named("can cut off network access", nil, "set-netfirewallprofile", "disable-netadapter", "ifdown"),
	named("can cut off network access", func(c Call) bool { return c.names("reset", "set") && c.names("advfirewall", "interface") }, "netsh"),
	named("bypasses the host key check, which the harness asks the user about itself", func(c Call) bool { return c.Name == "ssh-keyscan" || c.has("-R") }, "ssh-keyscan", "ssh-keygen"),
	func(c Call, _ *folders) string {
		for _, word := range c.words() {
			if strings.Contains(strings.ToLower(word), "stricthostkeychecking") || strings.Contains(strings.ToLower(word), "userknownhostsfile") {
				return "bypasses the host key check, which the harness asks the user about itself"
			}
		}
		return ""
	},
	named("deletes volumes or pools", func(c Call) bool {
		pos := c.plain()
		return len(pos) > 1 && (pos[0] == "volume" && slices.Contains([]string{"rm", "remove", "prune"}, pos[1]) || pos[0] == "system" && slices.Contains([]string{"prune", "reset"}, pos[1])) ||
			len(pos) > 1 && pos[0] == "compose" && pos[1] == "down" && c.has("-v", "--volumes")
	}, "docker", "podman", "nerdctl"),
	named("deletes volumes or pools", func(c Call) bool { return c.sub("destroy", "labelclear", "rollback") }, "zfs", "zpool"),
	named("deletes volumes or pools", nil, "lvremove", "vgremove", "pvremove"),
	named("deletes cloud resources", func(c Call) bool {
		return slices.ContainsFunc(c.plain(), func(word string) bool {
			verb, _, _ := strings.Cut(word, "-")
			return slices.Contains([]string{"delete", "terminate", "purge", "destroy", "rb", "deregister"}, verb)
		}) || slices.Contains(c.plain(), "rm") && c.has("--recursive")
	}, "aws", "gcloud", "az", "gsutil", "doctl", "hcloud", "flyctl", "fly", "heroku", "vercel", "netlify", "wrangler", "s3cmd", "rclone"),
	named("deletes a repository or a release for everyone", func(c Call) bool { return c.names("delete", "archive") }, "gh", "glab"),
	named("shows a password or token of the user", func(c Call) bool {
		return c.names("credential") && c.names("fill") || slices.ContainsFunc(c.plain(), func(word string) bool { return strings.HasPrefix(word, "credential-") })
	}, "git"),
	named("shows a password or token of the user", func(c Call) bool { return c.sub("git-credential") }, "endmin"),
	named("shows a password or token of the user", func(c Call) bool {
		return c.sub("auth") && (c.names("token") || c.has("-t", "--show-token"))
	}, "gh", "glab"),
	named("takes a published version back", func(c Call) bool { return c.sub("unpublish", "yank") }, "npm", "pnpm", "yarn", "cargo", "gem"),
	named("deletes every scheduled job", func(c Call) bool { return c.has("-r") }, "crontab"),
	named("stops every process", func(c Call) bool { return c.names("-1") }, "kill"),
	named("runs a script that came from elsewhere and was not read", func(c Call) bool { return c.unseen() }, append(slices.Clone(shells), "powershell", "pwsh", "invoke-expression", "python", "python3", "node", "perl", "ruby", "php")...),
	func(c Call, _ *folders) string {
		if c.Name == "git" {
			return gitDanger(c)
		}
		return ""
	},
	fileDanger,
}

// fetchers are what brings or unpacks a script that nobody has seen.
var fetchers = []string{"curl", "wget", "invoke-webrequest", "invoke-restmethod", "base64", "base32", "xxd", "openssl", "gunzip", "nc", "ncat", "dig"}

// unseen says whether an interpreter is fed with something from elsewhere.
func (c Call) unseen() bool {
	if c.Name == "invoke-expression" {
		return slices.ContainsFunc(c.Feeds, func(name string) bool { return slices.Contains(fetchers, name) }) ||
			slices.ContainsFunc(c.Args, func(w Word) bool { return w.Open && fetches().MatchString(w.Text) })
	}
	if c.Input != "" || !slices.ContainsFunc(c.Feeds, func(name string) bool { return slices.Contains(fetchers, name) }) {
		return slices.Contains(shells, c.Name) && slices.ContainsFunc(c.Args, func(w Word) bool { return w.Open && fetches().MatchString(w.Text) })
	}
	if slices.Contains(shells, c.Name) {
		return interpreter(c)
	}
	_, script := firstArgument(c.Args, "-m", "-c", "-e", "-o")
	return !script && !slices.ContainsFunc(c.Args, func(w Word) bool {
		return slices.Contains([]string{"-c", "-e", "-m", "-n", "-p", "-ne", "-pe"}, w.Text)
	})
}

var fetches = base.LazyRegexp(`(?i)\b(curl|wget|iwr|irm|invoke-webrequest|invoke-restmethod|downloadstring|base64)\b`)

// gitDanger finds what rewrites the history of others or removes it.
func gitDanger(c Call) string {
	args := gitSubcommand(c.words())
	if len(args) == 0 {
		return ""
	}
	has := func(flags ...string) bool { return Call{Args: texts(args[1:])}.has(flags...) }
	switch args[0] {
	case "push":
		if has("-f", "--force", "--mirror", "--delete", "-d", "--prune") || slices.ContainsFunc(args[1:], func(arg string) bool {
			return strings.HasPrefix(arg, "+") || strings.HasPrefix(arg, ":") || strings.HasPrefix(arg, "--force")
		}) {
			return "rewrites or deletes what others have already got"
		}
	case "filter-branch", "filter-repo":
		return "rewrites the whole history"
	case "reflog":
		if len(args) > 1 && (args[1] == "expire" || args[1] == "delete") {
			return "deletes the record from which lost commits are brought back"
		}
	case "gc", "prune":
		if args[0] == "prune" || slices.ContainsFunc(args, func(arg string) bool { return strings.HasPrefix(arg, "--prune=") && arg != "--prune=2.weeks.ago" }) {
			return "deletes commits that could still be brought back"
		}
	}
	if discards(c) {
		return "throws away uncommitted changes, which may be the user's own work"
	}
	return ""
}

func texts(args []string) []Word {
	out := make([]Word, len(args))
	for i, arg := range args {
		out[i] = Word{Text: arg}
	}
	return out
}

// discards says whether a Git command throws away uncommitted work.
func discards(c Call) bool {
	args := gitSubcommand(c.words())
	if len(args) == 0 {
		return false
	}
	rest := args[1:]
	has := func(flags ...string) bool { return Call{Args: texts(rest)}.has(flags...) }
	switch args[0] {
	case "restore":
		// --staged alone only unstages; any worktree restore drops edits.
		return !has("--staged", "-S") || has("--worktree", "-W")
	case "checkout":
		return has("-f", "--force", "-p", "--patch") || slices.Contains(rest, "--") || slices.Contains(rest, ".")
	case "switch":
		return has("--discard-changes", "-f", "--force")
	case "reset":
		return has("--hard", "--merge", "--keep")
	case "stash":
		return len(rest) == 0 || !slices.Contains([]string{"list", "show"}, rest[0])
	case "clean":
		return !has("-n", "--dry-run")
	}
	return false
}

// gitSubcommand skips the global options of Git, including those that take a
// value, and returns the subcommand and its arguments.
func gitSubcommand(args []string) []string {
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case slices.Contains([]string{"-C", "-c", "--git-dir", "--work-tree", "--namespace", "--exec-path", "--config-env"}, arg):
			i++
		case len(arg) > 0 && arg[0] == '-':
		default:
			return args[i:]
		}
	}
	return nil
}

// fileDanger finds what deletes or overwrites more than files of the project.
func fileDanger(c Call, at *folders) string {
	for _, change := range c.fileChanges(at) {
		if change.Level == risk.Extreme {
			return change.Reason
		}
	}
	return ""
}

// has says whether an option is given, also as --option=value and, for a
// single letter, among others as in -rf.
func (c Call) has(flags ...string) bool {
	for _, arg := range c.Args {
		text := arg.Text
		if c.Dialect == PowerShell {
			text = strings.ToLower(text)
		}
		name, _, _ := strings.Cut(text, "=")
		if slices.Contains(flags, name) {
			return true
		}
		if len(name) > 2 && name[0] == '-' && name[1] != '-' && slices.ContainsFunc(flags, func(flag string) bool {
			return len(flag) == 2 && strings.Contains(name[1:], flag[1:])
		}) {
			return true
		}
	}
	return false
}

// optionValues are options with a value of programs that have subcommands.
var optionValues = []string{"-n", "--namespace", "--context", "--kube-context", "--kubeconfig", "--cluster", "--user", "-o", "--output", "--server", "--profile", "--region", "--project", "-H", "--host", "-C", "--repo", "-R", "-f", "--file", "-p", "--project-name", "--argocd-context", "-chdir", "--cwd", "--prefix", "--dir", "-l", "--selector"}

// plain are the arguments that are no options.
func (c Call) plain() []string { return cmdrules.Positionals(c.words(), optionValues...) }

// sub says whether the subcommand is one of names.
func (c Call) sub(names ...string) bool {
	pos := c.plain()
	return len(pos) > 0 && slices.Contains(names, pos[0])
}

// names says whether one of the arguments is one of words.
func (c Call) names(words ...string) bool {
	return slices.ContainsFunc(c.words(), func(word string) bool { return slices.Contains(words, word) })
}

// kinds says whether an argument names one of the kinds of objects, as in
// pod, pods, pods.v1, pod/name or pod,service.
func (c Call) kinds(kinds ...string) bool {
	for _, word := range c.plain() {
		for part := range strings.SplitSeq(strings.ToLower(word), ",") {
			kind, _, _ := strings.Cut(part, "/")
			kind, _, _ = strings.Cut(kind, ".")
			if slices.Contains(kinds, kind) || slices.Contains(kinds, strings.TrimSuffix(kind, "s")) {
				return true
			}
		}
	}
	return false
}
