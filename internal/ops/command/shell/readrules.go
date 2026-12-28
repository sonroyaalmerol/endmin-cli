package shell

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell/cmdrules"
)

const (
	showVerb       = "show"
	printVerb      = "print"
	describeVerb   = "describe"
	configVerb     = "config"
	configFileFlag = "--config"
)

var assignment = base.LazyRegexp(`^[A-Za-z_][A-Za-z0-9_]*=`)

// steers matches variables that make programs run or load other code.
var steers = base.LazyRegexp(`^(PATH|IFS|ENV|BASH_ENV|SHELLOPTS|BASHOPTS|PROMPT_COMMAND|LD_\w+|DYLD_\w+|\w*PAGER|\w*EDITOR|VISUAL|BROWSER|GIT_\w+|PYTHON\w+|PERL5\w+|PERLLIB|RUBYOPT|RUBYLIB|NODE_OPTIONS|JAVA_TOOL_OPTIONS|LESSOPEN|LESSCLOSE|KUBECONFIG|DOCKER_HOST|PSMODULEPATH|CURL_HOME|OPENSSL_CONF|GCONV_PATH|TAR_OPTIONS|TAPE)$`)

// ReadOnly returns nil when a script only reads, or an error saying what is
// not allowed and how to proceed. It is strict: refusing a harmless command
// costs one retry, accepting a harmful one could cost a system.
func ReadOnly(dialect Dialect, command string) error {
	script, err := Parse(dialect, command)
	if err != nil {
		return err
	}
	return script.readOnly()
}

func (s *Script) readOnly() error {
	for _, n := range s.notes {
		switch n.kind {
		case noteLoop:
			return fmt.Errorf("%q may never end; a for loop over a list is fine", n.text)
		case noteFunction, noteFork:
			return errors.New("functions are not allowed; write the commands out")
		case noteMethod:
			return fmt.Errorf("%q calls into the system, and nobody can say what it does; use a cmdlet that reads", n.text)
		case noteHidden:
			return fmt.Errorf("%q runs a script that cannot be read", n.text)
		}
	}
	if i := slices.IndexFunc(s.assigned, func(name string) bool { return steers().MatchString(name) }); i >= 0 {
		return fmt.Errorf("setting %s can make programs run other code", s.assigned[i])
	}
	for _, call := range s.Calls {
		if err := call.readOnly(); err != nil {
			return err
		}
	}
	return nil
}

func (c Call) readOnly() error {
	if c.Background {
		return errors.New("running a command in the background with & is not allowed")
	}
	if c.Steers != "" {
		return fmt.Errorf("setting %s can make programs run other code", c.Steers)
	}
	for _, r := range c.Redirects {
		if r.Write && r.Text != "/dev/null" && r.Text != "$null" {
			return fmt.Errorf("writing output to %q is not allowed; only /dev/null may be a redirection target", r.Text)
		}
		if !r.Write && IsCredentialPath(r.Text) {
			return credentialReading(r.Text)
		}
	}
	if !slices.Contains(metadataOnly, c.Name) {
		flags := configValueFlags[c.Name]
		for i := 0; i < len(c.Args); i++ {
			arg := c.Args[i].Text
			if name, _, assigned := strings.Cut(arg, "="); slices.Contains(flags, name) {
				if !assigned {
					i++
				}
				continue
			}
			if IsCredentialPath(arg) {
				return credentialReading(arg)
			}
		}
	}
	switch {
	case c.Name == "":
		return nil
	case c.Open:
		return fmt.Errorf("which program %q runs is only known while it runs; write its name out", c.Text)
	case c.Path != "" && !slices.Contains(systemPaths, c.Path) && c.Dialect != PowerShell:
		return fmt.Errorf("%s%s is not a program of the system", c.Path, c.Name)
	case c.Dialect == PowerShell:
		return readsPowerShell(c)
	}
	return readsProgram(c)
}

var systemPaths = []string{"/bin/", "/sbin/", "/usr/bin/", "/usr/sbin/", "/usr/local/bin/", "/usr/local/sbin/", "/opt/homebrew/bin/", "/snap/bin/"}

