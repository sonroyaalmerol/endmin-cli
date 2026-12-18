package cloudflare

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// maxDepth bounds how far references are followed.
const maxDepth = 12

// schema is the part of JSON Schema that the API's description uses and that
// says what a request may hold.
type schema struct {
	Ref         string                     `json:"$ref"`
	Type        any                        `json:"type"`
	Title       string                     `json:"title"`
	Description string                     `json:"description"`
	Properties  map[string]json.RawMessage `json:"properties"`
	Required    []string                   `json:"required"`
	Items       json.RawMessage            `json:"items"`
	Enum        []any                      `json:"enum"`
	AllOf       []json.RawMessage          `json:"allOf"`
	AnyOf       []json.RawMessage          `json:"anyOf"`
	OneOf       []json.RawMessage          `json:"oneOf"`
	Additional  json.RawMessage            `json:"additionalProperties"`
	ReadOnly    bool                       `json:"readOnly"`
	Nullable    bool                       `json:"nullable"`
	Default     any                        `json:"default"`
}

func (c *Catalog) read(raw json.RawMessage) (schema, bool) {
	var s schema
	for range maxDepth {
		s = schema{}
		if len(raw) == 0 || json.Unmarshal(raw, &s) != nil {
			return schema{}, false
		}
		name, ok := strings.CutPrefix(s.Ref, "#/components/schemas/")
		if !ok {
			return s, s.Ref == ""
		}
		raw = c.schemas[name]
	}
	return schema{}, false
}

// fields are the fields an object may have by any of its forms. open says
// that it may have others.
func (c *Catalog) fields(raw json.RawMessage, depth int) (all map[string]json.RawMessage, open bool) {
	all = map[string]json.RawMessage{}
	s, ok := c.read(raw)
	if !ok || depth > maxDepth {
		return all, true
	}
	maps.Copy(all, s.Properties)
	if len(s.Additional) > 0 && string(s.Additional) != "false" {
		open = true
	}
	for _, part := range slices.Concat(s.AllOf, s.AnyOf, s.OneOf) {
		more, others := c.fields(part, depth+1)
		for name, field := range more {
			all[name] = either(all[name], field)
		}
		open = open || others && len(more) > 0
	}
	return all, open || len(all) == 0
}

// either is a schema for a field that differs between the forms of an object.
func either(a, b json.RawMessage) json.RawMessage {
	if len(a) == 0 || bytes.Equal(a, b) {
		return b
	}
	out, err := json.Marshal(map[string][]json.RawMessage{"anyOf": {a, b}})
	if err != nil {
		return a
	}
	return out
}

// enum are the values a field can have by any of its forms; none for any.
// With told it gives those that are told of, even if a form has no list.
func (c *Catalog) enum(raw json.RawMessage, told bool, depth int) []any {
	s, ok := c.read(raw)
	if !ok || depth > maxDepth {
		return nil
	}
	all := slices.Clone(s.Enum)
	for _, form := range slices.Concat(s.AnyOf, s.OneOf) {
		more := c.enum(form, told, depth+1)
		if len(more) == 0 && !told {
			return nil
		}
		for _, one := range more {
			if !slices.Contains(all, one) {
				all = append(all, one)
			}
		}
	}
	return all
}

// types are the types a schema allows; none for any.
func (s schema) types() []string {
	var out []string
	switch t := s.Type.(type) {
	case string:
		out = []string{t}
	case []any:
		for _, one := range t {
			if name, ok := one.(string); ok {
				out = append(out, name)
			}
		}
	}
	return out
}

func typeOf(value any) string {
	switch v := value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case json.Number:
		if strings.ContainsAny(v.String(), ".eE") {
			return "number"
		}
		return "integer"
	case []any:
		return "array"
	}
	return "object"
}

// filledIn says that a value is only known once the step runs, or that it is
// a secret.
func filledIn(value any) bool {
	text, ok := value.(string)
	return ok && strings.Contains(text, "{{")
}

