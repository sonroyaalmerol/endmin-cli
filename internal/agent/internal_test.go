package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/pubsub"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func newBenchRuntime(tb testing.TB) (*Runtime, *Session) {
	tb.Helper()
	done := make(chan struct{})
	rt := &Runtime{
		bus:      pubsub.New[Event](256),
		done:     done,
		sessions: make(map[string]*Session),
	}
	rt.perms = newPermissionBroker(func() time.Duration { return DefaultPermissionTimeout }, done, rt.emit)
	rt.SetPolicy(PolicyFunc(func(context.Context, PermissionRequest) (Decision, error) {
		return Decision{Verdict: VerdictAllow}, nil
	}))
	session := &Session{rt: rt, id: "session-bench", cwd: tb.TempDir()}
	rt.sessions[session.id] = session
	return rt, session
}

func benchFileContent(size int) []byte {
	if size <= 0 {
		return nil
	}
	line := []byte("0123456789abcdef\n")
	return bytes.Repeat(line, size/len(line)+1)
}

func writeBenchFile(tb testing.TB, session *Session, size int) []byte {
	tb.Helper()
	content := benchFileContent(size)
	if err := os.WriteFile(filepath.Join(session.Cwd(), "large.txt"), content, 0o644); err != nil {
		tb.Fatal(err)
	}
	return content
}

