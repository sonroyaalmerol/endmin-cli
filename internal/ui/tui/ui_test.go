package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	external "github.com/sonroyaalmerol/endmin-cli/internal/ui/tui/editor"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	stylepkg "github.com/sonroyaalmerol/endmin-cli/internal/ui/tui/style"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

// far is a daemon's screen that a test plays.
type far struct {
	next   []view.Patch
	did    []view.Event
	caught []string
}

func (f *far) Wake() <-chan struct{} { return nil }
func (f *far) Patches() []view.Patch {
	out := f.next
	f.next = nil
	return out
}
func (f *far) Do(event view.Event)         { f.did = append(f.did, event) }
func (f *far) CatchReturn(page, do string) { f.caught = append(f.caught, page+" "+do) }

// term is the terminal UI and the daemon behind it.
type term struct {
	t *testing.T
	Model
	far    *far
	opened []string
	copied []string
}

func newTerm(t *testing.T, change func(*Options)) *term {
	t.Helper()
	tm := &term{t: t, far: &far{}}
	options := Options{Screen: tm.far, Local: true, Dir: t.TempDir(),
		OpenURL: func(_ context.Context, link string) error { tm.opened = append(tm.opened, link); return nil },
		Copy:    func(_ context.Context, text string) error { tm.copied = append(tm.copied, text); return nil },
	}
	if change != nil {
		change(&options)
	}
	tm.Model = New(t.Context(), options)
	tm.systemCopy = true
	styles := tm.ed.ta.Styles()
	styles.Cursor.Blink = false
	tm.ed.ta.SetStyles(styles)
	tm.ed.focus()
	tm.send(tea.WindowSizeMsg{Width: 100, Height: 30})
	tm.show(view.Patch{Op: view.Put, Slot: view.Write, Nodes: []view.Node{{Kind: view.Composer, Options: []view.Option{
		{ID: "/model", Label: "/model", Detail: "choose the model"}, {ID: "/metrics", Label: "/metrics"}, {ID: "/new", Label: "/new"},
	}}}})
	return tm
}

func (tm *term) run(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	select {
	case msg := <-done:
		switch msg := msg.(type) {
		case tea.BatchMsg:
			for _, one := range msg {
				tm.run(one)
			}
		case noteMsg, external.Result, clipboardMsg:
			tm.send(msg)
		}
	case <-tm.t.Context().Done():
	}
}

func (tm *term) send(msg tea.Msg) {
	tm.t.Helper()
	next, cmd := tm.Model.Update(msg)
	tm.Model = next.(Model)
	if _, ok := msg.(stylepkg.AnimTickMsg); ok {
		return
	}
	if cmd != nil && tm.doing().State != view.Running && !tm.tr.Backlog() {
		tm.run(cmd)
	}
}

// show has the daemon change the screen.
func (tm *term) show(patches ...view.Patch) {
	tm.t.Helper()
	tm.far.next = append(tm.far.next, patches...)
	tm.run(tm.apply(tm.far.Patches()))
	tm.relayout()
}

func (tm *term) settle() {
	for range 400 {
		if !tm.tr.Backlog() {
			return
		}
		tm.send(stylepkg.AnimTickMsg{})
	}
	tm.t.Fatal("the text never finishes to show")
}

// longLog fills the transcript past what the view holds.
func (tm *term) longLog() {
	tm.t.Helper()
	nodes := make([]view.Node, 60)
	for i := range nodes {
		nodes[i] = view.Node{ID: fmt.Sprint(i), Kind: view.Message, Text: fmt.Sprint("message ", i)}
	}
	tm.show(add(nodes...))
	tm.settle()
}

var named = map[string]tea.KeyPressMsg{
	"enter": {Code: tea.KeyEnter}, "esc": {Code: tea.KeyEscape}, "up": {Code: tea.KeyUp}, "down": {Code: tea.KeyDown},
	"tab": {Code: tea.KeyTab}, "pgup": {Code: tea.KeyPgUp}, "pgdown": {Code: tea.KeyPgDown}, "backspace": {Code: tea.KeyBackspace},
	"alt+enter": {Code: tea.KeyEnter, Mod: tea.ModAlt},
	"end":       {Code: tea.KeyEnd},
	"ctrl+end":  {Code: tea.KeyEnd, Mod: tea.ModCtrl},
}

