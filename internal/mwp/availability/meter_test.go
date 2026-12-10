package availability

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sonroyaalmerol/snry-agy/internal/mwp/modelconfig"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/ports"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/ports/portstest"
)

type keySource func(ctx context.Context, provider string) (string, error)

func (k keySource) APIKey(ctx context.Context, provider string) (string, error) {
	return k(ctx, provider)
}

func rawResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func readingEndpoints() Endpoints {
	return Endpoints{GLM: "http://quota/glm", Mimo: "http://quota/mimo", Go: "http://quota/go"}
}

func nearUtil(t *testing.T, got, want float64) {
	t.Helper()
	if diff := got - want; diff > 1e-9 || diff < -1e-9 {
		t.Fatalf("util = %v, want %v", got, want)
	}
}

func TestScoutReadingReportsUtilization(t *testing.T) {
	keyed := portstest.New(t.TempDir(), t.TempDir())
	keyed.APIKeyFn = func(context.Context, string) (string, error) { return "key", nil }
	keyless := keySource(func(context.Context, string) (string, error) { return "", nil })
	cases := []struct {
		name      string
		route     Route
		status    int
		body      string
		keys      KeySource
		want      Availability
		util      float64
		hasUtil   bool
		wantCalls int
	}{
		{"glm used percentages", RouteGLM, 200, `{"success":true,"data":{"limits":[{"percentage":20},{"percentage":65}]}}`, keyed.Models(), Availability{StatusReady, "35% included headroom"}, 0.65, true, 1},
		{"glm exhausted", RouteGLM, 200, `{"success":true,"data":{"limits":[{"percentage":100}]}}`, keyed.Models(), Availability{StatusDepleted, "0% included headroom"}, 1, true, 1},
		{"mimo remaining percentages", RouteMimo, 200, `{"included":{"session":{"remaining_percent":25},"weekly":{"remaining_percent":50}}}`, keyed.Models(), Availability{StatusReady, "25% included headroom"}, 0.75, true, 1},
		{"mimo balance", RouteMimo, 200, `{"included":{"balance_usd":6,"allowance_usd":60}}`, keyed.Models(), Availability{StatusReady, "10% included headroom"}, 0.9, true, 1},
		{"go used percentages", RouteGo, 200, `{"usage":{"rolling":{"status":"ok","percent":10},"weekly":{"status":"ok","percent":25},"monthly":{"status":"ok","percent":5}}}`, keyed.Models(), Availability{StatusReady, "75% included headroom"}, 0.25, true, 1},
		{"go rate-limited", RouteGo, 200, `{"usage":{"rolling":{"status":"rate-limited"}}}`, keyed.Models(), Availability{StatusDepleted, "0% included headroom"}, 1, true, 1},
		{"http 429", RouteGLM, 429, ``, keyed.Models(), Availability{StatusDepleted, "quota check returned HTTP 429"}, 0, false, 1},
		{"http 401", RouteGLM, 401, ``, keyed.Models(), Availability{StatusUnavailable, "quota check returned HTTP 401"}, 0, false, 1},
		{"unparseable body", RouteGLM, 200, `{"success":true,"data":{"limits":[]}}`, keyed.Models(), Availability{StatusUnknown, "quota unknown"}, 0, false, 1},
		{"invalid json", RouteGLM, 200, `{broken`, keyed.Models(), Availability{StatusUnknown, "zai quota check unavailable"}, 0, false, 1},
		{"empty key", RouteGLM, 200, `{}`, keyless, Availability{StatusUnavailable, "no credential"}, 0, false, 0},
		{"nil keys", RouteGo, 200, `{}`, nil, Availability{StatusUnavailable, "no credential"}, 0, false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			doer := doerFunc(func(*http.Request) (*http.Response, error) {
				calls++
				return rawResponse(tc.status, tc.body), nil
			})
			reading, err := ScoutReading(context.Background(), tc.keys, doer, readingEndpoints(), tc.route)
			if err != nil {
				t.Fatalf("ScoutReading err = %v", err)
			}
			if reading.Availability != tc.want {
				t.Fatalf("availability = %+v, want %+v", reading.Availability, tc.want)
			}
			if reading.HasUtil != tc.hasUtil {
				t.Fatalf("HasUtil = %v, want %v", reading.HasUtil, tc.hasUtil)
			}
			if tc.hasUtil {
				nearUtil(t, reading.Util, tc.util)
			} else if reading.Util != 0 {
				t.Fatalf("an unreadable meter must not invent a utilization, got %v", reading.Util)
			}
			if calls != tc.wantCalls {
				t.Fatalf("doer calls = %d, want %d", calls, tc.wantCalls)
			}
			avail, err := ScoutAvailability(context.Background(), tc.keys, doer, readingEndpoints(), tc.route)
			if err != nil || avail != tc.want {
				t.Fatalf("ScoutAvailability = (%+v, %v), want (%+v, nil)", avail, err, tc.want)
			}
		})
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ScoutReading(cancelled, keyed.Models(), nil, readingEndpoints(), RouteGLM); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled reading must surface cancellation: %v", err)
	}
}

