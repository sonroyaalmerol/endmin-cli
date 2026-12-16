package readonly

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
)

// rule checks the arguments of one command; nil means they only read.
type rule func(args []string) error

func checkSegment(words []string) error {
	words = skipAssignments(words)
	words, err := unwrap(words)
	if err != nil {
		return err
	}
	if len(words) == 0 {
		return nil
	}
	name := path.Base(words[0])
	check, ok := rules[name]
	if !ok {
		return fmt.Errorf("%s is not a command known to be read-only; propose it as a step of change_plan instead", name)
	}
	if err := check(words[1:]); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

var assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

func skipAssignments(words []string) []string {
	for len(words) > 0 && assignment.MatchString(words[0]) {
		words = words[1:]
	}
	return words
}

// unwrap removes the prefixes that only change how a command runs: sudo
// (the harness supplies the password), timeout and nice.
func unwrap(words []string) ([]string, error) {
	for len(words) > 0 {
		switch path.Base(words[0]) {
		case "sudo":
			rest, err := sudoArgs(words[1:])
			if err != nil {
				return nil, err
			}
			words = rest
		case "timeout":
			words = skipFlags(words[1:], "-s", "--signal", "-k", "--kill-after")
			if len(words) > 0 {
				words = words[1:] // the duration
			}
		case "nice", "ionice":
			words = skipFlags(words[1:], "-n", "--adjustment", "-c", "--class")
		default:
			return words, nil
		}
	}
	return words, nil
}

func sudoArgs(args []string) ([]string, error) {
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		switch flag := args[0]; flag {
		case "-n", "--non-interactive", "-H", "--set-home", "-E", "--preserve-env":
			args = args[1:]
		case "-u", "--user", "-g", "--group":
			if len(args) < 2 {
				return nil, fmt.Errorf("sudo %s needs a value", flag)
			}
			args = args[2:]
		default:
			return nil, fmt.Errorf("sudo %s is not allowed; use plain sudo <command>", flag)
		}
	}
	return args, nil
}

// skipFlags drops leading flags, and the value of those in withValue.
func skipFlags(args []string, withValue ...string) []string {
	for len(args) > 0 && strings.HasPrefix(args[0], "-") && args[0] != "--" {
		if slices.Contains(withValue, args[0]) && len(args) > 1 {
			args = args[2:]
			continue
		}
		args = args[1:]
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	return args
}

// positionals are the arguments that are not flags or flag values.
func positionals(args []string, withValue ...string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			return append(out, args[i+1:]...)
		case strings.HasPrefix(arg, "-"):
			if slices.Contains(withValue, arg) {
				i++
			}
		default:
			out = append(out, arg)
		}
	}
	return out
}

// anyArgs is the rule of commands that only read whatever their arguments.
func anyArgs(args []string) error { return nil }

// firstPositional is the index of the first argument that is not a flag or a
// flag's value, or -1.
func firstPositional(args []string, withValue ...string) int {
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "--":
			if i+1 < len(args) {
				return i + 1
			}
			return -1
		case strings.HasPrefix(arg, "-"):
			if slices.Contains(withValue, arg) {
				i++
			}
		default:
			return i
		}
	}
	return -1
}

// refuse lists flags that make an otherwise read-only command write, wait
// forever or run other commands. A flag matches exactly or as --flag=value.
func refuse(flags ...string) rule {
	return func(args []string) error {
		for _, arg := range args {
			name, _, _ := strings.Cut(arg, "=")
			if slices.Contains(flags, name) {
				return fmt.Errorf("%s is not allowed here", arg)
			}
			// Bundled short flags, such as -fn for tail.
			if len(arg) > 2 && arg[0] == '-' && arg[1] != '-' {
				for _, short := range arg[1:] {
					if slices.Contains(flags, "-"+string(short)) {
						return fmt.Errorf("-%c is not allowed here", short)
					}
				}
			}
		}
		return nil
	}
}