// wrong lists what of value the schema does not allow. partial says not to
// ask for what is missing: in a PATCH it stays as it is, and further down the
// description asks for more than the API does.
func (c *Catalog) wrong(at string, raw json.RawMessage, value any, partial bool, depth int) []string {
	s, ok := c.read(raw)
	if !ok || depth > maxDepth || filledIn(value) {
		return nil
	}
	var found []string
	is := typeOf(value)
	if want := s.types(); len(want) > 0 && !slices.Contains(want, is) && !(is == "integer" && slices.Contains(want, "number")) && !(is == "null" && s.Nullable) {
		return []string{fmt.Sprintf("%s is %s and has to be %s", at, is, strings.Join(want, " or "))}
	}
	if len(s.Enum) > 0 && !allows(s.Enum, value) {
		found = append(found, fmt.Sprintf("%s is %v and has to be one of %s", at, value, choices(s.Enum)))
	}
	for _, part := range s.AllOf {
		found = append(found, c.wrong(at, part, value, partial, depth+1)...)
	}
	if object, ok := value.(map[string]any); ok && len(s.AnyOf)+len(s.OneOf) > 0 {
		fields, _ := c.fields(raw, 0)
		for _, name := range slices.Sorted(maps.Keys(object)) {
			if enum := c.enum(fields[name], false, 0); len(enum) > 0 && !filledIn(object[name]) && !allows(enum, object[name]) {
				// No form has it, so it is no use to say what one of them has.
				return []string{fmt.Sprintf("%s.%s is %v and has to be one of %s", at, name, object[name], choices(enum))}
			}
		}
	}
	for _, forms := range [][]json.RawMessage{s.AnyOf, s.OneOf} {
		// The form that fits best says what is wrong.
		var least []string
		for i, form := range forms {
			problems := c.wrong(at, form, value, partial, depth+1)
			if i == 0 || len(problems) < len(least) {
				least = problems
			}
		}
		found = append(found, least...)
	}
	switch v := value.(type) {
	case map[string]any:
		for _, name := range s.Required {
			if _, have := v[name]; have || partial {
				continue
			}
			if field, ok := c.read(s.Properties[name]); ok && field.ReadOnly {
				continue
			}
			found = append(found, fmt.Sprintf("%s needs %s", at, name))
		}
		for _, name := range slices.Sorted(maps.Keys(v)) {
			if field, ok := s.Properties[name]; ok {
				found = append(found, c.wrong(at+"."+name, field, v[name], true, depth+1)...)
			}
		}
	case []any:
		for i, one := range v {
			if len(s.Items) > 0 {
				found = append(found, c.wrong(fmt.Sprintf("%s[%d]", at, i), s.Items, one, true, depth+1)...)
			}
		}
	}
	return found
}

// unknown lists the fields of value that no form of the schema has.
func (c *Catalog) unknown(at string, raw json.RawMessage, value any, depth int) []string {
	if depth > maxDepth {
		return nil
	}
	var found []string
	switch v := value.(type) {
	case map[string]any:
		fields, open := c.fields(raw, 0)
		for _, name := range slices.Sorted(maps.Keys(v)) {
			field, ok := fields[name]
			switch {
			case ok:
				found = append(found, c.unknown(at+"."+name, field, v[name], depth+1)...)
			case !open:
				found = append(found, fmt.Sprintf("%s has no field %s; it has %s", at, name, strings.Join(slices.Sorted(maps.Keys(fields)), ", ")))
			}
		}
	case []any:
		s, ok := c.read(raw)
		for i, one := range v {
			if ok && len(s.Items) > 0 {
				found = append(found, c.unknown(fmt.Sprintf("%s[%d]", at, i), s.Items, one, depth+1)...)
			}
		}
	}
	return found
}

func allows(enum []any, value any) bool {
	return slices.ContainsFunc(enum, func(one any) bool { return fmt.Sprint(one) == fmt.Sprint(value) })
}

func choices(enum []any) string {
	const most = 25
	out := make([]string, 0, min(len(enum), most))
	for _, one := range enum[:min(len(enum), most)] {
		out = append(out, fmt.Sprint(one))
	}
	text := strings.Join(out, ", ")
	if len(enum) > most {
		text += fmt.Sprintf(" and %d more", len(enum)-most)
	}
	return text
}