func systemPath(value Word) bool {
	if value.Open {
		return false
	}
	for dir := range strings.SplitSeq(value.Text, ":") {
		if !slices.Contains(systemPaths, strings.TrimSuffix(dir, "/")+"/") {
			return false
		}
	}
	return true
}

func steeringVariable(arg Word) string {
	name, value, _ := strings.Cut(arg.Text, "=")
	if name == "PATH" && systemPath(Word{Text: value, Open: arg.Open}) {
		return ""
	}
	if steers().MatchString(name) {
		return name
	}
	return ""
}

var metadataOnly = []string{"ls", "stat", "test", "[", "realpath", "readlink", "basename", "dirname", "getfacl", "lsattr"}

var configValueFlags = map[string][]string{
	"kubectl": {cmdrules.KubeconfigFlag},
	"helm":    {cmdrules.KubeconfigFlag},
	"flux":    {cmdrules.KubeconfigFlag},
	"argocd":  {configFileFlag},
	"docker":  {configFileFlag},
	"podman":  {configFileFlag},
}

func credentialReading(path string) error {
	return fmt.Errorf("reading %q is not allowed; it holds keys or passwords", path)
}

// goBins are where go install puts the programs it builds, as scripts name
// them.
var goBins = []string{"$(go env GOPATH)/bin/", "$(go env GOBIN)/", "$HOME/go/bin/", "~/go/bin/"}

func readsProgram(c Call) error {
	if free[c.Name] {
		return nil
	}
	check, ok := rules[c.Name]
	if !ok {
		return fmt.Errorf("%s is not a command known to be read-only%s", c.Name, cmdrules.Propose)
	}
	args := c.Args
	if i := slices.IndexFunc(args, func(w Word) bool { return w.Text == "--" && !w.Open }); i >= 0 {
		args = args[:i]
	}
	if i := slices.IndexFunc(args, func(w Word) bool { return w.flag }); i >= 0 {
		return fmt.Errorf("%s: %s could become any option while the command runs; write it out, or put it in double quotes after some text", c.Name, args[i].Text)
	}
	if err := check(c.words()); err != nil {
		return fmt.Errorf("%s: %w", c.Name, err)
	}
	return nil
}

// free are the commands that only read whatever their arguments.
var free = func() map[string]bool {
	out := map[string]bool{}
	for _, name := range strings.Fields(`
		cat head ls stat wc grep egrep fgrep cut tr column jq nl tac rev fold strings diff cmp comm base64 od hexdump md5sum sha1sum sha256sum sha512sum
		realpath readlink basename dirname du df echo printf true false which test [ lsattr getfacl uptime uname id whoami groups ps pgrep pidof free vmstat
		iostat mpstat sar nproc lscpu lsmem lspci lsusb lsblk blkid findmnt last lastlog who w lsof numastat pvs vgs lvs pvdisplay vgdisplay lvdisplay
		sockstat kldstat freebsd-version opnsense-version netstat traceroute tracepath dig nslookup host getent whois cd pushd popd seq expr cksum b2sum arch
		getconf locale tty sum lsns lslocks pstree zcat zgrep bzcat xzcat wait watch export readonly local exit return break continue : pwd type sha224sum sha384sum`) {
		out[name] = true
	}
	return out
}()

var (
	helmValueFlags   = []string{"-n", "--namespace", "--kube-context", cmdrules.KubeconfigFlag, "-o", cmdrules.OutputFlag, "--revision"}
	argocdValueFlags = []string{"--server", "--argocd-context", configFileFlag, "--kube-context", "-N", "--app-namespace", "-o", cmdrules.OutputFlag}
)

