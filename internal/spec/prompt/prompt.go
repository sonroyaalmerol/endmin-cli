// Package prompt is the only way text reaches a model as instructions: what
// a prompt says about the harness (tool names, limits, outcomes, paths) comes
// from the code that defines it, so a prompt cannot go stale.
//
// A prompt is written as a Source: a text/template. The packages that own a
// harness fact register it, a tool with Tools, a number or word with Value,
// a derived text with Func, and the template names it: {{tool "read_file"}},
// {{arg "workflow_check" "scope" "all"}}, {{val "workflow_handoff" "outcome" "done"}},
// {{.FastFiles}},
// {{output "execute"}}. Rendering fails on a tool or value
// nobody registered. Check refuses a source that writes such a fact by hand:
// a digit, a number word or a snake_case name outside a template action, and
// a registered tool name, backticked or as "the github tool". Prose that only looks like one says so
// with {{lit "..."}}.
//
// What a model reads is a Text, which only rendering makes, so code cannot
// hand a model a string that skipped all this.
package prompt

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"text/template"
)

// Text is prompt text for a model: sources, rendered when it is read, so a
// Text made while packages still register their facts reads them all, and
// the content the harness passes on without having written it.
type Text struct{ parts []part }

type part struct {
	src     *Source
	render  func() (string, error)
	content string
}

func (p part) String() string {
	if p.src != nil {
		text, err := p.render()
		if err != nil {
			panic(err)
		}
		return text
	}
	return p.content
}

func (t Text) String() string {
	if len(t.parts) == 1 {
		return t.parts[0].String()
	}
	texts := make([]string, 0, len(t.parts))
	for _, p := range t.parts {
		if text := p.String(); text != "" {
			texts = append(texts, text)
		}
	}
	return strings.Join(texts, "\n\n")
}

func (t Text) Sources() []*Source {
	var sources []*Source
	for _, p := range t.parts {
		if p.src != nil {
			sources = append(sources, p.src)
		}
	}
	return sources
}

// MarshalJSON writes the text as it reads.
func (t Text) MarshalJSON() ([]byte, error) {
	return json.Marshal(t.String())
}

// Empty says whether the text says nothing.
func (t Text) Empty() bool {
	return t.String() == ""
}

func (t Text) IsZero() bool { return t.Empty() }

// Join puts texts one after another, separated by a blank line.
func Join(texts ...Text) Text {
	var parts []part
	for _, t := range texts {
		parts = append(parts, t.parts...)
	}
	return Text{parts}
}

func Distinct(texts ...Text) Text {
	var kept []Text
	seen := map[string]bool{}
	for _, t := range texts {
		text := t.String()
		if text == "" || seen[text] {
			continue
		}
		seen[text] = true
		kept = append(kept, t)
	}
	return Join(kept...)
}

// Content is text a model reads that the harness passes on and did not write:
// memory, skills, what the user said, what a tool found. Harness text never
// goes through it, since nothing checks it.
func Content(text string) Text {
	return Text{[]part{{content: strings.TrimSpace(text)}}}
}

// Source is a prompt as written, rendered once on first use.
type Source struct {
	name string
	text string
	// keys are the values each use gives it, with With.
	keys  []string
	whole []part
	raw   bool

	once     sync.Once
	rendered string
	err      error
}

var reg = struct {
	sync.Mutex
	sources []*Source
	tools   map[string]bool
	values  map[string]any
	funcs   template.FuncMap
}{tools: map[string]bool{}, values: map[string]any{}, funcs: template.FuncMap{}}

// New registers a prompt source. name says where it comes from, for errors.
// keys name the values each use gives it with With, such as a limit the
// user set; the rest it reads from what is registered.
func New(name, text string, keys ...string) *Source {
	s := &Source{name: name, text: text, keys: keys}
	s.whole = []part{{src: s, render: s.Render}}
	reg.Lock()
	reg.sources = append(reg.sources, s)
	reg.Unlock()
	return s
}

// Raw is a source the harness did not write, such as a user's: it reaches the
// model as it is, and is not held to the rules of the harness's own.
func Raw(name, text string) *Source {
	text = strings.TrimSpace(text)
	return &Source{name: name, text: text, whole: []part{{content: text}}, raw: true}
}

// NewFS registers every Markdown file of fsys as a source named prefix/path.
func NewFS(prefix string, fsys fs.FS) map[string]*Source {
	out := map[string]*Source{}
	err := fs.WalkDir(fsys, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || path.Ext(name) != ".md" {
			return err
		}
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		out[name] = New(path.Join(prefix, name), string(data))
		return nil
	})
	if err != nil {
		panic(err) // an embedded tree always reads
	}
	return out
}

// Tools registers names a session can be offered.
func Tools(names ...string) {
	reg.Lock()
	defer reg.Unlock()
	for _, name := range names {
		reg.tools[name] = true
	}
}

