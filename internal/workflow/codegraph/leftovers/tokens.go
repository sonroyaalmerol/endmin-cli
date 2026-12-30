package leftovers

import (
	"bytes"
	"hash/maphash"
	"path/filepath"
	"unicode"
	"unicode/utf8"
)

type tokenKind uint8

const (
	word tokenKind = iota + 1
	number
	text
	mark
)

type token struct {
	kind tokenKind
	src  []byte
	line int
}

// syntax is as much of a language as telling its words from its strings and
// comments takes.
type syntax struct {
	slashes, hash, raw, triple bool
}

func syntaxOf(rel string) syntax {
	switch filepath.Ext(rel) {
	case ".go", ".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx", ".templ", ".svelte", ".vue":
		return syntax{slashes: true, raw: true}
	case ".py":
		return syntax{hash: true, triple: true}
	case ".rb", ".sh", ".bash", ".yaml", ".yml", ".toml", "":
		return syntax{hash: true}
	case ".php":
		return syntax{slashes: true, hash: true}
	case ".kt", ".java", ".swift", ".cs":
		return syntax{slashes: true, triple: true}
	case ".c", ".cc", ".cpp", ".cxx", ".h", ".hpp", ".rs", ".proto":
		return syntax{slashes: true}
	}
	return syntax{}
}

// scan calls yield with each token of src outside comments.
func (s syntax) scan(src []byte, yield func(token)) {
	line := 1
	for i := 0; i < len(src); {
		c := src[i]
		end := i + 1
		kind := mark
		switch {
		case c == '\n':
			line++
			i++
			continue
		case c == ' ' || c == '\t' || c == '\r':
			i++
			continue
		case s.slashes && c == '/' && end < len(src) && src[end] == '/',
			s.hash && c == '#' && (i == 0 || bytes.IndexByte([]byte(" \t\n;"), src[i-1]) >= 0):
			i = until(src, i, "\n")
			continue
		case s.slashes && c == '/' && end < len(src) && src[end] == '*':
			end = past(src, end+1, "*/")
			line += bytes.Count(src[i:end], []byte{'\n'})
			i = end
			continue
		case c == '"' || c == '\'' || c == '`' && s.raw:
			kind, end = text, s.stringEnd(src, i)
			if end == i+1 {
				kind = mark
			}
		case c >= '0' && c <= '9':
			kind = number
			for end < len(src) && (wordByte(src[end]) || src[end] == '.') {
				end++
			}
		default:
			if r, size := utf8.DecodeRune(src[i:]); r == '_' || r == '$' || unicode.IsLetter(r) {
				kind, end = word, i+size
				for end < len(src) {
					r, size := utf8.DecodeRune(src[end:])
					if r != '_' && r != '$' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
						break
					}
					end += size
				}
			}
		}
		yield(token{kind: kind, src: src[i:end], line: line})
		line += bytes.Count(src[i:end], []byte{'\n'})
		i = end
	}
}

// stringEnd is where the string that opens at start ends, or start+1 for a
// quote that opens none, as in a Rust lifetime.
func (s syntax) stringEnd(src []byte, start int) int {
	quote := src[start]
	if quote == '`' {
		return past(src, start+1, "`")
	}
	if triple := string([]byte{quote, quote, quote}); s.triple && bytes.HasPrefix(src[start:], []byte(triple)) {
		return past(src, start+3, triple)
	}
	for i := start + 1; i < len(src) && src[i] != '\n'; i++ {
		switch src[i] {
		case '\\':
			i++
		case quote:
			return i + 1
		}
	}
	return start + 1
}

func until(src []byte, from int, end string) int {
	if at := bytes.Index(src[from:], []byte(end)); at >= 0 {
		return from + at
	}
	return len(src)
}

func past(src []byte, from int, end string) int {
	return min(until(src, from, end)+len(end), len(src))
}

func wordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// words calls yield with each word inside a string.
func words(src []byte, yield func([]byte)) {
	for i := 0; i < len(src); {
		if !wordByte(src[i]) {
			i++
			continue
		}
		start := i
		for i < len(src) && wordByte(src[i]) {
			i++
		}
		yield(src[start:i])
	}
}

var seed = maphash.MakeSeed()

// shape is what a token has in common with its counterpart in a copy that
// renamed its names and changed its literals.
func (t token) shape() uint64 {
	switch t.kind {
	case word:
		if keywords[string(t.src)] {
			return maphash.Bytes(seed, t.src)
		}
		return 1
	case number:
		return 2
	case text:
		return 3
	}
	return maphash.Bytes(seed, t.src)
}

var keywords = func() map[string]bool {
	set := map[string]bool{}
	for _, name := range []string{
		"as", "async", "await", "break", "case", "catch", "class", "const", "continue", "def", "default", "defer", "do", "elif", "else",
		"except", "false", "finally", "fn", "for", "foreach", "func", "function", "go", "goto", "if", "impl", "import", "in", "interface",
		"let", "loop", "map", "match", "new", "nil", "none", "None", "null", "raise", "range", "return", "select", "static", "struct",
		"switch", "this", "throw", "true", "try", "type", "unless", "until", "var", "while", "with", "yield",
	} {
		set[name] = true
	}
	return set
}()
