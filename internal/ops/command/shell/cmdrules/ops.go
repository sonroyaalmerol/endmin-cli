package cmdrules

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// curlValues are the short options of curl that take a value, which may
// follow without a space and after other short options.
const curlValues = "AbcCdDeEFhHKmoPQrTtuUwxXyYz"

// curlSends are options of curl that send data, write files or read more
// options.
var curlSends = []string{"-d", "--data", "--data-raw", "--data-binary", "--data-urlencode", "--data-ascii", "--json", "-F", "--form", "--form-string", "-T", "--upload-file", "-O", "--remote-name", "--remote-name-all", "-K", "--config", "-c", "--cookie-jar", "--create-dirs", "-D", "--dump-header", "--trace", "--trace-ascii", "--stderr", "--etag-save", "--hsts", "--alt-svc", "--libcurl", "-Q", "--quote", "-J", "--remote-header-name", "--output-dir"}

// CurlOption is one option of curl with its value.
type CurlOption struct{ Name, Value string }

// CurlOptions takes bundled options such as -sSXPOST apart.
func CurlOptions(args []string) []CurlOption {
	var out []CurlOption
	next := func(i *int) string {
		*i++
		if *i < len(args) {
			return args[*i]
		}
		return ""
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if strings.HasPrefix(arg, "--") {
			name, value, assigned := strings.Cut(arg, "=")
			option := CurlOption{Name: name, Value: value}
			if !assigned && slices.Contains([]string{"--request", OutputFlag}, name) {
				option.Value = next(&i)
			}
			out = append(out, option)
			continue
		}
		if len(arg) < 2 || arg[0] != '-' {
			continue
		}
		for j := 1; j < len(arg); j++ {
			option := CurlOption{Name: "-" + arg[j:j+1]}
			if strings.IndexByte(curlValues, arg[j]) >= 0 {
				if option.Value = arg[j+1:]; option.Value == "" {
					option.Value = next(&i)
				}
				j = len(arg)
			}
			out = append(out, option)
		}
	}
	return out
}

// curl may only fetch: methods other than GET and HEAD, request bodies and
// files it would write are refused.
func CurlRule(args []string) error {
	for _, option := range CurlOptions(args) {
		name, value := option.Name, option.Value
		switch name {
		case "-X", "--request":
			if m := strings.ToUpper(value); m != "GET" && m != "HEAD" {
				return fmt.Errorf("-X %s would change something%s", value, Propose)
			}
			continue
		case "-o", "--output":
			if value == "/dev/null" || value == "-" {
				continue
			}
			return fmt.Errorf("%s writes a file%s", name, Propose)
		}
		// curl takes any beginning of a long option that is not ambiguous.
		if slices.Contains(curlSends, name) || len(name) > 4 && strings.HasPrefix(name, "--") && slices.ContainsFunc(curlSends, func(flag string) bool { return strings.HasPrefix(flag, name) && name != "--trace-time" }) {
			return fmt.Errorf("%s sends data or writes a file%s", name, Propose)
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
	resources := args
	if at := firstPositional(args, KubectlValueFlags...); at >= 0 {
		resources = Positionals(args[at+1:], KubectlValueFlags...)
	}
	for _, arg := range resources {
		for _, part := range strings.Split(strings.ToLower(arg), ",") {
			kind, _, _ := strings.Cut(part, "/")
			if kind == "secret" || kind == "secrets" {
				reading = true
			}
		}
	}
	if slices.ContainsFunc(args, func(arg string) bool { return strings.HasPrefix(arg, "--raw") || arg == "dump" }) {
		return errors.New("--raw and dump print Secret data as well; name the kind of object")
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
				return errors.New("printing Secret data would send the values to the model; use kubectl describe secret, which shows the keys only")
			}
		}
	}
	return nil
}

// CloudSecrets refuses the read calls that return secret values.
func CloudSecrets(args []string) error {
	joined := " " + strings.Join(args, " ") + " "
	for _, bad := range []string{" get-secret-value ", " --with-decryption ", " keyvault secret show ", " secrets versions access "} {
		if strings.Contains(joined, bad) {
			return errors.New("this would send a secret value to the model; read it from the console instead")
		}
	}
	return nil
}

