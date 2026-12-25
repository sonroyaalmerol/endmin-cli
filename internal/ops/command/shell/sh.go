package shell

import (
	"fmt"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// maxBraces is how many words {a,b} may stand for.
const maxBraces = 64

// givenVariables are set by the system to what their names say. One of them
// cannot turn into an option, unless the script sets it itself.
var givenVariables = []string{"HOME", "USER", "LOGNAME", "PWD", "OLDPWD", "TMPDIR", "HOSTNAME", "SHELL", "PATH", "LANG", "UID", "EUID", "PPID", "RANDOM", "SECONDS", "?", "$", "!", "#"}

// givenQueries are commands that only print a folder the system or project
// sets, such as where go installs programs; their output is no more open
// than a given variable.
var givenQueries = []string{"go env GOPATH", "go env GOBIN", "go env GOROOT", "pwd", "git rev-parse --show-toplevel"}

// shReader walks the tree of a shell script.
type shReader struct {
	script *Script
	source string
	in     context
	// values are variables set once, to plain text, before anything else.
	values   map[string]string
	set      map[string]int
	declares bool
	err      error
}

func (s *Script) parseSh(command string, in context) error {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil {
		return fmt.Errorf("the shell could not read this: %w", err)
	}
	r := &shReader{script: s, source: command, in: in, values: map[string]string{}, set: map[string]int{}, declares: declaresCode(file)}
	syntax.Walk(file, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.Assign:
			if n.Name != nil {
				if n.Name.Value == "PATH" && !n.Append && n.Index == nil && n.Array == nil && n.Value != nil && systemPath(r.word(n.Value)) {
					r.set[n.Name.Value]++
				} else {
					r.assign(n.Name.Value)
				}
			}
		case *syntax.WordIter:
			r.assign(n.Name.Value)
			r.assign(n.Name.Value)
		case *syntax.ParamExp:
			if n.Exp != nil && n.Param != nil && strings.HasSuffix(n.Exp.Op.String(), "=") {
				r.assign(n.Param.Value)
			}
		case *syntax.CallExpr:
			r.builtinAssigns(n)
		}
		return true
	})
	for _, stmt := range file.Stmts {
		r.value(stmt)
		r.stmt(stmt, in)
	}
	return r.err
}

func (r *shReader) assign(name string) {
	r.set[name]++
	r.script.assigned = append(r.script.assigned, name)
}

// builtinAssigns notes the variables that read and the like set.
func (r *shReader) builtinAssigns(call *syntax.CallExpr) {
	if len(call.Args) == 0 {
		return
	}
	switch call.Args[0].Lit() {
	case "read", "mapfile", "readarray", "printf", "getopts", "unset", "eval", "source", ".", "command", "builtin":
		for _, arg := range call.Args[1:] {
			if name := arg.Lit(); syntax.ValidName(name) {
				r.assign(name)
				r.assign(name)
			}
		}
	}
}

// value remembers a variable that the script sets on a line of its own.
func (r *shReader) value(stmt *syntax.Stmt) {
	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) > 0 || stmt.Background {
		return
	}
	for _, assign := range call.Assigns {
		if assign.Append || assign.Index != nil || assign.Array != nil || r.set[assign.Name.Value] != 1 {
			continue
		}
		if assign.Value == nil {
			r.values[assign.Name.Value] = ""
			continue
		}
		if word := r.word(assign.Value); !word.Open && !strings.HasPrefix(word.Text, "~") {
			r.values[assign.Name.Value] = word.Text
		}
	}
}

func (r *shReader) text(node syntax.Node) string {
	from, to := int(node.Pos().Offset()), int(node.End().Offset())
	if from < 0 || to > len(r.source) || from > to {
		return ""
	}
	return r.source[from:to]
}