func (tm *term) press(keys ...string) {
	tm.t.Helper()
	for _, name := range keys {
		msg, ok := named[name]
		if rest, ctrl := strings.CutPrefix(name, "ctrl+"); !ok && ctrl {
			msg, ok = tea.KeyPressMsg{Code: rune(rest[0]), Mod: tea.ModCtrl}, true
		}
		if !ok {
			msg = tea.KeyPressMsg{Code: []rune(name)[0], Text: name}
		}
		tm.send(msg)
	}
}

func (tm *term) typed(text string) {
	for _, r := range text {
		tm.press(string(r))
	}
}

func (tm *term) screen() string { return ansi.Strip(tm.view()) }

func (tm *term) sees(words ...string) {
	tm.t.Helper()
	for _, word := range words {
		if !strings.Contains(tm.screen(), word) {
			tm.t.Fatalf("no %q on the screen\n%s", word, tm.screen())
		}
	}
}

func (tm *term) fits() {
	tm.t.Helper()
	rows := strings.Split(tm.view(), "\n")
	if len(rows) > tm.height {
		tm.t.Fatalf("%d rows on a terminal of %d\n%s", len(rows), tm.height, tm.screen())
	}
	for _, row := range rows {
		if w := ansi.StringWidth(row); w > tm.width {
			tm.t.Fatalf("a row of %d columns on a terminal of %d: %q", w, tm.width, ansi.Strip(row))
		}
	}
}

func (tm *term) last() view.Event {
	tm.t.Helper()
	if len(tm.far.did) == 0 {
		tm.t.Fatal("nothing was sent")
	}
	return tm.far.did[len(tm.far.did)-1]
}

func add(nodes ...view.Node) view.Patch {
	return view.Patch{Op: view.Add, Slot: view.Log, Nodes: nodes}
}
func put(slot view.Slot, nodes ...view.Node) view.Patch {
	return view.Patch{Op: view.Put, Slot: slot, Nodes: nodes}
}

func question(id string, more ...func(*view.Node)) view.Node {
	node := view.Node{ID: id, Kind: view.List, Label: "Pick one", Do: id + "/pick", Actions: []view.Action{{Do: id + "/close", Key: "esc", Label: "cancel"}},
		Options: []view.Option{{ID: "a", Label: "Alpha", Doc: "The first."}, {ID: "b", Label: "Beta", Current: true}, {ID: "c", Label: "Gamma"}}}
	for _, change := range more {
		change(&node)
	}
	return node
}

func TestAnAnswerStreamsIntoPlace(t *testing.T) {
	tm := newTerm(t, nil)
	tm.show(add(view.Node{ID: "n1", Kind: view.Message, Text: "Look at it"}), add(view.Node{ID: "n2", Kind: view.Markdown, Text: "It is **"}))
	tm.show(view.Patch{Op: view.Grow, ID: "n2", Text: "fine** now."})
	tm.settle()
	tm.sees("Look at it", "● It is fine now.")
	tm.show(put(view.Log, view.Node{ID: "n9", Kind: view.Notice, Tone: view.Warning, Text: "A new conversation"}))
	tm.sees("! A new conversation")
	if strings.Contains(tm.screen(), "Look at it") {
		t.Error("the old conversation still shows")
	}
}

func TestWhatIsSentShowsAtOnce(t *testing.T) {
	tm := newTerm(t, nil)
	tm.typed("hello")
	tm.press("enter")
	if got := tm.last(); got.Do != view.Send || got.Value != "hello" {
		t.Fatalf("sent %+v", got)
	}
	tm.sees("↑ hello")
	tm.show(add(view.Node{ID: "n1", Kind: view.Message, Text: "hello"}))
	if strings.Contains(tm.screen(), "↑ hello") {
		t.Error("it still says it is being sent")
	}
	tm.typed("later")
	tm.press("alt+enter")
	if got := tm.last(); got.Do != view.Later {
		t.Fatalf("sent %+v", got)
	}
	tm.press("up")
	if tm.ed.value() != "later" {
		t.Errorf("the history gives %q", tm.ed.value())
	}
}

