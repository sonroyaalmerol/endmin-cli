package codecheck

import (
	"go/format"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
)

// near is how close to a real change a formatter may have moved lines.
const near = 3

// reformatted finds changes of nothing but white space. Those beside a real
// change follow from it, and what gofmt demands is nobody's choice.
func (c *check) reformatted(hunks []edit.Hunk, after string) {
	only := make([]bool, len(hunks))
	for i, h := range hunks {
		was := squeeze(c.old[h.From:h.FromEnd])
		only[i] = was != "" && was == squeeze(c.now[h.To:h.ToEnd])
	}
	for i := 1; i < len(hunks); i++ {
		only[i] = only[i] && (only[i-1] || hunks[i].To-hunks[i-1].ToEnd > near)
	}
	for i := len(hunks) - 2; i >= 0; i-- {
		only[i] = only[i] && (only[i+1] || hunks[i+1].To-hunks[i].ToEnd > near)
	}
	if c.ext == ".go" && slices.Contains(only, true) {
		if formatted, err := format.Source([]byte(after)); err == nil && string(formatted) == after {
			return
		}
	}
	for i, h := range hunks {
		if only[i] {
			c.report(h.To, RuleDiff, "%d line(s) changed only in white space; put them back as they were, unless the project's own formatter did this", h.ToEnd-h.To)
		}
	}
}

// squeeze is the text of the lines without white space.
func squeeze(lines []line) string {
	var words []string
	for _, l := range lines {
		words = append(words, strings.Fields(l.text)...)
	}
	return strings.Join(words, "")
}

var pragma = regexp.MustCompile(`^\s*(//|#|/\*|--)?\s*(go:|nolint|noqa|eslint|prettier|pylint|type:|ts-|@ts|istanbul|c8 |clang-format|lint:|region|endregion|pragma|!|\+build|-\*-|shellcheck|rubocop|swiftlint|ktlint|noinspection|fmt:|rustfmt|SPDX|Copyright|@license|@generated)`)

// comments finds every comment the change adds: what a comment says belongs
// in a name, a type or a test, where it cannot go stale. Directives for tools,
// license headers and comments that moved with their code are left alone, and
// placeholders are found as such.
func (c *check) comments() {
	for i, l := range c.now {
		text := strings.TrimSpace(l.comment)
		if !c.added[i] || text == "" || pragma.MatchString(l.comment) || todo.MatchString(text) || stand.MatchString(text) || strings.Contains(c.before, text) || c.packageDoc(i) {
			continue
		}
		if i > 0 && c.added[i-1] && c.now[i-1].alone && l.alone && strings.TrimSpace(c.now[i-1].comment) != "" {
			continue
		}
		c.report(i, RuleComment, "a comment; say it in code instead, with a name, a type or a test, and delete the comment")
	}
}

func (c *check) packageDoc(i int) bool {
	if c.ext != ".go" || !c.now[i].alone {
		return false
	}
	first := i
	for first > 0 && c.now[first-1].alone && strings.HasPrefix(strings.TrimSpace(c.now[first-1].comment), "//") {
		first--
	}
	if !strings.HasPrefix(strings.TrimSpace(c.now[first].comment), "// Package ") {
		return false
	}
	last := i
	for last+1 < len(c.now) && c.now[last+1].alone && strings.HasPrefix(strings.TrimSpace(c.now[last+1].comment), "//") {
		last++
	}
	return last+1 < len(c.now) && strings.HasPrefix(strings.TrimSpace(c.now[last+1].code), "package ")
}

var (
	todo      = regexp.MustCompile(`\b(TODO|FIXME|XXX)\b`)
	stand     = regexp.MustCompile(`(?i)(^\W*(\.\.\.|…).*\b(rest|existing|remaining|same|unchanged)\b|rest of (the |your )?(code|file|function|implementation|logic)( (here|goes here|remains|stays|is|as)\b.*)?$|(existing|previous|original|remaining) (code|logic|implementation) (here|goes here|remains|unchanged|stays)|your (code|logic|implementation) (goes )?here|implement(ation)? ((this|me|it)( later)?\s*$|goes here|here|later)|(placeholder|stub(bed)?) (for now|out|implementation|logic|code|until)|in a real (app|application|implementation|world|system)|left as an exercise|not (yet )?implemented)`)
	openCode  = regexp.MustCompile(`\b(todo|unimplemented)!\s*\(|\braise\s+NotImplementedError\b|^\s*(return\s+)?TODO\s*\(`)
	openText  = regexp.MustCompile(`(?i)\b(panic|throw|raise|error|errorf|exception|fatal|fatalf)\b.*["'` + "`" + `][^"'` + "`" + `]*\b(not (yet )?implemented( yet)?|unimplemented|todo)["'` + "`" + `]`)
	abstracts = regexp.MustCompile(`\b(abstract|ABC|ABCMeta|Protocol|abstractmethod)\b`)
)

