// Package tui draws a screen of the daemon in a terminal. It knows how each
// component of package view looks and how it is used with keys and a mouse,
// and nothing of what any of it is about: that is the daemon's, in package
// app.
package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	external "github.com/sonroyaalmerol/endmin-cli/internal/ui/tui/editor"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/desktop"
	chatpkg "github.com/sonroyaalmerol/endmin-cli/internal/ui/tui/chat"
	dialogpkg "github.com/sonroyaalmerol/endmin-cli/internal/ui/tui/dialog"
	stylepkg "github.com/sonroyaalmerol/endmin-cli/internal/ui/tui/style"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

// Screen is the daemon's screen: what to draw, and where what the user does
// goes.
type Screen interface {
	// Wake says that there are Patches to take.
	Wake() <-chan struct{}
	Patches() []view.Patch
	Do(view.Event)
	// CatchReturn waits for the browser to come back from page to this
	// machine, and sends what it brought with do.
	CatchReturn(page, do string)
}

type Options struct {
	Screen Screen
	// Local says the daemon is on this machine, so files go by their path.
	Local bool
	// Dir is where files the user asked for go.
	Dir string
	// OpenURL shows a web page in the user's browser; nil opens none.
	OpenURL func(ctx context.Context, link string) error
	// Copy writes to the system's clipboard, beside the terminal's own way.
	Copy func(ctx context.Context, text string) error
}

const (
	exitArmTimeout  = 2 * time.Second
	mouseScrollRows = 3
	maxChromeLevel  = 4
)

type ui struct {
	ctx  context.Context
	opts Options
	st   stylepkg.Styles
	scr  *view.Screen

	width, height int
	lay           stylepkg.Layout
	level         int
	viewH         int
	top, total    int
	follow        bool
	// dialogRows is the most rows a dialog may take; noLimit for any.
	dialogRows int
	ruleText   string
	ruleWidth  int

	common *chatpkg.Common
	md     *chatpkg.Markdown
	tr     *chatpkg.Chat
	// head is what is above the conversation.
	head *chatpkg.NodeItem
	// folds are the classes of parts the user folded or unfolded.
	folds map[string]bool
	items map[string]chatpkg.ListItem
	sel   selection

	ed    editor
	comp  completer
	draft string // what was in the composer when a question took its place

	// dialog is the question on screen, and node what it was made from.
	dialog dialogpkg.Dialog
	node   view.Node
	// pageTop is how far the page is scrolled.
	pageTop int

	attachments []attachment
	attachSeq   int
	sentFiles   []attachment
	// sending is what was sent and does not show yet.
	sending []string

	term terminal
	// focused says the terminal told it is in front of the user.
	focused bool
	// finished says the work ended since the user last pressed a key.
	finished bool

	systemCopy bool

	note      string // of this frontend's own, such as that a copy failed
	animArmed bool
	exitArmed bool
	mouse     bool
	quitting  bool
}

// Model is the terminal UI as bubbletea runs it.
type Model struct{ *ui }

// New draws opts.Screen.
func New(ctx context.Context, opts Options) Model {
	a := &ui{
		ctx: ctx, opts: opts, st: stylepkg.NewStyles(), scr: view.NewScreen(), width: stylepkg.DefaultWidth, height: chatpkg.DefaultHeight,
		follow: true, folds: map[string]bool{}, items: map[string]chatpkg.ListItem{}, mouse: true,
		term: envTerminal, systemCopy: copiesWithSystemTool(runtime.GOOS, os.Getenv),
	}
	a.lay = stylepkg.NewLayout(a.width, a.height)
	a.common = &chatpkg.Common{Styles: &a.st}
	if kittyPlaceholders() {
		a.common.Images = &imageSet{}
	}
	a.md = chatpkg.NewMarkdown(a.st)
	a.tr = chatpkg.New(a.common)
	a.head = &chatpkg.NodeItem{Base: chatpkg.NewBase(a.common, a.md)}
	a.tr.Append(a.head)
	a.ed = newEditor(a.width, a.st)
	a.relayout()
	return Model{a}
}

// Run draws until the user leaves or the daemon says so.
func Run(ctx context.Context, opts Options, in io.Reader, out io.Writer) error {
	program := tea.NewProgram(New(ctx, opts), tea.WithInput(in), tea.WithOutput(out), tea.WithContext(ctx))
	final, err := program.Run()
	if done, ok := final.(Model); ok {
		// What was said stays in the terminal.
		width := stylepkg.WidthOr(done.width)
		done.tr.FinishTurn()
		if text := stylepkg.FitBlock(done.tr.Render(width), width); text != "" {
			if _, writeErr := io.WriteString(out, text+"\n"); writeErr != nil {
				err = writeErr
			}
		}
	}
	if errors.Is(err, tea.ErrProgramKilled) || errors.Is(err, tea.ErrInterrupted) {
		return nil
	}
	return err
}

type (
	wakeMsg      struct{}
	exitArmedMsg struct{}
	noteMsg      struct{ text string }
)