// Value registers a fact prompts read as {{.Name}}. Two packages cannot
// give one name different values.
func Value(name string, value any) {
	reg.Lock()
	defer reg.Unlock()
	if old, ok := reg.values[name]; ok && old != value {
		panic(fmt.Sprintf("prompt: value %s registered as %v and %v", name, old, value))
	}
	reg.values[name] = value
}

// Func registers a function prompts call, for facts derived from code such as
// a stage's handoff headings.
func Func(name string, fn any) {
	reg.Lock()
	defer reg.Unlock()
	if _, ok := reg.funcs[name]; ok {
		panic("prompt: func " + name + " registered twice")
	}
	reg.funcs[name] = fn
}

// IsTool says whether name is a registered tool.
func IsTool(name string) bool {
	reg.Lock()
	defer reg.Unlock()
	return reg.tools[name]
}

// Sources are every registered source.
func Sources() []*Source {
	reg.Lock()
	defer reg.Unlock()
	return slices.Clone(reg.sources)
}

func (s *Source) Name() string { return s.name }

// Text is the source as a Text, rendered when it is read.
func (s *Source) Text() Text {
	if len(s.keys) > 0 {
		panic("prompt " + s.name + " takes " + strings.Join(s.keys, ", ") + ": use With")
	}
	return Text{s.whole}
}

// With is the source with the values of this use, one for each of its keys.
func (s *Source) With(data map[string]any) Text {
	if len(data) != len(s.keys) {
		panic(fmt.Sprintf("prompt %s takes %v, given %d values", s.name, s.keys, len(data)))
	}
	for _, key := range s.keys {
		if _, ok := data[key]; !ok {
			panic("prompt " + s.name + " needs " + key)
		}
	}
	return Text{[]part{{src: s, render: sync.OnceValues(func() (string, error) { return s.execute(data) })}}}
}

// Render renders the source against what is registered, with a stand-in for
// each key a use gives.
func (s *Source) Render() (string, error) {
	if s.raw {
		return s.text, nil
	}
	s.once.Do(func() {
		s.rendered, s.err = s.execute(nil)
	})
	return s.rendered, s.err
}

func (s *Source) execute(data map[string]any) (string, error) {
	reg.Lock()
	funcs := maps.Clone(reg.funcs)
	values := maps.Clone(reg.values)
	tools := maps.Clone(reg.tools)
	reg.Unlock()
	for _, key := range s.keys {
		if _, taken := values[key]; taken {
			return "", fmt.Errorf("prompt %s: its key %s is a registered value", s.name, key)
		}
		values[key] = "<" + key + ">"
		if value, ok := data[key]; ok {
			values[key] = value
		}
	}
	funcs["tool"] = func(name string) (string, error) {
		if !tools[name] {
			return "", fmt.Errorf("no session is offered a tool named %q", name)
		}
		return "`" + name + "`", nil
	}
	funcs["lit"] = func(text string) (string, error) {
		if strings.TrimSpace(text) == "" {
			return "", errors.New("lit has no text")
		}
		return text, nil
	}
	funcs["json"] = func(text string) json.RawMessage { return json.RawMessage(text) }
	funcs["arg"] = func(tool, name string, value ...any) (string, error) {
		if !tools[tool] {
			return "", fmt.Errorf("no session is offered a tool named %q", tool)
		}
		if strings.TrimSpace(name) == "" {
			return "", fmt.Errorf("tool %q argument has no name", tool)
		}
		if len(value) > 1 {
			return "", fmt.Errorf("argument %q of tool %q takes at most one value, given %d", name, tool, len(value))
		}
		if len(value) == 0 {
			return "`" + name + "`", nil
		}
		given, err := json.Marshal(value[0])
		if err != nil {
			return "", err
		}
		return "`" + name + ": " + string(given) + "`", nil
	}
	funcs["val"] = func(tool, name string, value any) (string, error) {
		if !tools[tool] {
			return "", fmt.Errorf("no session is offered a tool named %q", tool)
		}
		if strings.TrimSpace(name) == "" {
			return "", fmt.Errorf("tool %q value has no argument name", tool)
		}
		return "`" + fmt.Sprint(value) + "`", nil
	}
	tmpl, err := template.New(s.name).Option("missingkey=error").Funcs(funcs).Parse(s.text)
	if err != nil {
		return "", fmt.Errorf("prompt %s: %w", s.name, err)
	}
	var out strings.Builder
	if err := tmpl.Execute(&out, values); err != nil {
		return "", fmt.Errorf("prompt %s: %w", s.name, err)
	}
	return strings.TrimSpace(out.String()), nil
}