func TestGeminiReadingReportsUtilization(t *testing.T) {
	cases := []struct {
		name    string
		stdout  string
		want    Availability
		util    float64
		hasUtil bool
	}{
		{
			"min fraction",
			`{"command":{"data":{"groups":[{"name":"Gemini Models","buckets":[{"remaining_fraction":0.85},{"remaining_fraction":0.5},{"disabled":true,"remaining_fraction":0}]}]}}}`,
			Availability{StatusReady, "50% Gemini quota remaining"}, 0.5, true,
		},
		{
			"exhausted",
			`{"command":{"data":{"groups":[{"name":"Gemini Models","buckets":[{"remaining_fraction":0}]}]}}}`,
			Availability{StatusDepleted, "0% Gemini quota remaining"}, 1, true,
		},
		{
			"over-full fraction clamps",
			`{"command":{"data":{"groups":[{"name":"Gemini Models","buckets":[{"remaining_fraction":1.5}]}]}}}`,
			Availability{StatusReady, "150% Gemini quota remaining"}, 0, true,
		},
		{
			"missing fraction",
			`{"command":{"data":{"groups":[{"name":"Gemini Models","buckets":[{"remaining_fraction":0.4},{}]}]}}}`,
			Availability{StatusUnknown, "quota could not be verified"}, 0, false,
		},
		{
			"no group",
			`{"command":{"data":{"groups":[{"name":"Other","buckets":[{"remaining_fraction":0.5}]}]}}}`,
			Availability{StatusUnknown, "quota could not be verified"}, 0, false,
		},
		{
			"non-zero exit",
			`not json`,
			Availability{StatusUnknown, "quota could not be verified"}, 0, false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := CommandFunc(func(_ context.Context, name string, args []string) (CommandOutput, error) {
				if name != "agy" || len(args) != 2 || args[0] != "usage" {
					t.Fatalf("command = %s %v, want agy usage --json", name, args)
				}
				code := 0
				if tc.name == "non-zero exit" {
					code = 1
				}
				return CommandOutput{Code: code, Stdout: tc.stdout}, nil
			})
			reading, err := GeminiReading(context.Background(), runner)
			if err != nil {
				t.Fatalf("GeminiReading err = %v", err)
			}
			if reading.Availability != tc.want || reading.HasUtil != tc.hasUtil {
				t.Fatalf("reading = %+v, want %+v with HasUtil %v", reading, tc.want, tc.hasUtil)
			}
			if tc.hasUtil {
				nearUtil(t, reading.Util, tc.util)
			} else if reading.Util != 0 {
				t.Fatalf("an unverified meter must not invent a utilization, got %v", reading.Util)
			}
			avail, err := GeminiQuota(context.Background(), runner)
			if err != nil || avail != tc.want {
				t.Fatalf("GeminiQuota = (%+v, %v), want (%+v, nil)", avail, err, tc.want)
			}
		})
	}

	reading, err := GeminiReading(context.Background(), nil)
	if err != nil || reading != (Reading{Status: StatusUnknown, Detail: DetailQuotaCheckUnavailable}) {
		t.Fatalf("nil runner = (%+v, %v), want an unknown reading without utilization", reading, err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := GeminiReading(cancelled, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled reading must surface cancellation: %v", err)
	}
}

type quotaServer struct {
	*httptest.Server
	mu   sync.Mutex
	hits map[string]int
}

func newQuotaServer(t *testing.T, bodies map[string]string, delay time.Duration) *quotaServer {
	t.Helper()
	srv := &quotaServer{hits: map[string]int{}}
	srv.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.mu.Lock()
		srv.hits[r.URL.Path]++
		srv.mu.Unlock()
		time.Sleep(delay)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(bodies[r.URL.Path]))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (s *quotaServer) endpoints() Endpoints {
	return Endpoints{GLM: s.URL + "/glm", Mimo: s.URL + "/mimo", Go: s.URL + "/go"}
}

func (s *quotaServer) hitCounts() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]int, len(s.hits))
	maps.Copy(out, s.hits)
	return out
}