func (a *ui) awaitPatches() tea.Cmd {
	wake, done := a.opts.Screen.Wake(), a.ctx.Done()
	return func() tea.Msg {
		select {
		case <-wake:
			return wakeMsg{}
		case <-done:
			return nil
		}
	}
}

func (m Model) Init() tea.Cmd { return tea.Batch(m.ed.focus(), m.awaitPatches()) }

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	cmd := m.update(msg)
	m.relayout()
	return m, tea.Batch(cmd, m.ensureAnim())
}

func (a *ui) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		if msg.Width > 0 {
			a.width, a.height = msg.Width, msg.Height
			a.lay = stylepkg.NewLayout(msg.Width, msg.Height)
		}
		a.sel = selection{}
	case tea.FocusMsg:
		a.focused = true
	case tea.BlurMsg:
		a.focused = false
	case tea.KeyPressMsg:
		a.note, a.finished = "", false
		return a.handleKey(msg)
	case tea.MouseClickMsg:
		a.mousePress(msg.Mouse())
	case tea.MouseMotionMsg:
		a.mouseMotion(msg.Mouse())
	case tea.MouseReleaseMsg:
		return a.mouseRelease()
	case tea.MouseWheelMsg:
		a.wheel(msg.Mouse())
	case wakeMsg:
		return tea.Batch(a.apply(a.opts.Screen.Patches()), a.awaitPatches())
	case noteMsg:
		a.note = msg.text
	case exitArmedMsg:
		a.exitArmed = false
	case external.Result:
		if msg.Err != nil {
			a.note = "editor: " + msg.Err.Error()
			return nil
		}
		a.ed.setValue(msg.Text)
		a.refreshCompletion()
	case clipboardMsg:
		switch {
		case errors.Is(msg.err, errNoClipboard):
			return tea.ReadClipboard
		case msg.err != nil:
			a.note = "paste: " + msg.err.Error()
		case a.dialog != nil:
			a.ed.insert(msg.text)
		case len(msg.img.Data) > 0:
			a.attachImage(msg.img, "clipboard", "")
			a.refreshCompletion()
		default:
			a.paste(msg.text)
		}
	case tea.PasteMsg:
		a.takeText(msg.Content)
	case tea.ClipboardMsg:
		a.takeText(msg.Content)
	case stylepkg.AnimTickMsg:
		a.animArmed = false
		state := a.doing().State
		a.tr.SetQuiet(state == view.Waiting)
		a.tr.Tick()
		a.tr.Advance(time.Now())
	default:
		var cmd tea.Cmd
		a.ed.ta, cmd = a.ed.ta.Update(msg)
		return cmd
	}
	return nil
}

func (a *ui) takeText(text string) {
	if a.dialog != nil {
		a.ed.insert(text)
		return
	}
	a.paste(text)
}

func (m Model) View() tea.View {
	v := tea.NewView(m.view())
	v.AltScreen = true
	if m.mouse {
		v.MouseMode = tea.MouseModeCellMotion
	}
	v.WindowTitle = m.windowTitle()
	v.ReportFocus = true
	v.ProgressBar, v.ProgramStatus = m.status()
	v.KeyboardEnhancements = tea.KeyboardEnhancements{ReportEventTypes: true}
	return v
}

func (a *ui) ensureAnim() tea.Cmd {
	if a.animArmed {
		return nil
	}
	delay := stylepkg.AnimTickDelay
	if !a.tr.Backlog() {
		if a.doing().State != view.Running {
			return nil
		}
		delay = stylepkg.SpinTickDelay
	}
	a.animArmed = true
	return tea.Tick(delay, func(time.Time) tea.Msg { return stylepkg.AnimTickMsg{} })
}

// apply takes in what changed on the daemon's screen.
func (a *ui) apply(patches []view.Patch) tea.Cmd {
	var cmds []tea.Cmd
	for _, p := range patches {
		wasDoing := len(a.scr.Slots[view.Doing]) > 0
		a.scr.Apply(p)
		switch p.Op {
		case view.Effect:
			cmds = append(cmds, a.effect(p))
			continue
		case view.Keys:
			continue
		}
		switch {
		case p.Op == view.Put && p.Slot == view.Log:
			a.tr.Clear()
			clear(a.items)
			a.tr.Append(a.head)
			for _, node := range a.scr.Slots[view.Log] {
				a.add(node)
			}
			a.tr.RevealAll()
			a.sending = nil
			a.follow = true
		case p.Op == view.Add && p.Slot == view.Log:
			for _, node := range p.Nodes {
				a.add(node)
			}
		case p.Op == view.Put && p.Slot == view.Top:
			a.head.Set(view.Node{Kind: chatpkg.Stack, Children: p.Nodes})
		case p.Op == view.Put && p.Slot == view.Dialog:
			cmds = append(cmds, a.showDialog())
		case p.Op == view.Put && p.Slot == view.Write:
			if a.dialog == nil {
				a.ed.setPlaceholder(a.composerHint())
			}
			a.refreshCompletion()
		case p.Op == view.Put && p.Slot == view.Doing:
			if len(p.Nodes) == 0 {
				a.tr.FinishTurn()
				a.finished = a.finished || wasDoing
			}
		case p.Op == view.Put:
		default:
			a.change(p)
		}
	}
	if images, ok := a.common.Images.(*imageSet); ok {
		cmds = append(cmds, images.take()...)
	}
	return tea.Batch(cmds...)
}

