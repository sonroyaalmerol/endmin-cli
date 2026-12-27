package shell

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// rule checks the arguments of one command; nil means they only read.
type rule func(args []string) error

// propose is what a model can do instead, where it has a tool for changes.
const propose = "; a change goes through ops_exec with why and check"

const (
	outputFlag     = "--output"
	followFlag     = "--follow"
	fileFlag       = "--file"
	execFlag       = "--exec"
	listFlag       = "--list"
	showVerb       = "show"
	listVerb       = "list"
	printVerb      = "print"
	describeVerb   = "describe"
	configVerb     = "config"
	kubeconfigFlag = "--kubeconfig"
	configFileFlag = "--config"
	logsSubcommand = "logs"
	versionFlag    = "--version"
	outputFormat   = "--output-format"
	decodeFlag     = "--decode"
	verboseFlag    = "--verbose"
	helpFlag       = "--help"
	versionVerb    = "version"
	inspectVerb    = "inspect"
	getVerb        = "get"
	getFlag        = "--get"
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
	"kubectl": {kubeconfigFlag},
	"helm":    {kubeconfigFlag},
	"flux":    {kubeconfigFlag},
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
		return fmt.Errorf("%s is not a command known to be read-only%s", c.Name, propose)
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
func anyArgs([]string) error { return nil }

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

// refuseExact is refuse for programs whose options are never bundled.
func refuseExact(flags ...string) rule {
	return func(args []string) error {
		for _, arg := range args {
			if name, _, _ := strings.Cut(arg, "="); slices.Contains(flags, name) {
				return fmt.Errorf("%s is not allowed here", arg)
			}
		}
		return nil
	}
}

// xxd writes a file when it is given a second name.
func xxdRule(args []string) error {
	if len(positionals(args, "-c", "-g", "-l", "-o", "-s", "-n", "-cols", "-len", "-seek")) > 1 {
		return errors.New("a second file argument would be written; give xxd at most one input")
	}
	return nil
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
		return errors.New("arguments would change the system; run it without any")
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

func sedRule(args []string) error {
	if len(args) == 1 && args[0] == versionFlag {
		return nil
	}
	scripts := []string{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "-e" || arg == "--expression" {
			if i+1 >= len(args) {
				return errors.New("give sed a print script after -e")
			}
			i++
			scripts = append(scripts, args[i])
			continue
		}
		if expr, ok := strings.CutPrefix(arg, "--expression="); ok {
			scripts = append(scripts, expr)
			continue
		}
		if strings.HasPrefix(arg, "-e") && len(arg) > 2 {
			scripts = append(scripts, arg[2:])
			continue
		}
		if arg == "-n" || arg == "-E" || arg == "-r" || arg == "--quiet" || arg == "--silent" {
			continue
		}
		if strings.HasPrefix(arg, "-") {
			return fmt.Errorf("%s is not allowed; sed may only print, as in sed -n '10,40p'", arg)
		}
		if len(scripts) == 0 {
			scripts = append(scripts, arg)
		}
	}
	if len(scripts) == 0 {
		return errors.New("give sed a print script, as in sed -n '10,40p' or sed -n '/error/p'")
	}
	for _, script := range scripts {
		if err := sedScript(script); err != nil {
			return fmt.Errorf("the script %q %w", script, err)
		}
	}
	return nil
}

var errSedControlEscape = errors.New(`uses the \c escape`)

type sedParser struct {
	src string
	at  int
}

func (p *sedParser) done() bool { return p.at >= len(p.src) }

func (p *sedParser) peek() byte {
	if p.done() {
		return 0
	}
	return p.src[p.at]
}

func (p *sedParser) spaces() {
	for !p.done() && (p.src[p.at] == ' ' || p.src[p.at] == '\t') {
		p.at++
	}
}

func sedScript(script string) error {
	if strings.ContainsAny(script, "\r\n") {
		return errors.New("may not span lines")
	}
	p := sedParser{src: script}
	commands := 0
	for {
		p.spaces()
		if p.done() {
			break
		}
		if p.peek() == ';' {
			p.at++
			continue
		}
		if err := p.command(); err != nil {
			return err
		}
		commands++
		p.spaces()
		if p.done() {
			break
		}
		if p.peek() != ';' {
			return errors.New("must separate commands with ;")
		}
		p.at++
	}
	if commands == 0 {
		return errors.New("has no commands, as in sed -n '10,40p' or sed -n '/error/p'")
	}
	return nil
}

func (p *sedParser) command() error {
	if err := p.address(); err != nil {
		return err
	}
	p.spaces()
	switch p.peek() {
	case 'p':
		p.at++
		return nil
	case 's':
		p.at++
		return p.substitute()
	case 0:
		return errors.New("ends with an address and no command")
	}
	return fmt.Errorf("uses the %q command; only p and s may print", string(p.peek()))
}

func (p *sedParser) address() error {
	first, err := p.addressPart()
	if err != nil || !first {
		return err
	}
	p.spaces()
	if p.peek() != ',' {
		return nil
	}
	p.at++
	p.spaces()
	second, err := p.addressPart()
	if err != nil {
		return err
	}
	if !second {
		return errors.New("has a comma without a second address")
	}
	return nil
}

func (p *sedParser) addressPart() (bool, error) {
	switch c := p.peek(); {
	case c == '$':
		p.at++
		return true, nil
	case c >= '0' && c <= '9':
		for !p.done() && p.src[p.at] >= '0' && p.src[p.at] <= '9' {
			p.at++
		}
		return true, nil
	case c == '/':
		return true, p.regex('/')
	}
	return false, nil
}

func (p *sedParser) regex(delim byte) error {
	p.at++
	found, err := p.scan(delim, true)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("opens a %s regex that never closes", string(delim))
	}
	return nil
}

func (p *sedParser) scan(delim byte, brackets bool) (bool, error) {
	for !p.done() {
		switch c := p.src[p.at]; {
		case c == '\\':
			if p.at+1 >= len(p.src) {
				return false, errors.New("ends with a lone backslash")
			}
			if brackets && p.src[p.at+1] == 'c' {
				return false, errSedControlEscape
			}
			p.at += 2
		case c == delim:
			p.at++
			return true, nil
		case brackets && c == '[':
			if err := p.bracket(delim); err != nil {
				return false, err
			}
		default:
			p.at++
		}
	}
	return false, nil
}

func (p *sedParser) bracket(delim byte) error {
	p.at++
	if p.peek() == '^' {
		p.at++
	}
	first := true
	for !p.done() {
		c := p.src[p.at]
		if c == delim {
			return fmt.Errorf("uses the %s delimiter inside a [ bracket", string(delim))
		}
		switch {
		case c == ']' && !first:
			p.at++
			return nil
		case c == '\\':
			if p.at+1 >= len(p.src) {
				return errors.New("ends with a lone backslash")
			}
			if p.src[p.at+1] == 'c' {
				return errSedControlEscape
			}
			p.at += 2
		case c == '[' && p.at+1 < len(p.src) && strings.IndexByte(":.=", p.src[p.at+1]) >= 0:
			marker := p.src[p.at+1]
			rest := p.src[p.at+2:]
			end := string(marker) + "]"
			next := strings.Index(rest, end)
			if next < 0 {
				return errors.New("opens a [ bracket that never closes")
			}
			if strings.IndexByte(rest[:next], marker) >= 0 {
				return errors.New("has an ambiguous [ bracket")
			}
			if marker == delim || strings.IndexByte(rest[:next], delim) >= 0 {
				return fmt.Errorf("uses the %s delimiter inside a [ bracket", string(delim))
			}
			if strings.Contains(rest[:next], `\c`) {
				return errSedControlEscape
			}
			p.at += 2 + next + 2
		default:
			p.at++
		}
		first = false
	}
	return errors.New("opens a [ bracket that never closes")
}

func (p *sedParser) substitute() error {
	if p.done() {
		return errors.New("uses s without a delimiter")
	}
	delim := p.src[p.at]
	if delim < 0x21 || delim > 0x7e || delim == '\\' {
		return fmt.Errorf("uses %q as the s delimiter, which is not allowed", string(delim))
	}
	if err := p.regex(delim); err != nil {
		return err
	}
	found, err := p.scan(delim, false)
	if err != nil {
		return err
	}
	if !found {
		return errors.New("ends s before its replacement closes")
	}
	return p.substitutionFlags()
}

func (p *sedParser) substitutionFlags() error {
	counted := false
	for !p.done() {
		c := p.src[p.at]
		if c == ' ' || c == '\t' || c == ';' {
			return nil
		}
		if c >= '0' && c <= '9' {
			if counted {
				return errors.New("gives s more than one count")
			}
			start := p.at
			for !p.done() && p.src[p.at] >= '0' && p.src[p.at] <= '9' {
				p.at++
			}
			if strings.Trim(p.src[start:p.at], "0") == "" {
				return errors.New("gives s a count of zero")
			}
			counted = true
			continue
		}
		if strings.IndexByte("gpIi", c) < 0 {
			return fmt.Errorf("uses the s option %q; only g, p, I, i and a count may print", string(c))
		}
		p.at++
	}
	return nil
}

var (
	awkValueFlags   = []string{"-F", "--field-separator", "-v", "--assign"}
	awkRefusedFlags = []string{"-f", fileFlag, "-i", "--include", "-l", "--load", "-E", execFlag, "-o", "--pretty-print", "-d", "--dump-variables", "-p", "--profile"}
	awkRefusedWords = []string{"getline", "close(", "@include", "@load"}
	awkSystemCall   = base.LazyRegexp(`\bsystem\b`)
)

// awk programs may not run commands or write files.
func awkRule(args []string) error {
	program := ""
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			if i+1 < len(args) {
				program = args[i+1]
			}
			break
		}
		if len(arg) > 1 && arg[0] == '-' {
			if err := awkFlag(arg, args, &i); err != nil {
				return err
			}
			continue
		}
		if program == "" {
			program = arg
		}
	}
	if program == "" {
		return nil
	}
	for _, bad := range awkRefusedWords {
		if strings.Contains(program, bad) {
			return fmt.Errorf("awk programs may not use %q", bad)
		}
	}
	if awkSystemCall().MatchString(program) {
		return fmt.Errorf("awk programs may not use %q", "system")
	}
	if awkRedirects(program) {
		return errors.New("awk print redirection or pipes are not allowed")
	}
	return nil
}

