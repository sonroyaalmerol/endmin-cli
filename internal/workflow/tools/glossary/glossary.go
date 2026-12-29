// Package glossary is the glossary tool: a model says which term of the
// project changes, and the harness changes it everywhere, checked before a
// file is written.
package glossary

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/glossary"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/classifier"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// Name is the tool's name.
const Name = "glossary"

const (
	shownNames  = 30
	shownReview = 20
	shownFiles  = 12
	shownFinds  = 80
	shownOpen   = 1000
	maxTexts    = 4000 // lines of text a decision model looks at
	senseSure   = 0.7
	optionYes   = "Change them"
	optionNo    = "Leave them"
)

// Judge says what a word stands for.
type Judge interface {
	Senses(ctx context.Context, word string, senses []classifier.Sense, cases []classifier.SenseCase) ([]classifier.SenseRuling, error)
}

// Deps are what the tool needs.
type Deps struct {
	Root  string
	Env   []string
	Judge Judge // nil has the model decide itself
	// Asker shows the user changes in languages that nothing checks; nil
	// leaves those out.
	Asker risk.Asker
}

type part struct {
	Canonical  string   `json:"canonical"`
	Definition string   `json:"definition"`
	Scope      []string `json:"scope"`
}

type params struct {
	Action     string            `json:"action"`
	Term       string            `json:"term"`
	To         string            `json:"to"`
	Terms      []string          `json:"terms"`
	Alias      string            `json:"alias"`
	Aliases    []string          `json:"aliases"`
	Definition string            `json:"definition"`
	Scope      []string          `json:"scope"`
	Parts      []part            `json:"parts"`
	Fix        bool              `json:"fix"`
	Preview    bool              `json:"preview"`
	Keep       []string          `json:"keep"`
	Change     []string          `json:"change"`
	Texts      bool              `json:"texts"`
	Assign     map[string]string `json:"assign"`
}

// Changes says whether a call with these arguments changes files.
func Changes(input map[string]any) bool {
	action, ok := input["action"].(string)
	if preview, is := input["preview"].(bool); is && preview {
		return false
	}
	return !ok || action != "show" && action != "audit"
}

var description = prompt.New("tools/glossary/description", "Change what the project calls something, everywhere at once: types, functions, fields, variables, comments and documents, in every casing {{lit \"(JobStream, jobStream, job_stream, JOB_STREAM)\"}}. "+
	"Use it instead of searching and editing files yourself whenever a name of a concept changes. In Go it follows the types, leaves what other modules or generated code ask for, and checks that the result compiles and that every name still stands for the same thing before it writes: a change with conflicts writes nothing and says where they are. "+
	"Strings, struct tags and file names are listed, never changed. You need not read the files again afterwards: an edit that still has old names is done with the new ones.")