func (a *ui) add(node view.Node) {
	item := chatpkg.NewItem(a.common, a.md, node, a.folds)
	a.items[node.ID] = item
	a.tr.Append(item)
	if node.Kind == view.Message {
		a.sending = slices.DeleteFunc(a.sending, func(text string) bool { return text == node.Text })
	}
}

// change brings a part of the conversation up to date.
func (a *ui) change(p view.Patch) {
	id, _, _ := strings.Cut(p.ID, "/")
	item := a.items[id]
	if item == nil {
		return
	}
	if p.Op == view.Drop && p.ID == id {
		a.tr.Drop(id)
		delete(a.items, id)
		return
	}
	if p.Op == view.Grow && p.ID == id {
		if grows, ok := item.(interface{ Append(string) }); ok {
			grows.Append(p.Text)
			return
		}
	}
	node := a.scr.Find(id)
	if node == nil {
		return
	}
	if drawn, ok := item.(*chatpkg.NodeItem); ok {
		drawn.Set(*node)
	}
}

// effect does what the daemon asks for outside the screen.
func (a *ui) effect(p view.Patch) tea.Cmd {
	switch p.Do {
	case view.Copy:
		return a.copyText(p.Text)
	case view.OpenPage:
		return a.openLink(p.Text)
	case view.Draft:
		text := p.Text
		if had := a.composed(); p.ID == "before" && had != "" {
			text += "\n\n" + had
		}
		if a.dialog != nil {
			a.draft = text
			return nil
		}
		a.ed.setValue(text)
		a.sending = nil
		a.refreshCompletion()
	case view.Save:
		a.note = a.save(p.ID, p.Text)
	case view.Notify:
		return a.notify(p.Text)
	case view.Mouse:
		a.mouse = p.Text == "on"
	case view.Quit:
		a.quitting = true
		return tea.Quit
	}
	return nil
}

// composed is the text of the composer, also while a question covers it.
func (a *ui) composed() string {
	if a.dialog != nil {
		return a.draft
	}
	return a.ed.value()
}

func (a *ui) save(name, text string) string {
	path := name
	if !filepath.IsAbs(path) {
		path = filepath.Join(a.opts.Dir, name)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "save: " + err.Error()
	}
	_, err = file.WriteString(text)
	if err := errors.Join(err, file.Close()); err != nil {
		return "save: " + err.Error()
	}
	return "saved " + path
}

func (a *ui) openLink(link string) tea.Cmd {
	if a.opts.OpenURL == nil || link == "" {
		return nil
	}
	return func() tea.Msg {
		if err := a.opts.OpenURL(a.ctx, link); err != nil {
			if errors.Is(err, desktop.ErrNoBrowser) {
				return noteMsg{"there is no browser here: open the page yourself"}
			}
			return noteMsg{"the browser did not open (" + err.Error() + "): open the page yourself"}
		}
		return nil
	}
}

func (a *ui) copyText(text string) tea.Cmd {
	if a.opts.Copy == nil || !a.systemCopy {
		return tea.SetClipboard(text)
	}
	return tea.Batch(tea.SetClipboard(text), func() tea.Msg {
		ctx, cancel := context.WithTimeout(a.ctx, clipboardWait)
		defer cancel()
		// Where there is no tool, the terminal's way is what is left.
		if err := a.opts.Copy(ctx, text); err != nil && !errors.Is(err, desktop.ErrNoClipboard) {
			return noteMsg{"the system's clipboard: " + err.Error()}
		}
		return nil
	})
}

