package availability

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/snry-agy/internal/mwp/ports/portstest"
)

type doerFunc func(req *http.Request) (*http.Response, error)

func (f doerFunc) Do(req *http.Request) (*http.Response, error) {
	return f(req)
}

func jsonResponse(status int, payload any) *http.Response {
	raw, _ := json.Marshal(payload)
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(raw)),
	}
}

func TestGuardrails_QuotaHeadroom(t *testing.T) {
	got, ok := QuotaHeadroom(RouteMimo, []byte(`{"included":{"balance_usd":0,"allowance_usd":60},"purchased":{"balance_usd":20}}`))
	if !ok || got != 0 {
		t.Fatalf("mimo depleted balance = (%v, %v), want (0, true)", got, ok)
	}

	got, ok = QuotaHeadroom(RouteMimo, []byte(`{"included":{"balance_usd":6,"allowance_usd":60}}`))
	if !ok || got != 10 {
		t.Fatalf("mimo 6/60 balance = (%v, %v), want (10, true)", got, ok)
	}

	got, ok = QuotaHeadroom(RouteGo, []byte(`{"usage":{"rolling":{"status":"rate-limited"}}}`))
	if !ok || got != 0 {
		t.Fatalf("go rate-limited = (%v, %v), want (0, true)", got, ok)
	}

	got, ok = QuotaHeadroom(RouteGLM, []byte(`{"success":true,"data":{"limits":[{"percentage":20},{"percentage":65}]}}`))
	if !ok || got != 35 {
		t.Fatalf("glm limits = (%v, %v), want (35, true)", got, ok)
	}

	if _, ok := QuotaHeadroom(RouteGLM, []byte(`{"success":false,"data":{"limits":[{"percentage":10}]}}`)); ok {
		t.Fatalf("glm success=false should fail")
	}

	if _, ok := QuotaHeadroom(RouteMimo, []byte(`{"included":{"session":null,"balance_usd":6,"allowance_usd":60}}`)); ok {
		t.Fatalf("mimo null window should fail")
	}

	if _, ok := QuotaHeadroom(RouteGo, []byte(`{"usage":{"rolling":{"status":"ok","percent":10}}}`)); ok {
		t.Fatalf("go missing weekly/monthly windows should fail")
	}

	got, ok = QuotaHeadroom(RouteGo, []byte(`{"usage":{"rolling":{"status":"ok","percent":10},"weekly":{"status":"ok","percent":25},"monthly":{"status":"ok","percent":5}}}`))
	if !ok || got != 75 {
		t.Fatalf("go all windows ok = (%v, %v), want (75, true)", got, ok)
	}
}

func TestGuardrails_SelectScout(t *testing.T) {
	var (
		mu              sync.Mutex
		zaiUsed         = 95.1
		ollamaRemaining = 8.0
		seenAuth        []string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenAuth = append(seenAuth, r.Header.Get("Authorization"))
		zu := zaiUsed
		or := ollamaRemaining
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/glm":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data": map[string]any{
					"limits": []any{map[string]any{"percentage": zu}},
				},
			})
		case "/mimo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"included":  map[string]any{"session": map[string]any{"remaining_percent": or}},
				"purchased": map[string]any{"balance_usd": 20},
			})
		case "/go":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"usage": map[string]any{
					"rolling": map[string]any{"status": "ok", "percent": 0},
					"weekly":  map[string]any{"status": "ok", "percent": 0},
					"monthly": map[string]any{"status": "ok", "percent": 0},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	endpoints := Endpoints{
		GLM:  srv.URL + "/glm",
		Mimo: srv.URL + "/mimo",
		Go:   srv.URL + "/go",
	}

	fake := portstest.New(t.TempDir(), t.TempDir())
	fake.APIKeyFn = func(context.Context, string) (string, error) {
		return "mock-key", nil
	}

	ctx := context.Background()

	route, err := SelectScout(ctx, fake.Models(), srv.Client(), endpoints, "")
	if err != nil || route != RouteMimo {
		t.Fatalf("SelectScout initial = (%q, %v), want (%q, nil)", route, err, RouteMimo)
	}

	mu.Lock()
	ollamaRemaining = 0
	mu.Unlock()

	route, err = SelectScout(ctx, fake.Models(), srv.Client(), endpoints, "")
	if err != nil || route != RouteGo {
		t.Fatalf("SelectScout fallback to go = (%q, %v), want (%q, nil)", route, err, RouteGo)
	}

	_, err = SelectScout(ctx, fake.Models(), srv.Client(), endpoints, RouteGLM)
	wantErr := "No scout provider has verified included quota. zai: 4% included headroom."
	if err == nil || !strings.Contains(err.Error(), "verified included quota") || err.Error() != wantErr {
		t.Fatalf("SelectScout forced glm err = %v, want %q", err, wantErr)
	}

	mu.Lock()
	zaiUsed = 0
	mu.Unlock()

	route, err = SelectScout(ctx, fake.Models(), srv.Client(), endpoints, "")
	if err != nil || route != RouteGLM {
		t.Fatalf("SelectScout restored glm = (%q, %v), want (%q, nil)", route, err, RouteGLM)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seenAuth) == 0 {
		t.Fatalf("expected HTTP requests with Authorization header")
	}
	for _, h := range seenAuth {
		if h != "Bearer mock-key" {
			t.Fatalf("Authorization = %q, want %q", h, "Bearer mock-key")
		}
	}
}