// placeholders finds what was left to do.
func (c *check) placeholders() {
	abstract := func() bool {
		return slices.ContainsFunc(c.now, func(l line) bool { return abstracts.MatchString(l.code) })
	}
	for i, l := range c.now {
		if !c.added[i] || strings.TrimSpace(l.comment) != "" && strings.Contains(c.before, strings.TrimSpace(l.comment)) {
			continue
		}
		switch {
		case todo.MatchString(l.comment):
			c.report(i, RulePlaceholder, "a %s is work left undone; do it now, or leave it out and name it in your report", todo.FindString(l.comment))
		case stand.MatchString(l.comment):
			c.report(i, RulePlaceholder, "%q stands in for code; write the code", strings.TrimSpace(l.comment))
		case openCode.MatchString(l.code) && !(strings.Contains(l.code, "NotImplementedError") && abstract()), openText.MatchString(l.text) && !l.alone && !c.test:
			c.report(i, RulePlaceholder, "this is a stub; implement it")
		}
	}
}

var swallows = []*regexp.Regexp{
	regexp.MustCompile(`\bcatch\s*(\([^)]*\))?\s*\{\s*\}`),
	regexp.MustCompile(`(?m)^[ \t]*except[^\n]*:[ \t]*\n?\s*(pass|\.\.\.)[ \t]*$`),
	regexp.MustCompile(`\bif\s+[^\n{]*\berr\s*!=\s*nil\s*\{\s*\}`),
	regexp.MustCompile(`(?m)^[ \t]*rescue[^\n]*\n\s*end\b`),
	regexp.MustCompile(`\.catch\(\s*(\(\s*\w*\s*\)|\w+)\s*=>\s*\{\s*\}\s*\)`),
}

// swallowed finds error handlers that do nothing.
func (c *check) swallowed() {
	if c.test {
		return
	}
	var code base.TextBuffer
	starts, length := make([]int, len(c.now)), 0
	for i, l := range c.now {
		starts[i] = length
		// Handlers far from the change are not new: their lines stay empty.
		if slices.Contains(c.added[max(i-near, 0):min(i+near+1, len(c.added))], true) {
			code.Add(l.code)
			length += len(l.code)
		}
		length++
		code.Add("\n")
	}
	text := code.String()
	at := func(offset int) int {
		index, exact := slices.BinarySearch(starts, offset)
		if !exact {
			index--
		}
		return index
	}
	for _, pattern := range swallows {
		for _, match := range pattern.FindAllStringIndex(text, -1) {
			from, to := at(match[0]), at(match[1]-1)
			if slices.Contains(c.added[from:to+1], true) {
				c.report(from, RuleError, "this handler drops the error; handle it or pass it on")
			}
		}
	}
}

var (
	branches   = regexp.MustCompile(`^\s*(\}\s*)?(else\s+if|elif|elsif|if|for|foreach|while|switch|match|try|select|unless|until|loop|do)\b`)
	function   = regexp.MustCompile(`\b(func|function|def|fn|fun)\b|=>\s*\{?\s*$|^\s*[\w<>\[\],.\s*&:]+\s+\w+\s*\([^;]*\)\s*\{\s*$`)
	elseAlone  = regexp.MustCompile(`^\s*(\}\s*)?else\s*[:{]\s*$`)
	plainIf    = regexp.MustCompile(`^\s*if\b`)
	goExit     = regexp.MustCompile(`^\s*(return|continue|break|goto)\b`)
	branchExit = regexp.MustCompile(`^\s*(return|continue|break|throw|raise)\b`)
)

