// Package history reads what past sessions and workflow runs kept, without
// changing anything, and lends the history tool to every workflow.
package history

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"math/big"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/runs"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/cbor"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

const Name = guard.History

const (
	defaultEventLimit      = 100
	eventDataBytes         = 200
	countKeyBytes          = 120
	countMissing           = "(none)"
	countByType            = "type"
	decimalBase            = 10
	floatBits              = 64
	jsonNull               = "null"
	invalidUTF8Replacement = "\uFFFD"
)

var Prompt = prompt.New("tools/history", "The {{tool \"history\"}} tool reads this machine's past sessions and workflow runs without changing them: "+
	"list sessions, read a session's events filtered by type or pattern and paged by offset, count events by type or a data field and sum their numbers, list workflow run ids, "+
	"and read or list a file inside a workflow run. Use it instead of guessing what happened in an earlier session.")

func Lending() adapter.Lending {
	return adapter.Lending{Tool: Tool}
}

type Query struct {
	Action  string              `json:"action"`
	Session string              `json:"session,omitempty"`
	Path    string              `json:"path,omitempty"`
	All     bool                `json:"all,omitempty"`
	Types   []string            `json:"types,omitempty"`
	Grep    string              `json:"grep,omitempty"`
	Offset  int                 `json:"offset,omitempty"`
	Limit   int                 `json:"limit,omitempty"`
	Bytes   int                 `json:"bytes,omitempty"`
	Count   string              `json:"count,omitempty"`
	Sum     []string            `json:"sum,omitempty"`
	Cwd     string              `json:"-"`
	Redact  func(string) string `json:"-"`
}