// Spec describes the tool.
func Spec() adapter.ToolSpec {
	return adapter.ToolSpec{
		Name: Name, Label: "Change a term everywhere", Deferred: true,
		Description: description.Text(),
		Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["action"],"properties":{` +
			`"action":{"type":"string","enum":["show","define","rename","merge","deprecate","split","audit"],"description":` +
			`"show: the terms. define: add a term. rename: call a term (a new one or one of the glossary) something else. merge: make terms one, under the name to. deprecate: an alias is no name for a term any more; fix changes where it is used. ` +
			`split: a term that stands for several things becomes several, by parts. audit: former names still in use, odd casing, terms nothing uses."},` +
			`"term":{"type":"string","description":"The term as words or in any casing, such as job stream or JobStream"},` +
			`"to":{"type":"string","description":"rename, merge: the name to have. Words in capitals, such as URL, stay so"},` +
			`"terms":{"type":"array","items":{"type":"string"},"description":"merge: the terms that go"},` +
			`"alias":{"type":"string","description":"deprecate: the name that goes"},` +
			`"aliases":{"type":"array","items":{"type":"string"},"description":"define: names it must not have"},` +
			`"definition":{"type":"string","description":"What the concept is, in a sentence. Give one whenever the term is also a plain word, such as run"},` +
			`"scope":{"type":"array","items":{"type":"string"},"description":"Only what is declared in these files or folders, such as internal/jobs/**"},` +
			`"parts":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["canonical","definition"],"properties":{"canonical":{"type":"string"},"definition":{"type":"string"},"scope":{"type":"array","items":{"type":"string"}}}},"description":"split: what the term becomes"},` +
			`"fix":{"type":"boolean"},` +
			`"preview":{"type":"boolean","description":"Show what would change and write nothing"},` +
			`"keep":{"type":"array","items":{"type":"string"},"description":"Names to leave as they are. An empty list says none, where you are asked to decide"},` +
			`"change":{"type":"array","items":{"type":"string"},"description":"Where you are asked to decide: only these names change, and all others stay"},` +
			`"texts":{"type":"boolean","description":"Where you are asked to decide: also change the word in all comments and documents"},` +
			`"assign":{"type":"object","additionalProperties":{"type":"string"},"description":"split: for names that were not plain, the part each belongs to"}}}`),
	}
}

type tool struct {
	deps Deps
	p    params
	// unsure are names the judge could not tell, with the sense it leans to.
	noJudge error // why the classifier did not tell
	unsure  []string
	open    []string // names nobody decided on
}

// Run runs the tool.
func Run(ctx context.Context, deps Deps, raw json.RawMessage, update adapter.Update) (adapter.ToolResult, error) {
	t := &tool{deps: deps}
	if err := toolkit.Decode(raw, &t.p); err != nil {
		return toolkit.Fail("%v", err), nil
	}
	if update == nil {
		update = func(string) {}
	}
	text, err := t.run(ctx, update)
	if ctx.Err() != nil {
		return adapter.ToolResult{}, ctx.Err()
	}
	if err != nil {
		return toolkit.Fail("%v", err), nil
	}
	return toolkit.Text(text), nil
}

func (t *tool) run(ctx context.Context, update adapter.Update) (string, error) {
	g, err := glossary.Load(t.deps.Root)
	if err != nil {
		return "", err
	}
	p := &t.p
	switch p.Action {
	case "show":
		return show(g), nil
	case "audit":
		return t.audit(g)
	case "define":
		term, err := g.Define(glossary.Term{Canonical: p.Term, Definition: p.Definition, Aliases: p.Aliases, Scope: p.Scope})
		if err != nil {
			return "", err
		}
		if p.Preview {
			return fmt.Sprintf("%q would be defined as %s.", term.Canonical, term.ID), nil
		}
		return fmt.Sprintf("Defined %q (%s) in %s.", term.Canonical, term.ID, glossary.File), g.Save(t.deps.Root)
	case "rename":
		term, err := t.term(g, p.Term)
		if err != nil {
			return "", err
		}
		from := term.Canonical
		if glossary.Key(from) != glossary.Key(p.Term) {
			return "", fmt.Errorf("%q is a former name of %q; rename that one, or deprecate the alias with fix to change what is left of it", p.Term, from)
		}
		if len(glossary.Words(p.To)) == 0 {
			return "", errors.New("rename needs to, the name to have")
		}
		if err := g.Rename(term, p.To); err != nil {
			return "", err
		}
		return t.change(ctx, update, g, fmt.Sprintf("%q is %q now", from, term.Canonical), from, []glossary.Swap{glossary.NewSwap(from, p.To)}, []classifier.Sense{{Name: from, Definition: term.Definition}})
	case "merge":
		return t.merge(ctx, update, g)
	case "deprecate":
		return t.deprecate(ctx, update, g)
	case "split":
		return t.split(ctx, update, g)
	}
	return "", fmt.Errorf("there is no action %q", p.Action)
}

// term is a term of the glossary, put there when it is new.
func (t *tool) term(g *glossary.Glossary, name string) (*glossary.Term, error) {
	if len(glossary.Words(name)) == 0 {
		return nil, fmt.Errorf("%s needs a term", t.p.Action)
	}
	term, ok := g.Find(name)
	if !ok {
		var err error
		if term, err = g.Define(glossary.Term{Canonical: strings.ToLower(strings.Join(glossary.Words(name), " ")), Definition: t.p.Definition}); err != nil {
			return nil, err
		}
	} else if t.p.Definition != "" {
		term.Definition = t.p.Definition
	}
	return term, nil
}

func (t *tool) merge(ctx context.Context, update adapter.Update, g *glossary.Glossary) (string, error) {
	p := &t.p
	if len(glossary.Words(p.To)) == 0 || len(p.Terms) == 0 {
		return "", errors.New("merge needs terms, those that go, and to, the name they get")
	}
	into, ok := g.Find(p.To)
	if !ok {
		// The survivor may be one of them with a new name.
		for _, name := range p.Terms {
			if _, err := t.term(g, name); err != nil {
				return "", err
			}
		}
		var err error
		if into, err = g.Define(glossary.Term{Canonical: p.To, Definition: p.Definition}); err != nil {
			return "", err
		}
	} else if p.Definition != "" {
		into.Definition = p.Definition
	}
	to := into.Canonical
	var swaps []glossary.Swap
	var gone []string
	for _, name := range p.Terms {
		term, err := t.term(g, name)
		if err != nil {
			return "", err
		}
		if glossary.Key(term.Canonical) == glossary.Key(to) {
			continue
		}
		swaps, gone = append(swaps, glossary.NewSwap(term.Canonical, to)), append(gone, term.Canonical)
		if err := g.Merge(to, term.Canonical); err != nil {
			return "", err
		}
	}
	if len(swaps) == 0 {
		return "", fmt.Errorf("%q is all there is to merge", to)
	}
	senses := make([]classifier.Sense, len(gone))
	for i, name := range gone {
		senses[i] = classifier.Sense{Name: name}
	}
	return t.change(ctx, update, g, fmt.Sprintf("%s: all are %q now", strings.Join(gone, ", "), to), "", swaps, senses)
}

func (t *tool) deprecate(ctx context.Context, update adapter.Update, g *glossary.Glossary) (string, error) {
	p := &t.p
	term, err := t.term(g, p.Term)
	if err != nil {
		return "", err
	}
	if len(glossary.Words(p.Alias)) == 0 || glossary.Key(p.Alias) == glossary.Key(term.Canonical) {
		return "", errors.New("deprecate needs alias, a name other than that of the term")
	}
	if other, ok := g.Find(p.Alias); ok && other != term {
		return "", fmt.Errorf("%q is a name of %q; merge the two instead", p.Alias, other.Canonical)
	} else if !ok {
		term.Aliases = append(term.Aliases, p.Alias)
	}
	if !p.Fix {
		if p.Preview {
			return fmt.Sprintf("%q would be a former name of %q.", p.Alias, term.Canonical), nil
		}
		if err := g.Save(t.deps.Root); err != nil {
			return "", err
		}
		return fmt.Sprintf("%q is a former name of %q now. New code that uses it is pointed out; nothing was changed. audit shows where it is, and fix changes it.", p.Alias, term.Canonical), nil
	}
	return t.change(ctx, update, g, fmt.Sprintf("%q is %q now", p.Alias, term.Canonical), p.Alias, []glossary.Swap{glossary.NewSwap(p.Alias, term.Canonical)}, []classifier.Sense{{Name: p.Alias, Definition: term.Definition}})
}

func (t *tool) split(ctx context.Context, update adapter.Update, g *glossary.Glossary) (string, error) {
	p := &t.p
	if len(p.Parts) < 2 {
		return "", errors.New("split needs two parts or more, each with a canonical name and a definition")
	}
	term, err := t.term(g, p.Term)
	if err != nil {
		return "", err
	}
	from := term.Canonical
	id := term.ID
	g.Terms = slices.DeleteFunc(g.Terms, func(t glossary.Term) bool { return t.ID == id })
	var swaps []glossary.Swap
	var senses []classifier.Sense
	var names []string
	for _, part := range p.Parts {
		if _, err := g.Define(glossary.Term{Canonical: part.Canonical, Definition: part.Definition, Scope: part.Scope}); err != nil {
			return "", err
		}
		swaps = append(swaps, glossary.NewSwap(from, part.Canonical))
		senses = append(senses, classifier.Sense{Name: part.Canonical, Definition: part.Definition})
		names = append(names, part.Canonical)
	}
	return t.change(ctx, update, g, fmt.Sprintf("%q is split into %s", from, strings.Join(names, ", ")), from, swaps, senses)
}

// change plans, checks and writes a change, and tells what it did. word is
// the one word or words the swaps replace; empty for several.
func (t *tool) change(ctx context.Context, update adapter.Update, g *glossary.Glossary, what, word string, swaps []glossary.Swap, senses []classifier.Sense) (string, error) {
	req := glossary.Request{
		Root: t.deps.Root, Env: t.deps.Env, Swaps: swaps, Scope: t.p.Scope, Registry: g,
		Foreign: func(file string, src []byte) ([]glossary.Foreign, []string, bool, error) {
			found, declared, ok, err := codegraph.Identifiers(ctx, file, src)
			out := make([]glossary.Foreign, len(found))
			for i, n := range found {
				out[i] = glossary.Foreign(n)
			}
			return out, declared, ok, err
		},
		Choose: func(ctx context.Context, names []glossary.Name) ([]int, error) {
			update(fmt.Sprintf("%d names to decide on", len(names)))
			return t.choose(ctx, word, senses, names)
		},
		ChooseText: func(ctx context.Context, lines []glossary.Text) ([]int, error) {
			return t.chooseText(ctx, word, swaps, senses, lines)
		},
	}
	update("reading the code")
	plan, err := glossary.Make(ctx, req)
	if errors.Is(err, glossary.ErrNothing) && len(t.open) == 0 {
		if t.p.Preview {
			return "Nothing in the project uses the term.", nil
		}
		return what + " in " + glossary.File + ". Nothing in the project used the term, so nothing else changed.", g.Save(t.deps.Root)
	}
	if err != nil && !errors.Is(err, glossary.ErrNothing) {
		return "", err
	}
	if len(t.open) > 0 {
		return "", t.undecided(senses)
	}
	if len(plan.Conflicts) > 0 {
		return "", t.conflict(plan)
	}
	left := ""
	if len(plan.Foreign) > 0 && !t.p.Preview {
		left, err = t.askForeign(ctx, plan)
		if err != nil {
			return "", err
		}
	}
	var out base.TextBuffer
	if t.p.Preview {
		out.Addf("Preview, nothing is written. %s.\n", what)
	} else {
		if err := plan.Apply(); err != nil {
			return "", err
		}
		out.Addf("%s. ", what)
	}
	t.report(&out, plan)
	if left != "" {
		out.Add("\n" + left + "\n")
	}
	return out.String(), nil
}

// plain says whether a word needs no judge: terms of several words are never
// a plain word.
func plain(senses []classifier.Sense, word string) bool {
	return len(senses) == 1 && len(glossary.Words(word)) > 1
}

func (t *tool) choose(ctx context.Context, word string, senses []classifier.Sense, names []glossary.Name) ([]int, error) {
	out := make([]int, len(names))
	var open []int
	for i, n := range names {
		kept := listed(t.p.Keep, n) || t.p.Change != nil && !listed(t.p.Change, n)
		to, assigned := t.p.Assign[n.Name]
		switch {
		case kept:
			out[i] = glossary.Keep
		case assigned:
			out[i] = slices.IndexFunc(senses, func(s classifier.Sense) bool { return glossary.Key(s.Name) == glossary.Key(to) })
			if out[i] < 0 {
				return nil, fmt.Errorf("%s is assigned to %q, which is no part", n.Name, to)
			}
		case word == "":
			// Merged terms each have their own words.
			out[i] = n.Swap()
		case t.partOf(n, &out[i]) || plain(senses, word) || len(senses) == 1 && t.p.Change != nil:
		case !glossary.Likely(word, n):
			out[i] = glossary.Keep
		default:
			open = append(open, i)
		}
	}
	if len(open) == 0 {
		return out, nil
	}
	if t.deps.Judge != nil {
		cases := make([]classifier.SenseCase, len(open))
		for k, i := range open {
			n := names[i]
			cases[k] = classifier.SenseCase{What: n.Kind + " " + n.Name, Where: fmt.Sprintf("%s: %s", n.File, base.Clip(n.Source, 200))}
		}
		rulings, err := t.deps.Judge.Senses(ctx, word, senses, cases)
		if err == nil {
			for k, i := range open {
				r := rulings[k]
				sure := r.Sure >= senseSure
				place := fmt.Sprintf("%s (%s:%d)", names[i].Key(), names[i].File, names[i].Line)
				switch {
				case sure && r.Sense < 0:
					out[i] = glossary.Keep
				case len(senses) == 1:
					// It is only taken out when that is plain.
					if !sure {
						t.unsure = append(t.unsure, place)
					}
				case sure:
					out[i] = r.Sense
				default:
					out[i] = glossary.Keep
					t.open = append(t.open, place)
				}
			}
			return out, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		t.noJudge = err
	}
	// Nobody to ask: the model strikes out, and an empty keep says nothing.
	if len(senses) > 1 || t.p.Keep == nil {
		for _, i := range open {
			line := names[i].Key()
			if len(open) <= shownFinds {
				line += fmt.Sprintf(" (%s:%d: %s)", names[i].File, names[i].Line, base.Clip(names[i].Source, 100))
			}
			t.open = append(t.open, line)
			out[i] = glossary.Keep
		}
	}
	return out, nil
}

// listed says whether a list has a name, with or without its kind and folder.
func listed(list []string, n glossary.Name) bool {
	return slices.Contains(list, n.Name) || slices.Contains(list, n.Key())
}

// partOf picks the one part of a split whose scope a name is declared in.
func (t *tool) partOf(n glossary.Name, into *int) bool {
	at := -1
	for i, p := range t.p.Parts {
		if len(p.Scope) == 0 || !glossary.InScope(p.Scope, n.File) {
			continue
		}
		if at >= 0 {
			return false
		}
		at = i
	}
	if at >= 0 {
		*into = at
	}
	return at >= 0
}

func (t *tool) chooseText(ctx context.Context, word string, swaps []glossary.Swap, senses []classifier.Sense, lines []glossary.Text) ([]int, error) {
	out := make([]int, len(lines))
	if word == "" {
		for i, line := range lines {
			out[i] = glossary.SwapIn(line.Source, swaps)
		}
		return out, nil
	}
	if plain(senses, word) || t.p.Texts && len(senses) == 1 {
		return out, nil
	}
	out, err := t.screenText(ctx, word, senses, lines)
	if err != nil && ctx.Err() == nil && len(senses) == 1 {
		// What the rule found stands.
		err = nil
	}
	return out, err
}

func (t *tool) screenText(ctx context.Context, word string, senses []classifier.Sense, lines []glossary.Text) ([]int, error) {
	out := make([]int, len(lines))
	var picks []int
	stands, err := classifier.Screen(lines, func(line glossary.Text) bool { return glossary.LikelyText(word, line.Source) }, func(found []glossary.Text) ([]bool, error) {
		if t.deps.Judge == nil || t.noJudge != nil || len(found) > maxTexts {
			return nil, classifier.ErrNoClassifier
		}
		cases := make([]classifier.SenseCase, len(found))
		for i, line := range found {
			cases[i] = classifier.SenseCase{What: base.Clip(line.Source, 240), Where: line.File}
		}
		rulings, err := t.deps.Judge.Senses(ctx, word, senses, cases)
		if err != nil {
			return nil, err
		}
		struck := make([]bool, len(found))
		for i, r := range rulings {
			sure := r.Sure >= senseSure
			// Which part of a split a line is about has to be plain.
			struck[i] = sure && r.Sense < 0 || len(senses) > 1 && !sure
			if !struck[i] {
				picks = append(picks, max(r.Sense, 0))
			}
		}
		return struck, nil
	})
	if err != nil && len(senses) > 1 {
		stands, err = make([]bool, len(lines)), ctx.Err()
	}
	next := 0
	for i, ok := range stands {
		if !ok {
			out[i] = glossary.Keep
			continue
		}
		if len(picks) > 0 {
			out[i] = picks[next]
			next++
		}
	}
	return out, err
}

func (t *tool) undecided(senses []classifier.Sense) error {
	ask := "Call again with change, the names that are the term, or keep, those that are something else, whichever is shorter; an empty keep changes them all. A name by itself stands for it in every folder. With texts, the word changes in all comments and documents too."
	if len(senses) > 1 {
		ask = "Call again with assign, which part each name belongs to, and keep for those that stay."
	}
	why := ""
	if t.noJudge != nil && !errors.Is(t.noJudge, classifier.ErrNoClassifier) {
		why = " The classifier did not tell: " + base.Clip(t.noJudge.Error(), 300) + "."
	}
	return fmt.Errorf("nothing was written: the word alone does not tell what these %d names stand for.%s %s\n%s", len(t.open), why, ask, list(t.open, shownOpen))
}

func (t *tool) conflict(plan *glossary.Plan) error {
	renamed := make([]string, 0, len(plan.Names))
	for key, to := range plan.Names {
		renamed = append(renamed, key+" to "+to)
	}
	slices.Sort(renamed)
	return fmt.Errorf("nothing was written: the result would not be right. Resolve these first, such as by making two types one by hand, pick another name, or give keep the names that are to stay.\n%s\n\nThe names it would change:\n%s",
		list(plan.Conflicts, shownReview), list(renamed, shownNames))
}

// askForeign has the user decide about the languages nothing checks.
func (t *tool) askForeign(ctx context.Context, plan *glossary.Plan) (left string, err error) {
	var files []string
	for _, c := range plan.Foreign {
		files = append(files, c.File)
	}
	names := make([]string, 0, len(plan.ForeignNames))
	for from, to := range plan.ForeignNames {
		names = append(names, from+" to "+to)
	}
	slices.Sort(names)
	about := fmt.Sprintf("%d names in %d files of other languages than Go:\n%s\n\nFiles:\n%s", len(names), len(files), list(names, shownNames), list(files, shownFiles))
	verdict := risk.Refused
	if t.deps.Asker != nil {
		verdict = risk.Ask(ctx, t.deps.Asker, risk.Medium, "Change "+about+"\n\nOnly their syntax is known, so nothing can check this as it does in Go. /undo takes it back.", optionYes, optionNo)
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if verdict == risk.Approved {
		plan.AddForeign()
		return "Run the checks of the project: the changes in other languages than Go were not checked.", nil
	}
	return "Not changed, as the user did not approve it: " + about, nil
}

func (t *tool) report(out *base.TextBuffer, plan *glossary.Plan) {
	if len(plan.Names) > 0 {
		out.Addf("%d uses of %d names in Go and %d lines of text, in %d files. The result compiles as before, and every name stands for what it did.\n", plan.Uses, len(plan.Names), plan.Lines, len(plan.Changes))
		names := make([]string, 0, len(plan.Names))
		for key, to := range plan.Names {
			names = append(names, key+" is "+to)
		}
		slices.Sort(names)
		out.Add("\nNames:\n" + list(names, shownNames) + "\n")
	} else {
		out.Addf("%d lines of text, in %d files.\n", plan.Lines, len(plan.Changes))
	}
	files := make([]string, len(plan.Changes))
	for i, c := range plan.Changes {
		files[i] = c.File
	}
	out.Add("\nFiles:\n" + list(files, shownFiles) + "\n")
	if t.p.Preview && len(plan.ForeignNames) > 0 {
		out.Addf("\nIn other languages, for the user to approve: %d names in %d files\n", len(plan.ForeignNames), len(plan.Foreign))
	}
	if len(t.unsure) > 0 {
		out.Add("\nThese were changed too, though it is less plain that they stand for it. Look whether they read right:\n" + list(t.unsure, shownNames) + "\n")
	}
	var other, kept []string
	for _, key := range slices.Sorted(maps.Keys(plan.Kept)) {
		switch why := plan.Kept[key]; {
		case key == "text":
			kept = append(kept, why)
		case why == glossary.SomethingElse:
			other = append(other, key)
		default:
			kept = append(kept, key+": "+why)
		}
	}
	if len(other) > 0 {
		out.Addf("\n%d names use the word for something else and stay, such as %s.\n", len(other), strings.Join(other[:min(len(other), 8)], ", "))
	}
	if len(kept) > 0 {
		out.Add("\nLeft as they are:\n" + list(kept, shownReview) + "\n")
	}
	if len(plan.Review) > 0 {
		out.Add("\nLook at these yourself: strings and tags may be data others depend on, and files keep their names:\n" + list(plan.Review, shownReview) + "\n")
	}
}

func list(lines []string, most int) string {
	out := ""
	for _, line := range lines[:min(len(lines), most)] {
		out += "- " + line + "\n"
	}
	if rest := len(lines) - most; rest > 0 {
		out += fmt.Sprintf("- and %d more\n", rest)
	}
	return strings.TrimSuffix(out, "\n")
}

func show(g *glossary.Glossary) string {
	if len(g.Terms) == 0 {
		return "The project has no glossary yet. define adds a term, and rename adds the one it changes."
	}
	var out base.TextBuffer
	for _, term := range g.Terms {
		out.Addf("- %s (%s)", term.Canonical, term.ID)
		if term.Definition != "" {
			out.Add(": " + term.Definition)
		}
		if len(term.Aliases) > 0 {
			out.Addf(" Formerly %s.", strings.Join(term.Aliases, ", "))
		}
		if len(term.Scope) > 0 {
			out.Addf(" Only in %s.", strings.Join(term.Scope, ", "))
		}
		out.Add("\n")
	}
	return out.String()
}

func (t *tool) audit(g *glossary.Glossary) (string, error) {
	found, err := glossary.Audit(t.deps.Root, g)
	if err != nil {
		return "", err
	}
	if len(found) == 0 {
		return fmt.Sprintf("All %d terms are used, and nothing uses a former name.", len(g.Terms)), nil
	}
	lines := make([]string, len(found))
	for i, f := range found {
		lines[i] = f.String()
	}
	return fmt.Sprintf("%d findings. deprecate with fix changes former names.\n%s", len(found), list(lines, shownFinds)), nil
}