// nesting finds branches too deep inside others, and an else that a return
// made needless.
func (c *check) nesting() {
	type level struct {
		indent int
		branch bool
	}
	leaves := branchExit
	if c.ext == ".go" {
		leaves = goExit
	}
	var stack []level
	reported, end := -1, len(c.added)
	for end > 0 && !c.added[end-1] {
		end--
	}
	for i, l := range c.now[:end] {
		if l.blank() || l.inString {
			continue
		}
		width := indentWidth(l.text[:l.indent])
		for len(stack) > 0 && stack[len(stack)-1].indent >= width {
			stack = stack[:len(stack)-1]
		}
		switch {
		case branches.MatchString(l.code) && (c.ext != ".py" || strings.HasSuffix(strings.TrimSpace(l.code), ":")):
			depth := 1
			for _, outer := range stack {
				if outer.branch {
					depth++
				}
			}
			stack = append(stack, level{width, true})
			if c.added[i] && depth > maxDepth && (reported < 0 || i > reported+10) {
				reported = i
				c.report(i, RuleNesting, "%d branches and loops deep; return or continue early, or move the inner part into a function named for what it does", depth)
			}
		case function.MatchString(l.code):
			// A function starts over, whatever it is inside of.
			stack = []level{{width, false}}
		}
		if !c.added[i] || !elseAlone.MatchString(l.code) || i == 0 {
			continue
		}
		last := i - 1
		for last > 0 && c.now[last].blank() {
			last--
		}
		if inner := c.now[last]; leaves.MatchString(inner.code) && indentWidth(inner.text[:inner.indent]) > width && c.single(last, width) {
			c.report(i, RuleNesting, "the branch before this else always leaves; drop the else and its nesting")
		}
	}
}

// single says whether the branch that ends at last and starts with a line
// indented by width is a plain if, and not the end of an else-if chain.
func (c *check) single(last, width int) bool {
	for i := last; i >= 0; i-- {
		l := c.now[i]
		if l.blank() || indentWidth(l.text[:l.indent]) > width {
			continue
		}
		return plainIf.MatchString(l.code)
	}
	return false
}

func indentWidth(space string) int {
	width := 0
	for _, r := range space {
		if r == '\t' {
			width += 4
		} else {
			width++
		}
	}
	return width
}

var (
	functionName = regexp.MustCompile(`\b(?:func|function|def|fn|fun)\s+(?:\([^)]*\)\s*)?([A-Za-z_]\w*)`)
	arrowName    = regexp.MustCompile(`\b(?:const|let|var)\s+(\w+)\s*=\s*(?:async\s*)?(?:\([^)]*\)|\w+)\s*(?::\s*[^=]+)?=>`)
	typeName     = regexp.MustCompile(`\b(?:class|struct|interface|enum|trait|type)\s+([A-Za-z_]\w*)`)
	variableName = regexp.MustCompile(`\b(?:const|let|var|val)\s+(\w+)\b|^\s*(?:for\s+|if\s+)?(\w+)(?:\s*,\s*\w+)*\s*:=|^\s*(\w+)\s*=[^=]`)

	// results are the idioms of Go for what a call returns beside an error.
	results = regexp.MustCompile(`^\s*(if\s+)?(data|info|tmp),\s*\w+\s*:?=|\b(data|info|tmp)\b.*\]byte\b`)

	emptyName = regexp.MustCompile(`(?i)^(handle|process|do|manage|perform|execute)_?(process|data|info|stuff|things?|something|objects?|it|logic)$|^(my|new|test|some)_?(function|func|method|class|object|var|variable|thing)$|^(foo|bar|baz|helper|helper_?function|utils?|stuff|thing|data_?(manager|handler|processor|helper)|my_?class)\d*$`)
	emptyVar  = regexp.MustCompile(`(?i)^(data|info|obj|stuff|thing|temp|tmp|my_?var|foo|bar|baz)\d*$`)
)