func TestToolsFoldByThemselvesAndTogether(t *testing.T) {
	tm := newTerm(t, nil)
	lines := make([]string, 20)
	for i := range lines {
		lines[i] = fmt.Sprint("line ", i)
	}
	tool := func(id string) view.Node {
		return view.Node{ID: id, Kind: view.Block, Class: "tools", Label: "shell", Detail: "make", State: view.Done, Took: 1500, Fold: true, Folded: true, Peek: 3,
			Children: []view.Node{{Kind: view.Code, Text: strings.Join(lines, "\n")}}}
	}
	tm.show(add(tool("n1"), tool("n2")), view.Patch{Op: view.Keys, Keys: []view.Action{{Do: view.OwnFold + "tools", Key: "ctrl+o"}}})
	tm.sees("● shell(make) · 1.5s", "line 2", "… 17 more lines (click or ctrl+o)")
	tm.send(tea.MouseClickMsg{Button: tea.MouseLeft, Y: strings.Count(tm.screen()[:strings.Index(tm.screen(), "shell(make)")], "\n")})
	tm.send(tea.MouseReleaseMsg{})
	if rows := tm.tr.Render(tm.width); strings.Count(rows, "line 19") != 1 {
		t.Errorf("a click unfolds %d blocks", strings.Count(rows, "line 19"))
	}
	tm.press("ctrl+o")
	if rows := tm.tr.Render(tm.width); strings.Count(rows, "line 19") != 2 {
		t.Errorf("ctrl+o leaves %d unfolded", strings.Count(rows, "line 19"))
	}
	// One that comes after is as the user wants them, and a change keeps it so.
	tm.show(add(tool("n3")))
	tm.show(view.Patch{Op: view.Swap, ID: "n3", Nodes: []view.Node{tool("n3")}})
	if rows := tm.tr.Render(tm.width); strings.Count(rows, "line 19") != 3 {
		t.Error("a later tool is folded again")
	}
	if len(tm.far.did) != 0 {
		t.Errorf("folding asked the daemon: %+v", tm.far.did)
	}
}

func TestAWorkersStepsAreUnderIt(t *testing.T) {
	tm := newTerm(t, nil)
	tm.show(add(view.Node{ID: "n1", Kind: view.Block, Label: "Scout", Detail: "0 tool uses", State: view.Running, Since: 1, Fold: true, Folded: true, Peek: 4, Tail: true}))
	for i := range 30 {
		tm.show(view.Patch{Op: view.Add, ID: "n1", Nodes: []view.Node{{ID: fmt.Sprintf("n1/%d", i), Kind: view.Notice, Text: fmt.Sprint("step ", i)}}})
	}
	tm.sees("Scout(0 tool uses)", "… 26 earlier lines", "step 29")
	if strings.Contains(tm.screen(), "step 12") {
		t.Error("all the steps show")
	}
	tm.show(view.Patch{Op: view.Head, ID: "n1", Nodes: []view.Node{{ID: "n1", Kind: view.Block, Label: "Scout", State: view.Done, Fold: true, Folded: true, Tail: true, Text: "Found it"}}})
	tm.sees("● Scout", "Found it")
}

func TestAListIsAnsweredWithWhatItNames(t *testing.T) {
	tm := newTerm(t, nil)
	tm.typed("a draft")
	tm.show(put(view.Dialog, question("d1", func(n *view.Node) { n.Filter, n.Cursor = true, "b" })))
	tm.sees("Pick one", "→ ✓ Beta", "esc cancel")
	tm.press("down", "enter")
	if got := tm.last(); got.Do != "d1/pick" || got.Value != "c" {
		t.Fatalf("sent %+v", got)
	}
	tm.typed("alp")
	tm.show(put(view.Dialog, question("d1", func(n *view.Node) {
		n.Filter = true
		n.Options = append(n.Options, view.Option{ID: "d", Label: "Alpaca"})
	})))
	tm.press("esc")
	if got := tm.last(); got.Do != "d1/close" || got.Query != "alp" || got.Value != "a" {
		t.Fatalf("a list that changed lost its place: sent %+v", got)
	}
	tm.show(put(view.Dialog))
	if tm.ed.value() != "a draft" || tm.dialog != nil {
		t.Errorf("the composer holds %q", tm.ed.value())
	}
}

