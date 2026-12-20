// Package view is what the daemon and its frontends speak about: a screen
// made of components, the way a web page is made of elements.
//
// The daemon decides everything: what is on the screen, what can be done
// there, and what happens then. A frontend draws each component its own way
// and, when the user does something, sends back the action the component
// names, whose meaning it never knows. So a new feature that is made of these
// components reaches every frontend without a change to any of them.
//
// What a frontend does by itself is what would feel slow over a distance and
// means nothing to the daemon: editing text, moving a cursor, scrolling,
// filtering a list, folding a block, turning a spinner.
package view

import "time"

// Kind is what a node is, and so how it is drawn.
type Kind string

const (
	// Text is Spans, or Text in Tone, wrapped.
	Text Kind = "text"
	// Markdown is Text in Markdown.
	Markdown Kind = "markdown"
	// Code is Text as it is, in the language Lang.
	Code Kind = "code"
	// Diff is the change of a file: Label says which, Lines what.
	Diff Kind = "diff"
	// Block is a part of the conversation: a marker for its State, Label and
	// Detail in one line, and Children under it. It folds when Fold is set.
	Block Kind = "block"
	// Message is what the user said.
	Message Kind = "message"
	// Notice is a remark to the user in Tone.
	Notice Kind = "notice"
	// Rule is a line across with Label on it.
	Rule Kind = "rule"
	// Row is Children side by side, those with End at the other end. Those
	// that do not fit are left out, the last ones first.
	Row Kind = "row"
	// Image is Data, with Label for who cannot see it.
	Image Kind = "image"
	// Table is Columns and Rows.
	Table Kind = "table"
	// Chart is Points under each other, as bars.
	Chart Kind = "chart"
	// Spark is Points side by side, as they came over time.
	Spark Kind = "spark"
	// Meter is how full something is: Label, a bar filled to Fill, from 0
	// to 1, in Tone, Text beside it and Detail under it.
	Meter Kind = "meter"
	// Status says what goes on: Label, since Since, with a spinner while
	// State is Running.
	Status Kind = "status"
	// List is Options to pick one of, with Do.
	List Kind = "list"
	// Field asks for a line of text, sent with Do.
	Field Kind = "field"
	// Composer is where the user writes to the models.
	Composer Kind = "composer"
	// Emblem is endmin's mark with Children beside it, each frontend drawing
	// the mark its own way.
	Emblem Kind = "emblem"
)

// Tone is what a text means, for a frontend to pick a color.
type Tone string

const (
	Plain   Tone = ""
	Dim     Tone = "dim"
	Muted   Tone = "muted"
	Strong  Tone = "strong"
	Accent  Tone = "accent"
	Success Tone = "success"
	Warning Tone = "warning"
	Error   Tone = "error"
)

// State is how far something is.
type State string

const (
	Still   State = ""
	Running State = "running"
	Quiet   State = "quiet"   // running without a sign of life
	Waiting State = "waiting" // running, held up by a question to the user
	Done    State = "done"
	Failed  State = "failed"
)

// Span is a stretch of text in one tone.
type Span struct {
	Text string `json:"t"`
	Tone Tone   `json:"o,omitempty"`
}

// Line is a line of a Diff. Op is "+", "-", " ", or "~" for a gap.
type Line struct {
	Op   string `json:"op"`
	Old  int    `json:"old,omitempty"`
	New  int    `json:"new,omitempty"`
	Text string `json:"t,omitempty"`
}

// Option is one of a List.
type Option struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Detail string `json:"detail,omitempty"`
	Tag    string `json:"tag,omitempty"`
	// Doc explains the option while the cursor is on it.
	Doc string `json:"doc,omitempty"`
	// Search is found by a filter though it is not shown.
	Search string `json:"search,omitempty"`
	// Current marks what is in use.
	Current bool `json:"current,omitempty"`
	// Group heads the options that follow, up to the next that names one,
	// while nothing is searched for.
	Group string `json:"group,omitempty"`
}

// Action is something the user can do. A frontend offers it as a key, a
// button, or both, and sends Do back with what the user had then.
type Action struct {
	Do    string `json:"do"`
	Label string `json:"label,omitempty"`
	// Key is what to press for it, such as "ctrl+l" or "esc".
	Key string `json:"key,omitempty"`
	// Danger asks a frontend to make it stand apart.
	Danger bool `json:"danger,omitempty"`
}

