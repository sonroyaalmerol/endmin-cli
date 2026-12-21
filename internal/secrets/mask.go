package secrets

import (
	"bytes"
	"cmp"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets/scan"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// Masking has to undo without loss: what a model copies out of masked text and
// a tool then writes must be the bytes that were masked. So a placeholder names
// one value and one way of writing it, and says by itself that it is one:
//
//	{{secret:db_password_x4f9a1c}}       the value
//	{{secret:db_password_x4f9a1c__b64}} the same value as base64
//
// The mark after _x is a keyed hash of the value. Text that only looks like a
// placeholder, as in documentation, has none, and a value keeps its placeholder
// when the daemon restarts, although values are never written down.

const (
	// markKeyFile holds the key of the marks.
	markKeyFile = "secret-marks.key"
	markBytes   = 3
	// namesFile holds the names, never the values, of the secrets the user
	// entered last, so that one of an earlier session is known for what it is.
	namesFile = "secret-names.json"
	maxNames  = 200
	keyBytes  = 32
	// maxNamed leaves room in a placeholder's 64 characters for the mark, a
	// form and a number.
	maxNamed = 40

	spreadFmt = "The agent wrote the hidden value %s to %s, which did not hold it before. Keep that file out of commits if it is not meant to have it."
)

var (
	placeholderRegex = regexp.MustCompile(`\{\{secret:([A-Za-z][A-Za-z0-9_]{0,79})\}\}`)
	// writtenRegex also takes what models make of a placeholder.
	writtenRegex = regexp.MustCompile(`(?i)\{\{\s*secret\s*:\s*([a-z][a-z0-9_]{0,79})\s*\}\}`)
	markRegex    = regexp.MustCompile(`_x([0-9a-f]{6})(?:_[0-9]+)?(?:__[a-z0-9]+)?$`)
	formRegex    = regexp.MustCompile(`__(?:b64[nru]?|jsonh?|url|path|html|l[0-9]+)$`)
)

// Placeholder is how a model and every tool result refer to a secret.
func Placeholder(name string) string {
	return "{{secret:" + name + "}}"
}

// form is one way tools print a value, with the suffix that names it.
type form struct{ suffix, text string }

// formsOf are the ways tools print a value: as it is, escaped for JSON, a URL
// or HTML, and in base64, the way Kubernetes shows it. A private key is also
// known by each of its lines, for when only part of the file is read.
func formsOf(value string) []form {
	forms := []form{{"", value}}
	add := func(suffix, text string) {
		if len(text) >= secretMinRunes && !slices.ContainsFunc(forms, func(f form) bool { return f.text == text }) {
			forms = append(forms, form{suffix, text})
		}
	}
	add("__json", jsonForm(value, false))
	add("__jsonh", jsonForm(value, true))
	if strings.Contains(value, "\n") {
		n := 0
		for line := range strings.Lines(value) {
			n++
			if line = strings.TrimSpace(line); len(line) >= 40 && !strings.HasPrefix(line, "-----") {
				add("__l"+strconv.Itoa(n), line)
			}
		}
	}
	add("__url", url.QueryEscape(value))
	add("__path", url.PathEscape(value))
	add("__html", html.EscapeString(value))
	if len(value) >= 8 {
		add("__b64", base64.StdEncoding.EncodeToString([]byte(value)))
		add("__b64n", base64.StdEncoding.EncodeToString([]byte(value+"\n")))
		add("__b64u", base64.URLEncoding.EncodeToString([]byte(value)))
		add("__b64r", base64.RawStdEncoding.EncodeToString([]byte(value)))
	}
	return forms
}

func jsonForm(value string, escapeHTML bool) string {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(escapeHTML)
	if enc.Encode(value) != nil {
		return ""
	}
	return strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(out.String()), `"`), `"`)
}

// withoutLineNumbers is a value of several lines as its file has it, when it
// was found in a listing that numbers the lines.
func withoutLineNumbers(value string) string {
	first, rest, many := strings.Cut(value, "\n")
	if !many {
		return value
	}
	lines := strings.Split(rest, "\n")
	for i, line := range lines {
		at := lineNumber.FindStringIndex(line)
		if at == nil {
			return value
		}
		lines[i] = line[at[1]:]
	}
	return first + "\n" + strings.Join(lines, "\n")
}

// outside runs change on the parts of text that are not placeholders, so that
// a secret such as "password" does not garble the placeholder of another.
func outside(text string, change func(string) string) string {
	if !strings.Contains(text, "{{secret:") {
		return change(text)
	}
	var out base.TextBuffer
	last := 0
	for _, m := range placeholderRegex.FindAllStringIndex(text, -1) {
		out.Add(change(text[last:m[0]]))
		out.Add(text[m[0]:m[1]])
		last = m[1]
	}
	out.Add(change(text[last:]))
	return out.String()
}

