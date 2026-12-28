package results_test

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/results"
)

func TestSearchAndRecover(t *testing.T) {
	var h results.History
	scope := results.Scope{Run: "a", Stage: "plan", Allowed: func(name string) bool { return name == "check" }}
	tools := h.Tools(func() results.Scope { return scope })
	search, read := tools[0].Run, tools[1].Run
	h.Add(scope, "check", "ok\nFAIL first\nFAIL second\nlast\n", true)
	h.Add(scope, "hidden", "FAIL secret", true)
	h.Add(scope, "check", `{"price":1234567890123456789}`, false)
	got, err := search(t.Context(), []byte(`{"query":"FAIL","failed":true}`))
	if err != nil || !strings.Contains(got, "obs1 plan check failed=true line=2") || strings.Contains(got, "secret") {
		t.Fatal(got, err)
	}
	for args, want := range map[string]string{
		`{"id":"obs1","query":"FAIL","context":1}`: "1 ok\n2 FAIL first\n3 FAIL second\n4 last\n",
		`{"id":"obs1","start":2,"limit":1}`:        "2 FAIL first\n",
		`{"id":"obs1","tail":true,"limit":1}`:      "4 last\n",
		`{"id":"obs3","field":"price"}`:            "1 1234567890123456789\n",
	} {
		got, err = read(t.Context(), []byte(args))
		if err != nil || got != want {
			t.Errorf("%s: %q %v", args, got, err)
		}
	}
	for _, args := range []string{`{"id":"obs2"}`, `{"id":"obs1","start":0}`, `{"id":"obs1","tail":true,"start":2}`, `{"id":"obs3","field":"unknown"}`} {
		if got, err = read(t.Context(), []byte(args)); err == nil {
			t.Errorf("accepted %s: %q", args, got)
		}
	}
	scope.Run = "b"
	if got, err = read(t.Context(), []byte(`{"id":"obs1"}`)); err == nil {
		t.Errorf("cross-run read %q", got)
	}
	if got, err = search(t.Context(), []byte("{}")); err != nil || strings.Contains(got, "obs1") {
		t.Errorf("cross-run search %q %v", got, err)
	}
}

func TestHistoryEviction(t *testing.T) {
	var h results.History
	scope := results.Scope{Run: "a", Allowed: func(string) bool { return true }}
	tools := h.Tools(func() results.Scope { return scope })
	for range 129 {
		h.Add(scope, "check", "old", false)
	}
	if _, err := tools[1].Run(t.Context(), []byte(`{"id":"obs1"}`)); err == nil {
		t.Fatal("oldest retained")
	}
	h.Add(scope, "check", strings.Repeat("界", 500000)+"evidence", true)
	got, err := tools[0].Run(t.Context(), []byte(`{"query":"evidence"}`))
	if err != nil || !strings.Contains(got, "obs130") {
		t.Fatal(got, err)
	}
}

func TestLongLineQueryKeepsMatch(t *testing.T) {
	var h results.History
	scope := results.Scope{Run: "a", Allowed: func(string) bool { return true }}
	h.Add(scope, "check", "before\n"+strings.Repeat("界", 4000)+"FAIL", true)
	got, err := h.Tools(func() results.Scope { return scope })[1].Run(t.Context(), []byte(`{"id":"obs1","query":"FAIL","context":1,"limit":1}`))
	if err != nil || !strings.Contains(got, "FAIL") {
		t.Fatal(got, err)
	}
}

func TestCompareLogs(t *testing.T) {
	var h results.History
	scope := results.Scope{Run: "a", Allowed: func(tool string) bool { return tool == "logs" }}
	h.Add(scope, "logs", "api 502 request=1234\nqueue stopped", false)
	h.Add(scope, "logs", "2026-12-27T12:34:00Z api 502 request=1235\napi 503\n2026-12-27T12:35:00Z api 502 request=1236", false)
	h.Add(scope, "other", "hidden", false)
	read := h.Tools(func() results.Scope { return scope })[1].Run
	got, err := read(t.Context(), []byte(`{"id":"obs2","logs":true,"compare":"obs1"}`))
	for _, want := range []string{"3 patterns", "count=2 before=1 lines=1..3 time=2026-12-27T12:34:00Z..2026-12-27T12:35:00Z", "count=0 before=1 queue stopped", "count=1 before=0 lines=2..2 api 503"} {
		if err != nil || !strings.Contains(got, want) {
			t.Errorf("want %q in %q (%v)", want, got, err)
		}
	}
	if got, err = read(t.Context(), []byte(`{"id":"obs2","logs":true,"compare":"obs3"}`)); err == nil {
		t.Fatal(got)
	}
}

func TestTimelineOrdersByInstantAndHonorsVisibility(t *testing.T) {
	var h results.History
	scope := results.Scope{Run: "a", Allowed: func(tool string) bool { return tool == "logs" }}
	h.Add(scope, "logs", "untimed\n2026-12-27T12:01:00Z request\n2026-12-27T12:02:00Z after", false)
	h.Add(scope, "logs", "2026-12-27T13:00:00+01:00 start\n2026-12-27T12:00:01 unzoned", false)
	h.Add(scope, "other", "2026-12-27T12:00:01Z private", false)
	read := h.Tools(func() results.Scope { return scope })[1].Run
	args := `{"id":"obs1","timeline":["obs2"],"from":"2026-12-27T12:00:00Z","until":"2026-12-27T12:02:00Z"}`
	got, err := read(t.Context(), []byte(args))
	if err != nil || !strings.Contains(got, "2 events") || !strings.Contains(got, "2 lines without") || !strings.Contains(got, "obs2:1") || strings.Index(got, "obs2:1") >= strings.Index(got, "obs1:2") || strings.Contains(got, "after") {
		t.Fatal(got, err)
	}
	if got, err = read(t.Context(), []byte(strings.Replace(args, "obs2", "obs3", 1))); err == nil || got != "" {
		t.Fatal(got, err)
	}
}