// names finds new names that say nothing about the problem. A name the file
// used before is its way of speaking.
func (c *check) names() {
	if c.test {
		return
	}
	known := func(name string) bool {
		return regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\b`).MatchString(c.before)
	}
	reported := map[string]bool{}
	say := func(i int, name string, empty *regexp.Regexp) {
		if name == "" || reported[name] || !empty.MatchString(name) || known(name) {
			return
		}
		reported[name] = true
		c.report(i, RuleName, "%s says nothing; name it after what it is in this program", name)
	}
	for i, l := range c.now {
		if !c.added[i] || l.inString {
			continue
		}
		for _, pattern := range []*regexp.Regexp{functionName, arrowName, typeName} {
			for _, match := range pattern.FindAllStringSubmatch(l.code, -1) {
				say(i, match[1], emptyName)
			}
		}
		if results.MatchString(l.code) {
			continue
		}
		for _, match := range variableName.FindAllStringSubmatch(l.code, -1) {
			say(i, match[1]+match[2]+match[3], emptyVar)
		}
	}
}

// habit is what a file does in nearly all of at least a few cases; empty when
// it has none.
func habit(a, b int, first, second string) string {
	total := a + b
	switch {
	case total < enough:
		return ""
	case a*10 >= total*9:
		return first
	case b*10 >= total*9:
		return second
	}
	return ""
}

// style finds additions that go against the habits of the file.
func (c *check) style() {
	type tally struct{ tabs, spaces, single, double, semicolon, bare, camel, snake int }
	measure := func(lines []line, use func(int) bool) (t tally, first map[string]int) {
		first = map[string]int{}
		mark := func(what string, i int) {
			if _, ok := first[what]; !ok {
				first[what] = i
			}
		}
		for i, l := range lines {
			if !use(i) || l.inString || l.blank() {
				continue
			}
			if l.indent > 0 {
				if l.text[0] == '\t' {
					t.tabs++
					mark("tabs", i)
				} else if l.indent > 1 {
					t.spaces++
					mark("spaces", i)
				}
			}
			for _, q := range l.quotes {
				switch q {
				case '\'':
					t.single++
					mark("single quotes", i)
				case '"':
					t.double++
					mark("double quotes", i)
				}
			}
			if code := strings.TrimSpace(l.code); ends.MatchString(code) && complete(lines, i) {
				if strings.HasSuffix(code, ";") {
					t.semicolon++
					mark("semicolons", i)
				} else {
					t.bare++
					mark("no semicolons", i)
				}
			}
			for _, match := range functionName.FindAllStringSubmatch(l.code, -1) {
				if c.test {
					break
				}
				switch name := strings.Trim(match[1], "_"); {
				case strings.Contains(name, "_"):
					t.snake++
					mark("snake_case", i)
				case strings.ContainsFunc(name[min(1, len(name)):], unicode.IsUpper):
					t.camel++
					mark("camelCase", i)
				}
			}
		}
		return t, first
	}
	was, _ := measure(c.old, func(int) bool { return true })
	is, first := measure(c.now, func(i int) bool { return c.added[i] })
	scripted := slices.Contains([]string{".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx"}, c.ext)
	for _, pair := range []struct {
		a, b         int
		first, other string
		addedA       int
		addedB       int
		applies      bool
	}{
		{was.tabs, was.spaces, "tabs", "spaces", is.tabs, is.spaces, true},
		{was.single, was.double, "single quotes", "double quotes", is.single, is.double, scripted || c.ext == ".py" || c.ext == ".rb"},
		{was.semicolon, was.bare, "semicolons", "no semicolons", is.semicolon, is.bare, scripted},
		{was.camel, was.snake, "camelCase", "snake_case", is.camel, is.snake, true},
	} {
		if !pair.applies {
			continue
		}
		usual := habit(pair.a, pair.b, pair.first, pair.other)
		against, count := pair.other, pair.addedB
		if usual == pair.other {
			against, count = pair.first, pair.addedA
		}
		if usual != "" && count > 0 {
			c.report(first[against], RuleStyle, "the file uses %s, and %d added line(s) %s", usual, count, against)
		}
	}
}

// ends matches a line of JavaScript that a semicolon could end.
var ends = regexp.MustCompile(`^(const|let|var|return|import|export|throw|await)\b.*[\w)\]'"` + "`" + `];?$`)

// complete says whether a statement ends with its line.
func complete(lines []line, i int) bool {
	code := lines[i].code
	for _, pair := range []string{"()", "[]", "{}"} {
		if strings.Count(code, pair[:1]) != strings.Count(code, pair[1:]) {
			return false
		}
	}
	for next := i + 1; next < len(lines); next++ {
		if !lines[next].blank() {
			return lines[next].indent <= lines[i].indent && !strings.ContainsAny(strings.TrimSpace(lines[next].code)[:1], "?:.&|+-*/,)]=<>")
		}
	}
	return true
}