func flagsOnly(args []string) error {
	for _, arg := range args {
		if !strings.HasPrefix(arg, "-") {
			return fmt.Errorf("%q would change the system; only flags are allowed", arg)
		}
	}
	return nil
}

func noArgs(args []string) error {
	if len(args) > 0 {
		return fmt.Errorf("arguments would change the system; run it without any")
	}
	return nil
}

// subcommands allows the command only with one of the listed subcommands as
// its first positional argument; withValue names global flags that take one.
func subcommands(allowed []string, withValue []string, nested map[string]rule) rule {
	return func(args []string) error {
		at := firstPositional(args, withValue...)
		if at < 0 {
			return nil
		}
		sub := args[at]
		if check, ok := nested[sub]; ok {
			// A nested rule sees everything after its subcommand, flags
			// included, so it can refuse them.
			return check(args[at+1:])
		}
		if !slices.Contains(allowed, sub) {
			return fmt.Errorf("%s is not a read-only subcommand; read-only ones are %s", sub, strings.Join(allowed, ", "))
		}
		return nil
	}
}

func require(flag string, alternatives ...string) rule {
	return func(args []string) error {
		for _, arg := range args {
			name, _, _ := strings.Cut(arg, "=")
			if name == flag || slices.Contains(alternatives, name) {
				return nil
			}
		}
		return fmt.Errorf("add %s so the command ends on its own", flag)
	}
}

func all(checks ...rule) rule {
	return func(args []string) error {
		for _, check := range checks {
			if err := check(args); err != nil {
				return err
			}
		}
		return nil
	}
}

var sedPrint = regexp.MustCompile(`^((\d+|\$)(,(\d+|\$))?|/[^/]*/)p$`)

// sed may only print line ranges or matching lines: its w and e commands
// write files and run programs, and -i edits in place. The first argument
// that is not a flag, or the value of -e, is the script; the rest are files.
func sedRule(args []string) error {
	script := ""
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "-n" || arg == "-E" || arg == "-r" || arg == "--quiet" || arg == "--silent":
		case arg == "-e" || arg == "--expression":
			if i+1 >= len(args) || script != "" {
				return fmt.Errorf("give sed exactly one print script")
			}
			i++
			script = args[i]
		case strings.HasPrefix(arg, "-"):
			return fmt.Errorf("%s is not allowed; sed may only print, as in sed -n '10,40p'", arg)
		case script == "":
			script = arg
		}
	}
	if !sedPrint.MatchString(script) {
		return fmt.Errorf("the script %q may only print a range or matches, as in sed -n '10,40p' or sed -n '/error/p'", script)
	}
	return nil
}

// awk programs may not run commands or write files.
func awkRule(args []string) error {
	for _, arg := range args {
		for _, bad := range []string{"system", "getline", ">", "|", "close("} {
			if strings.Contains(arg, bad) {
				return fmt.Errorf("awk programs may not use %q", bad)
			}
		}
	}
	return nil
}

func uniqRule(args []string) error {
	if len(positionals(args, "-f", "-s", "-w", "--skip-fields", "--skip-chars", "--check-chars")) > 1 {
		return fmt.Errorf("a second file argument would be written; give uniq at most one input")
	}
	return nil
}

func dateRule(args []string) error {
	for _, arg := range args {
		if arg == "-s" || strings.HasPrefix(arg, "--set") || !strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "+") {
			return fmt.Errorf("%q would set the clock", arg)
		}
	}
	return nil
}

var curlWriteFlags = []string{"-X", "--request", "-d", "--data", "--data-raw", "--data-binary", "--data-urlencode", "-F", "--form", "--form-string", "-T", "--upload-file", "-o", "--output", "-O", "--remote-name", "--remote-name-all", "-K", "--config", "-c", "--cookie-jar", "--create-dirs"}