func awkFlag(arg string, args []string, i *int) error {
	name, _, assigned := strings.Cut(arg, "=")
	if slices.Contains(awkValueFlags, name) {
		if !assigned {
			*i++
		}
		return nil
	}
	if len(name) > 2 && name[0] == '-' && name[1] != '-' {
		if name[1] == 'F' || name[1] == 'v' {
			return nil
		}
		if strings.ContainsRune("filEodp", rune(name[1])) {
			return fmt.Errorf("%s reads or writes more than the program; give awk only its text", arg)
		}
	}
	if slices.Contains(awkRefusedFlags, name) || strings.HasPrefix(name, "--") && slices.ContainsFunc(awkRefusedFlags, func(flag string) bool { return strings.HasPrefix(flag, "--") && strings.HasPrefix(flag, name) }) {
		return fmt.Errorf("%s reads or writes more than the program; give awk only its text", arg)
	}
	if strings.HasPrefix(name, "-") {
		return fmt.Errorf("%s is not an awk option known to be read-only; give awk only its text", arg)
	}
	return nil
}

func awkRedirects(program string) bool {
	printing := false
	paren, bracket := 0, 0
	var quote byte
	regex := false
	prev := byte(0)
	prevWord := ""
	word := ""
	for i := 0; i < len(program); i++ {
		c := program[i]
		if quote != 0 {
			if c == '\\' && quote == '"' && i+1 < len(program) {
				i++
			} else if c == quote {
				quote = 0
			}
			continue
		}
		if regex {
			if c == '\\' && i+1 < len(program) {
				i++
			} else if c == '/' {
				regex = false
			}
			continue
		}
		if c == '\\' && i+1 < len(program) {
			if program[i+1] == '\n' {
				i++
				continue
			}
			if program[i+1] == '\r' && i+2 < len(program) && program[i+2] == '\n' {
				i += 2
				continue
			}
		}
		if isAwkIdent(c) {
			word += string(c)
			prev = c
			continue
		}
		if word != "" {
			if word == "print" || word == "printf" {
				printing = true
			}
			prevWord = word
			word = ""
		}
		if c == '"' {
			quote = c
			prev = c
			continue
		}
		if c == '/' && (awkRegexStart(prev) || awkRegexWord(prevWord)) && strings.ContainsRune(program[i+1:], '/') {
			regex = true
			prev = c
			prevWord = ""
			continue
		}
		switch c {
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case '[':
			bracket++
		case ']':
			if bracket > 0 {
				bracket--
			}
		case ';', '{', '}', '\n':
			if paren == 0 && bracket == 0 {
				printing = false
			}
		case '>', '|':
			if printing && paren == 0 && bracket == 0 {
				return true
			}
		}
		if c != ' ' && c != '\t' && c != '\r' {
			prev = c
			prevWord = ""
		}
	}
	return false
}