var dockerRule = cmdrules.Subcommands(
	[]string{"ps", "images", "inspect", "logs", "version", "info", "top", "port", "diff", "history", "stats"},
	[]string{"--context", "-c", "-H", "--host", "--config", "-l", "--log-level"},
	map[string]cmdrules.Rule{
		"container": cmdrules.Subcommands([]string{"ls", "list", "ps", "inspect", "logs", "top", "port", "diff", "stats"}, nil, nil),
		"image":     cmdrules.Subcommands([]string{"ls", "list", "inspect", "history"}, nil, nil),
		"network":   cmdrules.Subcommands([]string{"ls", "list", "inspect"}, nil, nil),
		"volume":    cmdrules.Subcommands([]string{"ls", "list", "inspect"}, nil, nil),
		"system":    cmdrules.Subcommands([]string{"df", "info"}, nil, nil),
		"compose":   cmdrules.Subcommands([]string{"ps", "ls", "config", "logs", "images", "top", "version"}, []string{"-f", "--file", "-p", "--project-name", "--project-directory", "--env-file"}, nil),
	},
)

var systemdStatus = cmdrules.Subcommands([]string{"status", "show", "list", "list-units", "list-unit-files", "list-timers", "list-sockets", "list-dependencies", "list-machines", "list-sessions", "list-users", "list-links", "is-active", "is-enabled", "is-failed", "cat", "get-default", "show-environment", "--version"}, []string{"-H", "--host", "-M", "--machine", "-p", "--property", "-t", "--type", "--state", "-n", "--lines", "-o", "--output"}, nil)