// scanOutside is what a scan finds that is not part of a placeholder.
func scanOutside(source, text string) []scan.Finding {
	found := scan.Scan(source, text)
	if len(found) == 0 || !strings.Contains(text, "{{secret:") {
		return found
	}
	held := placeholderRegex.FindAllStringIndex(text, -1)
	return slices.DeleteFunc(found, func(f scan.Finding) bool {
		return slices.ContainsFunc(held, func(m []int) bool { return f.Start < m[1] && m[0] < f.End })
	})
}

// nameFor is the name of a value that was found rather than given; callers
// hold mu.
func (v *Keeper) nameFor(name, value string) string {
	name = scan.Identifier(name)
	return v.freeName(name[:min(len(name), maxNamed)] + "_x" + v.mark(value))
}

func (v *Keeper) mark(value string) string {
	v.markOnce.Do(func() { v.markKey = v.loadMarkKey() })
	mac := hmac.New(sha256.New, v.markKey)
	if _, err := mac.Write([]byte(value)); err != nil {
		return ""
	}
	return hex.EncodeToString(mac.Sum(nil)[:markBytes])
}

// loadMarkKey reads the key all sessions share, or makes it. Without a place
// to keep it the marks last as long as the session.
func (v *Keeper) loadMarkKey() []byte {
	path := filepath.Join(v.agentDir, markKeyFile)
	if saved, err := os.ReadFile(path); v.agentDir != "" && err == nil && len(saved) == keyBytes {
		return saved
	}
	fresh := make([]byte, keyBytes)
	if _, err := rand.Read(fresh); err != nil {
		v.log.Warn("secrets: make the key of the placeholders", "error", err)
	}
	if v.agentDir == "" {
		return fresh
	}
	saved, err := shareKey(path, fresh)
	if err != nil {
		v.log.Warn("secrets: keep the key of the placeholders", "error", err)
		return fresh
	}
	return saved
}

// shareKey saves key at path unless another session was first, and returns
// the one that is there. A link appears whole or not at all.
func shareKey(path string, key []byte) (_ []byte, err error) {
	file, err := os.CreateTemp(filepath.Dir(path), "."+markKeyFile+".*.tmp")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, os.Remove(file.Name())) }()
	_, err = file.Write(key)
	if err = errors.Join(err, file.Close()); err != nil {
		return nil, err
	}
	if linkErr := os.Link(file.Name(), path); linkErr != nil {
		saved, readErr := os.ReadFile(path)
		if readErr == nil && len(saved) == keyBytes {
			return saved, nil
		}
		// A damaged key, or a file system without links.
		return key, fileio.WriteAtomic(path, key, 0o600)
	}
	return key, nil
}

// lookup finds the entry a placeholder names and the text it stands for;
// callers hold mu.
func (v *Keeper) lookup(name string) (*secretEntry, string) {
	for _, name := range []string{name, strings.ToLower(name)} {
		if entry := v.byName[name]; entry != nil {
			return entry, entry.value
		}
		suffix := formRegex.FindString(name)
		if entry := v.byName[strings.TrimSuffix(name, suffix)]; suffix != "" && entry != nil {
			if text, ok := formOf(entry.value, suffix); ok {
				return entry, text
			}
		}
	}
	return nil, ""
}

func formOf(value, suffix string) (string, bool) {
	for _, f := range formsOf(value) {
		if f.suffix == suffix {
			return f.text, true
		}
	}
	return "", false
}

// find is lookup that goes on to what the target holds: a placeholder from
// before a restart, or one whose mark a model left out. Callers hold mu.
func (v *Keeper) find(name, current string) (*secretEntry, string) {
	if entry, text := v.lookup(name); entry != nil {
		return entry, text
	}
	name = strings.ToLower(name)
	suffix := formRegex.FindString(name)
	var found *secretEntry
	if m := markRegex.FindStringSubmatch(name); m != nil {
		for value, entry := range v.byValue {
			if v.mark(value) == m[1] {
				found = entry
			}
		}
		if found == nil {
			for _, f := range scan.Scan("", current) {
				if v.mark(f.Value) == m[1] {
					found = &secretEntry{name: strings.TrimSuffix(name, suffix), value: f.Value}
					break
				}
			}
		}
	} else {
		if strings.Contains(current, Placeholder(name)) {
			return nil, "" // the file's own text
		}
		plain := strings.TrimSuffix(name, suffix)
		for value, entry := range v.byValue {
			if at := markRegex.FindStringIndex(entry.name); at != nil && entry.name[:at[0]] == plain && strings.Contains(current, value) {
				if found != nil && found != entry {
					return nil, ""
				}
				found = entry
			}
		}
	}
	if found == nil {
		return nil, ""
	}
	if suffix == "" {
		return found, found.value
	}
	if text, ok := formOf(found.value, suffix); ok {
		return found, text
	}
	return nil, ""
}

