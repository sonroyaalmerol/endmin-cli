package design

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// maxSVG is the largest file that is read.
const maxSVG = 4 << 20

// allowed are the elements a drawing needs. What can run, load or embed
// something is not among them.
var allowed = map[string]bool{
	"svg": true, "g": true, "defs": true, "symbol": true, "use": true, "title": true, "desc": true,
	"path": true, "rect": true, "circle": true, "ellipse": true, "line": true, "polyline": true, "polygon": true,
	"linearGradient": true, "radialGradient": true, "stop": true, "clipPath": true, "mask": true, "pattern": true,
	"text": true, "tspan": true, "textPath": true, "style": true, "marker": true,
	"filter": true, "feGaussianBlur": true, "feOffset": true, "feBlend": true, "feColorMatrix": true, "feComposite": true,
	"feFlood": true, "feMerge": true, "feMergeNode": true, "feDropShadow": true,
}

var (
	attributeRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9:-]*$`)
	// remote finds what a style or an attribute would load from elsewhere.
	remote  = regexp.MustCompile(`(?i)@import|url\(\s*['"]?\s*[^#'"\s)]|javascript:|expression\(`)
	spaces  = regexp.MustCompile(`\s+`)
	lengths = regexp.MustCompile(`^\s*([0-9]*\.?[0-9]+)\s*(px)?\s*$`)
)

// report is what sanitize found and did.
type report struct {
	Removed  []string
	Width    float64
	Height   float64
	Elements int
	Nodes    int
	Text     bool // it has text that needs a font
	Bytes    int
}

type element struct {
	name       string
	attributes []xml.Attr
	children   []any // *element or string
}

// sanitize rewrites an SVG so that it is safe to show and behaves at any size:
// nothing in it runs or loads, its viewBox starts at 0 0, it has a width and a
// height, and paths have two decimals.
func sanitize(data []byte) ([]byte, report, error) {
	var found report
	if len(data) > maxSVG {
		return nil, found, errors.New("the SVG is larger than 4 MB")
	}
	root, err := parse(data, &found)
	if err != nil {
		return nil, found, err
	}
	if err := frame(root, &found); err != nil {
		return nil, found, err
	}
	var out bytes.Buffer
	if err := root.write(&out, 0); err != nil {
		return nil, found, err
	}
	found.Bytes = out.Len()
	slices.Sort(found.Removed)
	found.Removed = slices.Compact(found.Removed)
	return out.Bytes(), found, nil
}

func parse(data []byte, found *report) (*element, error) {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	decoder.Strict = true
	// No entities but XML's own: others can blow up or load files.
	decoder.Entity = map[string]string{}
	var root *element
	var stack []*element
	skip := 0
	for {
		token, err := decoder.RawToken()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("it is not well-formed XML: %w", err)
		}
		switch t := token.(type) {
		case xml.StartElement:
			if skip > 0 {
				skip++
				continue
			}
			if t.Name.Space != "" && t.Name.Space != "svg" || !allowed[t.Name.Local] {
				found.Removed = append(found.Removed, "<"+strings.TrimPrefix(t.Name.Space+":"+t.Name.Local, ":")+">")
				skip = 1
				continue
			}
			if len(stack) == 0 && (root != nil || t.Name.Local != "svg") {
				return nil, errors.New("it does not have one <svg> element around everything")
			}
			e := &element{name: t.Name.Local, attributes: keep(t, found)}
			found.Elements++
			if e.name == "text" {
				found.Text = true
			}
			if len(stack) == 0 {
				root = e
			} else {
				parent := stack[len(stack)-1]
				parent.children = append(parent.children, e)
			}
			if stack = append(stack, e); len(stack) > 200 {
				return nil, errors.New("its elements are nested too deeply")
			}
		case xml.EndElement:
			if skip > 0 {
				skip--
				continue
			}
			if len(stack) == 0 || stack[len(stack)-1].name != t.Name.Local {
				return nil, fmt.Errorf("it is not well-formed XML: </%s> closes nothing", t.Name.Local)
			}
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if skip > 0 || len(stack) == 0 || len(bytes.TrimSpace(t)) == 0 {
				continue
			}
			e, text := stack[len(stack)-1], string(t)
			switch e.name {
			case "style":
				if remote.MatchString(text) {
					found.Removed = append(found.Removed, "a style that loads something")
					continue
				}
			case "text", "tspan", "textPath", "title", "desc":
			default:
				continue
			}
			e.children = append(e.children, text)
		}
	}
	if root == nil || len(stack) > 0 {
		return nil, errors.New("it has no complete <svg> element")
	}
	return root, nil
}