var rules = map[string]cmdrules.Rule{
	// Files and text.
	"tail": cmdrules.Refuse("-f", "-F", "--follow", "--retry"),
	"rg":   cmdrules.Refuse("--pre", "--hostname-bin"), "file": cmdrules.Refuse("-C", "--compile"), "xxd": cmdrules.XxdRule,
	"yq": cmdrules.Refuse("-i", "--inplace", "-s", "--split-exp", "--split-exp-file"), "sort": cmdrules.Refuse("-o", "--output", "--compress-program"), "uniq": cmdrules.UniqRule, "sed": cmdrules.SedRule,
	"awk": cmdrules.AwkRule, "gawk": cmdrules.AwkRule, "mawk": cmdrules.AwkRule,

	"tree": cmdrules.Refuse("-o", "--output"), "find": cmdrules.Refuse("-delete", "-exec", "-execdir", "-ok", "-okdir", "-fprint", "-fprint0", "-fprintf", "-fls"),

	"command": cmdrules.CommandRule, "zstd": cmdrules.ZstdRule("zstd", cmdrules.ZstdNeedsBoth), "zstdcat": cmdrules.ZstdRule("zstdcat", cmdrules.ZstdNeedsNothing), "unzstd": cmdrules.ZstdRule("unzstd", cmdrules.ZstdNeedsStdout),
	"tar": cmdrules.TarRule, "dpkg": cmdrules.DpkgRule, "proxmox-backup-manager": cmdrules.ProxmoxManagerRule, "proxmox-backup-debug": cmdrules.ProxmoxDebugRule,

	// The system.
	"hostname": cmdrules.All(cmdrules.FlagsOnly, cmdrules.Refuse("-F", "--file", "-b", "--boot")), "date": cmdrules.DateRule,

	"mount": cmdrules.NoArgs, "top": cmdrules.Require("-b", "--batch"), "dmesg": cmdrules.Refuse("-c", "-C", "--clear", "-D", "-E", "-n", "--console-off", "--console-on", "--console-level", "-w", "--follow", "-W", "--follow-new"),
	"ulimit":     cmdrules.FlagsOnly,
	"journalctl": cmdrules.Refuse("-f", "--follow", "--vacuum-size", "--vacuum-time", "--vacuum-files", "--rotate", "--flush", "--sync", "--relinquish-var", "--smart-relinquish-var", "--setup-keys", "--update-catalog", "--cursor-file"),
	"systemctl":  systemdStatus, "timedatectl": cmdrules.Subcommands([]string{"status", "show", "list-timezones", "timesync-status", "show-timesync"}, nil, nil),
	"hostnamectl": cmdrules.Subcommands([]string{"status", "show"}, nil, nil), "localectl": cmdrules.Subcommands([]string{"status", "list-locales", "list-keymaps"}, nil, nil),
	"loginctl":   cmdrules.Subcommands([]string{"list-sessions", "list-users", "list-seats", "show-session", "show-user", "session-status", "user-status"}, nil, nil),
	"log":        cmdrules.Subcommands([]string{showVerb}, nil, nil),
	"launchctl":  cmdrules.Subcommands([]string{cmdrules.ListVerb, printVerb}, nil, nil),
	"networkctl": cmdrules.Subcommands([]string{"list", "status", "lldp", "label"}, nil, nil), "resolvectl": cmdrules.Subcommands([]string{"status", "query", "statistics", "dns", "domain"}, nil, nil),
	"sysctl": cmdrules.SysctlRule, "smartctl": cmdrules.Refuse("-s", "--smart", "-o", "--offlineauto", "-S", "--saveauto", "-t", "--test", "-X", "--abort", "--set"),
	"mdadm": cmdrules.Require("--detail", "-D", "--examine", "-E", "--query", "-Q"), "zpool": cmdrules.Subcommands([]string{"status", "list", "iostat", "get", "history"}, nil, nil),
	"zfs": cmdrules.Subcommands([]string{"list", "get"}, nil, nil),
	// The network.
	// FreeBSD, OPNsense and pfSense.
	"ifconfig": cmdrules.IfconfigRule, "pfctl": cmdrules.PfctlRule, "sysrc": cmdrules.SysrcRule,
	"arp": cmdrules.OnlyFlags("-a", "-n", "-an"), "ndp": cmdrules.OnlyFlags("-a", "-n", "-an"), "service": cmdrules.ServiceRule, "configctl": cmdrules.ServiceRule,
	"pkg": cmdrules.Subcommands([]string{"info", "version", "query", "search", "stats", "which"}, nil, nil),
	"ss":  cmdrules.Refuse("-K", "--kill", "-D", "--diag", "-E", "--events"), "ip": cmdrules.All(cmdrules.RefuseExact("-b", "-batch", "-force"), cmdrules.IPRule), "ping": cmdrules.Require("-c"), "mtr": cmdrules.Require("--report", "-r"),
	"curl": cmdrules.CurlRule, "ethtool": cmdrules.Refuse("-s", "--change", "-K", "--features", "--offload", "-A", "--pause", "-C", "--coalesce", "-G", "--set-ring", "-L", "--set-channels", "-E", "--change-eeprom", "-f", "--flash", "-r", "--negotiate", "-p", "--identify", "-t", "--test", "--reset", "-W", "--set-dump"),
	"iptables": cmdrules.IptablesRule, "ip6tables": cmdrules.IptablesRule, "nft": cmdrules.Subcommands([]string{"list"}, []string{"-f", "--file"}, nil), "ufw": cmdrules.Subcommands([]string{"status", "show", "app"}, nil, nil),
	"openssl": cmdrules.All(cmdrules.Refuse("-out", "-keyout"), cmdrules.Subcommands([]string{"x509", "s_client", "version", "verify", "ciphers", "crl", "asn1parse"}, nil, nil)),
	"nc":      cmdrules.All(cmdrules.Require("-z", "-zv", "-vz"), cmdrules.Refuse("-e", "-c", "--exec", "--sh-exec", "-l", "--listen")),
	// Services.
	"nginx": cmdrules.All(cmdrules.Require("-t", "-T", "-v", "-V"), cmdrules.Refuse("-s", "-g")), "apachectl": cmdrules.All(cmdrules.Require("-t", "-S", "-M", "configtest", "-v", "-V"), cmdrules.Refuse("-k")), "apache2ctl": cmdrules.All(cmdrules.Require("-t", "-S", "-M", "configtest", "-v", "-V"), cmdrules.Refuse("-k")),
	"haproxy": cmdrules.Require("-c", "-v", "-vv"), "caddy": cmdrules.All(cmdrules.Refuse("--overwrite", "-w"), cmdrules.Subcommands([]string{"validate", "version", "list-modules", "fmt"}, nil, nil)), "certbot": cmdrules.Subcommands([]string{"certificates"}, nil, nil),
	"docker": cmdrules.All(cmdrules.DockerFollow, dockerRule), "podman": cmdrules.All(cmdrules.DockerFollow, dockerRule),
	"crictl":  cmdrules.All(cmdrules.Refuse("-f", "--follow"), cmdrules.Subcommands([]string{"ps", "pods", "images", "inspect", "inspecti", "inspectp", "logs", "stats", "statsp", "info", "version", "img"}, nil, nil)),
	"kubectl": cmdrules.KubectlRule, "helm": cmdrules.All(cmdrules.Refuse("--output-dir", "--post-renderer"), cmdrules.Subcommands([]string{"list", "ls", "status", "history", "show", "version", "env", "search", "template", "lint"}, helmValueFlags, map[string]cmdrules.Rule{
		"get": cmdrules.Subcommands([]string{"values", "notes", "metadata"}, helmValueFlags, map[string]cmdrules.Rule{"all": cmdrules.ReleaseSecrets, "manifest": cmdrules.ReleaseSecrets, "hooks": cmdrules.ReleaseSecrets}),
	})),
	"argocd": cmdrules.All(cmdrules.Refuse("-f", "--follow", "--refresh", "--hard-refresh"), cmdrules.Subcommands([]string{"version"}, argocdValueFlags, map[string]cmdrules.Rule{
		"app":     cmdrules.Subcommands([]string{"list", "get", "diff", "history", "logs", "resources"}, argocdValueFlags, nil),
		"appset":  cmdrules.Subcommands([]string{"list", "get"}, argocdValueFlags, nil),
		"proj":    cmdrules.Subcommands([]string{"list", "get"}, argocdValueFlags, nil),
		"repo":    cmdrules.Subcommands([]string{"list", "get"}, argocdValueFlags, nil),
		"cluster": cmdrules.Subcommands([]string{"list", "get"}, argocdValueFlags, nil),
	})),
	"flux":      cmdrules.All(cmdrules.Refuse("-w", "--watch", "-f", "--follow"), cmdrules.Subcommands([]string{"get", "events", "logs", "stats", "tree", "trace", "check", "version", "diff"}, cmdrules.KubectlValueFlags, nil)),
	"terraform": cmdrules.Subcommands([]string{"version", "show", "output", "providers", "validate", "graph"}, nil, map[string]cmdrules.Rule{"state": cmdrules.Subcommands([]string{"list", "show"}, nil, nil), "plan": cmdrules.Refuse("-out", "-destroy", "-replace")}),
	"git": cmdrules.All(cmdrules.RefuseExact("-c", "--config-env", "--exec-path", "--output", "--ext-diff", "--upload-pack", "--exec", "--edit-description", "--paginate", "-O", "--open-files-in-pager"), cmdrules.Subcommands([]string{"grep", "rev-list", "cat-file", "name-rev", "merge-base", "for-each-ref", "ls-tree", "status", "log", "diff", "show", "describe", "rev-parse", "ls-files", "ls-remote", "blame", "shortlog"}, []string{"-C", "-c"}, map[string]cmdrules.Rule{
		// With a name these would create a branch, a tag or a remote.
		"branch": cmdrules.FlagsOnly, "tag": cmdrules.FlagsOnly,
		"remote":   cmdrules.Subcommands([]string{showVerb, "get-url"}, nil, nil),
		"stash":    cmdrules.Subcommands([]string{cmdrules.ListVerb, showVerb}, nil, nil),
		"worktree": cmdrules.Subcommands([]string{cmdrules.ListVerb}, nil, nil),
		configVerb: cmdrules.GitConfigRule,
	})),
	"aws": cmdrules.All(cmdrules.CloudSecrets, cmdrules.CloudRule(describeVerb, cmdrules.ListVerb, "get")), "gcloud": cmdrules.All(cmdrules.CloudSecrets, cmdrules.CloudRule(cmdrules.ListVerb, describeVerb)), "az": cmdrules.All(cmdrules.CloudSecrets, cmdrules.CloudRule(cmdrules.ListVerb, showVerb)),
}