var schema = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["action"],"properties":{` +
	`"action":{"type":"string","enum":["sessions","events","runs","read"],"description":` +
	`"sessions: list stored sessions, newest first, in the current project unless all. ` +
	`events: one session's events, filtered by types or grep, paged by offset and limit. ` +
	`runs: workflow run ids. read: list or read a path inside a workflow run."},` +
	`"session":{"type":"string","description":"The session id, for events"},` +
	`"all":{"type":"boolean","description":"For sessions: every project, not only the current one"},` +
	`"types":{"type":"array","items":{"type":"string"},"description":"For events: only these event types"},` +
	`"grep":{"type":"string","description":"For events: a regular expression the type or data must match"},` +
	`"offset":{"type":"integer","minimum":0,"description":"For events: how many matching events to skip"},` +
	`"limit":{"type":"integer","minimum":1,"description":"For events: how many matching events to return"},` +
	`"bytes":{"type":"integer","minimum":1,"description":"For events: the most data bytes each event prints, default ` + strconv.Itoa(eventDataBytes) + `"},` +
	`"count":{"type":"string","description":"For events: group matching events by the event type with type, or by a dotted JSON path inside the event data such as name or meta.model, and print each group's count"},` +
	`"sum":{"type":"array","items":{"type":"string"},"description":"For events with count: dotted JSON paths of numeric data fields to add up in each group"},` +
	`"path":{"type":"string","description":"For read: a path inside a run, such as runs/run-id/state.json"}}}`)

var description = prompt.New("tools/history/description", "Read past sessions and workflow runs without changing them: list sessions, read a session's events, "+
	"list workflow run ids, and list or read files inside a workflow run.")

var toolSpec = adapter.Register(adapter.ToolSpec{
	Name: Name, Label: "Read past history", Description: description.Text(), ExecutionMode: adapter.ExecutionParallel, Parameters: schema, Prompt: Prompt.Text(),
})

func Tool(deps adapter.Deps) toolkit.Tool {
	return toolkit.Tool{
		Spec: toolSpec,
		Run: func(_ context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			var q Query
			if err := toolkit.Decode(params, &q); err != nil {
				return toolkit.Fail("%v", err), nil
			}
			if deps.Host != nil {
				q.Cwd = deps.Host.Cwd()
			}
			if deps.Vault != nil {
				q.Redact = deps.Vault.Redact
			}
			text, err := Render(deps.AgentDir, q)
			if err != nil {
				return toolkit.Fail("%v", err), nil
			}
			return toolkit.Text(text), nil
		},
	}
}

func Render(agentDir string, q Query) (string, error) {
	switch q.Action {
	case "sessions":
		return renderSessions(agentDir, q)
	case "events":
		return renderEvents(agentDir, q)
	case "runs":
		return renderRuns(agentDir)
	case "read":
		return renderRead(agentDir, q)
	case "":
		return "", errors.New("say which action: sessions, events, runs or read")
	}
	return "", fmt.Errorf("unknown action %q", q.Action)
}

func renderSessions(agentDir string, q Query) (string, error) {
	stored, err := runs.StoredRuns(agentDir)
	if err != nil {
		return "", err
	}
	if !q.All && q.Cwd == "" {
		return "", errors.New("sessions needs the current project; pass all for every project")
	}
	var kept []runs.StoredRun
	for _, run := range stored {
		if !q.All && !fspath.Same(run.Info.Cwd, q.Cwd) {
			continue
		}
		kept = append(kept, run)
	}
	if len(kept) == 0 {
		if q.All {
			return "No sessions.", nil
		}
		return fmt.Sprintf("No sessions in %s; pass all for every project.", q.Cwd), nil
	}
	slices.SortFunc(kept, func(a, b runs.StoredRun) int {
		if c := b.Updated.Compare(a.Updated); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	var b base.TextBuffer
	b.Add("id\tupdated\tlive\tcwd\ttitle\n")
	for _, run := range kept {
		b.Addf("%s\t%s\t%t\t%s\t%s\n", run.ID, run.Updated.UTC().Format(time.RFC3339), run.Live, run.Info.Cwd, base.OneLine(run.Title))
	}
	return b.String(), nil
}

func renderEvents(agentDir string, q Query) (string, error) {
	id := strings.TrimSpace(q.Session)
	if id == "" {
		return "", errors.New("events needs a session id")
	}
	dir, err := runs.RunDir(agentDir, id)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("no stored session %q", id)
	} else if err != nil {
		return "", err
	}
	if len(q.Sum) > 0 && q.Count == "" {
		return "", errors.New("sum needs count: say what to group by, such as type")
	}
	var types map[string]bool
	if len(q.Types) > 0 {
		types = make(map[string]bool, len(q.Types))
		for _, name := range q.Types {
			if name = strings.TrimSpace(name); name != "" {
				types[name] = true
			}
		}
	}
	var grep *regexp.Regexp
	if q.Grep != "" {
		grep, err = regexp.Compile(q.Grep)
		if err != nil {
			return "", fmt.Errorf("invalid grep %q: %w", q.Grep, err)
		}
	}
	if q.Count != "" {
		return renderEventCount(dir, q, types, grep)
	}
	limit := q.Limit
	if limit <= 0 {
		limit = defaultEventLimit
	}
	offset := max(q.Offset, 0)
	dataBytes := q.Bytes
	if dataBytes <= 0 {
		dataBytes = eventDataBytes
	}
	var lines []string
	var valueErr error
	matched, more := 0, false
	err = runs.ReadEventsReadOnly(dir, func(event runs.Event) {
		if more || valueErr != nil {
			return
		}
		if len(types) > 0 && !types[event.Type] {
			return
		}
		encoded := ""
		if grep != nil {
			var value fieldValue
			value, valueErr = eventValue(event)
			if valueErr != nil {
				return
			}
			encoded, valueErr = value.rendered(q.Redact)
			if valueErr != nil {
				valueErr = wrapEvent(event, valueErr)
				return
			}
			if !grep.MatchString(event.Type + " " + encoded) {
				return
			}
		}
		if matched < offset {
			matched++
			return
		}
		if len(lines) == limit {
			more = true
			return
		}
		matched++
		line := fmt.Sprintf("%d %s %s", event.Seq, event.Time.UTC().Format(time.RFC3339), event.Type)
		if grep != nil {
			if encoded != "" {
				line += " " + base.ClipBytes(encoded, dataBytes)
			}
		} else {
			var data string
			var value fieldValue
			value, valueErr = eventValue(event)
			if valueErr != nil {
				return
			}
			data, valueErr = value.clipped(q.Redact, dataBytes)
			if valueErr != nil {
				valueErr = wrapEvent(event, valueErr)
				return
			}
			if data != "" {
				line += " " + data
			}
		}
		lines = append(lines, line)
	})
	if err != nil {
		return "", err
	}
	if valueErr != nil {
		return "", valueErr
	}
	if len(lines) == 0 {
		if offset > 0 {
			return fmt.Sprintf("No events at offset %d.", offset), nil
		}
		return "No events match.", nil
	}
	var b base.TextBuffer
	for _, line := range lines {
		b.Add(line, "\n")
	}
	if more {
		b.Addf("next offset: %d\n", offset+len(lines))
	}
	return b.String(), nil
}

func renderEventCount(dir string, q Query, types map[string]bool, grep *regexp.Regexp) (string, error) {
	if q.Offset > 0 || q.Limit > 0 {
		return "", errors.New("count sums every matching event; leave out offset and limit")
	}
	var fields []string
	var sumPaths [][]string
	for _, field := range q.Sum {
		field = strings.TrimSpace(field)
		if field == "" {
			return "", errors.New("sum needs dotted field paths of numeric data fields")
		}
		fields = append(fields, field)
		sumPaths = append(sumPaths, strings.Split(field, "."))
	}
	countPath := strings.Split(q.Count, ".")
	groups := map[string]*eventGroup{}
	var valueErr error
	err := runs.ReadEventsReadOnly(dir, func(event runs.Event) {
		if valueErr != nil || (len(types) > 0 && !types[event.Type]) {
			return
		}
		key := event.Type
		var data eventData
		if grep != nil || q.Count != countByType || len(fields) > 0 {
			var err error
			if data, err = newEventData(event); err != nil {
				valueErr = err
				return
			}
		}
		if grep != nil {
			text, err := data.rendered(q.Redact)
			if err != nil {
				valueErr = wrapEvent(event, err)
				return
			}
			if !grep.MatchString(event.Type + " " + text) {
				return
			}
		}
		if q.Count != countByType {
			found, ok, err := data.field(countPath)
			if err != nil {
				valueErr = wrapEvent(event, err)
				return
			}
			if !ok || found.kind == valueNull {
				key = countMissing
			} else {
				key, valueErr = scalarKey(found, q.Redact)
				if valueErr != nil {
					valueErr = wrapEvent(event, valueErr)
					return
				}
			}
		}
		group := groups[key]
		if group == nil {
			group = &eventGroup{key: key, sums: make([]sumValue, len(fields))}
			groups[key] = group
		}
		group.count++
		for i, path := range sumPaths {
			found, ok, err := data.field(path)
			if err != nil {
				valueErr = wrapEvent(event, err)
				return
			}
			if !ok {
				continue
			}
			if err := group.sums[i].add(found); err != nil {
				valueErr = wrapEvent(event, err)
				return
			}
		}
	})
	if err != nil {
		return "", err
	}
	if valueErr != nil {
		return "", valueErr
	}
	if len(groups) == 0 {
		return "No events match.", nil
	}
	ordered := make([]*eventGroup, 0, len(groups))
	for _, group := range groups {
		ordered = append(ordered, group)
	}
	slices.SortFunc(ordered, func(a, b *eventGroup) int {
		if c := b.count - a.count; c != 0 {
			return c
		}
		return strings.Compare(a.key, b.key)
	})
	var b base.TextBuffer
	b.Add(q.Count, "\tcount")
	for _, field := range fields {
		b.Add("\t", field)
	}
	b.Add("\n")
	for _, group := range ordered {
		b.Addf("%s\t%d", base.ClipBytes(base.OneLine(group.key), countKeyBytes), group.count)
		for _, sum := range group.sums {
			b.Add("\t", redactText(q.Redact, sum.String()))
		}
		b.Add("\n")
	}
	return b.String(), nil
}

type eventGroup struct {
	key   string
	count int
	sums  []sumValue
}

type sumValue struct {
	ints    int64
	floats  float64
	isFloat bool
	set     bool
}

func (s *sumValue) add(value fieldValue) error {
	if value.kind != valueNumber {
		return nil
	}
	if integer, err := value.number.Int64(); err == nil {
		s.addInt(integer)
		return nil
	}
	float, err := value.number.Float64()
	if err != nil {
		return err
	}
	s.addFloat(float)
	return nil
}

func (s *sumValue) addInt(integer int64) {
	if !s.isFloat && ((integer > 0 && s.ints > math.MaxInt64-integer) || (integer < 0 && s.ints < math.MinInt64-integer)) {
		s.floats = float64(s.ints)
		s.isFloat = true
	}
	if s.isFloat {
		s.floats += float64(integer)
	} else {
		s.ints += integer
	}
	s.set = true
}

func (s *sumValue) addFloat(float float64) {
	if !s.isFloat {
		s.floats = float64(s.ints)
		s.isFloat = true
	}
	s.floats += float
	s.set = true
}

func (s sumValue) String() string {
	switch {
	case !s.set:
		return "0"
	case s.isFloat:
		return strconv.FormatFloat(s.floats, 'f', -1, floatBits)
	default:
		return strconv.FormatInt(s.ints, decimalBase)
	}
}

type valueKind uint8

const (
	valueMissing valueKind = iota
	valueNull
	valueString
	valueNumber
	valueBool
	valueObject
	valueArray
)

type fieldValue struct {
	kind   valueKind
	text   string
	number json.Number
	object []objectField
	items  []fieldValue
}

type objectField struct {
	key   string
	value fieldValue
}

func (v fieldValue) field(path []string) (fieldValue, bool) {
	at := v
	for _, part := range path {
		if at.kind != valueObject {
			return fieldValue{}, false
		}
		found := false
		for i := len(at.object) - 1; i >= 0; i-- {
			if member := at.object[i]; member.key == part {
				at, found = member.value, true
				break
			}
		}
		if !found {
			return fieldValue{}, false
		}
	}
	return at, true
}

type eventData struct {
	decoded   any
	value     fieldValue
	converted bool
	blobs     blobCache
}

type blobValue struct {
	value fieldValue
	valid bool
}

type blobCache struct {
	decoded map[*byte]blobValue
}

func (c *blobCache) decode(blob []byte) (blobValue, error) {
	if c == nil || len(blob) == 0 {
		return decodeBlob(blob)
	}
	if found, ok := c.decoded[&blob[0]]; ok {
		return found, nil
	}
	found, err := decodeBlob(blob)
	if err != nil {
		return blobValue{}, err
	}
	if c.decoded == nil {
		c.decoded = map[*byte]blobValue{}
	}
	c.decoded[&blob[0]] = found
	return found, nil
}

func newEventData(event runs.Event) (eventData, error) {
	decoded, ok, err := decodeEvent(event)
	if err != nil {
		return eventData{}, wrapEvent(event, err)
	}
	if !ok {
		return eventData{converted: true}, nil
	}
	return eventData{decoded: decoded}, nil
}

func decodeBlob(blob []byte) (blobValue, error) {
	if len(blob) > 0 && json.Valid(blob) {
		value, err := decodeJSON(blob)
		return blobValue{value: value, valid: true}, err
	}
	return blobValue{value: fieldValue{kind: valueString, text: string(blob)}}, nil
}

func (d *eventData) convert() error {
	if d.converted {
		return nil
	}
	value, err := fromDecoded(d.decoded, nil)
	if err != nil {
		return err
	}
	d.value, d.converted = value, true
	return nil
}

func (d *eventData) rendered(redact func(string) string) (string, error) {
	if err := d.convert(); err != nil {
		return "", err
	}
	return d.value.rendered(redact)
}

func (d *eventData) field(path []string) (fieldValue, bool, error) {
	if d.converted {
		found, ok := d.value.field(path)
		return found, ok, nil
	}
	at := untag(d.decoded)
	for i, part := range path {
		switch value := at.(type) {
		case map[string]any:
			child, ok := value[part]
			if !ok {
				return fieldValue{}, false, nil
			}
			at = untag(child)
		case []byte:
			embedded, err := d.blobs.decode(value)
			if err != nil {
				return fieldValue{}, false, err
			}
			if !embedded.valid {
				return fieldValue{}, false, nil
			}
			found, ok := embedded.value.field(path[i:])
			return found, ok, nil
		default:
			return fieldValue{}, false, nil
		}
	}
	found, err := fromDecoded(at, &d.blobs)
	if err != nil {
		return fieldValue{}, false, err
	}
	return found, true, nil
}

func untag(decoded any) any {
	for {
		tag, ok := decoded.(cbor.Tag)
		if !ok {
			return decoded
		}
		decoded = tag.Content
	}
}

func decodeEvent(event runs.Event) (any, bool, error) {
	raw, ok := event.Data.(cbor.Raw)
	if !ok || len(raw) == 0 {
		return nil, false, nil
	}
	var decoded any
	if err := cbor.Unmarshal(raw, &decoded); err != nil {
		return nil, false, err
	}
	return decoded, true, nil
}

func fromDecoded(decoded any, blobs *blobCache) (fieldValue, error) {
	switch value := decoded.(type) {
	case nil:
		return fieldValue{kind: valueNull}, nil
	case bool:
		return fieldValue{kind: valueBool, text: strconv.FormatBool(value)}, nil
	case uint64:
		return fieldValue{kind: valueNumber, number: json.Number(strconv.FormatUint(value, decimalBase))}, nil
	case int64:
		return fieldValue{kind: valueNumber, number: json.Number(strconv.FormatInt(value, decimalBase))}, nil
	case float64:
		encoded, err := json.Marshal(value)
		if err != nil {
			return fieldValue{}, err
		}
		return fieldValue{kind: valueNumber, number: json.Number(encoded)}, nil
	case string:
		return fieldValue{kind: valueString, text: value}, nil
	case []byte:
		found, err := blobs.decode(value)
		return found.value, err
	case []any:
		converted := fieldValue{kind: valueArray, items: make([]fieldValue, len(value))}
		for i, item := range value {
			child, err := fromDecoded(item, blobs)
			if err != nil {
				return fieldValue{}, err
			}
			converted.items[i] = child
		}
		return converted, nil
	case map[string]any:
		converted := fieldValue{kind: valueObject, object: make([]objectField, 0, len(value))}
		for _, key := range slices.Sorted(maps.Keys(value)) {
			child, err := fromDecoded(value[key], blobs)
			if err != nil {
				return fieldValue{}, err
			}
			converted.object = append(converted.object, objectField{key: key, value: child})
		}
		return converted, nil
	case time.Time:
		return fieldValue{kind: valueString, text: value.UTC().Format(time.RFC3339Nano)}, nil
	case big.Int:
		return fieldValue{kind: valueNumber, number: json.Number(value.String())}, nil
	case cbor.Tag:
		return fromDecoded(value.Content, blobs)
	}
	return fieldValue{}, fmt.Errorf("unsupported CBOR value %T", decoded)
}

func decodeJSON(data []byte) (fieldValue, error) {
	dec := jsontext.NewDecoder(bytes.NewReader(data), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	var value fieldValue
	if err := decodeJSONValue(dec, &value); err != nil {
		return fieldValue{}, err
	}
	if _, err := dec.ReadToken(); !errors.Is(err, io.EOF) {
		return fieldValue{}, errors.New("unexpected trailing JSON after value")
	}
	return value, nil
}

func readJSONObject(dec *jsontext.Decoder) ([]objectField, error) {
	if _, err := dec.ReadToken(); err != nil {
		return nil, err
	}
	var object []objectField
	for dec.PeekKind() != '}' {
		key, err := readJSONString(dec)
		if err != nil {
			return nil, err
		}
		var value fieldValue
		if err := decodeJSONValue(dec, &value); err != nil {
			return nil, err
		}
		object = append(object, objectField{key: key, value: value})
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, err
	}
	return object, nil
}

func readJSONArray(dec *jsontext.Decoder) ([]fieldValue, error) {
	if _, err := dec.ReadToken(); err != nil {
		return nil, err
	}
	var items []fieldValue
	for dec.PeekKind() != ']' {
		var item fieldValue
		if err := decodeJSONValue(dec, &item); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, err
	}
	return items, nil
}

func decodeJSONValue(dec *jsontext.Decoder, value *fieldValue) error {
	switch dec.PeekKind() {
	case '{':
		object, err := readJSONObject(dec)
		if err != nil {
			return err
		}
		value.kind, value.object = valueObject, object
	case '[':
		items, err := readJSONArray(dec)
		if err != nil {
			return err
		}
		value.kind, value.items = valueArray, items
	case '"':
		text, err := readJSONString(dec)
		if err != nil {
			return err
		}
		value.kind, value.text = valueString, text
	case 'n', 't', 'f':
		token, err := dec.ReadToken()
		if err != nil {
			return err
		}
		if token.Kind() == 'n' {
			value.kind = valueNull
		} else {
			value.kind, value.text = valueBool, token.String()
		}
	default:
		raw, err := dec.ReadValue()
		if err != nil {
			return err
		}
		value.kind, value.number = valueNumber, json.Number(raw)
	}
	return nil
}

func readJSONString(dec *jsontext.Decoder) (string, error) {
	token, err := dec.ReadToken()
	if err != nil {
		return "", err
	}
	if token.Kind() != '"' {
		return "", fmt.Errorf("expected a JSON string, got %s", token.Kind())
	}
	return token.String(), nil
}

func scalarKey(value fieldValue, redact func(string) string) (string, error) {
	switch value.kind {
	case valueString:
		return redactText(redact, value.text), nil
	case valueNumber:
		return redactText(redact, string(value.number)), nil
	case valueBool:
		return value.text, nil
	case valueNull, valueMissing:
		return jsonNull, nil
	}
	return value.rendered(redact)
}

func redactText(redact func(string) string, text string) string {
	if redact == nil {
		return text
	}
	return redact(text)
}

func (v fieldValue) rendered(redact func(string) string) (string, error) {
	if v.kind == valueMissing {
		return "", nil
	}
	var out valueWriter
	out.redact = redact
	v.write(&out)
	return string(out.buf), out.err
}

func (v fieldValue) clipped(redact func(string) string, max int) (string, error) {
	if v.kind == valueMissing {
		return "", nil
	}
	var out valueWriter
	out.redact = redact
	out.limit = max
	v.write(&out)
	if out.err != nil {
		return "", out.err
	}
	if len(out.buf) <= max {
		return string(out.buf), nil
	}
	return base.Head(string(out.buf), max) + "…", nil
}

type valueWriter struct {
	buf    []byte
	redact func(string) string
	limit  int
	err    error
}

func (w *valueWriter) stopped() bool {
	return w.err != nil || (w.limit > 0 && len(w.buf) > w.limit)
}

func (w *valueWriter) add(text string) {
	if w.stopped() {
		return
	}
	w.buf = append(w.buf, text...)
}

func (w *valueWriter) addQuoted(text string) {
	if w.stopped() {
		return
	}
	var err error
	w.buf, err = jsontext.AppendQuote(w.buf, strings.ToValidUTF8(redactText(w.redact, text), invalidUTF8Replacement))
	w.err = err
}

func (w *valueWriter) addRaw(text string) {
	w.add(redactText(w.redact, text))
}

func (v fieldValue) write(w *valueWriter) {
	if w.stopped() {
		return
	}
	switch v.kind {
	case valueString:
		w.addQuoted(v.text)
	case valueNumber:
		w.addRaw(string(v.number))
	case valueBool:
		w.add(v.text)
	case valueNull, valueMissing:
		w.add(jsonNull)
	case valueArray:
		w.add("[")
		for i, item := range v.items {
			if i > 0 {
				w.add(",")
			}
			item.write(w)
		}
		w.add("]")
	case valueObject:
		w.add("{")
		for i, member := range v.object {
			if i > 0 {
				w.add(",")
			}
			w.addQuoted(member.key)
			w.add(":")
			member.value.write(w)
		}
		w.add("}")
	}
}

func eventValue(event runs.Event) (fieldValue, error) {
	data, err := newEventData(event)
	if err != nil {
		return fieldValue{}, err
	}
	if err := data.convert(); err != nil {
		return fieldValue{}, wrapEvent(event, err)
	}
	return data.value, nil
}

type eventError struct {
	seq       uint64
	eventType string
	err       error
}

func (e *eventError) Error() string {
	return fmt.Sprintf("event %d %s: %v", e.seq, e.eventType, e.err)
}

func (e *eventError) Unwrap() error {
	return e.err
}

func wrapEvent(event runs.Event, err error) error {
	return &eventError{seq: event.Seq, eventType: event.Type, err: err}
}

func renderRuns(agentDir string) (text string, err error) {
	store, ok, err := openStore(agentDir)
	if err != nil || !ok {
		return "", err
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	ids, err := store.ListRuns()
	if err != nil {
		return "", err
	}
	if len(ids) == 0 {
		return "", nil
	}
	return strings.Join(ids, "\n") + "\n", nil
}

func renderRead(agentDir string, q Query) (text string, err error) {
	store, ok, err := openStore(agentDir)
	if err != nil || !ok {
		return "", err
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	key, err := runPath(store, q.Path)
	if err != nil {
		return "", err
	}
	info, err := store.FS.Stat(key)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", q.Path, err)
	}
	if !info.IsDir() {
		contents, err := store.FS.ReadFile(key)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", q.Path, err)
		}
		return string(contents), nil
	}
	entries, err := store.FS.ReadDir(key)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", q.Path, err)
	}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() {
			name += "/"
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return "", nil
	}
	return strings.Join(names, "\n") + "\n", nil
}

func openStore(agentDir string) (workflow.Store, bool, error) {
	store, err := workflow.OpenReadOnly(agentDir)
	if errors.Is(err, fs.ErrNotExist) {
		return workflow.Store{}, false, nil
	}
	if err != nil {
		return workflow.Store{}, false, err
	}
	return store, true, nil
}

func runPath(store workflow.Store, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("read needs a path inside a run, such as runs/<id>/state.json")
	}
	if filepath.IsAbs(trimmed) {
		rel, ok := store.FS.Rel(trimmed)
		if !ok {
			return "", fmt.Errorf("%s is outside the workflow store", raw)
		}
		trimmed = rel
	}
	cleaned := path.Clean(filepath.ToSlash(trimmed))
	if !fs.ValidPath(cleaned) || !strings.HasPrefix(cleaned, "runs/") {
		return "", fmt.Errorf("%q is not a path inside a run; give a path such as runs/<id>/state.json", raw)
	}
	return cleaned, nil
}