func keyedModels(t *testing.T, keys ...string) ports.Models {
	t.Helper()
	fake := portstest.New(t.TempDir(), t.TempDir())
	fake.APIKeyFn = func(context.Context, string) (string, error) { return "key", nil }
	models := make([]ports.Model, 0, len(keys))
	for _, key := range keys {
		provider, id, _ := strings.Cut(key, "/")
		models = append(models, ports.Model{Provider: provider, ID: id})
	}
	fake.AvailableFn = func(context.Context) ([]ports.Model, error) { return models, nil }
	return fake.Models()
}

func TestMeterProbesEachProviderOncePerDispatch(t *testing.T) {
	srv := newQuotaServer(t, map[string]string{
		"/glm":  `{"success":true,"data":{"limits":[{"percentage":40}]}}`,
		"/mimo": `{"included":{"session":{"remaining_percent":100}}}`,
		"/go":   `{"usage":{"rolling":{"status":"ok","percent":95},"weekly":{"status":"ok","percent":95},"monthly":{"status":"ok","percent":95}}}`,
	}, 20*time.Millisecond)
	var usage atomic.Int32
	gemini := func(ctx context.Context) (Reading, error) {
		usage.Add(1)
		time.Sleep(20 * time.Millisecond)
		return GeminiReading(ctx, CommandFunc(func(context.Context, string, []string) (CommandOutput, error) {
			return CommandOutput{Stdout: `{"command":{"data":{"groups":[{"name":"Gemini Models","buckets":[{"remaining_fraction":0.25}]}]}}}`}, nil
		}))
	}
	meter := NewMeter(keyedModels(t, "zai/glm-5.4", "ollama-cloud/kimi-k2.7-code", "opencode-go/deepseek-v4.1-flash", "custom/m1", "antigravity/gemini-4-carbon-medium"), srv.Client(), srv.endpoints(), gemini)
	ctx := context.Background()

	util, ok := meter.Utilization(ctx, "ollama-cloud/kimi-k2.7-code")
	if !ok || util != 0 {
		t.Fatalf("ollama-cloud utilization = (%v, %v), want (0, true)", util, ok)
	}

	var wg sync.WaitGroup
	readings := make([]Reading, 8)
	errs := make([]error, 8)
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			readings[idx], errs[idx] = meter.Probe(ctx, "ollama-cloud")
		}(i)
	}
	wg.Wait()
	for i, reading := range readings {
		if errs[i] != nil || !reading.HasUtil || reading.Util != 0 || reading.Status != StatusReady {
			t.Fatalf("concurrent probe %d = (%+v, %v)", i, reading, errs[i])
		}
	}

	wantAvail := map[string]Availability{
		"zai/glm-5.4":                     {StatusReady, "60% included headroom"},
		"ollama-cloud/kimi-k2.7-code":     {StatusReady, "100% included headroom"},
		"opencode-go/deepseek-v4.1-flash": {StatusReady, "5% included headroom"},
		"custom/m1":                       {StatusReady, DetailQuotaUnmetered},
	}
	for key, want := range wantAvail {
		candidates := meter.Candidates([]string{key, key})
		if len(candidates) != 1 || candidates[0].Key != key {
			t.Fatalf("Candidates(%q) = %+v, want one deduplicated candidate", key, candidates)
		}
		for range 2 {
			avail, err := candidates[0].Availability(ctx)
			if err != nil || avail != want {
				t.Fatalf("Candidates(%q).Availability = (%+v, %v), want (%+v, nil)", key, avail, err, want)
			}
		}
	}
	if util, ok := meter.Utilization(ctx, "opencode-go/deepseek-v4.1-flash"); !ok || util != 0.95 {
		t.Fatalf("opencode-go utilization = (%v, %v), want (0.95, true)", util, ok)
	}
	if util, ok := meter.Utilization(ctx, "zai/glm-5.4"); !ok || util != 0.4 {
		t.Fatalf("zai utilization = (%v, %v), want (0.4, true)", util, ok)
	}

	antigravity := meter.Antigravity()
	for range 2 {
		avail, err := antigravity(ctx)
		if err != nil || avail != (Availability{Status: StatusReady, Detail: "25% Gemini quota remaining"}) {
			t.Fatalf("Antigravity() = (%+v, %v)", avail, err)
		}
	}
	if util, ok := meter.Utilization(ctx, "antigravity/gemini-4-carbon-medium"); !ok || util != 0.75 {
		t.Fatalf("antigravity utilization = (%v, %v), want (0.75, true)", util, ok)
	}
	if reading, err := meter.Probe(ctx, modelconfig.AntigravityProvider); err != nil || !reading.HasUtil || reading.Util != 0.75 {
		t.Fatalf("Probe(antigravity) = (%+v, %v)", reading, err)
	}

	if want := map[string]int{"/glm": 1, "/mimo": 1, "/go": 1}; !maps.Equal(srv.hitCounts(), want) {
		t.Fatalf("quota endpoint hits = %v, want %v", srv.hitCounts(), want)
	}
	if got := usage.Load(); got != 1 {
		t.Fatalf("agy usage calls = %d, want 1", got)
	}
}

