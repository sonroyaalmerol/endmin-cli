package contract

import (
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
)

type node struct {
	Type                 string           `json:"type,omitempty"`
	Format               string           `json:"format,omitempty"`
	ContentEncoding      string           `json:"contentEncoding,omitempty"`
	Ref                  string           `json:"$ref,omitempty"`
	Description          string           `json:"description,omitempty"`
	Enum                 []any            `json:"enum,omitempty"`
	Items                *node            `json:"items,omitempty"`
	AdditionalProperties *node            `json:"additionalProperties,omitempty"`
	Properties           map[string]*node `json:"properties,omitempty"`
	Required             []string         `json:"required,omitempty"`
	Defs                 map[string]*node `json:"$defs,omitempty"`
}

const (
	typeString  = "string"
	typeBoolean = "boolean"
	typeInteger = "integer"
	typeNumber  = "number"
	typeArray   = "array"
	typeObject  = "object"

	formatDateTime = "date-time"
	encodingBase64 = "base64"
	defsPrefix     = "#/$defs/"

	tagJSON     = "json"
	tagDesc     = "desc"
	tagEnum     = "enum"
	tagSkip     = "-"
	optionOmit  = "omitempty"
	optionZero  = "omitzero"
	recursiveID = "t"
)

var (
	rawMessageType    = reflect.TypeFor[json.RawMessage]()
	timeType          = reflect.TypeFor[time.Time]()
	jsonMarshalerType = reflect.TypeFor[json.Marshaler]()
	textMarshalerType = reflect.TypeFor[encoding.TextMarshaler]()
)

func For[T any]() Schema {
	t := reflect.TypeFor[T]()
	builder := schemaBuilder{open: map[reflect.Type]bool{}, inlined: map[reflect.Type]bool{}, names: map[reflect.Type]string{}, defs: map[string]*node{}}
	root := builder.nodeOf(t)
	root.Defs = builder.defs
	raw, err := json.Marshal(root)
	if err != nil {
		panic(fmt.Sprintf("contract: no schema for %s: %v", t, err))
	}
	schema, err := Parse(raw)
	if err != nil {
		panic(err)
	}
	return schema
}

type schemaBuilder struct {
	open    map[reflect.Type]bool
	inlined map[reflect.Type]bool
	names   map[reflect.Type]string
	defs    map[string]*node
}

func (b *schemaBuilder) nodeOf(t reflect.Type) *node {
	if t == rawMessageType {
		return &node{}
	}
	if t.Kind() == reflect.Pointer {
		return b.nodeOf(t.Elem())
	}
	if t == timeType {
		return &node{Type: typeString, Format: formatDateTime}
	}
	if implements(t, jsonMarshalerType) {
		return &node{}
	}
	if implements(t, textMarshalerType) {
		return &node{Type: typeString}
	}
	switch t.Kind() {
	case reflect.String:
		return &node{Type: typeString}
	case reflect.Bool:
		return &node{Type: typeBoolean}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return &node{Type: typeInteger}
	case reflect.Float32, reflect.Float64:
		return &node{Type: typeNumber}
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 {
			return &node{Type: typeString, ContentEncoding: encodingBase64}
		}
		return b.inline(t, func() *node { return &node{Type: typeArray, Items: b.nodeOf(t.Elem())} })
	case reflect.Array:
		return b.inline(t, func() *node { return &node{Type: typeArray, Items: b.nodeOf(t.Elem())} })
	case reflect.Map:
		return b.inline(t, func() *node { return &node{Type: typeObject, AdditionalProperties: b.nodeOf(t.Elem())} })
	case reflect.Struct:
		return b.named(t)
	case reflect.Interface:
		return &node{}
	}
	panic(fmt.Sprintf("contract: no schema for %s", t))
}

func (b *schemaBuilder) inline(t reflect.Type, build func() *node) *node {
	if b.inlined[t] {
		panic(fmt.Sprintf("contract: %s refers to itself without a struct", t))
	}
	b.inlined[t] = true
	defer delete(b.inlined, t)
	return build()
}

func (b *schemaBuilder) named(t reflect.Type) *node {
	if b.open[t] {
		if _, ok := b.names[t]; !ok {
			b.names[t] = recursiveID + strconv.Itoa(len(b.names))
		}
		return &node{Ref: defsPrefix + b.names[t]}
	}
	b.open[t] = true
	inlined := b.inlined
	b.inlined = map[reflect.Type]bool{}
	n := b.structNode(t)
	b.inlined = inlined
	delete(b.open, t)
	name, ok := b.names[t]
	if !ok {
		return n
	}
	b.defs[name] = n
	return &node{Ref: defsPrefix + name}
}

