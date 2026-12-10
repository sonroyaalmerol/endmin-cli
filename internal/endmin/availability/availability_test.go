package availability

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports/portstest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

func TestGuardrails_ChooseReplacementNoUI(t *testing.T) {
	agentDir := t.TempDir()
	fake := portstest.New(agentDir, t.TempDir())
	fake.SetHasUI(false)

	got, err := ChooseReplacement(context.Background(), fake, role.Scout, "zai/glm", "zai/glm", nil, "429", true)
	if err != nil {
		t.Fatalf("ChooseReplacement err = %v", err)
	}
	if got != "" {
		t.Fatalf("ChooseReplacement no UI = %q, want empty", got)
	}
	saved, err := LoadReplacement(agentDir, role.Scout)
	if err != nil {
		t.Fatalf("LoadReplacement err = %v", err)
	}
	if saved != nil {
		t.Fatalf("LoadReplacement after no-UI ChooseReplacement = %+v, want nil", saved)
	}
}

func TestGuardrails_TimeoutFailure(t *testing.T) {
	deadline := `AGY_ERROR: {"short_error":"print timeout after 1m30s while the agent was waiting on 1 background task(s)","status":"DEADLINE_EXCEEDED","reason":"print_timeout"}`
	if !TimeoutFailure(deadline) {
		t.Fatalf("TimeoutFailure(deadline) = false, want true")
	}
	if TimeoutFailure("429 quota") {
		t.Fatalf("TimeoutFailure(429 quota) = true, want false")
	}
	if !TimeoutFailure("Implementation worker timed out.") {
		t.Fatalf("TimeoutFailure(timed out) = false, want true")
	}
}

func TestReplacementStoreRoundTrip(t *testing.T) {
	agentDir := t.TempDir()

	initial, err := LoadReplacement(agentDir, role.Primary)
	if err != nil || initial != nil {
		t.Fatalf("LoadReplacement missing = (%+v, %v), want (nil, nil)", initial, err)
	}

	want := Replacement{
		Original:    "zai/glm-5.4",
		Selected:    "ollama-cloud/mimo-v2.6-flash",
		Blocked:     "zai/glm-5.4",
		BlockedPool: "zai",
		CheckAfter:  1796610931000,
	}
	if err := SaveReplacement(agentDir, role.Primary, want); err != nil {
		t.Fatalf("SaveReplacement err = %v", err)
	}

	path := ReplacementPath(agentDir, role.Primary)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat(%q) err = %v", path, err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("mode = %o, want 0600", perm)
	}

	rawBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile err = %v", err)
	}
	var rawMap map[string]any
	if err := json.Unmarshal(rawBytes, &rawMap); err != nil {
		t.Fatalf("Unmarshal raw json err = %v", err)
	}
	for _, field := range []string{"original", "selected", "blocked", "blockedPool", "checkAfter"} {
		if _, ok := rawMap[field]; !ok {
			t.Fatalf("missing JSON field %q in %s", field, string(rawBytes))
		}
	}

	got, err := LoadReplacement(agentDir, role.Primary)
	if err != nil || got == nil || *got != want {
		t.Fatalf("LoadReplacement = (%+v, %v), want (%+v, nil)", got, err, want)
	}

	if err := os.WriteFile(ReplacementPath(agentDir, role.Reviewer), []byte(`{"selected":"x"}`), 0o600); err != nil {
		t.Fatalf("WriteFile incomplete json err = %v", err)
	}
	incomplete, err := LoadReplacement(agentDir, role.Reviewer)
	if err != nil || incomplete != nil {
		t.Fatalf("LoadReplacement incomplete = (%+v, %v), want (nil, nil)", incomplete, err)
	}

	if err := ClearReplacement(agentDir, role.Primary); err != nil {
		t.Fatalf("ClearReplacement err = %v", err)
	}
	if err := ClearReplacement(agentDir, role.Primary); err != nil {
		t.Fatalf("ClearReplacement second call err = %v", err)
	}
	after, err := LoadReplacement(agentDir, role.Primary)
	if err != nil || after != nil {
		t.Fatalf("LoadReplacement after clear = (%+v, %v), want (nil, nil)", after, err)
	}
}

