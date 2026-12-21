package web

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"fmt"
	"html"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

// markdown leaves out raw HTML and links that run something.
var markdown = goldmark.New(goldmark.WithExtensions(extension.GFM))

// page writes HTML.
type page struct{ strings.Builder }

func (p *page) put(parts ...string) {
	for _, part := range parts {
		if _, err := p.WriteString(part); err != nil {
			panic(err) // it never fails
		}
	}
}

func (p *page) text(text string) { p.put(html.EscapeString(text)) }

// tag opens an element with attributes given as names and values; an empty
// value leaves the attribute out, and "-" has it without one.
func tag(name string, attrs ...string) string {
	out := "<" + name
	for i := 0; i+1 < len(attrs); i += 2 {
		switch attrs[i+1] {
		case "":
		case "-":
			out += " " + attrs[i]
		default:
			out += " " + attrs[i] + `="` + html.EscapeString(attrs[i+1]) + `"`
		}
	}
	return out + ">"
}

func yes(on bool) string {
	if on {
		return "-"
	}
	return ""
}

// fragments are the parts of the page that patches change, each in a
// template that says where it goes. find is a part as it is now, which may be
// ahead of the patches: then the next ones change nothing more.
func fragments(patches []view.Patch, find func(id string) *view.Node) string {
	var p page
	// A part that changes is sent once, whole, however often it did.
	var changed []string
	for _, patch := range patches {
		whole, _, _ := strings.Cut(patch.ID, "/")
		switch {
		case patch.Op == view.Put, patch.Op == view.Add && patch.ID == "":
			p.put(tag("template", "data-op", string(patch.Op), "data-slot", string(patch.Slot)))
			for _, node := range patch.Nodes {
				p.node(node)
			}
			p.put("</template>")
		case patch.Op == view.Keys:
			p.put(tag("template", "data-op", "keys"))
			p.actions(patch.Keys)
			p.put("</template>")
		case patch.Op == view.Effect:
			p.put(tag("template", "data-op", "effect", "data-do", patch.Do, "data-id", patch.ID))
			p.text(patch.Text)
			p.put("</template>")
		case patch.Op == view.Drop && whole == patch.ID:
			p.put(tag("template", "data-op", "drop", "data-id", patch.ID), "</template>")
		case !slices.Contains(changed, whole):
			changed = append(changed, whole)
		}
	}
	for _, id := range changed {
		if node := find(id); node != nil {
			p.put(tag("template", "data-op", "swap", "data-id", id))
			p.node(*node)
			p.put("</template>")
		}
	}
	return p.String()
}

func (p *page) actions(actions []view.Action) {
	for _, action := range actions {
		class := "action"
		if action.Danger {
			class += " danger"
		}
		p.put(tag("button", "type", "button", "class", class, "data-do", action.Do, "data-key", action.Key, "title", action.Key, "hidden", yes(action.Label == "")))
		p.text(action.Label)
		p.put("</button>")
	}
}

func (p *page) spans(node view.Node) {
	if len(node.Spans) == 0 {
		p.text(node.Text)
		return
	}
	for _, span := range node.Spans {
		p.put(tag("span", "class", tone(span.Tone)))
		p.text(span.Text)
		p.put("</span>")
	}
}

func tone(t view.Tone) string {
	if t == view.Plain {
		return ""
	}
	return "tone-" + string(t)
}

func class(names ...string) string {
	return strings.Join(strings.Fields(strings.Join(names, " ")), " ")
}

// visorSVG is endmin's mark: a helm with a slit visor and two fins.
const visorSVG = `<svg viewBox="0 0 96 64" aria-hidden="true">` +
	`<path class="fin" d="M6 4h8v10H6zM82 4h8v10h-8z"/>` +
	`<path class="shell" d="M6 14h84v6l-6 6H12l-6-6zM6 26h10v20H6zM80 26h10v20H80zM10 46h76l-10 12H20z"/>` +
	`<rect class="visor" x="22" y="33" width="52" height="5" rx="1"/>` +
	`<rect class="glint" x="22" y="33" width="10" height="5" rx="1"/>` +
	`</svg>`