func TestGuardrails_ScoutHTTPSHosts(t *testing.T) {
	defs := DefaultEndpoints()
	if defs.GLM != "https://api.z.ai/api/monitor/usage/quota/limit" {
		t.Fatalf("DefaultEndpoints().GLM = %q", defs.GLM)
	}
	if defs.Mimo != "https://ollama.com/api/balance" {
		t.Fatalf("DefaultEndpoints().Mimo = %q", defs.Mimo)
	}
	if defs.Go != "https://opencode.ai/inference/go/v1/usage" {
		t.Fatalf("DefaultEndpoints().Go = %q", defs.Go)
	}

	var calls []*url.URL
	doer := doerFunc(func(req *http.Request) (*http.Response, error) {
		calls = append(calls, req.URL)
		switch req.URL.Hostname() {
		case "api.z.ai":
			return jsonResponse(http.StatusOK, map[string]any{
				"success": true,
				"data":    map[string]any{"limits": []any{map[string]any{"percentage": 96}}},
			}), nil
		case "ollama.com":
			return jsonResponse(http.StatusOK, map[string]any{
				"included": map[string]any{"session": map[string]any{"remaining_percent": 0}},
			}), nil
		default:
			return jsonResponse(http.StatusOK, map[string]any{
				"usage": map[string]any{
					"rolling": map[string]any{"status": "ok", "percent": 0},
					"weekly":  map[string]any{"status": "ok", "percent": 0},
					"monthly": map[string]any{"status": "ok", "percent": 0},
				},
			}), nil
		}
	})

	fake := portstest.New(t.TempDir(), t.TempDir())
	fake.APIKeyFn = func(context.Context, string) (string, error) {
		return "mock-key", nil
	}

	route, err := SelectScout(context.Background(), fake.Models(), doer, Endpoints{}, "")
	if err != nil || route != RouteGo {
		t.Fatalf("SelectScout with default endpoints = (%q, %v), want (%q, nil)", route, err, RouteGo)
	}
	if len(calls) != 3 {
		t.Fatalf("recorded %d calls, want 3", len(calls))
	}
	allowedHosts := []string{"api.z.ai", "ollama.com", "opencode.ai"}
	for _, u := range calls {
		if u.Scheme != "https" || !slices.Contains(allowedHosts, u.Hostname()) {
			t.Fatalf("unexpected quota URL %q", u.String())
		}
	}
}

func TestDefaultDoerHasBackstopTimeout(t *testing.T) {
	client, ok := DefaultDoer().(*http.Client)
	if !ok || client.Timeout != defaultHTTPTimeout || client.CheckRedirect == nil {
		t.Fatalf("DefaultDoer() = %+v, want an http.Client with a %s timeout that still blocks redirects", client, defaultHTTPTimeout)
	}
}

func TestScoutAvailabilityHTTPStatusesAndRedirects(t *testing.T) {
	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "/target", http.StatusFound)
		case "/429":
			w.WriteHeader(http.StatusTooManyRequests)
		case "/401":
			w.WriteHeader(http.StatusUnauthorized)
		case "/500":
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer redirectSrv.Close()

	fake := portstest.New(t.TempDir(), t.TempDir())
	ctx := context.Background()

	noCred, err := ScoutAvailability(ctx, fake.Models(), DefaultDoer(), Endpoints{GLM: redirectSrv.URL + "/redirect"}, RouteGLM)
	if err != nil || noCred != (Availability{Status: StatusUnavailable, Detail: "no credential"}) {
		t.Fatalf("missing key = (%+v, %v)", noCred, err)
	}

	fake.APIKeyFn = func(context.Context, string) (string, error) {
		return "key", nil
	}

	redir, err := ScoutAvailability(ctx, fake.Models(), DefaultDoer(), Endpoints{GLM: redirectSrv.URL + "/redirect"}, RouteGLM)
	if err != nil || redir != (Availability{Status: StatusUnknown, Detail: "zai quota check unavailable"}) {
		t.Fatalf("redirect = (%+v, %v)", redir, err)
	}

	dep, err := ScoutAvailability(ctx, fake.Models(), redirectSrv.Client(), Endpoints{GLM: redirectSrv.URL + "/429"}, RouteGLM)
	if err != nil || dep != (Availability{Status: StatusDepleted, Detail: "quota check returned HTTP 429"}) {
		t.Fatalf("429 = (%+v, %v)", dep, err)
	}

	unauth, err := ScoutAvailability(ctx, fake.Models(), redirectSrv.Client(), Endpoints{GLM: redirectSrv.URL + "/401"}, RouteGLM)
	if err != nil || unauth != (Availability{Status: StatusUnavailable, Detail: "quota check returned HTTP 401"}) {
		t.Fatalf("401 = (%+v, %v)", unauth, err)
	}

	unk, err := ScoutAvailability(ctx, fake.Models(), redirectSrv.Client(), Endpoints{GLM: redirectSrv.URL + "/500"}, RouteGLM)
	if err != nil || unk != (Availability{Status: StatusUnknown, Detail: "quota check returned HTTP 500"}) {
		t.Fatalf("500 = (%+v, %v)", unk, err)
	}
}

