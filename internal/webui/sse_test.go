package webui

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseLastEventID(t *testing.T) {
	cases := []struct {
		name   string
		value  string
		seq    uint64
		n      int
		wantOK bool
	}{
		{name: "valid", value: "42.7", seq: 42, n: 7, wantOK: true},
		{name: "trimmed", value: " 3.0 ", seq: 3, n: 0, wantOK: true},
		{name: "empty", value: ""},
		{name: "missing index", value: "42"},
		{name: "non numeric seq", value: "x.1"},
		{name: "negative index", value: "1.-1"},
		{name: "extra dot", value: "1.2.3"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			seq, n, ok := parseLastEventID(tc.value)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !tc.wantOK {
				return
			}
			if seq != tc.seq || n != tc.n {
				t.Fatalf("parseLastEventID(%q) = %d, %d want %d, %d", tc.value, seq, n, tc.seq, tc.n)
			}
		})
	}
}

func TestStreamCursorPrefersLastEventID(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/runs/a/stream?seq=12&n=3", nil)
	if seq, n := streamCursor(r); seq != 12 || n != 3 {
		t.Fatalf("query cursor = %d, %d want 12, 3", seq, n)
	}
	r.Header.Set("Last-Event-ID", "40.9")
	if seq, n := streamCursor(r); seq != 40 || n != 9 {
		t.Fatalf("resumed cursor = %d, %d want 40, 9", seq, n)
	}
	r.Header.Set("Last-Event-ID", "bogus")
	if seq, n := streamCursor(r); seq != 12 || n != 3 {
		t.Fatalf("invalid header cursor = %d, %d want 12, 3", seq, n)
	}
}

func TestWriteSSEIncludesID(t *testing.T) {
	recorder := httptest.NewRecorder()
	controller := http.NewResponseController(recorder)
	if err := writeSSE(recorder, controller, "item", "5.2", "<div>\nline</div>"); err != nil {
		t.Fatalf("writeSSE() error = %v", err)
	}
	body := recorder.Body.String()
	for _, want := range []string{"event: item\n", "id: 5.2\n", "data: <div>\n", "data: line</div>\n"} {
		if !strings.Contains(body, want) {
			t.Fatalf("body %q missing %q", body, want)
		}
	}
}

func TestWriteHeartbeatIsComment(t *testing.T) {
	recorder := httptest.NewRecorder()
	controller := http.NewResponseController(recorder)
	if err := writeHeartbeat(recorder, controller); err != nil {
		t.Fatalf("writeHeartbeat() error = %v", err)
	}
	if got := recorder.Body.String(); got != ": ping\n\n" {
		t.Fatalf("heartbeat = %q", got)
	}
}

func TestEventIDRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	recorder := httptest.NewRecorder()
	controller := http.NewResponseController(recorder)
	if err := writeSSE(&buf, controller, "status", eventID(7, 11), "ok"); err != nil {
		t.Fatalf("writeSSE() error = %v", err)
	}
	seq, n, ok := parseLastEventID("7.11")
	if !ok || seq != 7 || n != 11 {
		t.Fatalf("round trip = %d, %d, %v", seq, n, ok)
	}
}