func TestNumberedQuestionsArePickedByNumber(t *testing.T) {
	tm := newTerm(t, nil)
	tm.show(put(view.Dialog, question("d1", func(n *view.Node) { n.Numbered, n.Text = true, "Which of these?" })))
	tm.sees("Which of these?", "2. Beta")
	tm.press("3")
	if got := tm.last(); got.Value != "c" {
		t.Fatalf("sent %+v", got)
	}
}

func TestAFieldTakesTheComposersPlaceAndGivesItBack(t *testing.T) {
	tm := newTerm(t, nil)
	tm.typed("a draft")
	field := view.Node{ID: "d1", Kind: view.Field, Label: "The key", Secret: true, URL: "https://example.com/in", Open: true, Do: "d1/answer", Actions: []view.Action{{Do: "d1/close", Key: "esc", Label: "cancel"}}}
	tm.show(put(view.Dialog, field))
	tm.typed("hunter2")
	tm.sees("The key", "https://example.com/in", "•••••••")
	if strings.Contains(tm.screen(), "hunter2") {
		t.Error("the secret shows")
	}
	if !slices.Equal(tm.opened, []string{"https://example.com/in"}) || !slices.Equal(tm.far.caught, []string{"https://example.com/in d1/answer"}) {
		t.Errorf("opened %q, waits for %q", tm.opened, tm.far.caught)
	}
	tm.press("enter")
	if got := tm.last(); got.Do != "d1/answer" || got.Value != "hunter2" {
		t.Fatalf("sent %+v", got)
	}
	// It is turned down: what was typed stays, and no second page opens.
	field.Children = []view.Node{{Kind: view.Notice, Tone: view.Error, Text: "not accepted"}}
	tm.show(put(view.Dialog, field))
	tm.sees("not accepted", "•••••••")
	tm.press("ctrl+y")
	if len(tm.opened) != 1 || !slices.Equal(tm.copied, []string{"https://example.com/in"}) {
		t.Errorf("opened %q, copied %q", tm.opened, tm.copied)
	}
	// Meanwhile the daemon gives a message back.
	tm.show(view.Patch{Op: view.Effect, Do: view.Draft, ID: "before", Text: "queued"}, put(view.Dialog))
	if tm.ed.value() != "queued\n\na draft" {
		t.Errorf("the composer holds %q", tm.ed.value())
	}
}

func TestCommandsAndFilesAreCompleted(t *testing.T) {
	tm := newTerm(t, nil)
	tm.typed("/m")
	tm.sees("→ /model", "/metrics")
	tm.press("down", "enter")
	if got := tm.last(); got.Value != "/metrics" {
		t.Fatalf("sent %+v", got)
	}
	tm.typed("see @par")
	if got := tm.last(); got.Do != view.Suggest || got.Value != "par" {
		t.Fatalf("sent %+v", got)
	}
	tm.show(put(view.Write, view.Node{Kind: view.Composer, Children: []view.Node{{Kind: view.List, Value: "par", Options: []view.Option{{ID: "src/parser.go", Label: "src/parser.go"}}}}}))
	tm.press("tab")
	if tm.ed.value() != "see src/parser.go" {
		t.Errorf("the composer holds %q", tm.ed.value())
	}
}