// showDialog puts the daemon's question on the screen. One that only changed
// keeps where the user was in it.
func (a *ui) showDialog() tea.Cmd {
	var node view.Node
	if nodes := a.scr.Slots[view.Dialog]; len(nodes) > 0 {
		node = nodes[0]
	}
	same := a.dialog != nil && node.ID == a.node.ID
	if a.dialog != nil && !same {
		a.closeDialog()
	}
	a.node = node
	if node.Kind == "" {
		return nil
	}
	switch node.Kind {
	case view.List:
		sel, ok := a.dialog.(*dialogpkg.Selector)
		if !same || !ok {
			sel = dialogpkg.NewSelector(&a.st, node.ID, "", nil, node.Filter)
			sel.SetQuery(node.Value)
			a.dialog = sel
			a.draft = a.ed.value()
			a.comp.close()
		}
		sel.SetTitle(node.Label)
		sel.SetSubtitle(node.Detail)
		sel.SetEmpty(node.Empty)
		sel.SetNumbered(node.Numbered)
		sel.SetHint(dialogHint(node))
		if sel.Body() != node.Text {
			sel.SetBody(node.Text)
		}
		if same {
			sel.SetItemsKeep(node.Options)
			return nil
		}
		sel.SetItems(node.Options)
		sel.SetCursorID(node.Cursor)
		return nil
	}
	ask, ok := a.dialog.(*dialogpkg.Ask)
	if !same || !ok {
		ask = dialogpkg.NewAsk(&a.st, node.ID, "", node.Secret)
		a.draft = a.ed.value()
		a.dialog = ask
		a.comp.close()
		a.ed.mask = node.Secret
		a.ed.setPlaceholder("")
		a.ed.setValue(node.Value)
	}
	ask.Prompt, ask.Doc, ask.Link = node.Label, node.Text, node.URL
	ask.Hint = dialogHint(node)
	ask.SetErr("")
	for _, child := range node.Children {
		if child.Tone == view.Error {
			ask.SetErr(child.Text)
		}
	}
	if node.Open && !same {
		a.opts.Screen.CatchReturn(node.URL, node.Do)
		return a.openLink(node.URL)
	}
	return nil
}

// dialogHint says which keys do what.
func dialogHint(node view.Node) string {
	parts := make([]string, 0, 6)
	if node.Hint != "" {
		parts = append(parts, node.Hint)
	}
	switch {
	case node.Kind == view.List && len(node.Options) == 0 && node.Empty != "":
	case node.Numbered:
		parts = append(parts, "↑↓ navigate · 1-9 or enter select")
	case node.Kind == view.List:
		parts = append(parts, "↑↓ navigate · enter select")
	default:
		parts = append(parts, "enter send")
	}
	if node.URL != "" {
		parts = append(parts, "ctrl+y copy link · ctrl+o open browser")
	}
	for _, action := range node.Actions {
		if action.Key != "" && action.Label != "" {
			parts = append(parts, action.Key+" "+action.Label)
		}
	}
	return strings.Join(parts, " · ")
}

func (a *ui) closeDialog() {
	if a.dialog == nil {
		return
	}
	if _, ok := a.dialog.(*dialogpkg.Ask); ok {
		a.ed.mask = false
		a.ed.kill = ""
		a.ed.setPlaceholder(a.composerHint())
		a.ed.setValue(a.draft)
	}
	a.dialog, a.node, a.draft = nil, view.Node{}, ""
	a.refreshCompletion()
}

// composerHint is what the empty composer says, as the daemon words it.
func (a *ui) composerHint() string {
	if nodes := a.scr.Slots[view.Write]; len(nodes) > 0 && nodes[0].Hint != "" {
		return nodes[0].Hint
	}
	return editorPlaceholder
}

// act sends an action, or does it when it is this frontend's own.
func (a *ui) act(do, value, query string) tea.Cmd {
	own, ok := strings.CutPrefix(do, view.Own)
	if !ok {
		a.opts.Screen.Do(view.Event{Do: do, Value: value, Query: query})
		return nil
	}
	switch {
	case do == view.OwnEdit:
		return external.Edit(a.ed.value())
	case do == view.OwnLeave:
		a.quitting = true
		return tea.Quit
	case strings.HasPrefix(do, view.OwnFold):
		a.foldAll(strings.TrimPrefix(own, strings.TrimPrefix(view.OwnFold, view.Own)))
	}
	return nil
}

// foldAll folds every part of a class, or unfolds them when they are.
func (a *ui) foldAll(class string) {
	folded, known := a.folds[class]
	if !known {
		for _, node := range a.scr.Slots[view.Log] {
			if node.Class == class {
				folded = node.Folded
			}
		}
	}
	a.folds[class] = !folded
	for id, item := range a.items {
		node := a.scr.Find(id)
		if node == nil || node.Class != class {
			continue
		}
		switch item := item.(type) {
		case *chatpkg.NodeItem:
			item.SetFolded(!folded)
		case *chatpkg.ThinkingItem:
			item.SetHidden(!folded)
		}
	}
}

// keyed is the action on a key among actions.
func keyed(actions []view.Action, press tea.KeyPressMsg) (view.Action, bool) {
	name := press.String()
	for _, action := range actions {
		if action.Key != "" && action.Key == name {
			return action, true
		}
	}
	return view.Action{}, false
}