// stmt reads one statement. in says what feeds it.
func (r *shReader) stmt(stmt *syntax.Stmt, in context) {
	if r.err != nil {
		return
	}
	call := Call{Text: r.text(stmt), Background: stmt.Background || stmt.Coprocess, Elevated: in.elevated, Piped: in.piped, Feeds: in.feeds, Dialect: Sh}
	for _, redirect := range stmt.Redirs {
		r.redirect(redirect, &call)
	}
	switch cmd := stmt.Cmd.(type) {
	case nil:
		r.add(call)
	case *syntax.CallExpr:
		words := r.words(cmd.Args)
		r.nested(cmd, in)
		if len(words) > 0 || len(call.Redirects) > 0 {
			r.command(call, words, in)
		}
	case *syntax.DeclClause:
		// export and its kind only set variables, which are noted above.
		r.nested(cmd, in)
		r.command(call, []Word{{Text: cmd.Variant.Value}}, in)
	case *syntax.BinaryCmd:
		if len(call.Redirects) > 0 || call.Background {
			r.add(call)
		}
		if cmd.Op != syntax.Pipe && cmd.Op != syntax.PipeAll {
			r.stmt(cmd.X, in)
			r.stmt(cmd.Y, in)
			return
		}
		first := len(r.script.Calls)
		r.stmt(cmd.X, in)
		next := in
		next.piped, next.feeds = true, slices.Clone(in.feeds)
		for _, fed := range r.script.Calls[first:] {
			next.feeds = append(next.feeds, fed.Name)
		}
		last := len(r.script.Calls) - 1
		said, known := "", false
		if last >= first {
			said, known = r.script.Calls[last].says()
		}
		before := len(r.script.Calls)
		r.stmt(cmd.Y, next)
		if known && before < len(r.script.Calls) && interpreter(r.script.Calls[before]) {
			r.script.Calls[before].Input = said
			r.fail(r.script.readInput(&r.script.Calls[before], in))
		}
	default:
		if len(call.Redirects) > 0 || call.Background {
			r.add(call)
		}
		switch c := cmd.(type) {
		case *syntax.WhileClause:
			r.script.note(noteLoop, call.Text)
		case *syntax.ForClause:
			iter, counted := c.Loop.(*syntax.WordIter)
			if !counted {
				r.script.note(noteLoop, call.Text)
			} else if items, ok := loopValues(iter); ok && !c.Select && !c.Foreach && !c.Braces && !c.Short {
				r.iterate(c.Do, iter.Name.Value, items, in)
				return
			}
		case *syntax.FuncDecl:
			r.script.note(noteFunction, call.Text)
			if r.forks(c) {
				r.script.note(noteFork, call.Text)
			}
		}
		r.nested(cmd, in)
	}
}

// forks says whether a function starts itself in the background or in a pipe,
// which fills the machine with processes.
func (r *shReader) forks(decl *syntax.FuncDecl) bool {
	if decl.Name == nil {
		return false
	}
	calls, parallel := false, false
	syntax.Walk(decl.Body, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.CallExpr:
			calls = calls || len(n.Args) > 0 && r.text(n.Args[0]) == decl.Name.Value
		case *syntax.Stmt:
			parallel = parallel || n.Background
		case *syntax.BinaryCmd:
			parallel = parallel || n.Op == syntax.Pipe
		}
		return true
	})
	return calls && parallel
}

// nested reads the statements inside of a node, such as those of a loop or of
// a substitution.
func (r *shReader) nested(node syntax.Node, in context) {
	syntax.Walk(node, func(child syntax.Node) bool {
		switch n := child.(type) {
		case *syntax.Stmt:
			r.stmt(n, in)
			return false
		case *syntax.CmdSubst, *syntax.ProcSubst:
			inner := context{depth: in.depth, elevated: in.elevated}
			for _, stmt := range substituted(n) {
				r.stmt(stmt, inner)
			}
			return false
		}
		return true
	})
}

func loopValues(iter *syntax.WordIter) ([]string, bool) {
	if iter.Name == nil || len(iter.Names) > 0 || !loopName(iter.Name.Value) || len(iter.Items) == 0 {
		return nil, false
	}
	items := make([]string, 0, len(iter.Items))
	for _, item := range iter.Items {
		text, ok := loopText(item.Parts)
		if !ok || text == "" || strings.HasPrefix(text, "-") || strings.ContainsAny(text, "\\$*?[]{}~ \t\r\n") {
			return nil, false
		}
		items = append(items, text)
	}
	return items, true
}