func isAwkIdent(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
}

func awkRegexStart(prev byte) bool {
	return prev == 0 || strings.ContainsRune("(,;{}[~!=&|?:\n", rune(prev))
}

func awkRegexWord(word string) bool {
	switch word {
	case "print", "printf", "return", "in", "case", "do", "else":
		return true
	}
	return false
}

func uniqRule(args []string) error {
	if len(positionals(args, "-f", "-s", "-w", "--skip-fields", "--skip-chars", "--check-chars")) > 1 {
		return errors.New("a second file argument would be written; give uniq at most one input")
	}
	return nil
}

func dateRule(args []string) error {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			if i+1 < len(args) {
				return fmt.Errorf("%q would set the clock", args[i+1])
			}
			return nil
		}
		if strings.HasPrefix(arg, "+") {
			continue
		}
		if strings.HasPrefix(arg, "--") {
			name, _, assigned := strings.Cut(arg, "=")
			switch name {
			case "--date", "--reference", fileFlag, "--rfc-3339":
				if !assigned {
					i++
				}
			case "--iso-8601", "--utc", "--universal", "--rfc-email", "--rfc-2822", "--debug", verboseFlag, helpFlag, versionFlag:
			default:
				if strings.HasPrefix(arg, "--set") {
					return fmt.Errorf("%q would set the clock", arg)
				}
				return fmt.Errorf("%s is not an option known to be read-only; date may only show the date", arg)
			}
			continue
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if err := dateShort(arg, &i); err != nil {
				return err
			}
			continue
		}
		return fmt.Errorf("%q would set the clock", arg)
	}
	return nil
}

