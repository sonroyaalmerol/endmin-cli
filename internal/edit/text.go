package edit

import (
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"
)

// synonyms are names models use for the same argument. A name is taken for an
// argument of its group only when the tool has exactly one of the group.
var synonyms = [][]string{
	{"path", "file", "filepath", "filename", "file_path", "file_name", "target_file", "files", "paths", "dir", "directory"},
	{"symbols", "symbol", "name", "names", "identifier", "identifiers"},
	{"pattern", "query", "regex", "search", "q"},
	{"command", "cmd", "script"},
	{"content", "contents", "text", "body"},
	{"start_line", "startline", "line_start", "from_line", "offset", "start"},
	{"end_line", "endline", "line_end", "to_line", "end"},
	{"limit", "max", "max_results", "count", "n"},
	{"url", "uri", "link"},
	{"prompt", "task", "instructions"},
}

// labels are the keys of an object that name it, for a list of strings
// given as objects.
var labels = []string{"label", "value", "name", "title", "text", "option"}

// property is what a tool's schema says of one argument.
type property struct {
	Type    any      `json:"type"`
	Minimum *float64 `json:"minimum"`
	Maximum *float64 `json:"maximum"`
	Items   *struct {
		Type       any                 `json:"type"`
		Properties map[string]property `json:"properties"`
	} `json:"items"`
}

type schema struct {
	Properties map[string]property `json:"properties"`
}

// schemas are the parsed schemas of tools, by the schema's bytes: a tool's
// schema stays the same, so it is parsed once.
var (
	schemas sync.Map
	stored  atomic.Int32
)

// maxSchemas bounds the cache, for tools whose schema is made anew.
const maxSchemas = 4096

func parsed(toolSchema json.RawMessage) *schema {
	if len(toolSchema) == 0 {
		return nil
	}
	key := unsafe.SliceData(toolSchema)
	if s, ok := schemas.Load(key); ok {
		return s.(*schema)
	}
	s := &schema{}
	if json.Unmarshal(toolSchema, s) != nil || len(s.Properties) == 0 {
		s = nil
	}
	if stored.Add(1) <= maxSchemas {
		schemas.Store(key, s)
	}
	return s
}

// Fit returns args made to fit a tool's JSON schema: arguments under another
// common name take the schema's name, and values take its types where the
// meaning is plain and the nearest number its range allows. Arguments that already fit come back as they were.
func Fit(args, toolSchema json.RawMessage) json.RawMessage {
	s := parsed(toolSchema)
	if s == nil {
		return args
	}
	var given map[string]json.RawMessage
	if json.Unmarshal(args, &given) != nil {
		return args
	}
	if !fitObject(given, s.Properties) {
		return args
	}
	out, err := json.Marshal(given)
	if err != nil {
		return args
	}
	return out
}

func fitObject(given map[string]json.RawMessage, properties map[string]property) bool {
	changed := false
	for key, value := range given {
		if _, ok := properties[key]; ok {
			continue
		}
		name := match(key, properties, given)
		if name == "" {
			continue
		}
		delete(given, key)
		given[name] = value
		changed = true
	}
	for name, value := range given {
		prop, ok := properties[name]
		if !ok {
			continue
		}
		if fixed, ok := fit(value, prop); ok {
			given[name] = fixed
			changed = true
		}
	}
	return changed
}

func fitItems(value json.RawMessage, properties map[string]property) (json.RawMessage, bool) {
	var items []map[string]json.RawMessage
	if json.Unmarshal(value, &items) != nil {
		return nil, false
	}
	changed := false
	for _, item := range items {
		if fitObject(item, properties) {
			changed = true
		}
	}
	if !changed {
		return nil, false
	}
	return marshal(items)
}

func squash(name string) string {
	return strings.NewReplacer("_", "", "-", "").Replace(strings.ToLower(name))
}

// match is the field a misnamed key stands for, or "".
func match(key string, fields map[string]property, given map[string]json.RawMessage) string {
	for name := range fields {
		if _, taken := given[name]; !taken && squash(name) == squash(key) {
			return name
		}
	}
	for _, group := range synonyms {
		if !inGroup(group, key) {
			continue
		}
		found := ""
		for name := range fields {
			if inGroup(group, name) {
				if found != "" {
					return ""
				}
				found = name
			}
		}
		if _, taken := given[found]; found != "" && !taken {
			return found
		}
		return ""
	}
	return ""
}

func inGroup(group []string, name string) bool {
	for _, member := range group {
		if squash(member) == squash(name) {
			return true
		}
	}
	return false
}

// kind is the one type a schema names, leaving out null.
func kind(t any) string {
	switch x := t.(type) {
	case string:
		return x
	case []any:
		found := ""
		for _, item := range x {
			if name, ok := item.(string); ok && name != "null" {
				if found != "" {
					return ""
				}
				found = name
			}
		}
		return found
	}
	return ""
}

// fit converts a value to the type of its argument where the meaning is plain.
func fit(value json.RawMessage, prop property) (json.RawMessage, bool) {
	if prop.Items != nil && len(prop.Items.Properties) > 0 {
		return fitItems(value, prop.Items.Properties)
	}
	var v any
	if json.Unmarshal(value, &v) != nil {
		return nil, false
	}
	switch kind(prop.Type) {
	case "array":
		if prop.Items == nil || kind(prop.Items.Type) != "string" {
			return nil, false
		}
		switch x := v.(type) {
		case string:
			return marshal([]string{x})
		case []any:
			out := make([]string, 0, len(x))
			fixed := false
			for _, item := range x {
				switch it := item.(type) {
				case string:
					out = append(out, it)
				case map[string]any:
					label := labelOf(it)
					if label == "" {
						return nil, false
					}
					out = append(out, label)
					fixed = true
				default:
					return nil, false
				}
			}
			if fixed {
				return marshal(out)
			}
		}
	case "integer":
		switch x := v.(type) {
		case string:
			if n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64); err == nil {
				if in := prop.within(float64(n)); in != float64(n) {
					return marshal(int64(in))
				}
				return marshal(n)
			}
		case float64:
			if in := prop.within(x); in != x || x != float64(int64(x)) {
				return marshal(int64(in))
			}
		}
	case "number":
		switch x := v.(type) {
		case string:
			if n, err := strconv.ParseFloat(strings.TrimSpace(x), 64); err == nil {
				return marshal(prop.within(n))
			}
		case float64:
			if in := prop.within(x); in != x {
				return marshal(in)
			}
		}
	case "boolean":
		if x, ok := v.(string); ok {
			if b, err := strconv.ParseBool(strings.TrimSpace(x)); err == nil {
				return marshal(b)
			}
		}
	case "string":
		switch x := v.(type) {
		case float64, bool:
			return marshal(strings.TrimSpace(string(value)))
		case []any:
			if len(x) == 1 {
				if s, ok := x[0].(string); ok {
					return marshal(s)
				}
			}
		}
	}
	return nil, false
}

func (p property) within(n float64) float64 {
	if p.Minimum != nil {
		n = max(n, *p.Minimum)
	}
	if p.Maximum != nil {
		n = min(n, *p.Maximum)
	}
	return n
}

func labelOf(item map[string]any) string {
	for _, key := range labels {
		if s, ok := item[key].(string); ok && strings.TrimSpace(s) != "" {
			if about, ok := item["description"].(string); ok && strings.TrimSpace(about) != "" {
				return s + ": " + about
			}
			return s
		}
	}
	return ""
}

func marshal(v any) (json.RawMessage, bool) {
	out, err := json.Marshal(v)
	return out, err == nil
}