// keep are the attributes of an element that are safe, in their order.
func keep(t xml.StartElement, found *report) []xml.Attr {
	var out []xml.Attr
	for _, a := range t.Attr {
		name := strings.TrimPrefix(a.Name.Space+":"+a.Name.Local, ":")
		switch {
		case name == "xmlns" || a.Name.Space == "xmlns" || strings.HasPrefix(name, "xml:"):
			continue
		case a.Name.Space != "" && name != "xlink:href", !attributeRe.MatchString(name):
			found.Removed = append(found.Removed, a.Name.Space+": attributes")
			continue
		case strings.HasPrefix(strings.ToLower(name), "on"):
			found.Removed = append(found.Removed, name)
			continue
		case name == "href" || name == "xlink:href":
			if !strings.HasPrefix(a.Value, "#") {
				found.Removed = append(found.Removed, "a link to something else")
				continue
			}
			name = "href"
		case remote.MatchString(a.Value):
			found.Removed = append(found.Removed, "a "+name+" that loads something")
			continue
		case name == "d" && t.Name.Local == "path":
			if p, err := parsePath(a.Value); err == nil {
				a.Value = p.String()
				found.Nodes += p.nodes()
			}
		}
		out = append(out, xml.Attr{Name: xml.Name{Local: name}, Value: a.Value})
	}
	return out
}

func (e *element) get(name string) string {
	for _, a := range e.attributes {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

func (e *element) set(name, value string) {
	for i := range e.attributes {
		if e.attributes[i].Name.Local == name {
			e.attributes[i].Value = value
			return
		}
	}
	e.attributes = append(e.attributes, xml.Attr{Name: xml.Name{Local: name}, Value: value})
}

func (e *element) drop(names ...string) {
	e.attributes = slices.DeleteFunc(e.attributes, func(a xml.Attr) bool { return slices.Contains(names, a.Name.Local) })
}

// frame gives the drawing a viewBox from 0 0, and a size that follows it.
func frame(root *element, found *report) error {
	var view [4]float64
	if text := strings.TrimSpace(root.get("viewBox")); text != "" {
		fields := strings.Fields(strings.ReplaceAll(text, ",", " "))
		if len(fields) != 4 {
			return fmt.Errorf("its viewBox %q does not have four numbers", text)
		}
		for i, field := range fields {
			v, err := strconv.ParseFloat(field, 64)
			if err != nil {
				return fmt.Errorf("its viewBox %q does not have four numbers", text)
			}
			view[i] = v
		}
	} else {
		w, h := lengths.FindStringSubmatch(root.get("width")), lengths.FindStringSubmatch(root.get("height"))
		if w == nil || h == nil {
			return errors.New("it has neither a viewBox nor a width and height, so nobody knows how large the drawing is; add viewBox=\"0 0 W H\"")
		}
		for i, text := range []string{w[1], h[1]} {
			v, err := strconv.ParseFloat(text, 64)
			if err != nil {
				return err
			}
			view[i+2] = v
		}
		found.Removed = append(found.Removed, "a fixed size without a viewBox")
	}
	if view[2] <= 0 || view[3] <= 0 || view[2] > 1e6 || view[3] > 1e6 {
		return errors.New("its viewBox has no area")
	}
	if view[0] != 0 || view[1] != 0 {
		group := &element{name: "g", children: root.children}
		group.set("transform", "translate("+number(-view[0])+" "+number(-view[1])+")")
		root.children = []any{group}
	}
	found.Width, found.Height = view[2], view[3]
	root.drop("x", "y", "version", "baseProfile", "enable-background", "viewBox", "width", "height", "preserveAspectRatio")
	rest := root.attributes
	root.attributes = nil
	root.set("xmlns", "http://www.w3.org/2000/svg")
	root.set("width", number(view[2]))
	root.set("height", number(view[3]))
	root.set("viewBox", "0 0 "+number(view[2])+" "+number(view[3]))
	root.attributes = append(root.attributes, rest...)
	if root.get("role") == "" {
		root.set("role", "img")
	}
	return nil
}

func (e *element) write(out *bytes.Buffer, depth int) error {
	indent := strings.Repeat("  ", depth)
	text := func(s string) error { _, err := out.WriteString(s); return err }
	if err := text(indent + "<" + e.name); err != nil {
		return err
	}
	for _, a := range e.attributes {
		if err := text(" " + a.Name.Local + `="` + attributeEscape.Replace(spaces.ReplaceAllString(a.Value, " ")) + `"`); err != nil {
			return err
		}
	}
	if len(e.children) == 0 {
		return text("/>\n")
	}
	_, inline := e.children[0].(string)
	if inline || e.name == "text" {
		// Space matters within text, so it stays as it is.
		if err := text(">"); err != nil {
			return err
		}
		for _, child := range e.children {
			switch c := child.(type) {
			case string:
				if err := text(textEscape.Replace(c)); err != nil {
					return err
				}
			case *element:
				var inner bytes.Buffer
				if err := c.write(&inner, 0); err != nil {
					return err
				}
				if err := text(strings.TrimSuffix(inner.String(), "\n")); err != nil {
					return err
				}
			}
		}
		return text("</" + e.name + ">\n")
	}
	if err := text(">\n"); err != nil {
		return err
	}
	for _, child := range e.children {
		if c, ok := child.(*element); ok {
			if err := c.write(out, depth+1); err != nil {
				return err
			}
		}
	}
	return text(indent + "</" + e.name + ">\n")
}

var (
	attributeEscape = strings.NewReplacer("&", "&amp;", "<", "&lt;", `"`, "&quot;")
	textEscape      = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
)