// node draws any component; one it does not know as the text in it.
func (p *page) node(node view.Node) {
	switch node.Kind {
	case view.Markdown:
		p.put(tag("div", "id", node.ID, "class", "markdown"))
		var out bytes.Buffer
		if err := markdown.Convert([]byte(node.Text), &out); err != nil {
			p.text(node.Text)
		} else {
			p.put(strings.ReplaceAll(out.String(), "<a href=", `<a target="_blank" rel="noopener noreferrer" href=`))
		}
		p.put("</div>")
	case view.Message:
		p.put(tag("div", "id", node.ID, "class", "message"))
		p.text(node.Text)
		p.put("</div>")
	case view.Notice:
		p.put(tag("p", "id", node.ID, "class", class("notice", tone(node.Tone)), "role", "status"))
		p.text(node.Text)
		p.put("</p>")
	case view.Rule:
		p.put(tag("h2", "id", node.ID, "class", "rule"))
		p.text(node.Label)
		if node.Detail != "" {
			p.put(" <small>")
			p.text(node.Detail)
			p.put("</small>")
		}
		p.put("</h2>")
	case view.Code:
		p.put(tag("pre", "id", node.ID, "class", class("code", tone(node.Tone))))
		p.text(node.Text)
		p.put("</pre>")
	case view.Diff:
		p.diff(node)
	case view.Block:
		p.block(node)
	case view.Row:
		p.put(tag("div", "id", node.ID, "class", "row"))
		for _, child := range node.Children {
			class := "cell"
			if child.End {
				class += " end"
			}
			p.put(tag("span", "class", class))
			p.node(child)
			p.put("</span>")
		}
		p.put("</div>")
	case view.Image:
		p.put(tag("figure", "id", node.ID), tag("img", "alt", node.Label, "src", "data:"+node.Lang+";base64,"+base64.StdEncoding.EncodeToString(node.Data)), "<figcaption>")
		p.text(node.Label)
		p.put("</figcaption></figure>")
	case view.Table:
		p.table(node)
	case view.Chart, view.Spark:
		p.chart(node)
	case view.Meter:
		p.meter(node)
	case view.Status:
		p.put(tag("div", "id", node.ID, "class", class("status", string(node.State)), "role", "status"), `<span class="spinner" aria-hidden="true"></span><span>`)
		p.text(node.Label)
		p.put("</span>")
		p.since(node)
		if node.Detail != "" {
			p.put(`<span class="tone-dim">`)
			p.text(node.Detail)
			p.put("</span>")
		}
		p.actions(node.Actions)
		p.put("</div>")
	case view.Emblem:
		p.put(tag("div", "id", node.ID, "class", "emblem"), visorSVG, "<div>")
		for _, child := range node.Children {
			p.node(child)
		}
		p.put("</div></div>")
	case view.List:
		p.list(node)
	case view.Field:
		p.field(node)
	case view.Composer:
		p.put(tag("div", "class", "composer-options", "data-hint", node.Hint, "data-do", node.Do))
		for _, option := range node.Options {
			p.option(option, "")
		}
		p.put("</div>")
		for _, child := range node.Children {
			p.put(tag("div", "class", "composer-files", "data-query", child.Value))
			for _, option := range child.Options {
				p.option(option, "")
			}
			p.put("</div>")
		}
	default:
		if node.Marker != "" {
			p.marked(node)
			return
		}
		p.plain(node)
	}
}

// marked is text behind a marker that says how far it is.
func (p *page) marked(node view.Node) {
	p.put(tag("div", "id", node.ID, "class", class("marked", string(node.State), tone(node.Tone))), `<span class="mark" aria-hidden="true">`)
	p.text(node.Marker)
	p.put("</span><span>")
	p.spans(node)
	p.put("</span></div>")
}

// plain is the text in a node, a button when it does something.
func (p *page) plain(node view.Node) {
	name, do := "span", ""
	if node.Do != "" {
		name, do = "button", node.Do
	}
	p.put(tag(name, "id", node.ID, "class", class("text", tone(node.Tone), map[bool]string{true: "label"}[node.Class == view.Label]), "data-do", do))
	if node.Text == "" && len(node.Spans) == 0 {
		p.text(node.Label)
	}
	p.spans(node)
	p.put("</" + name + ">")
}

func (p *page) since(node view.Node) {
	if node.Since > 0 {
		p.put(tag("time", "data-since", strconv.FormatInt(node.Since, 10)), "</time>")
	} else if node.Took > 0 {
		p.put(tag("time"), (time.Duration(node.Took) * time.Millisecond).Round(100*time.Millisecond).String(), "</time>")
	}
}