func (b *schemaBuilder) structNode(t reflect.Type) *node {
	object := &node{Type: typeObject, Properties: map[string]*node{}}
	for _, field := range jsonFields(t) {
		name, options, _ := strings.Cut(field.Tag.Get(tagJSON), ",")
		if name == "" {
			name = field.Name
		}
		property := b.nodeOf(field.Type)
		property.Description = field.Tag.Get(tagDesc)
		if enum := field.Tag.Get(tagEnum); enum != "" {
			setEnum(property, field.Type, enum)
		}
		object.Properties[name] = property
		if !hasOption(options, optionOmit) && !hasOption(options, optionZero) && !promotedThroughPointer(t, field.Index) {
			object.Required = append(object.Required, name)
		}
	}
	return object
}

func jsonFields(t reflect.Type) []reflect.StructField {
	byName := map[string][]reflect.StructField{}
	var names []string
	for _, field := range promotedFields(t, nil, map[reflect.Type]bool{}) {
		name := jsonName(field)
		if _, ok := byName[name]; !ok {
			names = append(names, name)
		}
		byName[name] = append(byName[name], field)
	}
	var fields []reflect.StructField
	for _, name := range names {
		if field, ok := dominantField(byName[name]); ok {
			fields = append(fields, field)
		}
	}
	return fields
}

func dominantField(group []reflect.StructField) (reflect.StructField, bool) {
	var shallow []reflect.StructField
	for _, field := range group {
		if len(shallow) > 0 && len(field.Index) > len(shallow[0].Index) {
			continue
		}
		if len(shallow) > 0 && len(field.Index) < len(shallow[0].Index) {
			shallow = nil
		}
		shallow = append(shallow, field)
	}
	if len(shallow) == 1 {
		return shallow[0], true
	}
	var tagged []reflect.StructField
	for _, field := range shallow {
		if hasJSONTag(field) {
			tagged = append(tagged, field)
		}
	}
	if len(tagged) == 1 {
		return tagged[0], true
	}
	return reflect.StructField{}, false
}

func jsonName(field reflect.StructField) string {
	if name, _, _ := strings.Cut(field.Tag.Get(tagJSON), ","); name != "" {
		return name
	}
	return field.Name
}

func hasJSONTag(field reflect.StructField) bool {
	name, _, _ := strings.Cut(field.Tag.Get(tagJSON), ",")
	return name != ""
}

func promotedFields(t reflect.Type, index []int, path map[reflect.Type]bool) []reflect.StructField {
	path[t] = true
	defer delete(path, t)
	var fields []reflect.StructField
	for i := range t.NumField() {
		field := t.Field(i)
		field.Index = append(slices.Clip(index), i)
		if field.Tag.Get(tagJSON) == tagSkip {
			continue
		}
		if field.Anonymous {
			embedded := indirect(field.Type)
			if !field.IsExported() && embedded.Kind() != reflect.Struct {
				continue
			}
			if !hasJSONTag(field) && embedded.Kind() == reflect.Struct {
				if !path[embedded] {
					fields = append(fields, promotedFields(embedded, field.Index, path)...)
				}
				continue
			}
		} else if !field.IsExported() {
			continue
		}
		fields = append(fields, field)
	}
	return fields
}

func promotedThroughPointer(root reflect.Type, index []int) bool {
	t := root
	for _, i := range index[:len(index)-1] {
		embedded := indirect(t).Field(i)
		if embedded.Type.Kind() == reflect.Pointer {
			return true
		}
		t = embedded.Type
	}
	return false
}

func setEnum(property *node, t reflect.Type, tag string) {
	t = indirect(t)
	if t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
		if property.Items == nil {
			panic(fmt.Sprintf("contract: enum on %s, which has no items to restrict", t))
		}
		property = property.Items
		t = indirect(t.Elem())
	}
	property.Enum = enumValues(t, tag)
}

func enumValues(t reflect.Type, tag string) []any {
	parts := strings.Split(tag, ",")
	values := make([]any, 0, len(parts))
	for _, part := range parts {
		if t.Kind() == reflect.String {
			values = append(values, part)
			continue
		}
		value := reflect.New(t)
		if err := json.Unmarshal([]byte(part), value.Interface()); err != nil {
			panic(fmt.Sprintf("contract: enum value %q does not decode as %s: %v", part, t, err))
		}
		values = append(values, value.Elem().Interface())
	}
	return values
}

func implements(t, iface reflect.Type) bool {
	return t.Implements(iface) || reflect.PointerTo(t).Implements(iface)
}

func indirect(t reflect.Type) reflect.Type {
	if t.Kind() == reflect.Pointer {
		return t.Elem()
	}
	return t
}

func hasOption(options, name string) bool {
	return slices.Contains(strings.Split(options, ","), name)
}