// FromModel implements modelio.Restorer: it puts the values back in what a
// model wrote. The harness's own keys go only where they are already.
func (v *Keeper) FromModel(out modelio.Output) (string, error) {
	matches := writtenRegex.FindAllStringSubmatchIndex(out.Text, -1)
	if matches == nil {
		return out.Text, nil
	}
	var text base.TextBuffer
	var spread []string
	last := 0
	v.mu.RLock()
	for _, m := range matches {
		written, name := out.Text[m[0]:m[1]], out.Text[m[2]:m[3]]
		entry, value := v.find(name, out.Current)
		held := entry != nil && strings.Contains(out.Current, entry.value) || value != "" && strings.Contains(out.Current, value)
		switch {
		case entry == nil && markRegex.MatchString(strings.ToLower(name)) && !strings.Contains(out.Current, written):
			v.mu.RUnlock()
			return "", fmt.Errorf("%s stands for a hidden value that is not known any more, as after a restart. Read the file it came from again and copy the placeholder you see there", written)
		case entry == nil && !strings.Contains(out.Current, written) && v.wasGiven(name):
			v.mu.RUnlock()
			return "", fmt.Errorf("%s was entered in an earlier session and is not known any more. Ask for it again under the same name", written)
		case entry == nil:
			continue // text about placeholders, not one of ours
		case entry.own && !held:
			v.mu.RUnlock()
			return "", fmt.Errorf("%s stands for one of the harness's own keys, which it gives to no command and copies to no file. Go on without it", written)
		}
		filled := value
		if out.Fill != nil {
			var err error
			if filled, err = out.Fill(m[0], value); err != nil {
				v.mu.RUnlock()
				return "", fmt.Errorf("%s: %w", written, err)
			}
		}
		if out.File != "" && !held && !slices.Contains(spread, entry.name) {
			spread = append(spread, entry.name)
		}
		text.Add(out.Text[last:m[0]])
		text.Add(filled)
		last = m[1]
	}
	v.mu.RUnlock()
	text.Add(out.Text[last:])
	v.tellSpread(out.File, spread)
	return text.String(), nil
}

// tellSpread tells the user, once for each file, that a value is in one more
// place.
func (v *Keeper) tellSpread(file string, names []string) {
	for _, name := range names {
		v.mu.Lock()
		key := [2]string{name, file}
		_, told := v.spread[key]
		v.spread[key] = struct{}{}
		v.mu.Unlock()
		if !told && v.operator != nil {
			v.operator.Notify(spec.LevelWarning, fmt.Sprintf(spreadFmt, name, file))
		}
	}
}

func byLength(a, b [2]string) int {
	return cmp.Or(cmp.Compare(len(b[0]), len(a[0])), strings.Compare(a[0], b[0]), strings.Compare(a[1], b[1]))
}

// namesMu keeps the sessions of this process from losing each other's names.
var namesMu sync.Mutex

func (v *Keeper) givenNames() []string {
	var names []string
	data, err := os.ReadFile(filepath.Join(v.agentDir, namesFile))
	if err == nil {
		err = json.Unmarshal(data, &names)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		v.log.Warn("secrets: read the names of earlier secrets", "error", err)
	}
	return names
}

// noteGiven remembers that a secret of this name was entered.
func (v *Keeper) noteGiven(name string) {
	if v.agentDir == "" {
		return
	}
	namesMu.Lock()
	defer namesMu.Unlock()
	names := v.givenNames()
	if slices.Contains(names, name) {
		return
	}
	names = append(names, name)
	data, err := json.Marshal(names[max(0, len(names)-maxNames):])
	if err == nil {
		err = fileio.WriteAtomic(filepath.Join(v.agentDir, namesFile), data, 0o600)
	}
	if err != nil {
		v.log.Warn("secrets: note the name of a secret", "error", err)
	}
}

func (v *Keeper) wasGiven(name string) bool {
	name = formRegex.ReplaceAllString(name, "")
	return v.agentDir != "" && slices.ContainsFunc(v.givenNames(), func(given string) bool { return strings.EqualFold(given, name) })
}
