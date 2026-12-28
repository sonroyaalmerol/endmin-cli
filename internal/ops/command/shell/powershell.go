package shell

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars/powershell"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell/cmdrules"
)

// psReader walks the tree of a PowerShell script.
type psReader struct {
	script   *Script
	source   []byte
	language *gotreesitter.Language
	err      error
}

func (s *Script) parsePowerShell(command string, in context) (err error) {
	// A fault of the parser must not count as a script that is harmless.
	defer func() {
		if fault := recover(); fault != nil {
			err = fmt.Errorf("PowerShell could not be read: %v", fault)
		}
	}()
	r := &psReader{script: s, source: []byte(command), language: powershell.Language()}
	tree, err := gotreesitter.NewParser(r.language).Parse(backslashDotSlash(r.source))
	if err != nil {
		return err
	}
	defer tree.Release()
	root := tree.RootNode()
	if root.HasError() {
		return errors.New("PowerShell could not read this: check quotes and brackets")
	}
	r.node(root, in)
	return r.err
}

var dotSlashAfterSeparator = base.LazyRegexp(`(^|[\s;|&({}=])\./`)

func backslashDotSlash(source []byte) []byte {
	if !bytes.Contains(source, []byte("./")) {
		return source
	}
	return dotSlashAfterSeparator().ReplaceAll(source, []byte(`${1}.\`))
}

func (r *psReader) kind(node *gotreesitter.Node) string { return node.Type(r.language) }

func (r *psReader) text(node *gotreesitter.Node) string {
	return strings.TrimSpace(node.Text(r.source))
}

func (r *psReader) children(node *gotreesitter.Node, in context) {
	for i := range node.ChildCount() {
		r.node(node.Child(i), in)
	}
}

func (r *psReader) fail(err error) {
	if r.err == nil {
		r.err = err
	}
}

// node reads a part of the tree and all below it.
func (r *psReader) node(node *gotreesitter.Node, in context) {
	if r.err != nil {
		return
	}
	switch r.kind(node) {
	case "pipeline_chain":
		r.pipe(node, in)
		return
	case "command":
		r.command(node, in)
		return
	case "while_statement", "do_statement", "for_statement":
		r.script.note(noteLoop, r.text(node))
	case "function_statement", "class_statement":
		r.script.note(noteFunction, r.text(node))
	case "trap_statement", "data_statement", "inlinescript_statement", "parallel_statement", "sequence_statement":
		r.script.note(noteHidden, r.text(node))
	case "invokation_expression":
		r.method(node)
	case "assignment_expression":
		r.assign(node)
	}
	r.children(node, in)
}

// psMethods are methods that only turn a value into another.
var psMethods = []string{"tostring", "trim", "trimstart", "trimend", "split", "replace", "substring", "tolower", "toupper", "startswith", "endswith", "contains", "indexof", "lastindexof", "padleft", "padright", "gettype", "equals", "compareto", "adddays", "addhours", "addminutes", "addseconds", "subtract", "touniversaltime", "tolocaltime", "round", "floor", "ceiling", "max", "min", "abs", "isnullorempty", "isnullorwhitespace", "join", "format", "containskey", "parse"}

func (r *psReader) method(node *gotreesitter.Node) {
	for i := range node.ChildCount() {
		if child := node.Child(i); r.kind(child) == "member_name" {
			if slices.Contains(psMethods, strings.ToLower(r.text(child))) {
				return
			}
			break
		}
	}
	r.script.note(noteMethod, r.text(node))
}

// assign notes a variable that steers programs or outlives the script; one
// of the script's own changes nothing.
func (r *psReader) assign(node *gotreesitter.Node) {
	if node.ChildCount() == 0 {
		return
	}
	target := r.text(node.Child(0))
	name, scoped := strings.CutPrefix(strings.ToLower(strings.Trim(target, "${}")), "env:")
	switch {
	case scoped:
		r.script.assigned = append(r.script.assigned, strings.ToUpper(name))
	case strings.ContainsAny(target, ".[:"):
		r.script.note(noteMethod, r.text(node))
	}
}

// pipe reads the commands of a pipeline in order.
func (r *psReader) pipe(node *gotreesitter.Node, in context) {
	first := len(r.script.Calls)
	for i := range node.ChildCount() {
		part := in
		if i > 0 {
			part.piped, part.feeds = true, slices.Clone(in.feeds)
			for _, fed := range r.script.Calls[first:] {
				part.feeds = append(part.feeds, fed.Name)
			}
		}
		r.node(node.Child(i), part)
	}
}

func (r *psReader) command(node *gotreesitter.Node, in context) {
	call := Call{Text: r.text(node), Elevated: in.elevated, Piped: in.piped, Feeds: in.feeds, Dialect: PowerShell}
	var words []Word
	for i := range node.ChildCount() {
		child := node.Child(i)
		switch r.kind(child) {
		case "command_invokation_operator":
			if r.text(child) == "." {
				r.script.note(noteHidden, call.Text)
			}
		case "command_name", "command_name_expr":
			words = append(words, r.word(child))
			r.children(child, context{depth: in.depth, elevated: in.elevated})
		case "command_elements":
			r.elements(child, &words, &call)
			r.children(child, context{depth: in.depth, elevated: in.elevated})
		}
	}
	if r.err == nil {
		r.fail(r.script.run(call, words, in))
	}
}

func (r *psReader) elements(node *gotreesitter.Node, words *[]Word, call *Call) {
	for i := range node.ChildCount() {
		child := node.Child(i)
		switch r.kind(child) {
		case "command_argument_sep":
			// In -Name:value the colon stays, as it ties the value to the name.
			if strings.HasPrefix(r.text(child), ":") && len(*words) > 0 {
				(*words)[len(*words)-1].Text += ":"
			}
		case "redirection":
			r.redirection(child, call)
		default:
			word := r.word(child)
			if target, ok := strings.CutPrefix(strings.TrimLeft(word.Text, "123456*"), ">"); ok && r.kind(child) == "generic_token" {
				if target = strings.TrimLeft(target, "> "); !strings.HasPrefix(target, "&") {
					call.Redirects = append(call.Redirects, Redirect{Word: Word{Text: target, Open: strings.HasPrefix(target, "$") && target != "$null"}, Write: true})
				}
				continue
			}
			if last := len(*words) - 1; last > 0 && strings.HasPrefix((*words)[last].Text, "-") && strings.HasSuffix((*words)[last].Text, ":") {
				(*words)[last].Text += word.Text
				(*words)[last].Open = word.Open
				continue
			}
			*words = append(*words, word)
		}
	}
}

func (r *psReader) redirection(node *gotreesitter.Node, call *Call) {
	for i := range node.ChildCount() {
		if child := node.Child(i); r.kind(child) == "redirected_file_name" {
			target := r.word(child)
			call.Redirects = append(call.Redirects, Redirect{Word: target, Write: true})
		}
	}
}

// given are variables of PowerShell itself whose values are no surprise.
var psGiven = []string{"$null", "$true", "$false", "$home", "$pwd", "$env:temp", "$env:tmp", "$env:userprofile", "$env:computername", "$env:username", "$env:systemroot", "$env:programfiles", "$env:programdata", "$env:appdata", "$env:localappdata"}

// word is an argument. Only what is plain text, or a variable that is given,
// is known before the script runs.
func (r *psReader) word(node *gotreesitter.Node) Word {
	out := Word{Text: r.text(node)}
	switch r.kind(node) {
	case "verbatim_string_characters":
		out.Text = strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(out.Text, "'"), "'"), "''", "'")
		return out
	case "expandable_string_literal":
		out.Text = strings.TrimSuffix(strings.TrimPrefix(out.Text, `"`), `"`)
		out.Open = r.opens(node)
		out.Text = strings.NewReplacer("`n", "\n", "`t", "\t", "`", "", `""`, `"`).Replace(out.Text)
		return out
	case "script_block_expression":
		// Its commands are read on their own.
		return out
	case "variable":
		out.Open = !slices.Contains(psGiven, strings.ToLower(out.Text))
		// @name spreads a table into any number of options.
		out.flag = strings.HasPrefix(out.Text, "@")
		return out
	case "member_access", "element_access", "sub_expression", "parenthesized_expression", "invokation_expression", "hash_literal_expression", "cast_expression", "type_literal":
		out.Open = true
		return out
	case "generic_token", "command_name", "command_parameter":
		out.Open = strings.Contains(out.Text, "$") && !r.givenPath(out.Text)
		out.Text = strings.ReplaceAll(out.Text, "`", "")
		return out
	}
	var parts []*gotreesitter.Node
	for i := range node.ChildCount() {
		if child := node.Child(i); r.kind(child) != "command_argument_sep" {
			parts = append(parts, child)
		}
	}
	if len(parts) == 1 {
		return r.word(parts[0])
	}
	for _, part := range parts {
		out.Open = out.Open || r.word(part).Open
	}
	return out
}

// givenPath says whether the only variable in a path is one that is given.
func (r *psReader) givenPath(text string) bool {
	lower := strings.ToLower(text)
	return slices.ContainsFunc(psGiven, func(name string) bool {
		rest, ok := strings.CutPrefix(lower, name)
		return ok && !strings.Contains(rest, "$") && (rest == "" || rest[0] == '/' || rest[0] == '\\')
	})
}

// opens says whether a string holds a variable or an expression.
func (r *psReader) opens(node *gotreesitter.Node) bool {
	for i := range node.ChildCount() {
		child := node.Child(i)
		switch r.kind(child) {
		case "variable":
			if !slices.Contains(psGiven, strings.ToLower(r.text(child))) {
				return true
			}
		case "sub_expression":
			return true
		}
		if r.opens(child) {
			return true
		}
	}
	return false
}

// psReadVerbs are the cmdlet verbs that only read or shape output.
var psReadVerbs = []string{"get", "test", "select", "where", "sort", "measure", "group", "compare", "convertto", "convertfrom", "resolve", "find", "search"}

// psRefusedCmdlets read but wait for a person or reveal secrets.
var psRefusedCmdlets = []string{"get-credential", "read-host", "get-secret", "get-secretinfo", "get-clipboard", "convertfrom-securestring"}

// psAliases maps the common read-only aliases to their cmdlets.
var psAliases = map[string]string{
	"dir": "get-childitem", "ls": "get-childitem", "gci": "get-childitem", "cat": "get-content", "gc": "get-content",
	"type": "get-content", "gps": "get-process", "ps": "get-process", "gsv": "get-service", "where": "where-object",
	"?": "where-object", "select": "select-object", "sort": "sort-object", "measure": "measure-object", "ft": "format-table",
	"fl": "format-list", "fw": "format-wide", "group": "group-object", "echo": "write-output", "write": "write-output",
	"gi": "get-item", "%": "foreach-object", "foreach": "foreach-object", "cd": "set-location", "sl": "set-location", "iex": "invoke-expression", "iwr": "invoke-webrequest", "irm": "invoke-restmethod", "curl": "invoke-webrequest", "wget": "invoke-webrequest",
	"rm": "remove-item", "del": "remove-item", "erase": "remove-item", "ri": "remove-item", "rd": "remove-item", "rmdir": "remove-item", "cp": "copy-item", "copy": "copy-item", "cpi": "copy-item", "mv": "move-item", "move": "move-item", "mi": "move-item", "ren": "rename-item", "rni": "rename-item",
	"ni": "new-item", "md": "mkdir", "si": "set-item", "sp": "set-itemproperty", "ac": "add-content", "tee": "tee-object", "kill": "stop-process", "spps": "stop-process", "saps": "start-process", "start": "start-process", "sajb": "start-job", "icm": "invoke-command", "sls": "select-string", "nal": "new-alias", "sal": "set-alias", "gp": "get-itemproperty", "gcm": "get-command", "gal": "get-alias", "gl": "get-location", "pwd": "get-location",
}

// psExtra are the other cmdlets that only read.
var psExtra = []string{"format-table", "format-list", "format-wide", "format-custom", "format-hex", "write-output", "write-host", "out-string", "out-host", "out-null", "foreach-object", "set-location", "push-location", "pop-location", "join-path", "split-path", "invoke-webrequest", "invoke-restmethod"}

// readsPowerShell checks one call of a cmdlet or program.
func readsPowerShell(call Call) error {
	name, args := call.Name, call.words()
	if verb, _, cmdlet := strings.Cut(name, "-"); cmdlet && !strings.Contains(name, ".") && call.Path == "" {
		switch {
		case slices.ContainsFunc(call.Args, func(w Word) bool { return w.flag }):
			return errors.New("options given as a table with @ cannot be checked; write them out")
		case slices.Contains(psRefusedCmdlets, name):
			return fmt.Errorf("%s waits for a person or reveals a secret", name)
		case name == "invoke-webrequest" || name == "invoke-restmethod":
			return webRequestRule(args)
		case name == "get-content" && hasPowerShellFlag(args, "-wait"):
			return errors.New("Get-Content -Wait never ends; use -Tail without -Wait")
		case slices.Contains(psReadVerbs, verb) || slices.Contains(psExtra, name):
			return nil
		}
		return fmt.Errorf("%s is not a read-only cmdlet%s", name, cmdrules.Propose)
	}
	return checkWindowsProgram(call)
}

func hasPowerShellFlag(args []string, flags ...string) bool {
	for _, arg := range args {
		name, _, _ := strings.Cut(strings.ToLower(arg), ":")
		// PowerShell takes any beginning of an option that is not ambiguous.
		if len(name) > 1 && slices.ContainsFunc(flags, func(flag string) bool { return strings.HasPrefix(flag, name) }) {
			return true
		}
	}
	return false
}

func webRequestRule(args []string) error {
	for i, arg := range args {
		name, value, _ := strings.Cut(strings.ToLower(arg), ":")
		switch name {
		case "-method", "-custommethod":
			if value == "" && i+1 < len(args) {
				value = strings.ToLower(args[i+1])
			}
			if value != "get" && value != "head" {
				return fmt.Errorf("-Method %s would change something%s", value, cmdrules.Propose)
			}
		case "-body", "-infile", "-outfile", "-form", "-sessionvariable", "-b", "-o", "-out", "-in":
			return fmt.Errorf("%s sends data or writes a file%s", arg, cmdrules.Propose)
		}
	}
	return nil
}

// windowsPrograms are Windows programs and the arguments that keep them
// read-only.
var windowsPrograms = map[string]cmdrules.Rule{
	"hostname": cmdrules.NoArgs, "whoami": cmdrules.AnyArgs, "systeminfo": cmdrules.AnyArgs, "tasklist": cmdrules.AnyArgs, "netstat": cmdrules.AnyArgs,
	"nslookup": cmdrules.AnyArgs, "tracert": cmdrules.AnyArgs, "pathping": cmdrules.AnyArgs, "getmac": cmdrules.AnyArgs, "driverquery": cmdrules.AnyArgs, "quser": cmdrules.AnyArgs,
	"ver": cmdrules.NoArgs, "where": cmdrules.AnyArgs, "findstr": cmdrules.AnyArgs, "more": cmdrules.AnyArgs, "sort": cmdrules.AnyArgs,
	"ping":     windowsRequire("-n", "/n"),
	"ipconfig": windowsOnly("/all", "/displaydns", "-all", "-displaydns"),
	"route":    windowsFirst("print"),
	"arp":      windowsOnly("-a", "/a", "-v"),
	"sc":       windowsFirst("query", "queryex", "qc", "qdescription", "qfailure", "qtriggerinfo", "getdisplayname", "getkeyname", "enumdepend", "sdshow"),
	"schtasks": windowsFirst("/query"),
	"reg":      windowsFirst("query"),
	"wevtutil": windowsFirst("qe", "query-events", "el", "enum-logs", "gl", "get-log", "gli", "get-loginfo"),
	"w32tm":    windowsFirst("/query", "/tz", "/stripchart"),
	"netsh":    windowsShow,
	"icacls":   windowsNoSwitches("/grant", "/deny", "/remove", "/setowner", "/reset", "/save", "/restore", "/setintegritylevel", "/inheritance"),
	"net":      windowsFirst("view", "statistics", "config", "accounts", "share", "session"),
}

func checkWindowsProgram(call Call) error {
	if check, ok := windowsPrograms[call.Name]; ok {
		if err := check(call.words()); err != nil {
			return fmt.Errorf("%s: %w", call.Name, err)
		}
		return nil
	}
	// Cross-platform tools such as kubectl, docker, git and curl follow the
	// same rules as on Unix.
	if _, ok := rules[call.Name]; ok && !slices.Contains([]string{"sort", "where", "hostname", "ping", "netstat"}, call.Name) {
		return readsProgram(call)
	}
	return fmt.Errorf("%s is not a command known to be read-only%s", call.Name, cmdrules.Propose)
}

func windowsRequire(flags ...string) cmdrules.Rule {
	return func(args []string) error {
		for _, arg := range args {
			if slices.Contains(flags, strings.ToLower(arg)) {
				return nil
			}
		}
		return fmt.Errorf("add %s so the command ends on its own", flags[0])
	}
}

func windowsOnly(allowed ...string) cmdrules.Rule {
	return func(args []string) error {
		for _, arg := range args {
			if !slices.Contains(allowed, strings.ToLower(arg)) {
				return fmt.Errorf("%s would change the system; only %s are allowed", arg, strings.Join(allowed, " "))
			}
		}
		return nil
	}
}

func windowsFirst(allowed ...string) cmdrules.Rule {
	return func(args []string) error {
		if len(args) == 0 {
			return fmt.Errorf("name one of %s", strings.Join(allowed, ", "))
		}
		if !slices.Contains(allowed, strings.ToLower(args[0])) {
			return fmt.Errorf("%s is not read-only; read-only ones are %s", args[0], strings.Join(allowed, ", "))
		}
		for _, arg := range args[1:] {
			if lower := strings.ToLower(arg); lower == "/delete" || lower == "/add" || lower == "/create" || lower == "/change" || lower == "/run" || lower == "/end" {
				return fmt.Errorf("%s would change the system", arg)
			}
		}
		return nil
	}
}

func windowsNoSwitches(refused ...string) cmdrules.Rule {
	return func(args []string) error {
		for _, arg := range args {
			name, _, _ := strings.Cut(strings.ToLower(arg), ":")
			if slices.Contains(refused, name) {
				return fmt.Errorf("%s would change permissions", arg)
			}
		}
		return nil
	}
}

// netsh may only show: every word after the context must be show or a
// show target.
func windowsShow(args []string) error {
	for _, arg := range args {
		lower := strings.ToLower(arg)
		if slices.Contains([]string{"set", "add", "delete", "reset", "dump", "exec", "install", "uninstall", "import", "export", "start", "stop", "connect", "disconnect"}, lower) {
			return fmt.Errorf("netsh %s would change the system; only show is read-only", arg)
		}
	}
	if !slices.ContainsFunc(args, func(arg string) bool { return strings.EqualFold(arg, "show") }) {
		return errors.New("only netsh ... show is read-only")
	}
	return nil
}