func BenchmarkReadTextFile(b *testing.B) {
	rt, session := newBenchRuntime(b)
	writeBenchFile(b, session, 1<<20)
	line, limit := 2, 1024
	cases := []struct {
		name string
		req  acp.ReadTextFileParams
	}{
		{name: "full", req: acp.ReadTextFileParams{SessionID: session.ID(), Path: "large.txt"}},
		{name: "lines", req: acp.ReadTextFileParams{SessionID: session.ID(), Path: "large.txt", Line: &line, Limit: &limit}},
	}
	ctx := context.Background()
	for _, testCase := range cases {
		b.Run(testCase.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := rt.readTextFile(ctx, testCase.req); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestWriteTracksOnlySuccessfulWrites(t *testing.T) {
	rt, session := newBenchRuntime(t)
	session.files = edit.New()
	path, err := session.resolvePath("file")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	req := acp.WriteTextFileParams{SessionID: session.ID(), Path: "file", Content: "first"}
	if err := rt.writeTextFile(t.Context(), req); err == nil || session.files.Knows(path) {
		t.Fatal("failed write recorded")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := rt.writeTextFile(t.Context(), req); err != nil || !session.files.Knows(path) {
		t.Fatalf("successful write missing from ledger: %v", err)
	}
}

func BenchmarkWriteTextFile(b *testing.B) {
	rt, session := newBenchRuntime(b)
	req := acp.WriteTextFileParams{SessionID: session.ID(), Path: "large.txt", Content: strings.Repeat("x", 1<<20)}
	ctx := context.Background()
	b.ReportAllocs()
	b.SetBytes(int64(len(req.Content)))
	for b.Loop() {
		if err := rt.writeTextFile(ctx, req); err != nil {
			b.Fatal(err)
		}
	}
}

// compactionTools is the tool list the framing charge is derived from. The spec
// is short so the expected numbers stay readable:
// len("read")+len("Read a file")+len(`{"type":"object"}`)+compactFramingBytes.
func referenceSliceLines(content string, line, limit *int) string {
	lines := strings.Split(content, "\n")
	start := 0
	if line != nil && *line > 1 {
		start = *line - 1
	}
	if start > len(lines) {
		start = len(lines)
	}
	end := len(lines)
	if limit != nil && *limit >= 0 && start+*limit < end {
		end = start + *limit
	}
	return strings.Join(lines[start:end], "\n")
}

func TestSliceLinesMatchesSplitJoin(t *testing.T) {
	contents := []string{
		"",
		"a",
		"a\n",
		"a\nb",
		"a\nb\n",
		"a\nb\nc\n",
		"a\nb\nc",
		"\n\n\n",
		"one\r\ntwo\r\nthree",
		strings.Repeat("line\n", 40),
		strings.Repeat("z", 10000) + "\nend",
	}
	lines := []*int{nil, new(-3), new(-1), new(0), new(1), new(2), new(3), new(4), new(5), new(41), new(1000)}
	limits := []*int{nil, new(-5), new(-1), new(0), new(1), new(2), new(3), new(4), new(1000)}
	for _, content := range contents {
		for _, line := range lines {
			for _, limit := range limits {
				want := referenceSliceLines(content, line, limit)
				got := sliceLines(content, line, limit)
				if got != want {
					t.Fatalf("content=%q line=%v limit=%v got=%q want=%q", content, showPtr(line), showPtr(limit), got, want)
				}
				if limit == nil || *limit < 0 {
					continue
				}
				streamed, err := readLines(strings.NewReader(content), line, *limit)
				if err != nil || streamed != want {
					t.Fatalf("streamed lines %v %v: got %q, %v, want %q", showPtr(line), showPtr(limit), streamed, err, want)
				}
			}
		}
	}
}

func showPtr(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}

func TestScratchEnvReplacesTempVariables(t *testing.T) {
	env := scratchEnv([]string{"PATH=/bin", "TMPDIR=/old", "TMP=/old-tmp", "OTHER=1"}, "/scratch")
	want := []string{"PATH=/bin", "OTHER=1", "TMPDIR=/scratch", "TMP=/scratch", "TEMP=/scratch"}
	if !reflect.DeepEqual(env, want) {
		t.Fatalf("env = %v, want %v", env, want)
	}
}

type fakeVirtual struct {
	files map[string][]byte
}

func (f fakeVirtual) Contains(path string) bool {
	_, ok := f.files[path]
	return ok
}

func (f fakeVirtual) ReadFile(path string) ([]byte, error) {
	data, ok := f.files[path]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return data, nil
}

func TestVirtualFSReadAndWrite(t *testing.T) {
	root := t.TempDir()
	workDir := filepath.Join(root, "work")
	agentDir := filepath.Join(root, "agent")
	runtime := &Runtime{sessions: map[string]*Session{}}
	session := &Session{rt: runtime, id: "s1", cwd: workDir}
	runtime.sessions["s1"] = session
	path := filepath.Join(agentDir, "workflows", "endmin", "runs", "run-abc123", "task.md")
	runtime.SetVirtualFS(fakeVirtual{files: map[string][]byte{path: []byte("one\ntwo\nthree\n")}})

	full, err := runtime.readTextFile(context.Background(), acp.ReadTextFileParams{SessionID: "s1", Path: path})
	if err != nil {
		t.Fatal(err)
	}
	if full.Content != "one\ntwo\nthree\n" {
		t.Fatalf("content = %q", full.Content)
	}
	line, limit := 2, 1
	window, err := runtime.readTextFile(context.Background(), acp.ReadTextFileParams{SessionID: "s1", Path: path, Line: &line, Limit: &limit})
	if err != nil {
		t.Fatal(err)
	}
	if window.Content != "two" {
		t.Fatalf("window = %q, want %q", window.Content, "two")
	}

	err = runtime.writeTextFile(context.Background(), acp.WriteTextFileParams{SessionID: "s1", Path: path, Content: "changed"})
	if err == nil || !errors.Is(err, ErrVirtualWrite) || !strings.Contains(err.Error(), "workflow_read") {
		t.Fatalf("virtual write = %v, want ErrVirtualWrite naming workflow_read", err)
	}
	if _, err := runtime.readTextFile(context.Background(), acp.ReadTextFileParams{SessionID: "s1", Path: filepath.Join(agentDir, "workflows", "endmin", "missing.md")}); err == nil {
		t.Fatal("a missing virtual file must not fall through to the disk read")
	}
}

// agyUsageJSON is the shape `agy usage --json` printed for a real account.
const agyUsageJSON = `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[` +
	`{"name":"Gemini Models","description":"Models within this group: Gemini 4 Neon, Gemini 4 Carbon, Orchestrator (Neon), Orchestrator (Carbon)","buckets":[` +
	`{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.538,"reset_time":"2026-12-19T22:12:06Z"},` +
	`{"id":"gemini-5h","window":"5h","remaining_fraction":0.867,"reset_time":"2026-12-15T05:03:46Z"}]},` +
	`{"name":"Claude and GPT models","description":"Models within this group: Claude Opus 5.5, Claude Sonnet 5.5","buckets":[` +
	`{"id":"3p-weekly","window":"weekly","remaining_fraction":1},{"id":"3p-5h","window":"5h","remaining_fraction":1}]}]}}}`

func TestAgyQuotaMatchesModelIdsToTheirGroup(t *testing.T) {
	groups, err := parseAgyQuota([]byte(agyUsageJSON))
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"gemini-4-neon-high":           "Gemini Models",
		"gemini-pro-orchestrator-neon": "Gemini Models",
		// Listed only as "Orchestrator (Carbon)": the group name's family word
		// still places it.
		"gemini-pro-orchestrator": "Gemini Models",
		"claude-opus-5-5-low":     "Claude and GPT models",
		"gpt-6-mini":              "Claude and GPT models",
	}
	for id, want := range cases {
		group, ok := QuotaFor(groups, id)
		if !ok || group.Name != want {
			t.Errorf("QuotaFor(%q) = %q, %v; want %q", id, group.Name, ok, want)
		}
	}
	if _, ok := QuotaFor(groups, "llama-5"); ok {
		t.Error("a model of no listed family must have no quota")
	}
	gemini, _ := QuotaFor(groups, "gemini-4-neon-high")
	if len(gemini.Buckets) != 2 || gemini.Buckets[1].Window != "5h" || gemini.Buckets[1].Remaining != 0.867 || gemini.Buckets[1].Reset.IsZero() {
		t.Fatalf("buckets = %+v", gemini.Buckets)
	}
}

type quotaDoer func(*http.Request) (*http.Response, error)

func (d quotaDoer) Do(req *http.Request) (*http.Response, error) { return d(req) }

type quotaSecrets map[string]string

func (s quotaSecrets) Secret(name string) (string, bool, error) {
	value, ok := s[name]
	return value, ok, nil
}

func TestAPIQuotaReadsEachPlanEndpoint(t *testing.T) {
	cases := []struct {
		name, baseURL, wantURL, body string
		want                         []QuotaBucket
	}{
		{
			name:    "ollama-cloud",
			baseURL: "https://ollama.com/v1",
			wantURL: "https://ollama.com/api/balance",
			body:    `{"included":{"session":{"remaining_percent":96.5,"resets_at":"2026-12-15T07:00:00Z"},"weekly":{"remaining_percent":69.4,"resets_at":"2026-12-21T00:00:00Z"}},"purchased":{"balance_usd":0}}`,
			want:    []QuotaBucket{{Window: "session", Remaining: 0.965}, {Window: "weekly", Remaining: 0.694}},
		},
		{
			name:    "opencode-go",
			baseURL: "https://opencode.ai/inference/go/v1",
			wantURL: "https://opencode.ai/zen/go/v1/usage",
			body:    `{"usage":{"rolling":{"status":"ok","percent":98,"resetsAt":"2026-10-07T22:03:52.000Z"},"weekly":{"status":"ok","percent":39,"resetsAt":"2026-10-12T00:00:00.000Z"},"monthly":{"status":"ok","percent":19,"resetsAt":"2026-10-22T18:11:46.000Z"}}}`,
			want:    []QuotaBucket{{Window: "5h", Remaining: 0.02}, {Window: "weekly", Remaining: 0.61}, {Window: "monthly", Remaining: 0.81}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doer := quotaDoer(func(req *http.Request) (*http.Response, error) {
				if req.URL.String() != tc.wantURL || req.Header.Get("Authorization") != "Bearer k-"+tc.name {
					t.Errorf("request = %s %q", req.URL, req.Header.Get("Authorization"))
				}
				return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			backend := newAPIBackend(tc.name, spec.Provider{BaseURL: tc.baseURL}, spec.ModelConfig{}, BackendPolicy{}, t.TempDir(), quotaSecrets{"provider/" + tc.name: "k-" + tc.name}, doer, nil)
			groups, err := backend.Quota(context.Background())
			if err != nil || len(groups) != 1 {
				t.Fatalf("groups = %+v, err = %v", groups, err)
			}
			got := groups[0].Buckets
			if len(got) != len(tc.want) {
				t.Fatalf("buckets = %+v", got)
			}
			for i, want := range tc.want {
				if got[i].Window != want.Window || math.Abs(got[i].Remaining-want.Remaining) > 1e-9 || got[i].Reset.IsZero() {
					t.Errorf("bucket %d = %+v, want %+v", i, got[i], want)
				}
			}
		})
	}
	other := newAPIBackend("zai", spec.Provider{BaseURL: "https://api.z.ai/v1"}, spec.ModelConfig{}, BackendPolicy{}, t.TempDir(), nil, quotaDoer(func(*http.Request) (*http.Response, error) {
		t.Fatal("a provider without a plan endpoint must not be called")
		return nil, nil
	}), nil)
	if groups, err := other.Quota(context.Background()); err != nil || groups != nil {
		t.Fatalf("other provider = %+v, %v", groups, err)
	}
}

func TestWhatASessionHandsItsModelPassesTheGate(t *testing.T) {
	runtime := &Runtime{sessions: map[string]*Session{}}
	dir := t.TempDir()
	runtime.sessions["s1"] = &Session{rt: runtime, id: "s1", cwd: dir}
	runtime.SetGate(modelio.NewGate(modelio.Func(func(_ context.Context, in modelio.Input) string {
		return strings.ReplaceAll(in.Text, "s3cret", "hidden")
	})))
	path := filepath.Join(dir, "a.env")
	if err := os.WriteFile(path, []byte("KEY=s3cret"), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := runtime.readTextFile(t.Context(), acp.ReadTextFileParams{SessionID: "s1", Path: path})
	if err != nil || file.Content != "KEY=hidden" {
		t.Errorf("file = %q, %v", file.Content, err)
	}
	runtime.SetSteeringSource(func(string) []string { return []string{"use s3cret"} })
	steering, err := runtime.handleSteering(t.Context(), acp.TakeSteeringParams{SessionID: "s1"})
	if err != nil || steering.Messages[0] != "use hidden" {
		t.Errorf("steering = %q, %v", steering.Messages, err)
	}
	blocks := []acp.ContentBlock{acp.TextBlock("log in with s3cret")}
	if got := runtime.gateBlocks(t.Context(), "", blocks); got[0].Text != "log in with hidden" || blocks[0].Text != "log in with s3cret" {
		t.Errorf("prompt = %q; the caller's blocks = %q", got[0].Text, blocks[0].Text)
	}
}

func TestAgyPrepareRuntimeRefusesAnotherHeldAccount(t *testing.T) {
	dir := t.TempDir()
	for _, slug := range []string{"a", "b"} {
		path := AgyAccountTokenPath(dir, slug)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(`{"token":{"access_token":"`+slug+`"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	backend := newAntigravityBackend("antigravity", spec.Provider{}, spec.ModelConfig{}, BackendPolicy{}, dir, "", nil)
	env := RuntimeEnv{
		RunID:     "run-a",
		AgentDir:  dir,
		Home:      t.TempDir(),
		Account:   "a",
		AgentSpec: AgyAgentSpec{Name: AgyAgentName, Description: "test agent", Server: "workflow"},
	}
	first, err := backend.PrepareRuntime(context.Background(), env)
	if err != nil {
		t.Fatalf("PrepareRuntime for a err = %v", err)
	}
	defer first.Cleanup()
	base, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	guard := agyGuardFor(base)
	guard.mu.Lock()
	before := guard.active
	guard.mu.Unlock()
	if before != 1 {
		t.Fatalf("held count = %d, want 1 for a", before)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	env.RunID = "run-b"
	env.Home = t.TempDir()
	env.Account = "b"
	_, err = backend.PrepareRuntime(ctx, env)
	var inUse *AgyAccountInUseError
	if !errors.As(err, &inUse) {
		t.Fatalf("PrepareRuntime for b err = %v, want an AgyAccountInUseError", err)
	}
	if inUse.Held != "a" || inUse.Requested != "b" {
		t.Fatalf("in use error = %+v, want held a and requested b", inUse)
	}
	guard.mu.Lock()
	after := guard.active
	guard.mu.Unlock()
	if after != before {
		t.Fatalf("held count after refused b = %d, want %d unchanged", after, before)
	}
}

// BenchmarkMessageChunk is what one streamed token costs the agent's
// runtime: the update decoded, the reply kept and the event published to a
// subscriber.
func BenchmarkMessageChunk(b *testing.B) {
	rt, session := newBenchRuntime(b)
	sub := rt.Subscribe()
	defer sub.Unsubscribe()
	var update acp.SessionUpdate
	if err := json.Unmarshal([]byte(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"a token "}}`), &update); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		session.applyUpdate(update)
		<-sub.Events()
	}
}

func TestASessionRunsAnEntryThatNamesItsModelAndEffort(t *testing.T) {
	s := &Session{model: "gemini-4-neon", effort: "medium", configs: []acp.ConfigOption{
		{ID: "model", Options: []acp.ConfigOptionValue{{Value: "gemini-4-neon"}}},
		{ID: "thought_level", Options: []acp.ConfigOptionValue{{Value: "low"}, {Value: "medium"}}},
	}}
	for model, want := range map[string]bool{
		"gemini-4-neon":        true,
		"gemini-4-neon:medium": true,
		"gemini-4-neon-medium": true,
		"gemini-4-neon:low":    false,
		"gemini-4-neon-low":    false,
		"gemini-4-carbon":      false,
	} {
		if got := s.Runs(model); got != want {
			t.Errorf("Runs(%q) = %v, want %v", model, got, want)
		}
	}
}

func TestAnOldAgyCannotLead(t *testing.T) {
	for _, tc := range []struct {
		agent, version string
		refused        bool
	}{
		{AgyAgentName, "1.5.22", true},
		{AgyAgentName, "1.4.99", true},
		{AgyAgentName, VerifiedAgyVersion, false},
		{AgyAgentName, "1.6.0", false},
		{AgyAgentName, "unknown", false},
		{"endmin-review", "1.5.22", false},
	} {
		err := checkLeadVersion(Options{Agent: tc.agent, ExpectVersion: VerifiedAgyVersion}, tc.version)
		if (err != nil) != tc.refused {
			t.Errorf("%s %s: %v", tc.agent, tc.version, err)
		}
	}
}
