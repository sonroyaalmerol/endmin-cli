package edit

import (
	"encoding/json"
	"testing"
)

// Each case is a call a model made in a real session, and the arguments the
// tool takes.
func TestFitRepairsWhatModelsGetWrong(t *testing.T) {
	cases := []struct {
		name, schema, args, want string
	}{
		{"file for path", `{"properties":{"path":{"type":"string"},"query":{"type":"string"}}}`, `{"file":"internal/tui/ui.go"}`, `{"path":"internal/tui/ui.go"}`},
		{"path for paths", `{"properties":{"action":{"type":"string"},"paths":{"type":"array","items":{"type":"string"}}}}`, `{"action":"diff","path":"internal/spec"}`, `{"action":"diff","paths":["internal/spec"]}`},
		{"name and path for symbols and files", `{"properties":{"files":{"type":"array","items":{"type":"string"}},"symbols":{"type":"array","items":{"type":"string"}},"diff":{"type":"boolean"}}}`, `{"name":"handleQuery","path":"internal/carddav/report.go"}`, `{"files":["internal/carddav/report.go"],"symbols":["handleQuery"]}`},
		{"camel case", `{"properties":{"path":{"type":"string"},"start_line":{"type":"integer"},"end_line":{"type":"integer"}}}`, `{"path":"a.go","startLine":"10","endLine":20}`, `{"end_line":20,"path":"a.go","start_line":10}`},
		{"options as objects", `{"properties":{"question":{"type":"string"},"options":{"type":"array","items":{"type":"string"}}}}`, `{"question":"Which?","options":[{"label":"A","description":"first"},{"label":"B"}]}`, `{"options":["A: first","B"],"question":"Which?"}`},
		{"numbers out of range", `{"properties":{"context":{"type":"integer","minimum":0,"maximum":5},"offset":{"type":"integer","minimum":1},"ratio":{"type":"number","maximum":1}}}`, `{"context":15,"offset":"0","ratio":1.5}`, `{"context":5,"offset":1,"ratio":1}`},
		{"names inside a list of objects", `{"properties":{"edits":{"type":"array","items":{"type":"object","properties":{"path":{"type":"string"},"old":{"type":"string"},"replaceAll":{"type":"boolean"}}}}}}`, `{"edits":[{"file_path":"a.go","old":"x"},{"Path":"b.go","replace_all":"true"}]}`, `{"edits":[{"path":"a.go","old":"x"},{"path":"b.go","replaceAll":true}]}`},
		{"bool in quotes", `{"properties":{"diff":{"type":"boolean"}}}`, `{"diff":"true"}`, `{"diff":true}`},
	}
	for _, c := range cases {
		got := Fit(json.RawMessage(c.args), json.RawMessage(c.schema))
		if !sameJSON(t, got, c.want) {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

func TestFitLeavesWhatItCannotPlace(t *testing.T) {
	schema := json.RawMessage(`{"properties":{"path":{"type":"string"},"files":{"type":"array","items":{"type":"string"}}}}`)
	for _, args := range []string{`{"path":"a.go"}`, `{"file":"a.go"}`, `{"colour":"red"}`, `not json`} {
		if got := Fit(json.RawMessage(args), schema); string(got) != args {
			t.Errorf("%s became %s", args, got)
		}
	}
}

func sameJSON(t *testing.T, got json.RawMessage, want string) bool {
	t.Helper()
	var a, b any
	if json.Unmarshal(got, &a) != nil || json.Unmarshal([]byte(want), &b) != nil {
		return false
	}
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

func BenchmarkFitArgumentsThatFit(b *testing.B) {
	schema := json.RawMessage(`{"properties":{"path":{"type":"string"},"start_line":{"type":"integer"},"end_line":{"type":"integer"}}}`)
	args := json.RawMessage(`{"path":"internal/llm/toolloop/loop.go","start_line":10,"end_line":80}`)
	b.ReportAllocs()
	for b.Loop() {
		Fit(args, schema)
	}
}