func dateShort(arg string, i *int) error {
	for j := 1; j < len(arg); j++ {
		switch arg[j] {
		case 'd', 'r', 'f', 'v':
			if j == len(arg)-1 {
				*i++
			}
			return nil
		case 'I':
			return nil
		case 's':
			return fmt.Errorf("%q would set the clock", arg)
		case 'u', 'R', 'j', 'n':
		default:
			return fmt.Errorf("-%c is not an option known to be read-only; date may only show the date", arg[j])
		}
	}
	return nil
}

// curlValues are the short options of curl that take a value, which may
// follow without a space and after other short options.
const curlValues = "AbcCdDeEFhHKmoPQrTtuUwxXyYz"

// curlSends are options of curl that send data, write files or read more
// options.
var curlSends = []string{"-d", "--data", "--data-raw", "--data-binary", "--data-urlencode", "--data-ascii", "--json", "-F", "--form", "--form-string", "-T", "--upload-file", "-O", "--remote-name", "--remote-name-all", "-K", "--config", "-c", "--cookie-jar", "--create-dirs", "-D", "--dump-header", "--trace", "--trace-ascii", "--stderr", "--etag-save", "--hsts", "--alt-svc", "--libcurl", "-Q", "--quote", "-J", "--remote-header-name", "--output-dir"}

// curlOption is one option of curl with its value.
type curlOption struct{ name, value string }

