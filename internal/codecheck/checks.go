package codecheck

import (
	"go/format"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/merge"
)

// near is how close to a real change a formatter may have moved lines.
const near = 3

// reformatted finds changes of nothing but white space. Those beside a real
// change follow from it, and what gofmt demands is nobody's choice.
func (c *check) reformatted(hunks []merge.Hunk, after string) {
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

var (
	// why are words of a comment that gives a reason rather than a summary.
	why    = regexp.MustCompile(`(?i)\b(because|since|so that|so it|so the|otherwise|avoid|until|unless|must|never|always|only|even|without|instead|despite|although|but|note|caution|warning|workaround|hack|see|cf|e\.g|i\.e|http|issue|bug|safe|race|order matters|deliberate|intentional|on purpose|not)\b|#\d+`)
	pragma = regexp.MustCompile(`^\s*(//|#|/\*|--)?\s*(go:|nolint|noqa|eslint|prettier|pylint|type:|ts-|@ts|istanbul|c8 |clang-format|lint:|region|endregion|pragma|!|\+build|-\*-|shellcheck|rubocop|swiftlint|ktlint|noinspection|fmt:|rustfmt|SPDX|Copyright)`)
	banner = regexp.MustCompile(`^[\s/#*-]*([-=*#~_]{4,}).*$|^[\s/#*-]*(end of|end)\s+\w+[\s/#*-]*$`)
	// dead is code in a comment.
	dead     = regexp.MustCompile(`^[\w.]+(\([^)]*\))?[\w.,\s\[\]]*\s(:=|\+=|=)\s.*[);{\]]$|^(return|if|for|while|const|let|var)\b.*[;{]$|^[\w.]+\(.*\);$`)
	declares = regexp.MustCompile(`^\s*(export\s+|default\s+|public\s+|private\s+|protected\s+|internal\s+|static\s+|abstract\s+|final\s+|async\s+|pub(\([a-z]+\))?\s+|unsafe\s+|override\s+|open\s+|sealed\s+|data\s+|@\w+.*)*(func|function|def|fn|fun|class|struct|interface|type|enum|trait|impl|module|namespace|package|object|protocol|extension|record|const|var|let|static|val|@\w+|template|using|typedef|union)\b|^\s*[A-Z]\w*(\s+\S+)?$|^\s*[\w<>\[\],.\s*&:]+\s+\w+\s*\([^;]*\)\s*(const\s*)?\{?\s*$|^\s*("\w+"|\w+)\s*:`)
	wordRe   = regexp.MustCompile(`[A-Za-z][a-z]*|[A-Z]+`)
)

var fillers = words(`a an the of to and or for in is are be if we it its this that these those now then new all each every with from on by into our your let us here just simply first next finally current given some any as at will can up out over do does using use used via when while`)

// generic are verbs that say what any code does.
var generic = words(`create make get set return call check initialize initialise init loop iterate go increment decrement add update define declare import open close start stop run print log handle parse convert append push assign store save read write delete remove build compute calculate process execute perform invoke instantiate fetch load send validate verify generate render display show apply reset clear copy find look filter map sort combine merge join split format`)

func words(list string) map[string]bool {
	out := map[string]bool{}
	for _, word := range strings.Fields(list) {
		out[word] = true
	}
	return out
}

// tokens are the lower case words of a text, with names taken apart.
func tokens(text string) []string {
	var out []string
	for _, word := range wordRe.FindAllString(text, -1) {
		out = append(out, strings.ToLower(word))
	}
	return out
}

// same compares words without their endings.
func same(a, b string) bool {
	stem := func(s string) string {
		for _, ending := range []string{"ing", "ies", "es", "ed", "s", "e", "y"} {
			if len(s) > len(ending)+2 && strings.HasSuffix(s, ending) {
				return s[:len(s)-len(ending)]
			}
		}
		return s
	}
	x, y := stem(a), stem(b)
	return x == y || len(x) >= 4 && strings.HasPrefix(y, x) || len(y) >= 3 && strings.HasPrefix(x, y)
}

// comments finds those that restate the code, and banners.
func (c *check) comments() {
	hadBanners := slices.ContainsFunc(c.old, func(l line) bool { return l.alone && banner.MatchString(l.text) })
	var comments, code int
	declared := false // whether the comment lines above belong to a declaration
	documents := func(i int) bool {
		for i < len(c.now) && c.now[i].alone {
			i++
		}
		return i == len(c.now) || declares.MatchString(c.now[i].code)
	}
	for i, l := range c.now {
		if !c.added[i] {
			continue
		}
		if l.comment == "" {
			if !l.blank() {
				code++
			}
			continue
		}
		if l.alone {
			if i == 0 || !c.now[i-1].alone {
				declared = documents(i)
			}
			if !declared {
				comments++
			}
		} else {
			code++
		}
		if pragma.MatchString(l.comment) {
			continue
		}
		if l.alone && banner.MatchString(l.text) {
			if !hadBanners {
				c.report(i, RuleComment, "a banner says nothing that the code below does not; remove it")
			}
			continue
		}
		if text := strings.TrimSpace(strings.TrimLeft(l.comment, "/#-* ")); l.alone && !declared && dead.MatchString(text) {
			c.report(i, RuleComment, "this is code in a comment; delete it, the history of the project keeps it")
			continue
		}
		// One line of several is a longer explanation.
		if l.alone && (i > 0 && c.now[i-1].alone || i+1 < len(c.now) && c.now[i+1].alone) {
			continue
		}
		target := l.code
		if l.alone {
			next := i + 1
			for next < len(c.now) && c.now[next].blank() {
				next++
			}
			if next == len(c.now) || next > i+1 || declares.MatchString(c.now[next].code) {
				continue
			}
			target = c.now[next].text
		}
		if restates(l.comment, target) {
			c.report(i, RuleComment, "%q restates the code; remove it, or say why the code is there", strings.TrimSpace(l.comment))
		}
	}
	habit := 0.0
	if len(c.old) > 40 {
		alone := 0
		for _, l := range c.old {
			if l.alone {
				alone++
			}
		}
		habit = float64(alone) / float64(len(c.old))
	}
	if share := float64(comments) / float64(max(code, 1)); comments >= 10 && share > 0.35 && share > 2*habit {
		c.report(slices.Index(c.added, true), RuleComment, "%d lines of comments for %d lines of code; keep those that say something the code cannot", comments, code)
	}
}

func restates(comment, code string) bool {
	if why.MatchString(comment) || strings.Contains(comment, "?") {
		return false
	}
	said := tokens(comment)
	if len(said) < 2 || len(said) > 12 {
		return false
	}
	have := tokens(code)
	if len(have) == 0 {
		return false
	}
	content, verbs := 0, 0
	for _, word := range said {
		if fillers[word] {
			continue
		}
		found := slices.ContainsFunc(have, func(h string) bool { return same(word, h) })
		switch {
		case found:
			content++
		case generic[word] || slices.ContainsFunc([]string{"ing", "es", "s"}, func(end string) bool { return generic[strings.TrimSuffix(word, end)] }):
			verbs++
		default:
			return false
		}
	}
	return content > 0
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

// swallowed finds error handlers that do nothing and do not say why.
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
			explained, isNew := false, false
			for i := from; i <= to; i++ {
				explained = explained || strings.TrimSpace(c.now[i].comment) != ""
				isNew = isNew || c.added[i]
			}
			if isNew && !explained {
				c.report(from, RuleError, "this handler drops the error; handle it, pass it on, or say in a comment why it can be ignored")
			}
		}
	}
}

var (
	branches  = regexp.MustCompile(`^\s*(\}\s*)?(else\s+if|elif|elsif|if|for|foreach|while|switch|match|try|select|unless|until|loop|do)\b`)
	function  = regexp.MustCompile(`\b(func|function|def|fn|fun)\b|=>\s*\{?\s*$|^\s*[\w<>\[\],.\s*&:]+\s+\w+\s*\([^;]*\)\s*\{\s*$`)
	elseAlone = regexp.MustCompile(`^\s*(\}\s*)?else\s*[:{]\s*$`)
	plainIf   = regexp.MustCompile(`^\s*if\b`)
	leaves    = regexp.MustCompile(`^\s*(return|continue|break|throw|raise)\b`)
)

// nesting finds branches too deep inside others, and an else that a return
// made needless.
func (c *check) nesting() {
	type level struct {
		indent int
		branch bool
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