// curl may only fetch: methods other than GET and HEAD, request bodies and
// files it would write are refused.
func curlRule(args []string) error {
	for i, arg := range args {
		name, value, hasValue := strings.Cut(arg, "=")
		if (name == "-X" || name == "--request") && i+1 < len(args) || hasValue && (name == "-X" || name == "--request") {
			method := value
			if !hasValue {
				method = args[i+1]
			}
			if m := strings.ToUpper(method); m == "GET" || m == "HEAD" {
				continue
			}
			return fmt.Errorf("-X %s would change something; propose it as a step of change_plan", method)
		}
		if (name == "-o" || name == "--output") && (value == "/dev/null" || !hasValue && i+1 < len(args) && args[i+1] == "/dev/null") {
			continue // discarding the body only reads
		}
		if slices.Contains(curlWriteFlags, name) {
			return fmt.Errorf("%s sends data or writes a file; propose it as a step of change_plan", name)
		}
	}
	return nil
}

// secretOutputs are kubectl output formats that would print secret values.
var secretOutputs = []string{"json", "yaml", "jsonpath", "go-template", "template", "custom-columns"}

// kubectlSecrets refuses printing a Secret's data: it would reach the model.
// describe shows the keys without values and stays allowed.
func kubectlSecrets(args []string) error {
	reading := false
	for _, arg := range args {
		for _, part := range strings.Split(strings.ToLower(arg), ",") {
			kind, _, _ := strings.Cut(part, "/")
			if kind == "secret" || kind == "secrets" {
				reading = true
			}
		}
	}
	if !reading {
		return nil
	}
	for i, arg := range args {
		format := ""
		switch {
		case arg == "-o" || arg == "--output":
			if i+1 < len(args) {
				format = args[i+1]
			}
		case strings.HasPrefix(arg, "--output="):
			format = strings.TrimPrefix(arg, "--output=")
		case strings.HasPrefix(arg, "-o"):
			format = strings.TrimPrefix(strings.TrimPrefix(arg, "-o"), "=")
		}
		for _, secret := range secretOutputs {
			if strings.HasPrefix(format, secret) {
				return fmt.Errorf("printing Secret data would send the values to the model; use kubectl describe secret, which shows the keys only")
			}
		}
	}
	return nil
}

// cloudSecrets refuses the read calls that return secret values.
func cloudSecrets(args []string) error {
	joined := " " + strings.Join(args, " ") + " "
	for _, bad := range []string{" get-secret-value ", " --with-decryption ", " keyvault secret show ", " secrets versions access "} {
		if strings.Contains(joined, bad) {
			return fmt.Errorf("this would send a secret value to the model; read it from the console instead")
		}
	}
	return nil
}

func ipRule(args []string) error {
	pos := positionals(args, "-n", "-netns", "-f", "-family")
	if len(pos) <= 1 {
		return nil
	}
	if slices.Contains([]string{"show", "list", "ls", "get"}, pos[1]) {
		return nil
	}
	return fmt.Errorf("ip %s %s would change the network; only show, list and get are read-only", pos[0], pos[1])
}

func iptablesRule(args []string) error {
	for _, arg := range args {
		if slices.Contains([]string{"-L", "--list", "-S", "--list-rules", "-n", "--numeric", "-v", "--verbose", "-t", "--table", "-x", "--exact", "--line-numbers", "-w", "--wait"}, arg) || !strings.HasPrefix(arg, "-") {
			continue
		}
		return fmt.Errorf("%s would change the firewall; use -L, -S or -n -v", arg)
	}
	return require("-L", "--list", "-S", "--list-rules")(args)
}

func sysctlRule(args []string) error {
	for _, arg := range args {
		if arg == "-w" || arg == "--write" || arg == "-p" || arg == "--load" || arg == "--system" || strings.Contains(arg, "=") {
			return fmt.Errorf("%q would set a kernel parameter", arg)
		}
	}
	return nil
}