func TestFailureClassification(t *testing.T) {
	if !AvailabilityFailure("HTTP 429 quota reached") || !QuotaFailure("HTTP 429 quota reached") {
		t.Fatalf("expected 429 quota to match both availability and quota failure")
	}
	if got := FailureLabel("HTTP 429 quota reached"); got != "429" {
		t.Fatalf("FailureLabel(429) = %q, want 429", got)
	}
	if got := FailureLabel("resource_exhausted on model"); got != LabelQuotaExhausted {
		t.Fatalf("FailureLabel(resource_exhausted) = %q, want %q", got, LabelQuotaExhausted)
	}
	if !AvailabilityFailure("service unavailable") || QuotaFailure("service unavailable") {
		t.Fatalf("service unavailable classification mismatch")
	}
	if got := FailureLabel("service unavailable"); got != LabelProviderUnavailable {
		t.Fatalf("FailureLabel(service unavailable) = %q, want %q", got, LabelProviderUnavailable)
	}
	if AvailabilityFailure("syntax error in foo.go") {
		t.Fatalf("unexpected AvailabilityFailure match")
	}
}

func TestChooseReplacementAndResolveModel(t *testing.T) {
	agentDir := t.TempDir()
	fake := portstest.New(agentDir, t.TempDir())
	nowMs := int64(1_000_000)
	fake.NowFn = func() time.Time {
		return time.UnixMilli(nowMs)
	}

	zaiReady := false
	candidates := []Candidate{
		{
			Key: "zai/glm-5.4",
			Availability: func(context.Context) (Availability, error) {
				if zaiReady {
					return Availability{Status: StatusReady, Detail: "90% included headroom"}, nil
				}
				return Availability{Status: StatusDepleted, Detail: "0% included headroom"}, nil
			},
		},
		{
			Key: "zai/glm-5.3-flash",
			Availability: func(context.Context) (Availability, error) {
				return Availability{Status: StatusReady, Detail: "80% included headroom"}, nil
			},
		},
		{
			Key: "ollama-cloud/mimo-v2.6-flash",
			Availability: func(context.Context) (Availability, error) {
				return Availability{Status: StatusReady, Detail: "40% included headroom"}, nil
			},
		},
		{
			Key: "anthropic/claude-sonnet-4",
			Availability: func(context.Context) (Availability, error) {
				return Availability{Status: StatusUnknown, Detail: DetailQuotaMeterUnavailable}, nil
			},
		},
	}

	var seenTitle string
	var seenOptions []string
	fake.SelectFn = func(_ context.Context, title string, options []string) (string, bool) {
		seenTitle = title
		seenOptions = options
		for _, opt := range options {
			if strings.HasPrefix(opt, "ollama-cloud/") {
				return opt, true
			}
		}
		return "", false
	}

	ctx := context.Background()
	chosen, err := ChooseReplacement(ctx, fake, role.Primary, "zai/glm-5.4", "zai/glm-5.4", candidates, "429", true)
	if err != nil {
		t.Fatalf("ChooseReplacement err = %v", err)
	}
	if chosen != "ollama-cloud/mimo-v2.6-flash" {
		t.Fatalf("chosen = %q, want ollama-cloud/mimo-v2.6-flash", chosen)
	}
	wantTitle := "primary: zai/glm-5.4 unavailable (429). Choose a temporary replacement."
	if seenTitle != wantTitle {
		t.Fatalf("title = %q, want %q", seenTitle, wantTitle)
	}
	for _, opt := range seenOptions {
		if strings.HasPrefix(opt, "zai/") {
			t.Fatalf("blocked pool zai offered in options: %v", seenOptions)
		}
	}
	wantOptions := []string{
		"ollama-cloud/mimo-v2.6-flash — 40% included headroom",
		"anthropic/claude-sonnet-4 — quota meter unavailable",
		WaitOption,
	}
	if !slices.Equal(seenOptions, wantOptions) {
		t.Fatalf("options = %v, want %v", seenOptions, wantOptions)
	}

	zaiReady = true
	nowMs += 60_000
	held, err := ResolveModel(ctx, fake, role.Primary, "zai/glm-5.4", candidates, true)
	if err != nil || held != "ollama-cloud/mimo-v2.6-flash" {
		t.Fatalf("ResolveModel during cooldown = (%q, %v), want (ollama-cloud/mimo-v2.6-flash, nil)", held, err)
	}

	nowMs += CooldownMillis
	restored, err := ResolveModel(ctx, fake, role.Primary, "zai/glm-5.4", candidates, true)
	if err != nil || restored != "zai/glm-5.4" {
		t.Fatalf("ResolveModel after cooldown = (%q, %v), want (zai/glm-5.4, nil)", restored, err)
	}
	if len(fake.Notifies) != 1 || fake.Notifies[0] != (portstest.NotifyCall{Level: ports.LevelInfo, Message: "primary: restored zai/glm-5.4"}) {
		t.Fatalf("notifies = %+v, want restored info notice", fake.Notifies)
	}
	if rep, err := LoadReplacement(agentDir, role.Primary); err != nil || rep != nil {
		t.Fatalf("expected replacement cleared on restore, got (%+v, %v)", rep, err)
	}
}

