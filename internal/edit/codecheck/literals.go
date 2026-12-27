package codecheck

import (
	"regexp"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

const (
	// plainNumber is the largest number that is a count rather than a fact.
	plainNumber = 2
	// repeated is how often a string may stand in a file before it needs a name.
	repeated = 3
	// shortest is the shortest string that can be a fact of its own.
	shortest = 4
	// layoutDate is the date Go writes time layouts with, which never changes.
	layoutDate = "2006-01-02"
)

var (
	number       = base.LazyRegexp(`(^|[^\w.$])(\d[\w.]*)`)
	indexed      = base.LazyRegexp(`\[\d+\]`)
	nameSide     = base.LazyRegexp(`^[\s\w.*\[\]<>,:]*([A-Za-z_]\w*|""|''|` + "``" + `)\s*$`)
	letters      = base.LazyRegexp(`[A-Za-z_]`)
	escapes      = base.LazyRegexp(`\\.`)
	emptyStrings = strings.NewReplacer(`""`, "", "''", "", "``", "")
	verbsOnly    = base.LazyRegexp(`^[%\s\w.:\-/,]*%[\w.]+[%\s\w.:\-/,]*$`)
	imports      = base.LazyRegexp(`^\s*(import|from|require|use|using|#include|package|module)\b|^\s*"[^"]*"\s*$`)
	stale        = []struct {
		pattern func() *regexp.Regexp
		what    string
	}{
		{base.LazyRegexp(`^\w+://[\w-]+\.[\w.-]+`), "an address"},
		{base.LazyRegexp(`\bv?\d+\.\d+\.\d+\b`), "a version"},
		{base.LazyRegexp(`\b(19|20)\d\d-[01]\d-[0-3]\d\b`), "a date"},
		{base.LazyRegexp(`^(/home/|/Users/|[A-Za-z]:\\Users\\)`), "a path of one machine"},
	}
)

// names says whether a line gives a name to literals and nothing else: there
// a fact is stated once, for the rest of the code to use by its name.
func names(code string) bool {
	at := assignment(code)
	if at < 0 || !nameSide().MatchString(code[:at]) {
		return false
	}
	value := number().ReplaceAllString(strings.TrimPrefix(code[at+1:], "="), "$1")
	return !letters().MatchString(emptyStrings.Replace(value))
}

// assignment is where a line gives its name a value: the first = that
// compares nothing, or else the first : of a key.
func assignment(code string) int {
	colon := -1
	for i := 0; i < len(code); i++ {
		switch code[i] {
		case '=':
			before, after := byte(' '), byte(' ')
			if i > 0 {
				before = code[i-1]
			}
			if i+1 < len(code) {
				after = code[i+1]
			}
			if before == ':' {
				return i - 1
			}
			if !strings.ContainsRune("=!<>", rune(before)) && after != '=' && after != '>' {
				return i
			}
		case ':':
			if colon < 0 && (i+1 >= len(code) || code[i+1] != ':' && code[i+1] != '=') && (i == 0 || code[i-1] != ':') {
				colon = i
			}
		}
	}
	return colon
}

// declares says whether a line names what it holds rather than uses it.
func declares(code string) bool {
	return imports().MatchString(code) || names(code)
}

// literals finds numbers and strings written where they are used: they are
// facts that change, and a copy of one goes stale while its source moves on.
func (c *check) literals() {
	if c.test {
		return
	}
	declaring := make([]bool, len(c.now))
	counts := map[string]int{}
	inList := false
	for i, l := range c.now {
		code := strings.TrimSpace(l.code)
		switch {
		case code == "const (" || code == "import (":
			inList = true
		case inList && code == ")":
			inList = false
		}
		if c.added[i] {
			declaring[i] = inList || declares(l.code)
			for _, s := range l.literals {
				counts[s] = 0
			}
		}
	}
	for i, l := range c.now {
		for _, s := range l.literals {
			n, asked := counts[s]
			if !asked {
				continue
			}
			named := declaring[i]
			if !c.added[i] {
				named = declares(l.code)
			}
			if !named {
				counts[s] = n + 1
			}
		}
	}
	reported := map[string]bool{}
	for i, l := range c.now {
		if !c.added[i] || declaring[i] || l.inString {
			continue
		}
		for _, match := range number().FindAllStringSubmatch(indexed().ReplaceAllString(l.code, "[]"), -1) {
			if value := match[2]; !reported[value] && magic(value) {
				reported[value] = true
				c.report(i, RuleLiteral, "the number %s stands where it is used; name it once where it is decided, or read it from there", value)
			}
		}
		for _, s := range l.literals {
			if reported[s] {
				continue
			}
			for _, kind := range stale {
				if kind.pattern().MatchString(s) && !strings.Contains(s, layoutDate) {
					reported[s] = true
					c.report(i, RuleLiteral, "%q is %s written into the code; it goes stale here, so read it from where it is decided or name it once", s, kind.what)
					break
				}
			}
			if !reported[s] && counts[s] >= repeated && len(s) >= shortest && letters().MatchString(escapes().ReplaceAllString(s, "")) && !verbsOnly().MatchString(s) {
				reported[s] = true
				c.report(i, RuleLiteral, "%q is written %d times in this file; name it once, so a change cannot miss a copy", s, counts[s])
			}
		}
	}
}

// magic says whether a number is a fact rather than a count, a mask or a
// file mode.
func magic(value string) bool {
	if strings.HasPrefix(value, "0") {
		return false
	}
	digits := strings.TrimRight(value, "uUlLfF")
	n, whole := 0, true
	for _, r := range digits {
		if r < '0' || r > '9' {
			whole = false
			break
		}
		n = n*10 + int(r-'0')
		if n > plainNumber {
			return true
		}
	}
	return !whole
}