func (p *page) block(node view.Node) {
	if !node.Fold {
		// A part of a page: a heading, and what is under it.
		p.put(tag("section", "id", node.ID), "<h3>")
		p.text(node.Label)
		if node.Detail != "" {
			p.put(" <small>")
			p.text(node.Detail)
			p.put("</small>")
		}
		p.put("</h3>")
		p.children(node.Children)
		p.put(`<div class="actions">`)
		p.actions(node.Actions)
		p.put("</div></section>")
		return
	}
	// A block that ended is folded over what it came to, and one that did
	// not shows its last steps.
	p.put(tag("details", "id", node.ID, "class", class("block", string(node.State)), "data-class", node.Class, "open", yes(!node.Folded)), `<summary><span class="mark" aria-hidden="true">`)
	p.text(node.Marker)
	p.put("</span><b>")
	p.text(node.Label)
	p.put("</b>")
	if node.Detail != "" {
		p.put(` <span class="detail">`)
		p.text(node.Detail)
		p.put("</span>")
	}
	p.since(node)
	p.put("</summary>")
	if node.Text != "" {
		p.put(tag("div", "class", class("body", tone(node.Tone))))
		p.text(node.Text)
		p.put("</div>")
	}
	if len(node.Children) > 0 {
		p.put(`<div class="body">`)
		p.children(node.Children)
		p.put("</div>")
	}
	p.put("</details>")
	if node.Peek > 0 && len(node.Children) > 0 {
		class := "peek"
		if node.Tail {
			class += " tail"
		}
		p.put(tag("div", "class", class, "data-for", node.ID, "aria-hidden", "true"))
		p.peek(node)
		p.put("</div>")
	}
}

// peek is what shows of a folded block: the first lines, or the last steps.
func (p *page) peek(node view.Node) {
	children := node.Children
	if node.Tail {
		for _, child := range children[max(len(children)-3, 0):] {
			p.put("<div>")
			p.text(strings.TrimSpace(child.Label + " " + child.Detail + " " + base.FirstLine(child.Text)))
			p.put("</div>")
		}
		return
	}
	first := children[0]
	if first.Kind == view.Diff {
		first.Lines = first.Lines[:min(len(first.Lines), node.Peek)]
		first.ID = ""
		p.diff(first)
		return
	}
	lines := strings.SplitN(first.Text, "\n", node.Peek+1)
	more := len(lines) > node.Peek
	p.put(tag("pre", "class", class("code", tone(first.Tone))))
	p.text(strings.Join(lines[:min(len(lines), node.Peek)], "\n"))
	if more {
		p.put("\n…")
	}
	p.put("</pre>")
}

func (p *page) children(nodes []view.Node) {
	for _, node := range nodes {
		p.node(node)
	}
}

func (p *page) diff(node view.Node) {
	p.put(tag("figure", "id", node.ID, "class", "diff"), "<figcaption>")
	p.text(node.Label)
	p.put("</figcaption><table>")
	for _, line := range node.Lines {
		kind, number := "same", line.New
		switch line.Op {
		case "+":
			kind = "added"
		case "-":
			kind, number = "removed", line.Old
		case "~":
			p.put(`<tr class="gap"><td>⋮</td><td></td></tr>`)
			continue
		}
		p.put(tag("tr", "class", kind), "<td>", strconv.Itoa(number), "</td><td>")
		p.text(line.Op + line.Text)
		p.put("</td></tr>")
	}
	p.put("</table></figure>")
}

func (p *page) table(node view.Node) {
	p.put(tag("table", "id", node.ID, "class", "table"))
	if node.Label != "" {
		p.put("<caption>")
		p.text(node.Label)
		p.put("</caption>")
	}
	if len(node.Columns) > 0 {
		p.put("<thead><tr>")
		for _, column := range node.Columns {
			p.put("<th>")
			p.text(column.Label)
			p.put("</th>")
		}
		p.put("</tr></thead>")
	}
	for _, row := range node.Rows {
		p.put("<tr>")
		for _, cell := range row {
			p.put(tag("td", "class", tone(cell.Tone)))
			p.text(cell.Text)
			p.put("</td>")
		}
		p.put("</tr>")
	}
	p.put("</table>")
}

// chart is an SVG, as styles in the page itself are not allowed.
func (p *page) chart(node view.Node) {
	most := 0.0
	for _, point := range node.Points {
		most = max(most, point.Value)
	}
	if most == 0 {
		most = 1
	}
	if node.Kind == view.Chart {
		p.put(tag("table", "id", node.ID, "class", "bars"))
		for _, point := range node.Points {
			p.put("<tr><th>")
			p.text(point.Label)
			p.put(`</th><td><svg viewBox="0 0 100 10" preserveAspectRatio="none" aria-hidden="true"><rect width="`, fmt.Sprintf("%.2f", point.Value/most*100), `" height="10"/></svg></td><td>`)
			p.text(point.Text)
			p.put("</td></tr>")
		}
		p.put("</table>")
		return
	}
	p.put(tag("svg", "id", node.ID, "class", "spark", "viewBox", fmt.Sprintf("0 0 %d 40", max(len(node.Points)*4, 1)), "preserveAspectRatio", "none", "role", "img"))
	for i, point := range node.Points {
		height := point.Value / most * 40
		p.put(fmt.Sprintf(`<rect x="%d" y="%.2f" width="3" height="%.2f"><title>`, i*4, 40-height, height))
		p.text(point.Text)
		p.put("</title></rect>")
	}
	p.put("</svg>")
}