func TestModelCandidatesAndExtraCap(t *testing.T) {
	var zaiHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		zaiHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"limits":[{"percentage":10}]}}`))
	}))
	defer srv.Close()

	fake := portstest.New(t.TempDir(), t.TempDir())
	fake.APIKeyFn = func(_ context.Context, provider string) (string, error) {
		if provider == "noauth" {
			return "", nil
		}
		return "key", nil
	}

	avail := []ports.Model{
		{Provider: "ollama-cloud", ID: "mimo-v2.6-flash", Name: "Mimo"},
		{Provider: "zai", ID: "glm-5.3-flash"},
	}
	for i := range 20 {
		avail = append(avail, ports.Model{Provider: "custom", ID: fmt.Sprintf("m-%02d", i)})
	}
	fake.AvailableFn = func(context.Context) ([]ports.Model, error) {
		return avail, nil
	}

	endpoints := Endpoints{
		GLM:  srv.URL + "/glm",
		Mimo: srv.URL + "/mimo",
		Go:   srv.URL + "/go",
	}

	prim, err := PrimaryCandidates(context.Background(), fake, srv.Client(), endpoints, "zai/glm-5.4", "zai/glm-5.4", []string{
		"zai/glm-5.3-flash",
		"zai/glm-5.4",
		"ollama-cloud/mimo-v2.6-flash",
		"opencode-go/mimo-v2.6-flash",
	}, nil)
	if err != nil {
		t.Fatalf("PrimaryCandidates err = %v", err)
	}
	if len(prim) != 1+2+MaxExtraCandidates {
		t.Fatalf("len(PrimaryCandidates) = %d, want %d", len(prim), 1+2+MaxExtraCandidates)
	}
	if prim[0].Key != "zai/glm-5.4" || prim[1].Key != "zai/glm-5.3-flash" || prim[2].Key != "ollama-cloud/mimo-v2.6-flash" {
		t.Fatalf("unexpected preference prefix: %q, %q, %q", prim[0].Key, prim[1].Key, prim[2].Key)
	}

	ctx := context.Background()
	a1, err := prim[0].Availability(ctx)
	if err != nil || a1.Status != StatusReady {
		t.Fatalf("prim[0] availability = (%+v, %v)", a1, err)
	}
	a2, err := prim[1].Availability(ctx)
	if err != nil || a2.Status != StatusReady {
		t.Fatalf("prim[1] availability = (%+v, %v)", a2, err)
	}
	if got := zaiHits.Load(); got != 1 {
		t.Fatalf("zai quota endpoint hit %d times, want 1", got)
	}

	unmetered, err := prim[3].Availability(ctx)
	if err != nil || unmetered != (Availability{Status: StatusReady, Detail: DetailQuotaUnmetered}) {
		t.Fatalf("a listed model without a quota meter is ready: (%+v, %v)", unmetered, err)
	}

	noAuth := ModelCandidates(fake, srv.Client(), endpoints, []string{"noauth/m1"})
	na, err := noAuth[0].Availability(ctx)
	if err != nil || na != (Availability{Status: StatusUnavailable, Detail: DetailModelOrCredentialUnavailable}) {
		t.Fatalf("noauth availability = (%+v, %v)", na, err)
	}
}

func TestPrimaryCandidatesExcludeProviders(t *testing.T) {
	fake := portstest.New(t.TempDir(), t.TempDir())
	fake.AvailableFn = func(context.Context) ([]ports.Model, error) {
		return []ports.Model{
			{Provider: "cloudflare-workers-ai", ID: "clef-flash"},
			{Provider: "zai", ID: "glm-5.4"},
		}, nil
	}
	candidates, err := PrimaryCandidates(context.Background(), fake, nil, Endpoints{}, "cloudflare-workers-ai/clef-flash", "cloudflare-workers-ai/clef-flash", []string{"cloudflare-workers-ai/clef-flash", "zai/glm-5.4"}, func(provider string) bool {
		return provider == "cloudflare-workers-ai"
	})
	if err != nil || !slices.Equal(keysOf(candidates), []string{"zai/glm-5.4"}) {
		t.Fatalf("PrimaryCandidates = (%q, %v)", keysOf(candidates), err)
	}
}

func TestPrimaryCandidatesNeedAListedInventory(t *testing.T) {
	fake := portstest.New(t.TempDir(), t.TempDir())
	fake.APIKeyFn = func(context.Context, string) (string, error) { return "key", nil }
	fake.AvailableFn = func(context.Context) ([]ports.Model, error) {
		return nil, errors.New("models.json: invalid JSON")
	}
	candidates, err := PrimaryCandidates(context.Background(), fake, nil, Endpoints{}, "zai/glm-5.4", "zai/glm-5.4", []string{"ollama-cloud/mimo-v2.6-flash"}, nil)
	if err == nil || err.Error() != DetailModelsUnavailable+": models.json: invalid JSON" || candidates != nil {
		t.Fatalf("an inventory the harness could not list must surface its error and offer nothing: (%q, %v)", keysOf(candidates), err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	fake.AvailableFn = func(ctx context.Context) ([]ports.Model, error) { return nil, ctx.Err() }
	if _, err = PrimaryCandidates(cancelled, fake, nil, Endpoints{}, "a/b", "a/b", nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled listing must surface cancellation: %v", err)
	}
	withoutHost, err := PrimaryCandidates(context.Background(), nil, nil, Endpoints{}, "zai/glm-5.4", "zai/glm-5.4", []string{"ollama-cloud/mimo-v2.6-flash"}, nil)
	if err != nil || !slices.Equal(keysOf(withoutHost), []string{"zai/glm-5.4"}) {
		t.Fatalf("without a host only the current model is a candidate, since nothing lists the preferences: (%+v, %v)", keysOf(withoutHost), err)
	}
}

func keysOf(candidates []Candidate) []string {
	out := make([]string, 0, len(candidates))
	for _, c := range candidates {
		out = append(out, c.Key)
	}
	return out
}

func TestPrimaryCandidateKeysFollowPreferences(t *testing.T) {
	available := []string{
		"custom/x",
		"zai/glm-5.3-flash",
		"zai/glm-5.3-flash",
		"ollama-cloud/mimo-v2.6-flash",
		"custom/y",
	}
	preferences := []string{"opencode-go/mimo-v2.6-flash", "ollama-cloud/mimo-v2.6-flash", "zai/glm-5.3-flash"}
	got := PrimaryCandidateKeys(available, "orig/a", "cur/b", preferences)
	want := []string{"orig/a", "cur/b", "ollama-cloud/mimo-v2.6-flash", "zai/glm-5.3-flash", "custom/x", "custom/y"}
	if !slices.Equal(got, want) {
		t.Fatalf("PrimaryCandidateKeys = %q, want %q", got, want)
	}

	got = PrimaryCandidateKeys(available, "orig/a", "orig/a", nil)
	want = []string{"orig/a", "orig/a", "custom/x", "zai/glm-5.3-flash", "ollama-cloud/mimo-v2.6-flash", "custom/y"}
	if !slices.Equal(got, want) {
		t.Fatalf("PrimaryCandidateKeys without preferences = %q, want %q", got, want)
	}

	many := make([]string, 0, MaxExtraCandidates+5)
	for i := range MaxExtraCandidates + 5 {
		many = append(many, fmt.Sprintf("custom/m-%02d", i))
	}
	got = PrimaryCandidateKeys(many, "orig/a", "cur/b", nil)
	if len(got) != 2+MaxExtraCandidates {
		t.Fatalf("len(PrimaryCandidateKeys) = %d, want %d", len(got), 2+MaxExtraCandidates)
	}
	if got[0] != "orig/a" || got[1] != "cur/b" || got[2] != "custom/m-00" || got[len(got)-1] != fmt.Sprintf("custom/m-%02d", MaxExtraCandidates-1) {
		t.Fatalf("PrimaryCandidateKeys cap = %q", got)
	}
}
