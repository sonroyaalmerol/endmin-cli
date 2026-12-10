package availability

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports/portstest"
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

	for _, route := range []Route{RouteGLM, RouteMimo, RouteGo} {
		if _, err := ScoutReading(context.Background(), fake, doer, Endpoints{}, route); err != nil {
			t.Fatalf("ScoutReading(%q) with default endpoints err = %v", route, err)
		}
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

func TestDefaultDoerHasNoBackstopTimeout(t *testing.T) {
	client, ok := DefaultDoer().(*http.Client)
	if !ok || client.Timeout != 0 || client.CheckRedirect == nil {
		t.Fatalf("DefaultDoer() = %+v, want an http.Client without a timeout that still blocks redirects", client)
	}
	if err := client.CheckRedirect(&http.Request{}, nil); !errors.Is(err, errRedirectBlocked) {
		t.Fatalf("CheckRedirect() = %v, want redirects blocked", err)
	}
}