// cloudRule allows cloud CLIs only with verbs that read: describe, list and
// get for aws, list and describe for gcloud, list and show for az.
func cloudRule(verbs ...string) rule {
	return func(args []string) error {
		for _, arg := range positionals(args, "--region", "--profile", "--project", "--output", "-o", "--query", "--format", "--subscription", "-g", "--resource-group") {
			for _, verb := range verbs {
				if arg == verb || strings.HasPrefix(arg, verb+"-") {
					return nil
				}
			}
		}
		if len(args) > 0 && (args[0] == "--version" || args[0] == "version") {
			return nil
		}
		return fmt.Errorf("only %s operations are read-only", strings.Join(verbs, ", "))
	}
}

var kubectlValueFlags = []string{"-n", "--namespace", "--context", "--cluster", "--user", "--kubeconfig", "-l", "--selector", "-o", "--output", "-c", "--container", "--field-selector", "--sort-by", "--tail", "--since", "--since-time", "-f", "--filename", "--request-timeout", "--chunk-size", "--template", "-L", "--label-columns", "--server", "-s"}

var (
	helmValueFlags   = []string{"-n", "--namespace", "--kube-context", "--kubeconfig", "-o", "--output", "--revision"}
	argocdValueFlags = []string{"--server", "--argocd-context", "--config", "--kube-context", "-N", "--app-namespace", "-o", "--output"}
)

// releaseSecrets refuses the parts of helm get that print the Secrets a
// release contains.
func releaseSecrets([]string) error {
	return fmt.Errorf("this prints the release's Secret data; read the live objects with kubectl, or use helm get values, notes or metadata")
}

func kubectlRule(args []string) error {
	if err := refuse("-f", "--follow", "-w", "--watch", "--watch-only", "-i", "--stdin", "-t", "--tty")(args); err != nil {
		return err
	}
	if err := kubectlSecrets(args); err != nil {
		return err
	}
	return subcommands(
		[]string{"get", "describe", "logs", "top", "explain", "api-resources", "api-versions", "version", "cluster-info", "events"},
		kubectlValueFlags,
		map[string]rule{
			"config":  subcommands([]string{"view", "get-contexts", "current-context", "get-clusters", "get-users"}, nil, nil),
			"auth":    subcommands([]string{"can-i", "whoami"}, nil, nil),
			"rollout": subcommands([]string{"status", "history"}, nil, nil),
		},
	)(args)
}

var dockerRule = subcommands(
	[]string{"ps", "images", "inspect", "logs", "version", "info", "top", "port", "diff", "history", "stats"},
	[]string{"--context", "-c", "-H", "--host", "--config", "-l", "--log-level"},
	map[string]rule{
		"container": subcommands([]string{"ls", "list", "ps", "inspect", "logs", "top", "port", "diff", "stats"}, nil, nil),
		"image":     subcommands([]string{"ls", "list", "inspect", "history"}, nil, nil),
		"network":   subcommands([]string{"ls", "list", "inspect"}, nil, nil),
		"volume":    subcommands([]string{"ls", "list", "inspect"}, nil, nil),
		"system":    subcommands([]string{"df", "info"}, nil, nil),
		"compose":   subcommands([]string{"ps", "ls", "config", "logs", "images", "top", "version"}, []string{"-f", "--file", "-p", "--project-name", "--project-directory", "--env-file"}, nil),
	},
)

func dockerFollow(args []string) error {
	if err := refuse("-f", "--follow")(args); err != nil {
		return err
	}
	for i, arg := range args {
		if arg == "stats" && !slices.Contains(args[i:], "--no-stream") {
			return fmt.Errorf("add --no-stream so docker stats ends on its own")
		}
	}
	return nil
}