// curlOptions takes bundled options such as -sSXPOST apart.
func curlOptions(args []string) []curlOption {
	var out []curlOption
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
			option := curlOption{name: name, value: value}
			if !assigned && slices.Contains([]string{"--request", outputFlag}, name) {
				option.value = next(&i)
			}
			out = append(out, option)
			continue
		}
		if len(arg) < 2 || arg[0] != '-' {
			continue
		}
		for j := 1; j < len(arg); j++ {
			option := curlOption{name: "-" + arg[j:j+1]}
			if strings.IndexByte(curlValues, arg[j]) >= 0 {
				if option.value = arg[j+1:]; option.value == "" {
					option.value = next(&i)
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
func curlRule(args []string) error {
	for _, option := range curlOptions(args) {
		name, value := option.name, option.value
		switch name {
		case "-X", "--request":
			if m := strings.ToUpper(value); m != "GET" && m != "HEAD" {
				return fmt.Errorf("-X %s would change something%s", value, propose)
			}
			continue
		case "-o", "--output":
			if value == "/dev/null" || value == "-" {
				continue
			}
			return fmt.Errorf("%s writes a file%s", name, propose)
		}
		// curl takes any beginning of a long option that is not ambiguous.
		if slices.Contains(curlSends, name) || len(name) > 4 && strings.HasPrefix(name, "--") && slices.ContainsFunc(curlSends, func(flag string) bool { return strings.HasPrefix(flag, name) && name != "--trace-time" }) {
			return fmt.Errorf("%s sends data or writes a file%s", name, propose)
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
	if at := firstPositional(args, kubectlValueFlags...); at >= 0 {
		resources = positionals(args[at+1:], kubectlValueFlags...)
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

// cloudSecrets refuses the read calls that return secret values.
func cloudSecrets(args []string) error {
	joined := " " + strings.Join(args, " ") + " "
	for _, bad := range []string{" get-secret-value ", " --with-decryption ", " keyvault secret show ", " secrets versions access "} {
		if strings.Contains(joined, bad) {
			return errors.New("this would send a secret value to the model; read it from the console instead")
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
		pos := positionals(args, "--region", "--profile", "--project", outputFlag, "-o", "--query", "--format", "--subscription", "-g", "--resource-group")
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

func gitConfigRule(args []string) error {
	if err := refuseExact(gitConfigRefused...)(args); err != nil {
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

var kubectlValueFlags = []string{"-n", "--namespace", "--context", "--cluster", "--user", kubeconfigFlag, "-l", "--selector", "-o", outputFlag, "-c", "--container", "--field-selector", "--sort-by", "--tail", "--since", "--since-time", "-f", "--filename", "--request-timeout", "--chunk-size", "--template", "-L", "--label-columns", "--server", "-s"}

var (
	helmValueFlags   = []string{"-n", "--namespace", "--kube-context", kubeconfigFlag, "-o", outputFlag, "--revision"}
	argocdValueFlags = []string{"--server", "--argocd-context", configFileFlag, "--kube-context", "-N", "--app-namespace", "-o", outputFlag}
)

// releaseSecrets refuses the parts of helm get that print the Secrets a
// release contains.
func releaseSecrets([]string) error {
	return errors.New("this prints the release's Secret data; read the live objects with kubectl, or use helm get values, notes or metadata")
}

func kubectlRule(args []string) error {
	follow := []string{"-w", "--watch", "--watch-only", "-i", "--stdin", "-t", "--tty"}
	if at := firstPositional(args, kubectlValueFlags...); at >= 0 && args[at] == logsSubcommand {
		follow = append(follow, "-f", followFlag)
	}
	if err := refuse(follow...)(args); err != nil {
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
		if err := refuse("-f", followFlag)([]string{arg}); err != nil {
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

var systemdStatus = subcommands([]string{"status", "show", "list", "list-units", "list-unit-files", "list-timers", "list-sockets", "list-dependencies", "list-machines", "list-sessions", "list-users", "list-links", "is-active", "is-enabled", "is-failed", "cat", "get-default", "show-environment", "--version"}, []string{"-H", "--host", "-M", "--machine", "-p", "--property", "-t", "--type", "--state", "-n", "--lines", "-o", "--output"}, nil)

var rules = map[string]rule{
	// Files and text.
	"tail": refuse("-f", "-F", "--follow", "--retry"),
	"rg":   refuse("--pre", "--hostname-bin"), "file": refuse("-C", "--compile"), "xxd": xxdRule,
	"yq": refuse("-i", "--inplace", "-s", "--split-exp", "--split-exp-file"), "sort": refuse("-o", "--output", "--compress-program"), "uniq": uniqRule, "sed": sedRule,
	"awk": awkRule, "gawk": awkRule, "mawk": awkRule,

	"tree": refuse("-o", "--output"), "find": refuse("-delete", "-exec", "-execdir", "-ok", "-okdir", "-fprint", "-fprint0", "-fprintf", "-fls"),

	"command": commandRule, "zstd": zstdRule("zstd", zstdNeedsBoth), "zstdcat": zstdRule("zstdcat", zstdNeedsNothing), "unzstd": zstdRule("unzstd", zstdNeedsStdout),
	"tar": tarRule, "dpkg": dpkgRule, "proxmox-backup-manager": proxmoxManagerRule, "proxmox-backup-debug": proxmoxDebugRule,

	// The system.
	"hostname": all(flagsOnly, refuse("-F", "--file", "-b", "--boot")), "date": dateRule,

	"mount": noArgs, "top": require("-b", "--batch"), "dmesg": refuse("-c", "-C", "--clear", "-D", "-E", "-n", "--console-off", "--console-on", "--console-level", "-w", "--follow", "-W", "--follow-new"),
	"ulimit":     flagsOnly,
	"journalctl": refuse("-f", "--follow", "--vacuum-size", "--vacuum-time", "--vacuum-files", "--rotate", "--flush", "--sync", "--relinquish-var", "--smart-relinquish-var", "--setup-keys", "--update-catalog", "--cursor-file"),
	"systemctl":  systemdStatus, "timedatectl": subcommands([]string{"status", "show", "list-timezones", "timesync-status", "show-timesync"}, nil, nil),
	"hostnamectl": subcommands([]string{"status", "show"}, nil, nil), "localectl": subcommands([]string{"status", "list-locales", "list-keymaps"}, nil, nil),
	"loginctl":   subcommands([]string{"list-sessions", "list-users", "list-seats", "show-session", "show-user", "session-status", "user-status"}, nil, nil),
	"log":        subcommands([]string{showVerb}, nil, nil),
	"launchctl":  subcommands([]string{listVerb, printVerb}, nil, nil),
	"networkctl": subcommands([]string{"list", "status", "lldp", "label"}, nil, nil), "resolvectl": subcommands([]string{"status", "query", "statistics", "dns", "domain"}, nil, nil),
	"sysctl": sysctlRule, "smartctl": refuse("-s", "--smart", "-o", "--offlineauto", "-S", "--saveauto", "-t", "--test", "-X", "--abort", "--set"),
	"mdadm": require("--detail", "-D", "--examine", "-E", "--query", "-Q"), "zpool": subcommands([]string{"status", "list", "iostat", "get", "history"}, nil, nil),
	"zfs": subcommands([]string{"list", "get"}, nil, nil),
	// The network.
	// FreeBSD, OPNsense and pfSense.
	"ifconfig": ifconfigRule, "pfctl": pfctlRule, "sysrc": sysrcRule,
	"arp": onlyFlags("-a", "-n", "-an"), "ndp": onlyFlags("-a", "-n", "-an"), "service": serviceRule, "configctl": serviceRule,
	"pkg": subcommands([]string{"info", "version", "query", "search", "stats", "which"}, nil, nil),
	"ss":  refuse("-K", "--kill", "-D", "--diag", "-E", "--events"), "ip": all(refuseExact("-b", "-batch", "-force"), ipRule), "ping": require("-c"), "mtr": require("--report", "-r"),
	"curl": curlRule, "ethtool": refuse("-s", "--change", "-K", "--features", "--offload", "-A", "--pause", "-C", "--coalesce", "-G", "--set-ring", "-L", "--set-channels", "-E", "--change-eeprom", "-f", "--flash", "-r", "--negotiate", "-p", "--identify", "-t", "--test", "--reset", "-W", "--set-dump"),
	"iptables": iptablesRule, "ip6tables": iptablesRule, "nft": subcommands([]string{"list"}, []string{"-f", "--file"}, nil), "ufw": subcommands([]string{"status", "show", "app"}, nil, nil),
	"openssl": all(refuse("-out", "-keyout"), subcommands([]string{"x509", "s_client", "version", "verify", "ciphers", "crl", "asn1parse"}, nil, nil)),
	"nc":      all(require("-z", "-zv", "-vz"), refuse("-e", "-c", "--exec", "--sh-exec", "-l", "--listen")),
	// Services.
	"nginx": all(require("-t", "-T", "-v", "-V"), refuse("-s", "-g")), "apachectl": all(require("-t", "-S", "-M", "configtest", "-v", "-V"), refuse("-k")), "apache2ctl": all(require("-t", "-S", "-M", "configtest", "-v", "-V"), refuse("-k")),
	"haproxy": require("-c", "-v", "-vv"), "caddy": all(refuse("--overwrite", "-w"), subcommands([]string{"validate", "version", "list-modules", "fmt"}, nil, nil)), "certbot": subcommands([]string{"certificates"}, nil, nil),
	"docker": all(dockerFollow, dockerRule), "podman": all(dockerFollow, dockerRule),
	"crictl":  all(refuse("-f", "--follow"), subcommands([]string{"ps", "pods", "images", "inspect", "inspecti", "inspectp", "logs", "stats", "statsp", "info", "version", "img"}, nil, nil)),
	"kubectl": kubectlRule, "helm": all(refuse("--output-dir", "--post-renderer"), subcommands([]string{"list", "ls", "status", "history", "show", "version", "env", "search", "template", "lint"}, helmValueFlags, map[string]rule{
		"get": subcommands([]string{"values", "notes", "metadata"}, helmValueFlags, map[string]rule{"all": releaseSecrets, "manifest": releaseSecrets, "hooks": releaseSecrets}),
	})),
	"argocd": all(refuse("-f", "--follow", "--refresh", "--hard-refresh"), subcommands([]string{"version"}, argocdValueFlags, map[string]rule{
		"app":     subcommands([]string{"list", "get", "diff", "history", "logs", "resources"}, argocdValueFlags, nil),
		"appset":  subcommands([]string{"list", "get"}, argocdValueFlags, nil),
		"proj":    subcommands([]string{"list", "get"}, argocdValueFlags, nil),
		"repo":    subcommands([]string{"list", "get"}, argocdValueFlags, nil),
		"cluster": subcommands([]string{"list", "get"}, argocdValueFlags, nil),
	})),
	"flux":      all(refuse("-w", "--watch", "-f", "--follow"), subcommands([]string{"get", "events", "logs", "stats", "tree", "trace", "check", "version", "diff"}, kubectlValueFlags, nil)),
	"terraform": subcommands([]string{"version", "show", "output", "providers", "validate", "graph"}, nil, map[string]rule{"state": subcommands([]string{"list", "show"}, nil, nil), "plan": refuse("-out", "-destroy", "-replace")}),
	"git": all(refuseExact("-c", "--config-env", "--exec-path", "--output", "--ext-diff", "--upload-pack", "--exec", "--edit-description", "--paginate", "-O", "--open-files-in-pager"), subcommands([]string{"grep", "rev-list", "cat-file", "name-rev", "merge-base", "for-each-ref", "ls-tree", "status", "log", "diff", "show", "describe", "rev-parse", "ls-files", "ls-remote", "blame", "shortlog"}, []string{"-C", "-c"}, map[string]rule{
		// With a name these would create a branch, a tag or a remote.
		"branch": flagsOnly, "tag": flagsOnly,
		"remote":   subcommands([]string{showVerb, "get-url"}, nil, nil),
		"stash":    subcommands([]string{listVerb, showVerb}, nil, nil),
		"worktree": subcommands([]string{listVerb}, nil, nil),
		configVerb: gitConfigRule,
	})),
	"aws": all(cloudSecrets, cloudRule(describeVerb, listVerb, "get")), "gcloud": all(cloudSecrets, cloudRule(listVerb, describeVerb)), "az": all(cloudSecrets, cloudRule(listVerb, showVerb)),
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
		return errors.New("more than an interface name would configure it")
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
		return errors.New("only pfctl -s is read-only")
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
	return errors.New("only NAME status is read-only")
}

func commandRule(args []string) error {
	if len(args) > 0 && (args[0] == "-v" || args[0] == "-V") {
		return nil
	}
	return errors.New("command is only read-only with -v or -V, which only look up programs")
}

type zstdMode int

const (
	zstdNeedsBoth zstdMode = iota
	zstdNeedsStdout
	zstdNeedsNothing
)

type zstdOp int

const (
	zstdNone zstdOp = iota
	zstdDecompress
	zstdList
	zstdTest
)

func zstdRule(name string, mode zstdMode) rule {
	return func(args []string) error {
		op := zstdNone
		if mode != zstdNeedsBoth {
			op = zstdDecompress
		}
		stdout := mode == zstdNeedsNothing
		version := false
		for i := 0; i < len(args); i++ {
			arg := args[i]
			if arg == "--" {
				break
			}
			if arg == "-" || !strings.HasPrefix(arg, "-") {
				continue
			}
			if strings.HasPrefix(arg, "--") {
				flag, _, assigned := strings.Cut(arg, "=")
				switch flag {
				case "--decompress":
					op = zstdDecompress
				case "--stdout":
					stdout = true
				case listFlag:
					op = zstdList
				case "--test":
					op = zstdTest
				case versionFlag:
					version = true
				case "--force", "--quiet", verboseFlag:
				default:
					return fmt.Errorf("%s is not allowed; %s may only decompress to stdout, list, test or show its version", arg, name)
				}
				if assigned {
					return fmt.Errorf("%s takes no value", arg)
				}
				continue
			}
			for _, flag := range arg[1:] {
				switch flag {
				case 'd':
					op = zstdDecompress
				case 'c':
					stdout = true
				case 'l':
					op = zstdList
				case 't':
					op = zstdTest
				case 'V':
					version = true
				case 'f', 'q', 'v':
				default:
					return fmt.Errorf("-%c is not allowed; %s may only decompress to stdout, list, test or show its version", flag, name)
				}
			}
		}
		if version || op == zstdList || op == zstdTest || op == zstdDecompress && stdout {
			return nil
		}
		return fmt.Errorf("%s may only decompress to stdout with -d -c, list with -l, test with -t or show its version", name)
	}
}

var tarShortFlags = "txOzvfjJ"

type tarMode uint8

const (
	tarList tarMode = 1 << iota
	tarExtract
	tarStdout
	tarVersion
)

type tarStyle uint8

const (
	tarGNU tarStyle = iota
	tarOld
)

func tarRule(args []string) error {
	mode := tarMode(0)
	archive := func(value string) error {
		if value != "-" && strings.HasPrefix(value, "-") {
			return fmt.Errorf("archive %q starts with '-'; give a local archive path or '-'", value)
		}
		if strings.Contains(value, ":") {
			return fmt.Errorf("archive %q names a remote host; only local archives are allowed", value)
		}
		if strings.ContainsAny(value, "$`") {
			return fmt.Errorf("archive %q contains an expansion; give the archive path literally", value)
		}
		return nil
	}
	short := func(style tarStyle, cluster string, i *int) error {
		for j := 0; j < len(cluster); j++ {
			flag := cluster[j]
			if !strings.ContainsRune(tarShortFlags, rune(flag)) {
				return fmt.Errorf("-%c is not allowed; tar may only list, extract to stdout or show its version", flag)
			}
			switch flag {
			case 't':
				mode |= tarList
			case 'x':
				mode |= tarExtract
			case 'O':
				mode |= tarStdout
			case 'f':
				if style == tarGNU && j+1 < len(cluster) {
					return archive(cluster[j+1:])
				}
				*i++
				if *i >= len(args) {
					return errors.New("give tar an archive after -f")
				}
				if err := archive(args[*i]); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case i == 0 && arg != "" && !strings.HasPrefix(arg, "-") && !strings.ContainsAny(arg, "/."):
			if err := short(tarOld, arg, &i); err != nil {
				return err
			}
		case arg == "--":
			i = len(args)
		case strings.HasPrefix(arg, "--"):
			name, value, assigned := strings.Cut(arg, "=")
			switch name {
			case fileFlag:
				if !assigned {
					i++
					if i >= len(args) {
						return errors.New("give tar an archive after --file")
					}
					value = args[i]
				}
				if err := archive(value); err != nil {
					return err
				}
			case listFlag, "--extract", getFlag, "--to-stdout", versionFlag, "--gzip", "--gunzip", "--ungzip", "--bzip2", "--xz", "--zstd", "--lzma", "--lzip", "--lzop", verboseFlag:
				if assigned {
					return fmt.Errorf("%s takes no value", arg)
				}
				switch name {
				case listFlag:
					mode |= tarList
				case "--extract", getFlag:
					mode |= tarExtract
				case "--to-stdout":
					mode |= tarStdout
				case versionFlag:
					mode |= tarVersion
				}
			default:
				return fmt.Errorf("%s is not allowed; tar may only list, extract to stdout or show its version", arg)
			}
		case strings.HasPrefix(arg, "-") && len(arg) > 1:
			if err := short(tarGNU, arg[1:], &i); err != nil {
				return err
			}
		}
	}
	switch {
	case mode&tarVersion != 0:
		return nil
	case mode&tarExtract != 0 && mode&tarStdout == 0:
		return errors.New("extracting writes files; add -O or --to-stdout to print them")
	case mode&(tarExtract|tarList) != 0:
		return nil
	}
	return errors.New("tar may only list with -t, extract to stdout with -x -O or show its version")
}

var dpkgReadFlags = []string{"-l", listFlag, "-L", "--listfiles", "-s", "--status", "-S", "--search", "-p", "--print-avail", "-I", "--info", "-c", "--contents", "--get-selections", versionFlag, helpFlag, "--no-pager"}

func dpkgRule(args []string) error {
	read := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			continue
		}
		if !slices.Contains(dpkgReadFlags, arg) {
			return fmt.Errorf("%s is not a read-only dpkg query; use -l, -L, -s or -S", arg)
		}
		read = true
	}
	if !read {
		return errors.New("dpkg may only run a query such as -l, -L, -s or -S")
	}
	return nil
}

var proxmoxOutputFormats = []string{"text", "json", "json-pretty"}

func proxmoxManagerRule(args []string) error {
	switch {
	case len(args) == 1 && args[0] == versionVerb:
		return nil
	case len(args) >= 2 && args[0] == "task" && args[1] == listVerb:
		return proxmoxTaskListRule(args[2:])
	}
	return errors.New("proxmox-backup-manager is only read-only as version or task list")
}

func proxmoxTaskListRule(args []string) error {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, _, assigned := strings.Cut(arg, "=")
		switch {
		case arg == "--all":
		case name == "--limit":
			if !assigned {
				i++
				if i >= len(args) {
					return errors.New("give --limit a value")
				}
			}
		default:
			return fmt.Errorf("%s is not allowed; task list is read-only with --all and --limit", arg)
		}
	}
	return nil
}

func proxmoxDebugRule(args []string) error {
	if len(args) == 0 {
		return errors.New("proxmox-backup-debug is only read-only for inspect, api get, help and version")
	}
	switch args[0] {
	case versionFlag, "-V", helpFlag, "-h", "help":
		return nil
	case inspectVerb:
		return proxmoxDebugInspectRule(args[1:])
	case "api":
		return proxmoxDebugAPIRule(args[1:])
	}
	return errors.New("proxmox-backup-debug is only read-only for inspect, api get, help and version")
}

func proxmoxDebugInspectRule(args []string) error {
	if len(args) == 0 {
		return errors.New("inspect needs file, chunk or device")
	}
	switch args[0] {
	case "file":
		return proxmoxDebugInspectFileRule(args[1:])
	case "chunk", "device":
		return proxmoxDebugInspectObjectRule(args[1:])
	}
	return errors.New("inspect is only read-only for file, chunk and device")
}

func proxmoxDebugInspectFileRule(args []string) error {
	files := 0
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			files += len(args) - i - 1
			break
		}
		if arg == "-" || !strings.HasPrefix(arg, "-") {
			files++
			continue
		}
		name, value, assigned := strings.Cut(arg, "=")
		switch name {
		case decodeFlag:
			if !assigned {
				i++
				if i >= len(args) {
					return errors.New("give --decode a path or - for stdout")
				}
				value = args[i]
			}
			if value != "-" {
				return errors.New("--decode writes a file; only --decode - to stdout is allowed")
			}
		case "--keyfile", outputFormat:
			if !assigned {
				i++
				if i >= len(args) {
					return fmt.Errorf("give %s a value", name)
				}
				value = args[i]
			}
			if strings.HasPrefix(value, "-") {
				return fmt.Errorf("%s needs a value that is not an option", name)
			}
			if name == outputFormat && !slices.Contains(proxmoxOutputFormats, value) {
				return fmt.Errorf("%s is not an output format; use text, json or json-pretty", value)
			}
		default:
			return fmt.Errorf("%s is not allowed with inspect file", arg)
		}
	}
	if files != 1 {
		return errors.New("give inspect file one file")
	}
	return nil
}

func proxmoxDebugInspectObjectRule(args []string) error {
	objects := 0
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			objects += len(args) - i - 1
			break
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			return fmt.Errorf("%s is not allowed; inspect chunk and device only read their object", arg)
		}
		objects++
	}
	if objects != 1 {
		return errors.New("give inspect one chunk or device")
	}
	return nil
}

func proxmoxDebugAPIRule(args []string) error {
	if len(args) == 0 || args[0] != getVerb {
		return errors.New("only proxmox-backup-debug api get is read-only")
	}
	paths := 0
	for i := 1; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			paths += len(args) - i - 1
			break
		}
		if arg == "-" || !strings.HasPrefix(arg, "-") {
			paths++
			continue
		}
		name, value, assigned := strings.Cut(arg, "=")
		if name != outputFormat {
			return fmt.Errorf("%s is not allowed with api get", arg)
		}
		if !assigned {
			i++
			if i >= len(args) {
				return errors.New("give --output-format a value")
			}
			value = args[i]
		}
		if !slices.Contains(proxmoxOutputFormats, value) {
			return fmt.Errorf("%s is not an output format; use text, json or json-pretty", value)
		}
	}
	if paths != 1 {
		return errors.New("give api get one API path")
	}
	return nil
}