func decode(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, fmt.Errorf("there is more after the JSON value")
	}
	return value, nil
}

// Describe says how a call is made.
func (c *Catalog) Describe(call *Call) string {
	var b base.TextBuffer
	b.Addf("%s: %s\n", call.Name(), call.Summary)
	if call.Deprecated {
		b.Add("Deprecated; look for a newer call.\n")
	}
	if text := strings.TrimSpace(call.Description); text != "" && text != call.Summary {
		b.Add(base.Clip(text, 900) + "\n")
	}
	if len(call.Permissions) > 0 {
		b.Addf("The token needs one of: %s\n", strings.Join(call.Permissions, ", "))
	}
	for _, p := range call.Params {
		if p.Name == "" || p.In != "path" && p.In != "query" {
			continue
		}
		need := ""
		if p.Required && p.In != "path" {
			need = ", required"
		}
		b.Addf("%s %s%s%s\n", p.In, p.Name, need, c.about(p.Schema, p.Description))
	}
	switch {
	case len(call.Body) > 0:
		b.Add("JSON body:\n")
		c.describeFields(&b, call.Body, "  ", 0)
	case call.OtherBody != "":
		b.Addf("Its body is %s, which plans cannot send.\n", call.OtherBody)
	}
	return b.String()
}

func (c *Catalog) describeFields(b *base.TextBuffer, raw json.RawMessage, indent string, depth int) {
	const most = 60
	if s, ok := c.read(raw); ok && len(s.Items) > 0 {
		b.Add(indent + "a list of:\n")
		raw = s.Items
	}
	fields, _ := c.fields(raw, 0)
	required := c.required(raw, 0)
	names := slices.SortedFunc(maps.Keys(fields), func(a, b string) int {
		if required[a] != required[b] {
			if required[a] {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	for _, name := range names[:min(len(names), most)] {
		field, _ := c.read(fields[name])
		if field.ReadOnly {
			continue
		}
		need := ""
		if required[name] {
			need = ", required"
		}
		b.Add(indent + name + need + c.about(fields[name], "") + "\n")
		inner := fields[name]
		if len(field.Items) > 0 {
			inner = field.Items
		}
		if nested, _ := c.fields(inner, 0); depth < 1 && len(nested) > 0 {
			c.describeFields(b, inner, indent+"  ", depth+1)
		}
	}
	if rest := len(names) - most; rest > 0 {
		b.Addf("%sand %d more fields\n", indent, rest)
	}
}

// required are the fields every form needs.
func (c *Catalog) required(raw json.RawMessage, depth int) map[string]bool {
	out := map[string]bool{}
	s, ok := c.read(raw)
	if !ok || depth > maxDepth {
		return out
	}
	for _, name := range s.Required {
		out[name] = true
	}
	for _, part := range s.AllOf {
		maps.Copy(out, c.required(part, depth+1))
	}
	for _, forms := range [][]json.RawMessage{s.AnyOf, s.OneOf} {
		count := map[string]int{}
		for _, form := range forms {
			for name := range c.required(form, depth+1) {
				count[name]++
			}
		}
		for name, n := range count {
			if n == len(forms) {
				out[name] = true
			}
		}
	}
	return out
}

func (c *Catalog) about(raw json.RawMessage, text string) string {
	s, _ := c.read(raw)
	out := ""
	if len(s.Enum) == 0 {
		s.Enum = c.enum(raw, true, 0)
	}
	for form := range slices.Values(slices.Concat(s.AnyOf, s.OneOf)) {
		if f, ok := c.read(form); ok && len(s.types()) == 0 {
			s.Type, s.Description = f.Type, strings.TrimSpace(s.Description+" "+f.Description)
		}
	}
	if types := s.types(); len(types) > 0 {
		out += " (" + strings.Join(types, " or ") + ")"
	}
	if len(s.Enum) > 0 {
		out += " one of " + choices(s.Enum)
	}
	if text == "" {
		text = s.Description
	}
	if text = strings.Join(strings.Fields(text), " "); text != "" {
		out += ": " + base.Clip(text, 160)
	}
	return out
}