func TestGeminiQuota(t *testing.T) {
	ctx := context.Background()

	var gotName string
	var gotArgs []string
	readyRunner := CommandFunc(func(_ context.Context, name string, args []string) (CommandOutput, error) {
		gotName = name
		gotArgs = slices.Clone(args)
		return CommandOutput{
			Code:   0,
			Stdout: `{"command":{"data":{"groups":[{"name":"Gemini Models","buckets":[{"remaining_fraction":0.85},{"remaining_fraction":0.5},{"disabled":true,"remaining_fraction":0}]}]}}}`,
		}, nil
	})
	avail, err := GeminiQuota(ctx, readyRunner)
	if err != nil {
		t.Fatalf("GeminiQuota ready err = %v", err)
	}
	if gotName != "agy" || !slices.Equal(gotArgs, []string{"usage", "--json"}) {
		t.Fatalf("command = %q %v, want agy [usage --json]", gotName, gotArgs)
	}
	if avail != (Availability{Status: StatusReady, Detail: "50% Gemini quota remaining"}) {
		t.Fatalf("GeminiQuota ready = %+v", avail)
	}

	zeroRunner := CommandFunc(func(context.Context, string, []string) (CommandOutput, error) {
		return CommandOutput{
			Code:   0,
			Stdout: `{"command":{"data":{"groups":[{"name":"Gemini Models","buckets":[{"remaining_fraction":0}]}]}}}`,
		}, nil
	})
	avail, err = GeminiQuota(ctx, zeroRunner)
	if err != nil || avail != (Availability{Status: StatusDepleted, Detail: "0% Gemini quota remaining"}) {
		t.Fatalf("GeminiQuota zero = (%+v, %v)", avail, err)
	}

	missingFractionRunner := CommandFunc(func(context.Context, string, []string) (CommandOutput, error) {
		return CommandOutput{
			Code:   0,
			Stdout: `{"command":{"data":{"groups":[{"name":"Gemini Models","buckets":[{}]}]}}}`,
		}, nil
	})
	avail, err = GeminiQuota(ctx, missingFractionRunner)
	if err != nil || avail != (Availability{Status: StatusUnknown, Detail: "quota could not be verified"}) {
		t.Fatalf("GeminiQuota missing fraction = (%+v, %v)", avail, err)
	}

	nonZeroRunner := CommandFunc(func(context.Context, string, []string) (CommandOutput, error) {
		return CommandOutput{Code: 1, Stdout: "not json"}, nil
	})
	avail, err = GeminiQuota(ctx, nonZeroRunner)
	if err != nil || avail != (Availability{Status: StatusUnknown, Detail: "quota could not be verified"}) {
		t.Fatalf("GeminiQuota code 1 = (%+v, %v)", avail, err)
	}

	badJSONRunner := CommandFunc(func(context.Context, string, []string) (CommandOutput, error) {
		return CommandOutput{Code: 0, Stdout: "{broken"}, nil
	})
	avail, err = GeminiQuota(ctx, badJSONRunner)
	if err != nil || avail != (Availability{Status: StatusUnknown, Detail: "quota check unavailable"}) {
		t.Fatalf("GeminiQuota bad json = (%+v, %v)", avail, err)
	}

	errRunner := CommandFunc(func(context.Context, string, []string) (CommandOutput, error) {
		return CommandOutput{}, errors.New("exec failed")
	})
	avail, err = GeminiQuota(ctx, errRunner)
	if err != nil || avail != (Availability{Status: StatusUnknown, Detail: "quota check unavailable"}) {
		t.Fatalf("GeminiQuota runner error = (%+v, %v)", avail, err)
	}
}