// meter is a bar on a track, filled to the node's share.
func (p *page) meter(node view.Node) {
	p.put(tag("div", "id", node.ID, "class", class("meter", "tone-"+cmp.Or(string(node.Tone), "accent"))), `<span class="label">`)
	p.text(node.Label)
	p.put(`</span><svg viewBox="0 0 100 10" preserveAspectRatio="none" aria-hidden="true"><rect class="track" width="100" height="10"/><rect width="`, fmt.Sprintf("%.2f", min(max(node.Fill, 0), 1)*100), `" height="10"/></svg><span>`)
	p.text(node.Text)
	p.put("</span>")
	if node.Detail != "" {
		p.put(`<span class="detail tone-dim">`)
		p.text(node.Detail)
		p.put("</span>")
	}
	p.put("</div>")
}

func (p *page) option(option view.Option, cursor string) {
	p.put(tag("li", "role", "option", "data-id", option.ID, "data-find", strings.ToLower(option.Label+" "+option.Search), "data-group", option.Group, "aria-selected", map[bool]string{true: "true"}[option.ID == cursor && cursor != ""]))
	if option.Current {
		p.put(`<span class="tone-success">✓</span> `)
	}
	p.put("<b>")
	p.text(option.Label)
	p.put("</b>")
	if option.Detail != "" {
		p.put(` <span class="tone-dim">`)
		p.text(option.Detail)
		p.put("</span>")
	}
	if option.Tag != "" {
		p.put(` <span class="tone-muted">`)
		p.text(option.Tag)
		p.put("</span>")
	}
	if option.Doc != "" {
		p.put(`<small>`)
		p.text(option.Doc)
		p.put("</small>")
	}
	p.put("</li>")
}

func (p *page) list(node view.Node) {
	p.put(tag("div", "id", node.ID, "class", "list", "data-do", node.Do, "data-numbered", yes(node.Numbered)))
	p.heading(node)
	if node.Filter {
		p.put(tag("input", "type", "search", "class", "filter", "placeholder", "Type to search", "aria-label", "Search", "value", node.Value, "autocomplete", "off"))
	}
	if len(node.Options) == 0 && node.Empty != "" {
		p.put(`<p class="tone-muted">`)
		p.text(node.Empty)
		p.put("</p>")
	}
	p.put(`<ul role="listbox">`)
	for _, option := range node.Options {
		p.option(option, node.Cursor)
	}
	p.put(`</ul><div class="actions">`)
	p.actions(node.Actions)
	p.put("</div></div>")
}

func (p *page) heading(node view.Node) {
	p.put("<h2>")
	p.text(node.Label)
	p.put("</h2>")
	if node.Kind == view.List && node.Detail != "" {
		p.put(`<p class="tone-dim">`)
		p.text(node.Detail)
		p.put("</p>")
	}
	if node.Text != "" {
		p.put(`<p class="question">`)
		p.text(node.Text)
		p.put("</p>")
	}
}

func webPage(link string) bool {
	return strings.HasPrefix(link, "https://") || strings.HasPrefix(link, "http://")
}

func (p *page) field(node view.Node) {
	p.put(tag("form", "id", node.ID, "class", "field", "data-do", node.Do, "data-open", map[bool]string{true: node.URL}[node.Open && webPage(node.URL)], "autocomplete", "off"))
	p.heading(node)
	if node.Detail != "" {
		p.put(`<p><output class="big">`)
		p.text(node.Detail)
		p.put("</output> ", tag("button", "type", "button", "data-copy", node.Detail), "Copy</button></p>")
	}
	if webPage(node.URL) {
		p.put("<p>", tag("a", "href", node.URL, "target", "_blank", "rel", "noopener noreferrer", "class", "link"), "Open the page</a></p>")
	}
	for _, child := range node.Children {
		p.node(child)
	}
	kind := "text"
	if node.Secret {
		kind = "password"
	}
	if node.Lang != "" {
		p.put(tag("textarea", "name", "value", "rows", "8", "aria-label", node.Label))
		p.text(node.Value)
		p.put("</textarea>")
	} else {
		p.put(tag("input", "name", "value", "type", kind, "value", node.Value, "placeholder", node.Hint, "aria-label", node.Label, "autocomplete", "off"))
	}
	p.put(`<div class="actions"><button class="primary">Send</button>`)
	p.actions(node.Actions)
	p.put("</div></form>")
}
