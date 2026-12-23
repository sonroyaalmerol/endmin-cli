// Package history reads what past sessions and workflow runs kept, without
// changing anything, and lends the history tool to every workflow.
package history

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/runs"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/cbor"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

const Name = "history"

const (
	defaultEventLimit = 100
	eventDataBytes    = 200
)

var Prompt = prompt.New("tools/history", "The {{tool \"history\"}} tool reads this machine's past sessions and workflow runs without changing them: "+
	"list sessions, read a session's events filtered by type or pattern and paged by offset, list workflow run ids, "+
	"and read or list a file inside a workflow run. Use it instead of guessing what happened in an earlier session.")

func Lending() adapter.Lending {
	return adapter.Lending{Tool: Tool, Prompt: Prompt.Text()}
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
	`"path":{"type":"string","description":"For read: a path inside a run, such as runs/run-id/state.json"}}}`)

func Tool(deps adapter.Deps) toolkit.Tool {
	return toolkit.Tool{
		Spec: adapter.ToolSpec{
			Name: Name, Label: "Read past history", ExecutionMode: adapter.ExecutionParallel, Parameters: schema,
			Description: "Read past sessions and workflow runs without changing them: list sessions, read a session's events, " +
				"list workflow run ids, and list or read files inside a workflow run.",
		},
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
	limit := q.Limit
	if limit <= 0 {
		limit = defaultEventLimit
	}
	offset := max(q.Offset, 0)
	var lines []string
	matched, more := 0, false
	err = runs.ReadEventsReadOnly(dir, func(event runs.Event) {
		if more {
			return
		}
		if len(types) > 0 && !types[event.Type] {
			return
		}
		encoded := eventData(event)
		if q.Redact != nil {
			encoded = q.Redact(encoded)
		}
		if grep != nil && !grep.MatchString(event.Type+" "+encoded) {
			return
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
		if encoded != "" {
			line += " " + base.ClipBytes(encoded, eventDataBytes)
		}
		lines = append(lines, line)
	})
	if err != nil {
		return "", err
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

func eventData(event runs.Event) string {
	raw, ok := event.Data.(cbor.Raw)
	if !ok || len(raw) == 0 {
		return ""
	}
	var value any
	if err := cbor.Unmarshal(raw, &value); err != nil {
		return ""
	}
	if value == nil {
		return "null"
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(jsonReady(reflect.ValueOf(value)).Interface()); err != nil {
		return ""
	}
	return strings.TrimSuffix(out.String(), "\n")
}

func jsonReady(value reflect.Value) reflect.Value {
	if !value.IsValid() {
		return value
	}
	switch value.Kind() {
	case reflect.Interface:
		if value.IsNil() {
			return value
		}
		return jsonReady(value.Elem())
	case reflect.Slice:
		if value.Type().Elem().Kind() == reflect.Uint8 {
			raw := value.Bytes()
			if json.Valid(raw) {
				return reflect.ValueOf(json.RawMessage(raw))
			}
			return reflect.ValueOf(string(raw))
		}
		for i := 0; i < value.Len(); i++ {
			value.Index(i).Set(jsonReady(value.Index(i)))
		}
	case reflect.Map:
		for _, key := range value.MapKeys() {
			value.SetMapIndex(key, jsonReady(value.MapIndex(key)))
		}
	}
	return value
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