func (a *ui) handleKey(msg tea.KeyPressMsg) tea.Cmd {
	if a.exitArmed && !key.Matches(msg, editorKeys.Quit) {
		a.exitArmed = false
	}
	if key.Matches(msg, editorKeys.Suspend) {
		return func() tea.Msg { return tea.Suspend() }
	}
	switch {
	case a.dialog != nil:
		return a.dialogKey(msg)
	case len(a.scr.Slots[view.Page]) > 0:
		return a.pageKey(msg)
	}
	if a.comp.active() {
		if cmd, done := a.completerKey(msg); done {
			return cmd
		}
	}
	km := editorKeys
	switch {
	case key.Matches(msg, km.PageUp):
		a.scrollBy(-max(a.viewH-2, 1))
		return nil
	case key.Matches(msg, km.PageDown):
		a.scrollBy(max(a.viewH-2, 1))
		return nil
	case key.Matches(msg, km.Bottom), msg.String() == "end" && a.ed.empty():
		a.toBottom()
		return nil
	case key.Matches(msg, km.Submit):
		return a.send(view.Send)
	case key.Matches(msg, km.Later):
		return a.send(view.Later)
	case key.Matches(msg, km.Quit):
		return a.ctrlC()
	case key.Matches(msg, km.QuitEmpty) && a.ed.empty():
		return a.act(view.OwnLeave, "", "")
	case key.Matches(msg, km.Paste):
		return readClipboard(a.ctx)
	case msg.String() == "esc" && a.sel.active():
		a.sel = selection{}
		return nil
	case key.Matches(msg, km.CursorUp) && a.ed.atFirstLine() && a.ed.prevHistory():
		return nil
	case key.Matches(msg, km.CursorDown) && a.ed.atLastLine() && a.ed.nextHistory():
		return nil
	case msg.String() == "backspace" && a.deleteMarker():
		a.refreshCompletion()
		return nil
	}
	if action, ok := keyed(a.scr.Keys, msg); ok {
		return a.act(action.Do, "", "")
	}
	cmd := a.ed.update(msg)
	a.refreshCompletion()
	return cmd
}

func (a *ui) dialogKey(msg tea.KeyPressMsg) tea.Cmd {
	name := msg.String()
	if name == "ctrl+c" {
		name = "esc"
	}
	sel, list := a.dialog.(*dialogpkg.Selector)
	if list {
		value := ""
		if item, ok := sel.Selected(); ok {
			value = item.ID
		}
		for _, action := range a.node.Actions {
			if action.Key == name {
				return a.act(action.Do, value, sel.Query())
			}
		}
		if action, ok := sel.HandleMsg(msg).(dialogpkg.ActionSelect); ok {
			return a.act(a.node.Do, action.Value, sel.Query())
		}
		return nil
	}
	for _, action := range a.node.Actions {
		if action.Key == name {
			return a.act(action.Do, "", "")
		}
	}
	ask, ok := a.dialog.(*dialogpkg.Ask)
	if !ok {
		return nil
	}
	switch {
	case ask.ScrollKey(msg):
		return nil
	case ask.Link != "" && name == "ctrl+y":
		a.note = "the link is on the clipboard"
		return a.copyText(ask.Link)
	case ask.Link != "" && name == "ctrl+o":
		return a.openLink(ask.Link)
	case key.Matches(msg, editorKeys.Submit):
		return a.act(a.node.Do, a.ed.value(), "")
	case key.Matches(msg, editorKeys.Paste):
		return readClipboard(a.ctx)
	}
	return a.ed.update(msg)
}

func (a *ui) pageKey(msg tea.KeyPressMsg) tea.Cmd {
	for _, node := range a.scr.Slots[view.Page] {
		if action, ok := keyed(node.Actions, msg); ok {
			a.pageTop = 0
			return a.act(action.Do, "", "")
		}
	}
	switch msg.String() {
	case "up", "k":
		a.pageTop--
	case "down", "j":
		a.pageTop++
	case "pgup":
		a.pageTop -= max(a.height-4, 1)
	case "pgdown":
		a.pageTop += max(a.height-4, 1)
	default:
		if action, ok := keyed(a.scr.Keys, msg); ok {
			return a.act(action.Do, "", "")
		}
	}
	return nil
}

// send sends what is in the composer.
func (a *ui) send(how string) tea.Cmd {
	if a.ed.empty() {
		return nil
	}
	text := strings.TrimSpace(a.ed.value())
	files, err := a.takeFiles(text)
	if err != nil {
		a.note = err.Error()
		return nil
	}
	a.ed.pushHistory(text)
	a.ed.reset()
	a.comp.close()
	a.follow = true
	if !strings.HasPrefix(text, "/") {
		a.sending = append(a.sending, text)
	}
	a.opts.Screen.Do(view.Event{Do: how, Value: text, Files: files})
	return nil
}

func (a *ui) ctrlC() tea.Cmd {
	if !a.ed.empty() {
		a.ed.reset()
		a.comp.close()
		return nil
	}
	if a.exitArmed {
		return a.act(view.OwnLeave, "", "")
	}
	a.exitArmed = true
	return tea.Tick(exitArmTimeout, func(time.Time) tea.Msg { return exitArmedMsg{} })
}

// The mouse.