func loopName(name string) bool {
	if len(name) == 0 || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for i := 1; i < len(name); i++ {
		c := name[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

func loopText(parts []syntax.WordPart) (string, bool) {
	var text string
	for _, part := range parts {
		switch p := part.(type) {
		case *syntax.Lit:
			text += p.Value
		case *syntax.SglQuoted:
			if p.Dollar {
				return "", false
			}
			text += p.Value
		case *syntax.DblQuoted:
			inner, ok := loopText(p.Parts)
			if !ok {
				return "", false
			}
			text += inner
		default:
			return "", false
		}
	}
	return text, true
}

func (r *shReader) iterate(body []*syntax.Stmt, name string, items []string, in context) {
	if r.declares || !loopBodyAllowed(body) || r.script.iterations+len(items) > maxIterations {
		delete(r.values, name)
		r.statements(body, in)
		return
	}
	calls, notes, assigned, iterations, err := len(r.script.Calls), len(r.script.notes), len(r.script.assigned), r.script.iterations, r.err
	r.script.iterations += len(items)
	for _, item := range items {
		r.values[name] = item
		r.statements(body, in)
		if r.err != nil {
			break
		}
	}
	if r.err == errMany {
		r.script.Calls = r.script.Calls[:calls]
		r.script.notes = r.script.notes[:notes]
		r.script.assigned = r.script.assigned[:assigned]
		r.script.iterations = iterations
		r.err = err
		delete(r.values, name)
		r.statements(body, in)
	}
	delete(r.values, name)
}

func (r *shReader) statements(body []*syntax.Stmt, in context) {
	for _, stmt := range body {
		r.stmt(stmt, in)
	}
}

func loopBodyAllowed(body []*syntax.Stmt) bool {
	for _, stmt := range body {
		if !loopStmtAllowed(stmt) {
			return false
		}
	}
	return true
}

func loopStmtAllowed(stmt *syntax.Stmt) bool {
	if stmt == nil || stmt.Background || stmt.Coprocess || stmt.Disown || stmt.Negated {
		return false
	}
	for _, redirect := range stmt.Redirs {
		if !loopRedirectAllowed(redirect) {
			return false
		}
	}
	switch cmd := stmt.Cmd.(type) {
	case nil:
		return true
	case *syntax.CallExpr:
		return loopCallAllowed(cmd)
	case *syntax.BinaryCmd:
		switch cmd.Op {
		case syntax.AndStmt, syntax.OrStmt, syntax.Pipe, syntax.PipeAll:
			return loopStmtAllowed(cmd.X) && loopStmtAllowed(cmd.Y)
		}
	}
	return false
}

func loopRedirectAllowed(redirect *syntax.Redirect) bool {
	if redirect.N != nil && (redirect.N.Value == "" || strings.Trim(redirect.N.Value, "0123456789") != "") {
		return false
	}
	if redirect.Word != nil && !loopWordAllowed(redirect.Word) {
		return false
	}
	if redirect.Hdoc != nil && !loopWordAllowed(redirect.Hdoc) {
		return false
	}
	return true
}

func loopCallAllowed(call *syntax.CallExpr) bool {
	if len(call.Assigns) > 0 || len(call.Args) == 0 {
		return false
	}
	name, ok := loopCommandName(call.Args[0])
	if !ok || slices.Contains(bashBuiltins, name) {
		return false
	}
	for _, arg := range call.Args[1:] {
		if !loopWordAllowed(arg) {
			return false
		}
	}
	return true
}

func loopCommandName(word *syntax.Word) (string, bool) {
	if len(word.Parts) != 1 {
		return "", false
	}
	p, ok := word.Parts[0].(*syntax.Lit)
	if !ok || p.Value == "" || strings.ContainsAny(p.Value, "\\${}*?[]~") {
		return "", false
	}
	return p.Value, true
}

var bashBuiltins = []string{"alias", "bg", "bind", "break", "builtin", "caller", "cd", "command", "compgen", "complete", "compopt", "continue", "declare", "dirs", "disown", "enable", "eval", "exec", "exit", "export", "fc", "fg", "getopts", "hash", "help", "history", "jobs", "kill", "let", "local", "logout", "mapfile", "popd", "printf", "pushd", "pwd", "read", "readarray", "readonly", "return", "set", "shift", "shopt", "source", "suspend", "test", "times", "trap", "type", "typeset", "ulimit", "umask", "unalias", "unset", "wait", ":", ".", "["}

func loopWordText(parts []syntax.WordPart, quotes bool) (string, bool) {
	var text string
	for _, part := range parts {
		switch p := part.(type) {
		case *syntax.Lit:
			text += unescape(p.Value, quotes)
		case *syntax.SglQuoted:
			if p.Dollar {
				return "", false
			}
			text += p.Value
		case *syntax.DblQuoted:
			inner, ok := loopWordText(p.Parts, true)
			if !ok {
				return "", false
			}
			text += inner
		default:
			return "", false
		}
	}
	return text, true
}

func loopWordAllowed(word *syntax.Word) bool {
	return loopPartsAllowed(word.Parts)
}

func loopPartsAllowed(parts []syntax.WordPart) bool {
	for _, part := range parts {
		switch p := part.(type) {
		case *syntax.Lit, *syntax.SglQuoted:
		case *syntax.DblQuoted:
			if !loopPartsAllowed(p.Parts) {
				return false
			}
		case *syntax.ParamExp:
			if !plainParam(p) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func plainParam(p *syntax.ParamExp) bool {
	return p != nil && p.Param != nil && p.Flags == nil &&
		!p.Excl && !p.Length && !p.Width && !p.IsSet &&
		p.Split == syntax.OptUnset && p.GlobSubst == syntax.OptUnset && p.RcExpand == syntax.OptUnset &&
		p.NestedParam == nil && p.Index == nil && len(p.Subscripts) == 0 &&
		len(p.Modifiers) == 0 && p.Slice == nil &&
		p.Repl == nil && p.Names == 0 && p.Exp == nil
}

func declaresCode(file *syntax.File) bool {
	found := false
	syntax.Walk(file, func(node syntax.Node) bool {
		if found {
			return false
		}
		switch n := node.(type) {
		case *syntax.FuncDecl:
			found = true
		case *syntax.CallExpr:
			if len(n.Args) > 0 {
				if text, ok := loopWordText(n.Args[0].Parts, false); ok && text == "alias" {
					found = true
				}
			}
		}
		return !found
	})
	return found
}

func substituted(node syntax.Node) []*syntax.Stmt {
	switch n := node.(type) {
	case *syntax.CmdSubst:
		return n.Stmts
	case *syntax.ProcSubst:
		return n.Stmts
	}
	return nil
}

func (r *shReader) redirect(redirect *syntax.Redirect, call *Call) {
	inner := context{depth: r.in.depth, elevated: r.in.elevated}
	if redirect.Word != nil {
		r.nested(redirect.Word, inner)
	}
	switch redirect.Op {
	case syntax.Hdoc, syntax.DashHdoc:
		call.Given = true
		if redirect.Hdoc != nil {
			r.nested(redirect.Hdoc, inner)
			if body := r.word(redirect.Hdoc); !body.Open || quoted(redirect.Word) {
				call.Input = body.Text
			}
		}
		return
	case syntax.WordHdoc:
		call.Given = true
		if word := r.word(redirect.Word); !word.Open {
			call.Input = word.Text
		}
		return
	case syntax.DplIn, syntax.DplOut:
		word := r.word(redirect.Word)
		if digits := strings.TrimSuffix(word.Text, "-"); !word.Open && strings.Trim(digits, "0123456789") == "" {
			return
		}
		call.Redirects = append(call.Redirects, Redirect{Word: word, Write: redirect.Op == syntax.DplOut})
		return
	}
	call.Redirects = append(call.Redirects, Redirect{Word: r.word(redirect.Word), Write: redirect.Op != syntax.RdrIn})
}

// quoted says whether the delimiter of a here-document is, so that the shell
// leaves its text alone.
func quoted(word *syntax.Word) bool {
	return word != nil && word.Lit() == ""
}

// command adds what words run.
func (r *shReader) command(call Call, words []Word, in context) {
	if r.err == nil {
		r.fail(r.script.run(call, words, in))
	}
}

func (r *shReader) add(call Call) { r.fail(r.script.add(call)) }

func (r *shReader) fail(err error) {
	if r.err == nil {
		r.err = err
	}
}

func (r *shReader) words(args []*syntax.Word) []Word {
	var out []Word
	for _, arg := range args {
		syntax.SplitBraces(arg)
		var expanded []*syntax.Word
		for word, err := range expand.BracesSeq(&expand.Config{}, arg) {
			if err != nil || len(expanded) == maxBraces {
				expanded = nil
				break
			}
			expanded = append(expanded, word)
		}
		if expanded == nil {
			out = append(out, Word{Text: r.text(arg), Open: true, flag: true})
			continue
		}
		for _, word := range expanded {
			w, fields := r.word(word), []string(nil)
			if name := plainVariable(word); name != "" && !w.Open {
				// Without quotes the shell splits a value into words.
				fields = strings.Fields(w.Text)
			}
			if len(fields) > 1 {
				for _, field := range fields {
					out = append(out, Word{Text: field})
				}
				continue
			}
			out = append(out, w)
		}
	}
	return out
}

// plainVariable is the name of the variable that is all of a word.
func plainVariable(word *syntax.Word) string {
	if len(word.Parts) != 1 {
		return ""
	}
	if param, ok := word.Parts[0].(*syntax.ParamExp); ok && param.Param != nil {
		return param.Param.Value
	}
	return ""
}

func (r *shReader) word(word *syntax.Word) Word {
	var out Word
	r.parts(word.Parts, false, &out)
	return out
}

func (r *shReader) parts(parts []syntax.WordPart, quotes bool, out *Word) {
	for _, part := range parts {
		switch p := part.(type) {
		case *syntax.Lit:
			out.Text += unescape(p.Value, quotes)
		case *syntax.SglQuoted:
			text := p.Value
			if p.Dollar {
				decoded, err := expand.Literal(&expand.Config{Env: expand.ListEnviron()}, &syntax.Word{Parts: []syntax.WordPart{p}})
				if err != nil {
					r.open(p, quotes, out)
					continue
				}
				text = decoded
			}
			out.Text += text
		case *syntax.DblQuoted:
			r.parts(p.Parts, true, out)
		case *syntax.ParamExp:
			r.param(p, quotes, out)
		case *syntax.CmdSubst:
			if len(p.Stmts) == 1 && slices.Contains(givenQueries, strings.Join(strings.Fields(r.text(p.Stmts[0])), " ")) {
				out.Text += r.text(p)
				continue
			}
			r.open(part, quotes, out)
		default:
			r.open(part, quotes, out)
		}
	}
}

func (r *shReader) param(param *syntax.ParamExp, quotes bool, out *Word) {
	plain := param.Param != nil && !param.Excl && !param.Length && !param.Width && param.Index == nil && param.Slice == nil && param.Repl == nil && param.Names == 0 && param.Exp == nil
	if !plain {
		r.open(param, quotes, out)
		return
	}
	name := param.Param.Value
	if value, known := r.values[name]; known {
		out.Text += value
		return
	}
	if r.set[name] == 0 && slices.Contains(givenVariables, name) {
		out.Text += "$" + name
		return
	}
	r.open(param, quotes, out)
}

func (r *shReader) open(node syntax.Node, quotes bool, out *Word) {
	out.Open = true
	out.flag = out.flag || !quotes || out.Text == "" || strings.HasPrefix(out.Text, "-")
	out.Text += r.text(node)
}

func unescape(text string, quotes bool) string {
	if !strings.Contains(text, `\`) {
		return text
	}
	out := make([]byte, 0, len(text))
	for i := 0; i < len(text); i++ {
		if text[i] != '\\' || i+1 == len(text) || quotes && !strings.ContainsRune("$`\"\\\n", rune(text[i+1])) {
			out = append(out, text[i])
			continue
		}
		i++
		if text[i] != '\n' {
			out = append(out, text[i])
		}
	}
	return string(out)
}