func TestFilesGoByPathOrByWhatIsInThem(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(path, []byte("milk"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, local := range []bool{true, false} {
		tm := newTerm(t, func(o *Options) { o.Local = local })
		tm.send(tea.PasteMsg{Content: path})
		tm.sees("[File #1: notes.txt]", "⎘ file 1")
		tm.press("enter")
		files := tm.last().Files
		if len(files) != 1 || files[0].Label != "[File #1: notes.txt]" || (files[0].Path != "") != local || (string(files[0].Data) == "milk") == local {
			t.Errorf("local %v: sent %+v", local, files)
		}
	}
	tm := newTerm(t, nil)
	tm.send(tea.PasteMsg{Content: strings.Repeat("long ", 2000)})
	tm.press("backspace")
	if tm.ed.value() != "" {
		t.Errorf("backspace leaves %q of a marker", tm.ed.value())
	}
}

func TestSelectingCopiesTheWordsAsWritten(t *testing.T) {
	tm := newTerm(t, nil)
	words := strings.TrimSpace(strings.Repeat("these are the words that wrap ", 12))
	tm.show(add(view.Node{ID: "n1", Kind: view.Markdown, Text: words}))
	tm.settle()
	tm.send(tea.MouseClickMsg{Button: tea.MouseLeft, X: 0, Y: 0})
	tm.send(tea.MouseMotionMsg{Button: tea.MouseLeft, X: 99, Y: 20})
	tm.send(tea.MouseReleaseMsg{})
	if len(tm.copied) != 1 || strings.TrimSpace(tm.copied[0]) != words {
		t.Errorf("copied %q", tm.copied)
	}
}

func TestAPageCoversTheScreen(t *testing.T) {
	tm := newTerm(t, nil)
	nodes := []view.Node{{ID: "p", Kind: view.Block, Label: "Metrics", Detail: "All", Actions: []view.Action{{Do: "m/close", Key: "esc", Label: "close"}}}}
	for i := range 40 {
		nodes = append(nodes, view.Node{Kind: view.Block, Label: fmt.Sprint("Section ", i), Children: []view.Node{
			{Kind: view.Chart, Points: []view.Point{{Label: "in", Value: 3, Text: "3k"}, {Label: "out", Value: 1, Text: "1k"}}},
			{Kind: view.Spark, Points: []view.Point{{Value: 1, Text: "1"}, {Value: 9, Text: "9"}}},
		}})
	}
	tm.show(put(view.Page, nodes...))
	tm.sees("Metrics", "Section 0", "3k", "esc close")
	tm.fits()
	tm.press("pgdown", "pgdown")
	if strings.Contains(tm.screen(), "Section 0 ") {
		t.Error("the page does not scroll")
	}
	tm.press("esc")
	if tm.last().Do != "m/close" {
		t.Errorf("sent %+v", tm.last())
	}
}

func TestLeavingTakesTwoOfOneKey(t *testing.T) {
	tm := newTerm(t, nil)
	tm.typed("x")
	tm.press("ctrl+c")
	if tm.ed.value() != "" || tm.exitArmed {
		t.Fatal("ctrl+c does not clear the composer first")
	}
	next, _ := tm.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	tm.Model = next.(Model)
	tm.sees("press ctrl+c again")
	next, _ = tm.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if !next.(Model).quitting {
		t.Error("it does not leave")
	}
}

func TestAFileIsSavedHereAndNotOverAnother(t *testing.T) {
	tm := newTerm(t, nil)
	save := view.Patch{Op: view.Effect, Do: view.Save, ID: "s.md", Text: "# Hi"}
	tm.show(save)
	if data, err := os.ReadFile(filepath.Join(tm.opts.Dir, "s.md")); err != nil || string(data) != "# Hi" {
		t.Fatalf("saved %q, %v", data, err)
	}
	save.Text = "other"
	tm.show(save)
	tm.sees("save: ")
}

func TestALinkThatDoesNotOpenIsSaidSo(t *testing.T) {
	tm := newTerm(t, func(o *Options) {
		o.OpenURL = func(context.Context, string) error { return errors.New("exit status 3") }
	})
	tm.show(put(view.Dialog, view.Node{ID: "d", Kind: view.Field, Label: "Sign in", URL: "https://example.com", Open: true}))
	tm.sees("did not open (exit status 3)")
}

// TestEverythingFitsEveryTerminal draws each component, and each kind of
// question over them, on terminals from tiny to large.
func TestEverythingFitsEveryTerminal(t *testing.T) {
	long := strings.TrimSpace(strings.Repeat("a question that goes on ", 60))
	many := make([]view.Option, 60)
	for i := range many {
		many[i] = view.Option{ID: fmt.Sprint(i), Label: strings.Repeat("option ", i%9+1) + fmt.Sprint(i), Detail: "what it is", Tag: "[tag]", Doc: "What it does, at some length, so that it wraps."}
	}
	dialogs := map[string]view.Node{
		"none":     {},
		"few":      question("d", func(n *view.Node) { n.Text, n.Numbered = long, true }),
		"many":     question("d", func(n *view.Node) { n.Options, n.Filter, n.Detail = many, true, long }),
		"nothing":  question("d", func(n *view.Node) { n.Options, n.Empty = nil, "One moment…" }),
		"field":    {ID: "d", Kind: view.Field, Label: long, Text: long, URL: "https://example.com/" + strings.Repeat("x", 300), Children: []view.Node{{Kind: view.Notice, Tone: view.Error, Text: long}}},
		"one word": question("d", func(n *view.Node) { n.Label = strings.Repeat("w", 400) }),
	}
	for name, dialog := range dialogs {
		for _, size := range [][2]int{{120, 40}, {60, 30}, {40, 20}, {40, 10}, {24, 8}, {20, 5}, {200, 60}} {
			t.Run(fmt.Sprintf("%s-%dx%d", name, size[0], size[1]), func(t *testing.T) {
				tm := newTerm(t, nil)
				tm.show(
					put(view.Top, view.Node{Kind: view.Text, Text: long}),
					put(view.Aside, view.Node{Kind: view.Text, Text: "↳ Steering: " + long}, view.Node{Kind: view.Text, Text: "worker"}),
					put(view.Foot, view.Node{Kind: view.Row, Children: []view.Node{{Text: "◆ Coding"}, {Text: "~/a/very/long/path/to/a/project (feature/branch)"}, {Text: "5h 92%", End: true}, {Text: "wk 10%", End: true}}}, view.Node{Kind: view.Row, Children: []view.Node{{Text: "0%"}, {Text: "a-model • high", End: true}}}),
					add(view.Node{ID: "1", Kind: view.Message, Text: long}, view.Node{ID: "2", Kind: view.Markdown, Text: "# Title\n\n" + long + "\n\n```go\nfunc main() {}\n```\n"},
						view.Node{ID: "3", Kind: view.Block, Class: "tools", Label: "edit", Detail: long, State: view.Failed, Fold: true, Folded: true, Peek: 5, Children: []view.Node{{Kind: view.Diff, Label: "Updated a.go", Lang: "a.go", Lines: []view.Line{{Op: " ", Old: 1, New: 1, Text: long}, {Op: "-", Old: 2, Text: "\tx"}, {Op: "~"}, {Op: "+", New: 2000, Text: "\ty"}}}}},
						view.Node{ID: "4", Kind: view.Table, Label: "Keys", Rows: [][]view.Cell{{{Text: "✓"}, {Text: "name"}, {Text: long}}}}, view.Node{ID: "5", Kind: view.Rule, Label: "Stage: " + long},
						view.Node{ID: "6", Kind: "of a later release", Text: "words of something new"},
						view.Node{ID: "7", Kind: view.Block, Class: "plan", Label: "Tasks", Detail: "1 of 2 done", State: view.Running, Fold: true, Children: []view.Node{{Kind: view.Text, Marker: "✓", State: view.Done, Text: long}, {Kind: view.Text, Marker: "◇", State: view.Running, Text: long}}}),
				)
				if dialog.Kind != "" {
					tm.show(put(view.Dialog, dialog))
				}
				tm.send(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
				tm.fits()
				for range 5 {
					tm.press("pgup")
					tm.fits()
				}
				if name == "few" && size[1] >= 8 {
					tm.sees("3. Gamma")
				}
			})
		}
	}
}

func TestATaskWrapsUnderItsMark(t *testing.T) {
	tm := newTerm(t, nil)
	tm.send(tea.WindowSizeMsg{Width: 40, Height: 20})
	tm.show(add(view.Node{ID: "p", Kind: view.Block, Label: "Tasks", Detail: "0 of 1 done", State: view.Running, Fold: true, Children: []view.Node{
		{Kind: view.Text, Marker: "○", Text: "rewrite the pool editor so each entry moves on its own"},
	}}))
	tm.settle()
	rows := strings.Split(tm.screen(), "\n")
	at := slices.IndexFunc(rows, func(row string) bool { return strings.Contains(row, "○ rewrite") })
	if at < 0 || at+1 >= len(rows) {
		t.Fatalf("no task on the screen\n%s", tm.screen())
	}
	words := ansi.StringWidth(rows[at][:strings.Index(rows[at], "rewrite")])
	if next := rows[at+1]; strings.TrimSpace(next) == "" || len(next)-len(strings.TrimLeft(next, " ")) != words {
		t.Fatalf("the task's second row does not start under its words\n%s", tm.screen())
	}
}

func TestWhatIsNewToTheTerminalShowsItsWords(t *testing.T) {
	tm := newTerm(t, nil)
	tm.show(add(view.Node{ID: "1", Kind: "hologram", Label: "A hologram of the plan"}))
	tm.sees("A hologram of the plan")
}

func TestCtrlEndFollowsAgain(t *testing.T) {
	tm := newTerm(t, nil)
	tm.longLog()
	if !tm.follow || tm.total <= tm.viewH {
		t.Fatalf("follow %v with total %d and view %d", tm.follow, tm.total, tm.viewH)
	}
	tm.press("pgup")
	if tm.follow {
		t.Fatal("pgup still follows")
	}
	tm.press("ctrl+end")
	if !tm.follow {
		t.Fatal("ctrl+end does not follow again")
	}
}

func TestEndFollowsOnlyWithAnEmptyComposer(t *testing.T) {
	tm := newTerm(t, nil)
	tm.longLog()
	if tm.total <= tm.viewH {
		t.Fatalf("the transcript does not scroll: total %d, view %d", tm.total, tm.viewH)
	}
	tm.press("pgup")
	tm.typed("x")
	tm.press("end")
	if tm.follow {
		t.Error("end follows while the composer holds text")
	}
	tm.press("ctrl+u")
	if tm.ed.value() != "" {
		t.Fatalf("ctrl+u leaves %q", tm.ed.value())
	}
	tm.press("end")
	if !tm.follow {
		t.Error("end does not follow with an empty composer")
	}
}

func TestTheRuleSaysWhenNotFollowing(t *testing.T) {
	tm := newTerm(t, nil)
	tm.longLog()
	tm.press("pgup")
	if tm.follow {
		t.Fatal("pgup still follows")
	}
	tm.sees("↓ ctrl+end")
	tm.press("ctrl+end")
	if !tm.follow {
		t.Fatal("ctrl+end does not follow again")
	}
	if strings.Contains(tm.screen(), "ctrl+end") {
		t.Fatalf("the rule still says ctrl+end while following\n%s", tm.screen())
	}
}

func TestTheRuleKeepsItsTagBesideALongStatus(t *testing.T) {
	tm := newTerm(t, nil)
	tm.longLog()
	tm.press("pgup")
	if tm.follow {
		t.Fatal("pgup still follows")
	}
	tm.show(put(view.Doing, view.Node{Kind: view.Status, Label: "Working…", State: view.Running, Detail: strings.Repeat("running a long command ", 4), Actions: []view.Action{{Do: "interrupt", Key: "esc", Label: "interrupt"}}}),
		view.Patch{Op: view.Keys, Keys: []view.Action{{Do: "interrupt", Key: "esc"}}})
	tm.send(tea.WindowSizeMsg{Width: 40, Height: 20})
	if !strings.Contains(tm.screen(), "↓") {
		t.Fatalf("no ↓ on the screen at width 40\n%s", tm.screen())
	}
	tm.fits()
}

func TestTheRuleShortensItsTagOnANarrowTerminal(t *testing.T) {
	tm := newTerm(t, nil)
	tm.longLog()
	tm.press("pgup")
	if tm.follow {
		t.Fatal("pgup still follows")
	}
	tm.send(tea.WindowSizeMsg{Width: 12, Height: 20})
	if !strings.Contains(tm.screen(), "↓") {
		t.Fatalf("no ↓ on the screen at width 12\n%s", tm.screen())
	}
	if strings.Contains(tm.screen(), "ctrl+end") {
		t.Fatalf("the full key shows at width 12\n%s", tm.screen())
	}
	tm.fits()
}

func TestTheRuleDropsItsTagWhenTheTerminalIsTooNarrow(t *testing.T) {
	tm := newTerm(t, nil)
	tm.longLog()
	tm.press("pgup")
	if tm.follow {
		t.Fatal("pgup still follows")
	}
	tm.show(put(view.Doing, view.Node{Kind: view.Status, Label: "Working…", State: view.Running, Detail: strings.Repeat("running a long command ", 4)}))
	tm.send(tea.WindowSizeMsg{Width: 7, Height: 20})
	if strings.Contains(tm.screen(), "↓") {
		t.Fatalf("the tag shows at width 7\n%s", tm.screen())
	}
	tm.fits()
}

func TestClickingTheScrollbarJumps(t *testing.T) {
	tm := newTerm(t, nil)
	tm.longLog()
	if tm.total <= tm.viewH {
		t.Fatalf("the transcript does not scroll: total %d, view %d", tm.total, tm.viewH)
	}
	tm.press("pgup")
	if tm.follow {
		t.Fatal("pgup still follows")
	}
	tm.send(tea.MouseClickMsg{Button: tea.MouseLeft, X: tm.width - 1, Y: tm.viewH - 1})
	tm.send(tea.MouseReleaseMsg{})
	if !tm.follow {
		t.Fatal("clicking the bottom of the scrollbar does not follow again")
	}
	if len(tm.copied) != 0 {
		t.Errorf("scrollbar click copied %q", tm.copied)
	}
	tm.send(tea.MouseClickMsg{Button: tea.MouseLeft, X: tm.width - 1, Y: 0})
	tm.send(tea.MouseReleaseMsg{})
	if tm.follow {
		t.Fatal("clicking the top of the scrollbar still follows")
	}
	if tm.top != 0 {
		t.Fatalf("clicking the top of the scrollbar set top to %d", tm.top)
	}
}

func TestAScrollbarShowsWhereTheViewIs(t *testing.T) {
	endsBar := func(row string) bool {
		return strings.HasSuffix(row, "│") || strings.HasSuffix(row, "┃")
	}
	tm := newTerm(t, nil)
	tm.show(add(view.Node{ID: "0", Kind: view.Message, Text: "short"}))
	tm.settle()
	if tm.total > tm.viewH {
		t.Fatalf("the transcript scrolls: total %d, view %d", tm.total, tm.viewH)
	}
	for i, row := range strings.Split(tm.screen(), "\n")[:tm.viewH] {
		if endsBar(row) {
			t.Fatalf("row %d ends in a scrollbar with nothing to scroll: %q", i, row)
		}
	}
	tm.longLog()
	if tm.total <= tm.viewH {
		t.Fatalf("the transcript does not scroll: total %d, view %d", tm.total, tm.viewH)
	}
	rows := strings.Split(tm.screen(), "\n")
	for i, row := range rows[:tm.viewH] {
		if !endsBar(row) {
			t.Fatalf("row %d has no scrollbar: %q", i, row)
		}
	}
	if !strings.HasSuffix(rows[tm.viewH-1], "┃") {
		t.Fatalf("the thumb does not reach the bottom when following: %q", rows[tm.viewH-1])
	}
	tm.press("pgup")
	if tm.follow {
		t.Fatal("pgup still follows")
	}
	rows = strings.Split(tm.screen(), "\n")
	if !strings.HasSuffix(rows[tm.viewH-1], "│") {
		t.Fatalf("the thumb still reaches the bottom after pgup: %q", rows[tm.viewH-1])
	}
}

func TestTheRuleCountsWhatGoesOn(t *testing.T) {
	tm := newTerm(t, nil)
	tm.show(put(view.Doing, view.Node{Kind: view.Status, Label: "Working…", State: view.Running, Since: 1, Detail: "running go test", Actions: []view.Action{{Do: "interrupt", Key: "esc", Label: "interrupt"}}}),
		view.Patch{Op: view.Keys, Keys: []view.Action{{Do: "interrupt", Key: "esc"}}})
	tm.sees("Working…", "s · running go test · esc to interrupt")
	tm.Model.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if tm.last().Do != "interrupt" {
		t.Errorf("sent %+v", tm.last())
	}
}

func TestAMeterFillsToItsShare(t *testing.T) {
	tm := newTerm(t, nil)
	tm.show(put(view.Page,
		view.Node{ID: "u", Kind: view.Block, Label: "Plans & usage", Actions: []view.Action{{Do: "u/close", Key: "esc", Label: "close"}}},
		view.Node{Kind: view.Block, Label: "Claude OAuth", Children: []view.Node{
			{Kind: view.Meter, Label: "Weekly limit", Fill: 0.54, Text: "54% used", Detail: "46% left · resets Thu 7:00pm (in 5 days 3h)"},
			{Kind: view.Meter, Label: "5-hour limit", Text: "0% used"},
		}}))
	tm.sees("Weekly limit", "54% used", "resets Thu 7:00pm", "5-hour limit")
	tm.fits()
}