func IPRule(args []string) error {
	pos := Positionals(args, "-n", "-netns", "-f", "-family")
	if len(pos) <= 1 {
		return nil
	}
	if slices.Contains([]string{"show", "list", "ls", "get"}, pos[1]) {
		return nil
	}
	return fmt.Errorf("ip %s %s would change the network; only show, list and get are read-only", pos[0], pos[1])
}

func IptablesRule(args []string) error {
	for _, arg := range args {
		if slices.Contains([]string{"-L", "--list", "-S", "--list-rules", "-n", "--numeric", "-v", "--verbose", "-t", "--table", "-x", "--exact", "--line-numbers", "-w", "--wait"}, arg) || !strings.HasPrefix(arg, "-") {
			continue
		}
		return fmt.Errorf("%s would change the firewall; use -L, -S or -n -v", arg)
	}
	return Require("-L", "--list", "-S", "--list-rules")(args)
}

func SysctlRule(args []string) error {
	for _, arg := range args {
		if arg == "-w" || arg == "--write" || arg == "-p" || arg == "--load" || arg == "--system" || strings.Contains(arg, "=") {
			return fmt.Errorf("%q would set a kernel parameter", arg)
		}
	}
	return nil
}

// CloudRule allows cloud CLIs only with verbs that read: describe, list and
// get for aws, list and describe for gcloud, list and show for az.
func CloudRule(verbs ...string) Rule {
	return func(args []string) error {
		pos := Positionals(args, "--region", "--profile", "--project", OutputFlag, "-o", "--query", "--format", "--subscription", "-g", "--resource-group")
		for _, arg := range pos {
			for _, verb := range verbs {
				if arg == verb || strings.HasPrefix(arg, verb+"-") {
					return nil
				}
			}
		}
		if len(pos) >= 2 && pos[0] == "s3" && pos[1] == "ls" {
			return nil
		}
		if len(pos) >= 2 && pos[0] == "logging" && pos[1] == "read" {
			return nil
		}
		if len(args) > 0 && (args[0] == "--version" || args[0] == "version") {
			return nil
		}
		return fmt.Errorf("only %s operations are read-only", strings.Join(verbs, ", "))
	}
}

var (
	gitConfigReadFlags       = []string{listFlag, "-l", "--get", "--get-all", "--get-regexp", "--get-urlmatch"}
	gitConfigOutputFlags     = []string{"--show-origin", "--show-scope"}
	gitConfigRefused         = []string{"--unset", "--unset-all", "--add", "--replace-all", "--edit", "-e", "--rename-section", "--remove-section", "--comment", "--fixed-value"}
	gitConfigValues          = []string{fileFlag, "-f", "--blob", "--type", "--default"}
	gitConfigScopes          = []string{"--global", "--system", "--local", "--worktree"}
	gitConfigPositionalVerbs = []string{"edit", "set", "unset", "rename-section", "remove-section"}
)

func GitConfigRule(args []string) error {
	if err := RefuseExact(gitConfigRefused...)(args); err != nil {
		return err
	}
	read := false
	pos := []string{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, _, assigned := strings.Cut(arg, "=")
		if slices.Contains(gitConfigReadFlags, name) {
			read = true
			continue
		}
		if slices.Contains(gitConfigOutputFlags, name) || slices.Contains(gitConfigScopes, name) {
			continue
		}
		if slices.Contains(gitConfigValues, name) {
			if !assigned {
				i++
			}
			continue
		}
		if strings.HasPrefix(arg, "-") {
			return fmt.Errorf("%s is not allowed; git config may only read", arg)
		}
		pos = append(pos, arg)
	}
	for _, verb := range gitConfigPositionalVerbs {
		if slices.Contains(pos, verb) {
			return fmt.Errorf("git config %s would change the config; only read-only queries are allowed", verb)
		}
	}
	if read {
		return nil
	}
	if len(pos) == 1 {
		return nil
	}
	if len(pos) == 0 {
		return fmt.Errorf("git config needs a key or %s to read", listFlag)
	}
	return fmt.Errorf("git config %s would set a value; only read-only queries are allowed", pos[0])
}