func (a *ui) mousePress(mouse tea.Mouse) {
	if mouse.Button != tea.MouseLeft || a.dialog != nil || mouse.Y < 0 || mouse.Y >= a.viewH || len(a.scr.Slots[view.Page]) > 0 {
		return
	}
	if mouse.X == a.width-1 && a.width > 1 && a.total > a.viewH {
		if mouse.Y == a.viewH-1 {
			a.toBottom()
		} else {
			maxTop := a.total - a.viewH
			a.top = stylepkg.Clamp(mouse.Y*maxTop/max(a.viewH-1, 1), 0, maxTop)
			a.follow = a.top >= maxTop
		}
		return
	}
	top := a.viewportTop()
	at := cell{row: top + mouse.Y, col: stylepkg.Clamp(mouse.X, 0, max(a.width-1, 0))}
	rows, spans, _ := a.tr.RowSpans(a.width)
	a.sel = selection{anchor: at, end: at, top: top, rows: append(make([]string, 0, len(rows)+1), rows...),
		spans: append([]chatpkg.Span(nil), spans...), items: append([]chatpkg.ListItem(nil), a.tr.Items()...)}
}

func (a *ui) mouseMotion(mouse tea.Mouse) {
	if !a.sel.active() {
		return
	}
	a.sel.end = cell{row: a.sel.top + stylepkg.Clamp(mouse.Y, 0, max(a.viewH-1, 0)), col: stylepkg.Clamp(mouse.X, 0, max(a.width-1, 0))}
	a.sel.dragged = a.sel.dragged || a.sel.end != a.sel.anchor
}

func (a *ui) mouseRelease() tea.Cmd {
	if !a.sel.active() {
		return nil
	}
	done := a.sel
	a.sel = selection{}
	if done.dragged {
		if text := done.text(); text != "" {
			return a.copyText(text)
		}
		return nil
	}
	for _, span := range done.spans {
		if done.anchor.row >= span.Start && done.anchor.row < span.End {
			a.tr.Toggle(span.Index)
		}
	}
	return nil
}

func (a *ui) wheel(mouse tea.Mouse) {
	delta := mouseScrollRows
	switch mouse.Button {
	case tea.MouseWheelUp:
		delta = -delta
	case tea.MouseWheelDown:
	default:
		return
	}
	long, scrolls := a.dialog.(dialogpkg.Scroller)
	switch {
	case a.sel.active():
		a.sel.scroll(delta, a.viewH)
	case scrolls && long.Scroll(delta):
	case a.dialog == nil && len(a.scr.Slots[view.Page]) > 0:
		a.pageTop += delta
	default:
		a.scrollBy(delta)
	}
}

func (a *ui) scrollBy(delta int) {
	maxTop := max(a.total-a.viewH, 0)
	a.top = stylepkg.Clamp(a.viewportTop()+delta, 0, maxTop)
	a.follow = a.top >= maxTop
}

func (a *ui) toBottom() {
	a.follow = true
	a.top = max(a.total-a.viewH, 0)
}

func (a *ui) viewportTop() int {
	if a.follow {
		return max(a.total-a.viewH, 0)
	}
	return a.top
}

// Files of this machine go with a message as the daemon can use them.