// Own begins the Do of an action that a frontend carries out by itself.
const Own = "~"

const (
	// OwnFold folds or unfolds every node of a class, named after it.
	OwnFold = Own + "fold "
	// OwnEdit opens the composer's text in the user's editor.
	OwnEdit = Own + "edit"
	// OwnLeave closes the frontend.
	OwnLeave = Own + "leave"
)

// Point is a value of a Chart or Spark.
type Point struct {
	Label string  `json:"label,omitempty"`
	Value float64 `json:"v"`
	// Text is the value as it should read.
	Text string `json:"text,omitempty"`
}

// Column is a column of a Table.
type Column struct {
	Label string `json:"label"`
	Right bool   `json:"right,omitempty"`
}

// Cell is a cell of a Table.
type Cell struct {
	Text string `json:"t"`
	Tone Tone   `json:"o,omitempty"`
}

// Node is a component. Which fields count depends on Kind; those that do not
// are empty. ID names it within the screen, for a Patch to find; that of a
// child begins with its parent's and a slash.
type Node struct {
	ID   string `json:"id,omitempty"`
	Kind Kind   `json:"kind"`

	Text  string `json:"text,omitempty"`
	Tone  Tone   `json:"tone,omitempty"`
	Spans []Span `json:"spans,omitempty"`
	Lang  string `json:"lang,omitempty"`

	Label  string `json:"label,omitempty"`
	Detail string `json:"detail,omitempty"`
	// Marker stands in front, such as "●"; a frontend may draw State instead.
	Marker string `json:"marker,omitempty"`
	State  State  `json:"state,omitempty"`
	// Since is when it began, in milliseconds of the Unix time, for a
	// frontend to count; Took is how long it took in the end.
	Since int64 `json:"since,omitempty"`
	Took  int64 `json:"took,omitempty"`

	// Fold lets the user fold the node. Folded it shows Peek rows of its
	// children, the last ones with Tail. Class names what folds together.
	Fold   bool   `json:"fold,omitempty"`
	Folded bool   `json:"folded,omitempty"`
	Peek   int    `json:"peek,omitempty"`
	Tail   bool   `json:"tail,omitempty"`
	Class  string `json:"class,omitempty"`

	// End puts a child of a Row at its other end.
	End bool `json:"end,omitempty"`

	Children []Node   `json:"children,omitempty"`
	Lines    []Line   `json:"lines,omitempty"`
	Data     []byte   `json:"data,omitempty"`
	Columns  []Column `json:"columns,omitempty"`
	Rows     [][]Cell `json:"rows,omitempty"`
	Points   []Point  `json:"points,omitempty"`
	Fill     float64  `json:"fill,omitempty"`

	// Options, Filter and Numbered are a List's: whether typing filters it,
	// and whether number keys pick. Cursor is the option to begin at.
	Options  []Option `json:"options,omitempty"`
	Filter   bool     `json:"filter,omitempty"`
	Numbered bool     `json:"numbered,omitempty"`
	Cursor   string   `json:"cursor,omitempty"`
	// Empty shows when there is nothing to list.
	Empty string `json:"empty,omitempty"`

	// Value is what a Field or Composer begins with, Hint what it shows while
	// empty. A Secret is not shown while typed.
	Value  string `json:"value,omitempty"`
	Hint   string `json:"hint,omitempty"`
	Secret bool   `json:"secret,omitempty"`

	// URL is a page that belongs to the node, to open in the user's browser
	// or to copy. Open asks a frontend to open it at once, where it can.
	URL  string `json:"url,omitempty"`
	Open bool   `json:"open,omitempty"`

	// Do is sent when the node is picked from, sent or pressed.
	Do      string   `json:"do,omitempty"`
	Actions []Action `json:"actions,omitempty"`
}

// Label is the Class of a node that belongs to the one after it, such as the
// name of the model that says it.
const Label = "label"

// Slot is a place of the screen.
type Slot string