func TestMeterKeepsUnknownUtilizationExplicit(t *testing.T) {
	srv := newQuotaServer(t, map[string]string{
		"/mimo": `{"included":{"session":{"remaining_percent":30}}}`,
		"/go":   `{"usage":{"rolling":{"status":"ok","percent":10},"weekly":{"status":"ok","percent":10},"monthly":{"status":"ok","percent":10}}}`,
	}, 0)
	models := keyedModels(t, "ollama-cloud/kimi-k2.7-code", "opencode-go/deepseek-v4.1-flash", "custom/m1", "antigravity/gemini-4-carbon-medium")
	meter := NewMeter(models, srv.Client(), srv.endpoints(), nil)
	ctx := context.Background()

	if util, ok := meter.Utilization(ctx, "custom/m1"); ok || util != 0 {
		t.Fatalf("an unmetered provider has no utilization, got (%v, %v)", util, ok)
	}
	reading, err := meter.Probe(ctx, "custom")
	if err != nil || reading != (Reading{Status: StatusReady, Detail: DetailQuotaUnmetered}) {
		t.Fatalf("Probe(custom) = (%+v, %v), want ready and unmetered without utilization", reading, err)
	}
	if avail, err := meter.Antigravity()(ctx); err != nil || avail != (Availability{Status: StatusUnavailable, Detail: DetailQuotaCheckUnavailable}) {
		t.Fatalf("Antigravity() without a Gemini check = (%+v, %v)", avail, err)
	}
	if util, ok := meter.Utilization(ctx, "antigravity/gemini-4-carbon-medium"); ok || util != 0 {
		t.Fatalf("without a Gemini check the utilization stays unknown, got (%v, %v)", util, ok)
	}
	if hits := srv.hitCounts(); len(hits) != 0 {
		t.Fatalf("nothing metered was probed yet, hits = %v", hits)
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := meter.Probe(cancelled, "zai"); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled probe must surface cancellation: %v", err)
	}
	if util, ok := meter.Utilization(cancelled, "zai/glm-5.4"); ok || util != 0 {
		t.Fatalf("a cancelled probe has no utilization, got (%v, %v)", util, ok)
	}
	if avail, err := meter.Candidates([]string{"ollama-cloud/kimi-k2.7-code"})[0].Availability(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled candidate must surface cancellation: (%+v, %v)", avail, err)
	}
	if hits := srv.hitCounts(); len(hits) != 0 {
		t.Fatalf("a cancelled probe must not reach the endpoint, hits = %v", hits)
	}

	keyless := portstest.New(t.TempDir(), t.TempDir())
	keyless.APIKeyFn = func(context.Context, string) (string, error) { return "", nil }
	blank := NewMeter(keyless.Models(), srv.Client(), srv.endpoints(), nil)
	if util, ok := blank.Utilization(ctx, "ollama-cloud/kimi-k2.7-code"); ok || util != 0 {
		t.Fatalf("without a credential the utilization stays unknown, got (%v, %v)", util, ok)
	}
	if avail, err := blank.Candidates([]string{"ollama-cloud/kimi-k2.7-code"})[0].Availability(ctx); err != nil || avail != (Availability{Status: StatusUnavailable, Detail: DetailModelOrCredentialUnavailable}) {
		t.Fatalf("a keyless candidate = (%+v, %v)", avail, err)
	}
	if hits := srv.hitCounts(); len(hits) != 0 {
		t.Fatalf("a keyless probe must not reach the endpoint, hits = %v", hits)
	}

	for key, want := range map[string]float64{"ollama-cloud/kimi-k2.7-code": 0.7, "opencode-go/deepseek-v4.1-flash": 0.1} {
		util, ok := meter.Utilization(ctx, key)
		if !ok {
			t.Fatalf("a parsed meter reports its utilization for %s, got (%v, %v)", key, util, ok)
		}
		nearUtil(t, util, want)
	}
	if want := map[string]int{"/mimo": 1, "/go": 1}; !maps.Equal(srv.hitCounts(), want) {
		t.Fatalf("quota endpoint hits = %v, want %v", srv.hitCounts(), want)
	}
}
