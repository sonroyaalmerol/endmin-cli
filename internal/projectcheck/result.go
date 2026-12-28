package projectcheck

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

type Status string

const (
	StatusPassed Status = "passed"
	StatusFailed Status = "failed"
	StatusEmpty  Status = "empty"
)

const (
	KindTest  = "test"
	KindFmt   = "fmt"
	KindBuild = "build"
)

type TestID struct {
	// Dir and Runner are empty for a Go test of the workspace's own module.
	Dir     string
	Runner  string
	Package string
	Name    string
}

type Result struct {
	Kind        string
	Status      Status
	Complete    bool
	Passed      int
	Failed      int
	Skipped     int
	FailedTests []TestID
	Diagnostics []Diagnostic
	Root        string
	Generation  int
	Scope       Scope
	Focused     bool
	Fallback    string
}

func (r *Result) Verifies(root string, generation int) bool {
	return r.PassedCheck() && r.Root == root && r.Generation == generation
}
func (r *Result) PassedCheck() bool {
	return r != nil && r.Status == StatusPassed && r.Complete && r.Kind != KindFmt && !r.Focused
}

const (
	actionStart = "start"
	actionRun   = "run"
	actionPass  = "pass"
	ActionFail  = "fail"
	actionSkip  = "skip"
)

func (r *Result) ReadGoTests(stream string) string {
	var text base.TextBuffer
	running := make(map[string][]string)
	for line := range strings.Lines(stream) {
		var event testEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			r.Complete = false
			text.Add(line)
			continue
		}
		key := event.Package + "\x00" + event.Test
		switch event.Action {
		case actionStart, actionRun:
			running[key] = nil
		case actionPass, actionSkip, ActionFail:
			if event.Action == ActionFail {
				text.Add(running[key]...)
			}
			delete(running, key)
			r.count(event)
		default:
			if event.Test == "" {
				text.Add(event.Output)
				continue
			}
			running[key] = append(running[key], event.Output)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(running)) {
		r.Complete = false
		text.Add(running[key]...)
	}
	return text.String()
}

func (r *Result) count(event testEvent) {
	if event.Test == "" {
		return
	}
	switch event.Action {
	case actionPass:
		r.Passed++
	case actionSkip:
		r.Skipped++
	case ActionFail:
		r.Failed++
		if len(r.FailedTests) < MaxCheckEntries {
			r.FailedTests = append(r.FailedTests, TestID{Package: event.Package, Name: event.Test})
		}
	}
}