var systemdStatus = subcommands([]string{"status", "show", "list", "list-units", "list-unit-files", "list-timers", "list-sockets", "list-dependencies", "list-machines", "list-sessions", "list-users", "list-links", "is-active", "is-enabled", "is-failed", "cat", "get-default", "show-environment", "--version"}, []string{"-H", "--host", "-M", "--machine", "-p", "--property", "-t", "--type", "--state", "-n", "--lines", "-o", "--output"}, nil)

var rules = map[string]rule{
	// Files and text.
	"cat": anyArgs, "head": anyArgs, "tail": refuse("-f", "-F", "--follow", "--retry"), "ls": anyArgs, "stat": anyArgs, "file": anyArgs,
	"wc": anyArgs, "grep": anyArgs, "egrep": anyArgs, "fgrep": anyArgs, "rg": refuse("--pre"), "cut": anyArgs, "tr": anyArgs, "column": anyArgs,
	"jq": anyArgs, "yq": refuse("-i", "--inplace"), "sort": refuse("-o", "--output"), "uniq": uniqRule, "sed": sedRule,
	"awk": awkRule, "gawk": awkRule, "mawk": awkRule, "nl": anyArgs, "tac": anyArgs, "rev": anyArgs, "fold": anyArgs, "strings": anyArgs,
	"diff": anyArgs, "cmp": anyArgs, "comm": anyArgs, "base64": anyArgs, "xxd": anyArgs, "od": anyArgs, "hexdump": anyArgs,
	"md5sum": anyArgs, "sha1sum": anyArgs, "sha256sum": anyArgs, "sha512sum": anyArgs, "realpath": anyArgs, "readlink": anyArgs,
	"basename": anyArgs, "dirname": anyArgs, "tree": refuse("-o"), "du": anyArgs, "df": anyArgs, "find": refuse("-delete", "-exec", "-execdir", "-ok", "-okdir", "-fprint", "-fprint0", "-fprintf", "-fls"),
	"echo": anyArgs, "printf": anyArgs, "true": anyArgs, "false": anyArgs, "which": anyArgs, "test": anyArgs, "[": anyArgs,
	"lsattr": anyArgs, "getfacl": anyArgs,
	// The system.
	"uptime": anyArgs, "uname": anyArgs, "hostname": all(flagsOnly, refuse("-F", "--file", "-b", "--boot")), "id": anyArgs, "whoami": anyArgs, "groups": anyArgs, "date": dateRule,
	"ps": anyArgs, "pgrep": anyArgs, "pidof": anyArgs, "free": anyArgs, "vmstat": anyArgs, "iostat": anyArgs, "mpstat": anyArgs, "sar": anyArgs,
	"nproc": anyArgs, "lscpu": anyArgs, "lsmem": anyArgs, "lspci": anyArgs, "lsusb": anyArgs, "lsblk": anyArgs, "blkid": anyArgs, "findmnt": anyArgs,
	"mount": noArgs, "top": require("-b", "--batch"), "dmesg": refuse("-c", "-C", "--clear", "-D", "-E", "-n", "--console-off", "--console-on", "--console-level", "-w", "--follow", "-W", "--follow-new"),
	"last": anyArgs, "lastlog": anyArgs, "who": anyArgs, "w": anyArgs, "lsof": anyArgs, "numastat": anyArgs, "ulimit": flagsOnly,
	"journalctl": refuse("-f", "--follow", "--vacuum-size", "--vacuum-time", "--vacuum-files", "--rotate", "--flush", "--sync", "--relinquish-var", "--smart-relinquish-var", "--setup-keys", "--update-catalog"),
	"systemctl":  systemdStatus, "timedatectl": subcommands([]string{"status", "show", "list-timezones", "timesync-status", "show-timesync"}, nil, nil),
	"hostnamectl": subcommands([]string{"status", "show"}, nil, nil), "localectl": subcommands([]string{"status", "list-locales", "list-keymaps"}, nil, nil),
	"loginctl":   subcommands([]string{"list-sessions", "list-users", "list-seats", "show-session", "show-user", "session-status", "user-status"}, nil, nil),
	"networkctl": subcommands([]string{"list", "status", "lldp", "label"}, nil, nil), "resolvectl": subcommands([]string{"status", "query", "statistics", "dns", "domain"}, nil, nil),
	"sysctl": sysctlRule, "smartctl": refuse("-s", "--smart", "-o", "--offlineauto", "-S", "--saveauto", "-t", "--test", "-X", "--abort", "--set"),
	"mdadm": require("--detail", "-D", "--examine", "-E", "--query", "-Q"), "zpool": subcommands([]string{"status", "list", "iostat", "get", "history"}, nil, nil),
	"zfs": subcommands([]string{"list", "get"}, nil, nil), "pvs": anyArgs, "vgs": anyArgs, "lvs": anyArgs, "pvdisplay": anyArgs, "vgdisplay": anyArgs, "lvdisplay": anyArgs,
	// The network.
	// FreeBSD, OPNsense and pfSense.
	"sockstat": anyArgs, "kldstat": anyArgs, "freebsd-version": anyArgs, "opnsense-version": anyArgs, "ifconfig": ifconfigRule, "pfctl": pfctlRule, "sysrc": sysrcRule,
	"arp": onlyFlags("-a", "-n", "-an"), "ndp": onlyFlags("-a", "-n", "-an"), "service": serviceRule, "configctl": serviceRule,
	"pkg": subcommands([]string{"info", "version", "query", "search", "stats", "which"}, nil, nil),
	"ss":  anyArgs, "netstat": anyArgs, "ip": ipRule, "ping": require("-c"), "traceroute": anyArgs, "tracepath": anyArgs, "mtr": require("--report", "-r"),
	"dig": anyArgs, "nslookup": anyArgs, "host": anyArgs, "getent": anyArgs, "whois": anyArgs, "curl": curlRule, "ethtool": refuse("-s", "--change", "-K", "--features", "--offload", "-A", "--pause", "-C", "--coalesce", "-G", "--set-ring", "-L", "--set-channels", "-E", "--change-eeprom", "-f", "--flash", "-r", "--negotiate", "-p", "--identify", "-t", "--test", "--reset", "-W", "--set-dump"),
	"iptables": iptablesRule, "ip6tables": iptablesRule, "nft": subcommands([]string{"list"}, []string{"-f", "--file"}, nil), "ufw": subcommands([]string{"status", "show", "app"}, nil, nil),
	"openssl": all(refuse("-out", "-keyout"), subcommands([]string{"x509", "s_client", "version", "verify", "ciphers", "crl", "asn1parse"}, nil, nil)),
	"nc":      all(require("-z"), refuse("-e", "-c", "--exec", "--sh-exec", "-l", "--listen")),
	// Services.
	"nginx": require("-t", "-T", "-v", "-V"), "apachectl": require("-t", "-S", "-M", "configtest", "-v", "-V"), "apache2ctl": require("-t", "-S", "-M", "configtest", "-v", "-V"),
	"haproxy": require("-c", "-v", "-vv"), "caddy": subcommands([]string{"validate", "version", "list-modules", "fmt"}, nil, nil), "certbot": subcommands([]string{"certificates"}, nil, nil),
	"docker": all(dockerFollow, dockerRule), "podman": all(dockerFollow, dockerRule),
	"crictl":  all(refuse("-f", "--follow"), subcommands([]string{"ps", "pods", "images", "inspect", "inspecti", "inspectp", "logs", "stats", "statsp", "info", "version", "img"}, nil, nil)),
	"kubectl": kubectlRule, "helm": subcommands([]string{"list", "ls", "status", "history", "show", "version", "env", "search", "template", "lint"}, helmValueFlags, map[string]rule{
		"get": subcommands([]string{"values", "notes", "metadata"}, helmValueFlags, map[string]rule{"all": releaseSecrets, "manifest": releaseSecrets, "hooks": releaseSecrets}),
	}),
	"argocd": all(refuse("-f", "--follow", "--refresh", "--hard-refresh"), subcommands([]string{"version"}, argocdValueFlags, map[string]rule{
		"app":     subcommands([]string{"list", "get", "diff", "history", "logs", "resources"}, argocdValueFlags, nil),
		"appset":  subcommands([]string{"list", "get"}, argocdValueFlags, nil),
		"proj":    subcommands([]string{"list", "get"}, argocdValueFlags, nil),
		"repo":    subcommands([]string{"list", "get"}, argocdValueFlags, nil),
		"cluster": subcommands([]string{"list", "get"}, argocdValueFlags, nil),
	})),
	"flux":      all(refuse("-w", "--watch", "-f", "--follow"), subcommands([]string{"get", "events", "logs", "stats", "tree", "trace", "check", "version", "diff"}, kubectlValueFlags, nil)),
	"terraform": subcommands([]string{"version", "show", "output", "providers", "validate", "graph"}, nil, map[string]rule{"state": subcommands([]string{"list", "show"}, nil, nil), "plan": refuse("-out", "-destroy", "-replace")}),
	"git": subcommands([]string{"status", "log", "diff", "show", "describe", "rev-parse", "ls-files", "ls-remote", "blame", "shortlog"}, []string{"-C", "-c"}, map[string]rule{
		// With a name these would create a branch, a tag or a remote.
		"branch": flagsOnly, "tag": flagsOnly,
		"remote": subcommands([]string{"show", "get-url"}, nil, nil),
	}),
	"aws": all(cloudSecrets, cloudRule("describe", "list", "get")), "gcloud": all(cloudSecrets, cloudRule("list", "describe")), "az": all(cloudSecrets, cloudRule("list", "show")),
}