const (
	// Top is above the conversation and scrolls away with it.
	Top Slot = "top"
	// Log is the conversation, which grows at its end and scrolls.
	Log Slot = "log"
	// Aside is between the conversation and the composer: what is queued,
	// what workers do.
	Aside Slot = "aside"
	// Doing is the line that says what goes on.
	Doing Slot = "doing"
	// Write is the composer.
	Write Slot = "write"
	// Foot is the line at the bottom.
	Foot Slot = "foot"
	// Dialog is a question before everything else; empty when there is none.
	Dialog Slot = "dialog"
	// Page covers the screen while it has something.
	Page Slot = "page"
)

// Slots are all of them, from top to bottom.
var Slots = []Slot{Top, Log, Aside, Doing, Write, Foot, Dialog, Page}

// Op is what a Patch does.
type Op string

const (
	// Put replaces everything in Slot with Nodes.
	Put Op = "put"
	// Add puts Nodes at the end of Slot, or of the children of the node ID.
	Add Op = "add"
	// Swap replaces the node ID with Nodes[0].
	Swap Op = "swap"
	// Head is Swap that leaves the children.
	Head Op = "head"
	// Grow appends Text to that of the node ID.
	Grow Op = "grow"
	// Drop removes the node ID.
	Drop Op = "drop"
	// Keys replaces the actions that work anywhere on the screen.
	Keys Op = "keys"
	// Effect has the frontend do something outside the screen; see Do.
	Effect Op = "effect"
)

// What an Effect can ask for, in Do. Text has what it needs.
const (
	// Open opens a page in the user's browser.
	OpenPage = "open"
	// Copy puts Text in the user's clipboard.
	Copy = "copy"
	// Draft puts Text in the composer.
	Draft = "draft"
	// Title names the window.
	Title = "title"
	// Notify tells the user, who may be looking elsewhere, Text.
	Notify = "notify"
	// Save gives the user a file named ID with Text in it.
	Save = "save"
	// Mouse has a terminal take the mouse for itself, with Text "on", or
	// leave it to the user's.
	Mouse = "mouse"
	// Quit closes the frontend.
	Quit = "quit"
)

// Patch changes a screen.
type Patch struct {
	Op    Op       `json:"op"`
	Slot  Slot     `json:"slot,omitempty"`
	ID    string   `json:"id,omitempty"`
	Text  string   `json:"text,omitempty"`
	Do    string   `json:"do,omitempty"`
	Nodes []Node   `json:"nodes,omitempty"`
	Keys  []Action `json:"keys,omitempty"`
}

// File is something the user attached.
type File struct {
	Name string `json:"name"`
	// Label is what stands for it in the message, such as "[File #1: a.pdf]".
	Label string `json:"label,omitempty"`
	// Path is where it is, for a frontend on the daemon's machine; else Data
	// is what is in it.
	Path string `json:"path,omitempty"`
	Type string `json:"type,omitempty"`
	Data []byte `json:"data,omitempty"`
}

// Event is what the user did: an action the screen named, with the option
// the cursor was on or the text that was written.
type Event struct {
	Do    string `json:"do"`
	Value string `json:"value,omitempty"`
	// Query is what a List was filtered by.
	Query string `json:"query,omitempty"`
	Files []File `json:"files,omitempty"`
}

// What every screen takes besides the actions it names.
const (
	// Send is what was written in the composer; Later the same, for after
	// the work that goes on.
	Send  = "send"
	Later = "later"
	// Suggest asks for what completes Value, the text up to the cursor.
	Suggest = "suggest"
)

// Millis is a time as Since has it.
func Millis(at time.Time) int64 {
	if at.IsZero() {
		return 0
	}
	return at.UnixMilli()
}

// Begin is how a frontend wants its screen to begin; what it leaves empty is
// as the settings say.
type Begin struct {
	// ID is the frontend's name for the screen, by which it finds it again.
	ID string `json:"id"`
	// Run is the run it showed last, to go on with when the daemon no longer
	// has the screen.
	Run string `json:"run,omitempty"`

	Cwd      string   `json:"cwd,omitempty"`
	AddDirs  []string `json:"addDirs,omitempty"`
	Pin      string   `json:"pin,omitempty"`
	Effort   string   `json:"effort,omitempty"`
	Prompt   string   `json:"prompt,omitempty"`
	Continue bool     `json:"continue,omitempty"`
	Resume   bool     `json:"resume,omitempty"`
}