var KubectlValueFlags = []string{"-n", "--namespace", "--context", "--cluster", "--user", KubeconfigFlag, "-l", "--selector", "-o", OutputFlag, "-c", "--container", "--field-selector", "--sort-by", "--tail", "--since", "--since-time", "-f", "--filename", "--request-timeout", "--chunk-size", "--template", "-L", "--label-columns", "--server", "-s"}

// ReleaseSecrets refuses the parts of helm get that print the Secrets a
// release contains.
func ReleaseSecrets([]string) error {
	return errors.New("this prints the release's Secret data; read the live objects with kubectl, or use helm get values, notes or metadata")
}

func KubectlRule(args []string) error {
	follow := []string{"-w", "--watch", "--watch-only", "-i", "--stdin", "-t", "--tty"}
	if at := firstPositional(args, KubectlValueFlags...); at >= 0 && args[at] == logsSubcommand {
		follow = append(follow, "-f", followFlag)
	}
	if err := Refuse(follow...)(args); err != nil {
		return err
	}
	if err := kubectlSecrets(args); err != nil {
		return err
	}
	return Subcommands(
		[]string{"get", "describe", "logs", "top", "explain", "api-resources", "api-versions", "version", "cluster-info", "events"},
		KubectlValueFlags,
		map[string]Rule{
			"config":  Subcommands([]string{"view", "get-contexts", "current-context", "get-clusters", "get-users"}, nil, nil),
			"auth":    Subcommands([]string{"can-i", "whoami"}, nil, nil),
			"rollout": Subcommands([]string{"status", "history"}, nil, nil),
		},
	)(args)
}

func DockerFollow(args []string) error {
	compose := slices.Index(args, "compose")
	sub := -1
	if compose >= 0 {
		sub = firstPositional(args[compose+1:], "-f", fileFlag, "-p", "--project-name", "--project-directory", "--env-file")
		if sub >= 0 {
			sub += compose + 1
		}
	}
	composeValue := false
	for i, arg := range args {
		value := composeValue
		composeValue = false
		if !value {
			value = arg == "-f" || arg == fileFlag
			composeValue = value
		}
		file := value || strings.HasPrefix(arg, "-f=") || strings.HasPrefix(arg, "--file=") || len(arg) > 2 && strings.HasPrefix(arg, "-f")
		if file && compose >= 0 && i > compose && i <= sub {
			continue
		}
		if err := Refuse("-f", followFlag)([]string{arg}); err != nil {
			return err
		}
	}
	for i, arg := range args {
		if arg == "stats" && !slices.Contains(args[i:], "--no-stream") {
			return errors.New("add --no-stream so docker stats ends on its own")
		}
	}
	return nil
}

// ifconfig shows an interface when given only its name; anything after the
// name configures it.
func IfconfigRule(args []string) error {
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
		return errors.New("more than an interface name would configure it")
	}
	return nil
}

// pfctl reads only with -s; every other action loads, flushes or kills.
func PfctlRule(args []string) error {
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
		return errors.New("only pfctl -s is read-only")
	}
	return nil
}

func SysrcRule(args []string) error {
	for _, arg := range args {
		if strings.Contains(arg, "=") || strings.HasPrefix(arg, "-x") {
			return fmt.Errorf("%s would change rc.conf", arg)
		}
	}
	return nil
}

// ServiceRule allows service NAME status and lists of services.
func ServiceRule(args []string) error {
	if len(args) == 1 && slices.Contains([]string{"-e", "-l", "--status-all"}, args[0]) {
		return nil
	}
	if len(args) == 2 && slices.Contains([]string{"status", "onestatus"}, args[1]) && !strings.HasPrefix(args[0], "-") {
		return nil
	}
	return errors.New("only NAME status is read-only")
}

func CommandRule(args []string) error {
	if len(args) > 0 && (args[0] == "-v" || args[0] == "-V") {
		return nil
	}
	return errors.New("command is only read-only with -v or -V, which only look up programs")
}