var (
	actionRe   = regexp.MustCompile(`(?s)\{\{(?:"(?:[^"\\]|\\.)*"|\x60[^\x60]*\x60|[^"\x60])*?\}\}`)
	listItemRe = regexp.MustCompile(`(?m)^\s*\d+\.\s`)
	digitRe    = regexp.MustCompile(`\S*\d\S*`)
	snakeRe    = regexp.MustCompile(`\S*\w_\w\S*`)
	numberRe   = regexp.MustCompile(`(?i)\b(two|three|four|five|six|seven|eight|nine|ten|eleven|twelve|thirteen|fourteen|fifteen|sixteen|seventeen|eighteen|nineteen|twenty|thirty|forty|fifty|sixty|seventy|eighty|ninety|hundred|thousand|twice|thrice)\b`)
	codeSpanRe = regexp.MustCompile("`([^`\n]+)`")
	toolCallRe = regexp.MustCompile(`\btool\s+"([^"]+)"`)
	argCallRe  = regexp.MustCompile(`\b(?:arg|val)\s+"([^"]+)"\s+"([^"]+)"(?:\s+(\(json\s+\x60[^\x60]*\x60\)|"(?:[^"\\]|\\.)*"|[^\s}]+))?`)
	jsonCallRe = regexp.MustCompile(`^\(json\s+\x60([^\x60]*)\x60\)$`)
	toolWordRe = regexp.MustCompile(`(?i)\b([a-z][a-z0-9]*) tool\b`)
	litCallRe  = regexp.MustCompile(`\blit\s+("(?:[^"\\]|\\.)*"|\x60[^\x60]*\x60)`)
)

// Tools are the tools the source names, in order, each once, so a test can
// hold them to the tools its reader is offered.
func (s *Source) Tools() []string {
	var names []string
	for _, action := range actionRe.FindAllString(s.text, -1) {
		for _, m := range toolCallRe.FindAllStringSubmatch(action, -1) {
			if !slices.Contains(names, m[1]) {
				names = append(names, m[1])
			}
		}
	}
	return names
}

// Arg is an argument of a tool that a source names, with the value it gives
// as JSON, or none.
type Arg struct {
	Tool, Name string
	Value      json.RawMessage
}

// Args are the tool arguments and values the source names, so a test can hold them to
// the tool's schema.
func (s *Source) Args() []Arg {
	var args []Arg
	for _, action := range actionRe.FindAllString(s.text, -1) {
		for _, m := range argCallRe.FindAllStringSubmatch(action, -1) {
			args = append(args, Arg{Tool: m[1], Name: m[2], Value: json.RawMessage(jsonCallRe.ReplaceAllString(m[3], "$1"))})
		}
	}
	return args
}

// Check says what in the source states a harness fact by hand instead of
// naming it from code.
func (s *Source) Check() []string {
	reg.Lock()
	tools := maps.Clone(reg.tools)
	reg.Unlock()
	problems := s.handWritten(actionRe.ReplaceAllString(s.text, " "), tools)
	for _, action := range actionRe.FindAllString(s.text, -1) {
		for _, m := range litCallRe.FindAllStringSubmatch(action, -1) {
			text, err := strconv.Unquote(m[1])
			switch {
			case err != nil:
				problems = append(problems, fmt.Sprintf("%s gives {{lit}} the malformed string %s: %v", s.name, m[1], err))
			case strings.TrimSpace(text) == "":
				problems = append(problems, fmt.Sprintf("%s gives {{lit}} no text", s.name))
			case !strings.Contains(text, "{{") && len(s.handWritten(text, tools)) == 0:
				problems = append(problems, fmt.Sprintf("%s wraps %q in {{lit}}, which no check refuses: write it as plain text", s.name, text))
			}
		}
	}
	return problems
}

func (s *Source) handWritten(prose string, tools map[string]bool) []string {
	var problems []string
	for _, m := range codeSpanRe.FindAllStringSubmatch(prose, -1) {
		if tools[m[1]] {
			problems = append(problems, fmt.Sprintf("%s names the tool %s by hand: write {{tool %q}}", s.name, m[0], m[1]))
		}
	}
	for _, m := range toolWordRe.FindAllStringSubmatch(prose, -1) {
		if name := strings.ToLower(m[1]); tools[name] {
			problems = append(problems, fmt.Sprintf("%s names the tool %q by hand: write {{tool %q}}", s.name, m[0], name))
		}
	}
	for _, word := range snakeRe.FindAllString(prose, -1) {
		problems = append(problems, fmt.Sprintf("%s writes %q by hand: name it with {{tool}}, a registered value, or {{lit}} if it is no harness name", s.name, word))
	}
	for _, word := range digitRe.FindAllString(listItemRe.ReplaceAllString(prose, " "), -1) {
		problems = append(problems, fmt.Sprintf("%s writes the number %q by hand: use a registered value, or {{lit}} if it is no harness fact", s.name, word))
	}
	for _, word := range numberRe.FindAllString(prose, -1) {
		problems = append(problems, fmt.Sprintf("%s writes the number %q by hand: use a registered value, or {{lit}} if it is no harness fact", s.name, word))
	}
	return problems
}