func onlyFlags(allowed ...string) rule {
	return func(args []string) error {
		for _, arg := range args {
			if !slices.Contains(allowed, arg) {
				return fmt.Errorf("%q could change the system; only %s are allowed", arg, strings.Join(allowed, " "))
			}
		}
		return nil
	}
}

// ifconfig shows an interface when given only its name; anything after the
// name configures it.
func ifconfigRule(args []string) error {
	names := 0
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			if !slices.Contains([]string{"-a", "-l", "-m", "-v", "-s", "-g"}, arg) {
				return fmt.Errorf("%s is not allowed here", arg)
			}
			continue
		}
		names++
	}
	if names > 1 {
		return fmt.Errorf("more than an interface name would configure it")
	}
	return nil
}

// pfctl reads only with -s; every other action loads, flushes or kills.
func pfctlRule(args []string) error {
	shows := false
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "-s" || arg == "-a" || arg == "-i":
			shows = shows || arg == "-s"
			i++
		case strings.HasPrefix(arg, "-s"):
			shows = true
		case slices.Contains([]string{"-v", "-vv", "-q", "-n", "-r"}, arg):
		default:
			return fmt.Errorf("%s could change the firewall; only pfctl -s is read-only", arg)
		}
	}
	if !shows {
		return fmt.Errorf("only pfctl -s is read-only")
	}
	return nil
}

func sysrcRule(args []string) error {
	for _, arg := range args {
		if strings.Contains(arg, "=") || strings.HasPrefix(arg, "-x") {
			return fmt.Errorf("%s would change rc.conf", arg)
		}
	}
	return nil
}

// serviceRule allows service NAME status and lists of services.
func serviceRule(args []string) error {
	if len(args) == 1 && slices.Contains([]string{"-e", "-l", "--status-all"}, args[0]) {
		return nil
	}
	if len(args) == 2 && slices.Contains([]string{"status", "onestatus"}, args[1]) && !strings.HasPrefix(args[0], "-") {
		return nil
	}
	return fmt.Errorf("only NAME status is read-only")
}
