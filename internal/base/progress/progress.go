// Package progress tells when a loop repeats itself.
package progress

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

var uuid = regexp.MustCompile(`-?[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)

type Trail []string

func Key(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		if err := writePart(h, part); err != nil {
			return ""
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func Normalize(text string) string {
	var b strings.Builder
	w := &chunkWriter{w: &b}
	writeNormalized(w, text)
	w.flush()
	if w.err != nil {
		return ""
	}
	return b.String()
}

type chunkWriter struct {
	w   io.Writer
	buf [512]byte
	n   int
	err error
}

func (c *chunkWriter) addByte(b byte) {
	if c.n == len(c.buf) {
		c.flush()
	}
	c.buf[c.n] = b
	c.n++
}

func (c *chunkWriter) addRune(r rune) {
	if c.n+utf8.UTFMax > len(c.buf) {
		c.flush()
	}
	c.n += utf8.EncodeRune(c.buf[c.n:], r)
}

func (c *chunkWriter) flush() {
	if c.n == 0 {
		return
	}
	if c.err == nil {
		if _, err := c.w.Write(c.buf[:c.n]); err != nil {
			c.err = err
		}
	}
	c.n = 0
}

func writeNormalized(w *chunkWriter, text string) {
	space, digits, started, pending := false, false, false, false
	write := func(r rune) {
		if pending {
			w.addByte(' ')
			pending = false
		}
		w.addRune(r)
		started = true
	}
	emit := func(segment string) {
		for _, r := range segment {
			switch {
			case unicode.IsDigit(r):
				if !digits {
					write('#')
				}
				digits, space, pending = true, false, false
			case unicode.IsSpace(r):
				if started && !space {
					pending = true
				}
				digits, space = false, true
			default:
				write(r)
				digits, space = false, false
			}
		}
	}
	pos := 0
	for _, span := range uuid.FindAllStringIndex(text, -1) {
		emit(text[pos:span[0]])
		pos = span[1]
	}
	emit(text[pos:])
}

func (t *Trail) Add(key string) (fresh bool) {
	if slices.Contains(*t, key) {
		return false
	}
	*t = append(*t, key)
	return true
}

type Stall struct {
	seen map[string]struct{}
}

func NewStall() *Stall {
	return &Stall{seen: make(map[string]struct{})}
}

func (s *Stall) Add(name, args, result string) (fresh bool) {
	if s.seen == nil {
		s.seen = make(map[string]struct{})
	}
	key := callKey(name, args, result)
	if _, ok := s.seen[key]; ok {
		return false
	}
	s.seen[key] = struct{}{}
	return true
}

func (s *Stall) Clear() {
	clear(s.seen)
}

func callKey(name, args, result string) string {
	h := sha256.New()
	if err := writePart(h, name); err != nil {
		return ""
	}
	if err := writePart(h, args); err != nil {
		return ""
	}
	w := &chunkWriter{w: h}
	writeNormalized(w, result)
	w.flush()
	if w.err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

func writePart(h io.Writer, part string) error {
	if _, err := io.WriteString(h, strconv.Itoa(len(part))); err != nil {
		return err
	}
	if _, err := h.Write([]byte{':'}); err != nil {
		return err
	}
	_, err := io.WriteString(h, part)
	return err
}