// takeFiles are the attachments whose markers text still holds; the rest are
// dropped, as the user took them out. A message sent before, from the
// history or back from the queue, finds what it had.
func (a *ui) takeFiles(text string) ([]view.File, error) {
	var taken []attachment
	for _, t := range append(slices.Clone(a.attachments), a.sentFiles...) {
		if strings.Contains(text, t.marker()) && !slices.ContainsFunc(taken, func(o attachment) bool { return o.n == t.n }) {
			taken = append(taken, t)
		}
	}
	files := make([]view.File, 0, len(taken))
	for _, t := range taken {
		file, err := t.file(a.opts.Local)
		if err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	a.attachments = nil
	for _, t := range taken {
		if !slices.ContainsFunc(a.sentFiles, func(o attachment) bool { return o.n == t.n }) {
			a.sentFiles = append(a.sentFiles, t)
		}
	}
	if extra := len(a.sentFiles) - keptAttachments; extra > 0 {
		a.sentFiles = slices.Delete(a.sentFiles, 0, extra)
	}
	return files, nil
}

// maxUpload is the largest file sent to a daemon on another machine.
const maxUpload = 20 << 20

func (t attachment) file(local bool) (view.File, error) {
	out := view.File{Name: t.name, Label: t.marker()}
	switch t.kind {
	case attachedImage:
		out.Type, out.Data = t.img.MediaType, t.img.Data
		return out, nil
	case attachedText:
		out.Name, out.Type, out.Data = "pasted.txt", "text/plain", []byte(t.text)
		return out, nil
	}
	if local {
		out.Path = t.path
		return out, nil
	}
	if t.kind == attachedFolder {
		return out, fmt.Errorf("%s is a folder, which only a daemon on this machine can read", t.path)
	}
	if t.size > maxUpload {
		return out, fmt.Errorf("%s is too large to send to another machine", t.path)
	}
	data, err := os.ReadFile(t.path)
	out.Data = data
	return out, err
}

// Drawing.

func (a *ui) doing() view.Node {
	if nodes := a.scr.Slots[view.Doing]; len(nodes) > 0 {
		return nodes[0]
	}
	return view.Node{}
}

func (a *ui) relayout() {
	a.lay = stylepkg.NewLayout(a.width, a.height)
	// The chrome gives up what it can spare before a dialog has to shrink.
	// The input is sized before anything is measured and from the terminal
	// alone: sized after, from what was measured, each redraw would undo the
	// one before and the screen would flicker.
	a.ed.layout(a.width, editorRowsFor(a.height))
	a.dialogRows = dialogpkg.NoLimit
	level := 0
	for level < maxChromeLevel && a.height-stylepkg.RowsOf(a.chrome(level), a.width)-1 < chatpkg.LiveMinRows {
		level++
	}
	a.level = level
	chromeRows := stylepkg.RowsOf(a.chrome(level), a.width)
	a.viewH = max(chatpkg.LiveMinRows, a.height-chromeRows-1)
	if over := chromeRows + 1 + a.viewH - a.height; a.height > 0 && over > 0 {
		// Still too tall. A dialog takes the transcript's last rows, then
		// shrinks to what is left; without one the transcript gives way.
		a.viewH = max(a.viewH-over, 0)
		if a.dialog != nil {
			own := stylepkg.RowsOf([]string{dialogpkg.RenderDialog(a.dialog, a.width, dialogpkg.NoLimit)}, a.width)
			a.dialogRows = max(a.height-1-(chromeRows-own), 1)
			chromeRows = stylepkg.RowsOf(a.chrome(level), a.width)
			a.viewH = max(a.height-chromeRows-1, 0)
		}
	}
	_, _, a.total = a.tr.RenderView(a.width, 0, 0)
	a.top = stylepkg.Clamp(a.viewportTop(), 0, max(a.total-a.viewH, 0))
}

const editorRowsDivisor = 3

func editorRowsFor(height int) int {
	return stylepkg.Clamp(height/editorRowsDivisor, 1, chatpkg.EditorMaxRows)
}

// view is the whole screen: the rows of the transcript in view, then the
// chrome.
func (a *ui) view() string {
	if len(a.scr.Slots[view.Page]) > 0 && a.dialog == nil {
		return a.pageView()
	}
	top := a.viewportTop()
	lines := a.sel.view(a.viewH)
	if lines != nil {
		top = a.sel.top
	} else {
		lines = a.tr.ViewRows(a.width, top, a.viewH)
	}
	lines = a.withScrollbar(lines, top)
	chrome := a.chrome(a.level)
	size := a.viewH + len(chrome) + 1
	for _, line := range lines {
		size += len(line)
	}
	for _, part := range chrome {
		size += len(part)
	}
	var out strings.Builder
	out.Grow(size)
	put := func(text string) {
		if _, err := out.WriteString(text); err != nil {
			panic(err) // it never fails
		}
	}
	for i := range a.viewH {
		if i > 0 {
			put("\n")
		}
		if i < len(lines) {
			put(lines[i])
		}
	}
	if a.viewH > 0 {
		put("\n")
	}
	for _, part := range chrome {
		put("\n")
		put(part)
	}
	return stylepkg.LastRows(out.String(), a.height)
}

// draw is components as rows, a margin on either side.
func (a *ui) draw(nodes []view.Node) []string {
	var rows []string
	item := &chatpkg.NodeItem{Base: chatpkg.NewBase(a.common, a.md)}
	for _, node := range nodes {
		for _, row := range item.Rows(node, a.lay.Content()) {
			rows = append(rows, stylepkg.Indent(stylepkg.Fit(row, a.lay.Content()), stylepkg.Gutter))
		}
	}
	return rows
}

// pageView is the page, scrolled, with its keys at the bottom.
func (a *ui) pageView() string {
	nodes := a.scr.Slots[view.Page]
	var rows []string
	for n, node := range nodes {
		if n > 1 {
			rows = append(rows, "")
		}
		rows = append(rows, a.draw([]view.Node{node})...)
	}
	var hints []string
	for _, node := range nodes {
		for _, action := range node.Actions {
			if action.Label != "" {
				hints = append(hints, action.Key+" "+action.Label)
			}
		}
	}
	height := max(a.height-2, 1)
	a.pageTop = stylepkg.Clamp(a.pageTop, 0, max(len(rows)-height, 0))
	out := append([]string(nil), rows[a.pageTop:min(a.pageTop+height, len(rows))]...)
	for len(out) < height {
		out = append(out, "")
	}
	out = append(out, "", stylepkg.Indent(a.st.Base.Dim.Render(stylepkg.Hints(a.lay.Content(), " · ", append(hints, "↑↓ scroll")...)), stylepkg.Gutter))
	return strings.Join(out, "\n")
}

func (a *ui) chrome(level int) []string {
	parts := make([]string, 0, 10)
	tight := level >= maxChromeLevel
	add := func(text string) {
		if text != "" {
			parts = append(parts, text)
		}
	}
	// A question comes before what goes on beside it when both do not fit.
	if !tight || a.dialog == nil {
		aside := a.draw(a.scr.Slots[view.Aside])
		for _, text := range a.sending {
			aside = append(aside, stylepkg.Indent(a.st.Base.Dim.Render(stylepkg.Fit("↑ "+base.FirstLine(text), a.lay.Content())), stylepkg.Gutter))
		}
		if tight && len(aside) > 1 {
			aside = append(aside[:1:1], stylepkg.Indent(a.st.Base.Dim.Render(fmt.Sprintf("+%d more", len(aside)-1)), stylepkg.Gutter))
		}
		add(strings.Join(aside, "\n"))
	}
	_, list := a.dialog.(*dialogpkg.Selector)
	if a.dialog != nil {
		parts = append(parts, stylepkg.FitBlock(dialogpkg.RenderDialog(a.dialog, a.width, a.dialogRows), a.width))
	}
	if note := a.ownNote(); note != "" {
		add(stylepkg.Indent(a.st.Base.Muted.Render(stylepkg.Fit(note, a.lay.Content())), stylepkg.Gutter))
	}
	if !list {
		if a.dialog == nil {
			add(stylepkg.FitBlock(a.completerView(level), a.width))
			if !tight {
				add(a.attachmentView())
			}
		}
		parts = append(parts, a.rule(), stylepkg.FitBlock(a.ed.view(), a.width), a.plainRule())
	}
	foot := a.scr.Slots[view.Foot]
	if (tight || a.lay.Short) && len(foot) > 1 {
		foot = foot[:1]
	}
	add(strings.Join(a.draw(foot), "\n"))
	return parts
}

func (a *ui) ownNote() string {
	if a.exitArmed {
		return "press ctrl+c again to exit; what goes on goes on"
	}
	return a.note
}

// plainRule is the same for a width, so it is drawn once per width.
func (a *ui) plainRule() string {
	if a.ruleWidth != a.width || a.ruleText == "" {
		a.ruleText, a.ruleWidth = a.st.Rule.Dim.Render(strings.Repeat("─", max(a.width, 1))), a.width
	}
	return a.ruleText
}

// rule is the line above the composer, which says what goes on.
func (a *ui) rule() string {
	doing := a.doing()
	var labels []string
	frame, painted := "", ""
	status := ""
	now := time.Now()
	if doing.Kind == view.Status {
		frame = stylepkg.QuietFrame
		painted = a.st.Rule.Accent.Render(frame)
		switch doing.State {
		case view.Running:
			painted = stylepkg.ScanFrame(now, a.st)
			frame = ansi.Strip(painted)
			if a.width < stylepkg.MinWidth {
				frame = stylepkg.SpinnerFrame(now)
				painted = a.st.Rule.Accent.Render(frame)
			}
		case view.Quiet:
			frame = stylepkg.SpinnerFrame(now)
			painted = a.st.Rule.Accent.Render(frame)
		case view.Waiting:
			frame = stylepkg.WaitingFrame
			painted = a.st.Base.Warning.Render(frame)
		}
		status = doing.Label
		elapsed := ""
		if doing.Since > 0 {
			elapsed = fmt.Sprintf("%ds", max(time.Now().UnixMilli()-doing.Since, 0)/1000)
			status += " " + elapsed
		}
		keys := ""
		for _, action := range doing.Actions {
			keys += " · " + action.Key + " to " + action.Label
		}
		if doing.Detail != "" {
			labels = append(labels, status+" · "+doing.Detail+keys, status+" · "+doing.Detail)
		}
		labels = append(labels, status+keys, status, elapsed)
	}
	tag := ""
	if !a.follow {
		for _, want := range []string{" ↓ ctrl+end ", " ↓ "} {
			// The rule keeps a space after what grows before it, so the tag
			// counts the frame and that space too.
			if ansi.StringWidth("── "+frame+want+" ") <= a.width {
				tag = want
				break
			}
		}
	}
	tagW := ansi.StringWidth(tag)
	chosen := ""
	for _, label := range labels {
		if label != "" && ansi.StringWidth("── "+frame+" "+label+" ") <= a.width-tagW {
			chosen = label
			break
		}
	}
	if frame == "" && chosen == "" && tag == "" {
		return a.plainRule()
	}
	pad := max(a.width-ansi.StringWidth("── "+frame+map[bool]string{true: " "}[chosen != "" && frame != ""]+chosen)-1-tagW, 0)
	out := a.st.Rule.Dim.Render("── ") + painted
	if chosen != "" && frame != "" {
		out += " "
	}
	// The words of what goes on shimmer while it goes on; the rest is quiet.
	if doing.State == view.Running && status != "" && strings.HasPrefix(chosen, status) {
		out += stylepkg.Shimmer(status, now, a.st)
		chosen = chosen[len(status):]
	}
	return out + a.st.Rule.Dim.Render(chosen+" ") + a.st.Rule.Dim.Render(strings.Repeat("─", pad)) + a.st.Rule.Accent.Render(tag)
}
