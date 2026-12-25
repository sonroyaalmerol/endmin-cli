package cloudflare

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/secrets"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools/change"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// cloud is Cloudflare with one account, one zone and its records.
type cloud struct {
	t       *testing.T
	mu      sync.Mutex
	records map[string]map[string]any
	sent    []string
}

func (c *cloud) Do(req *http.Request) (*http.Response, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	answer := func(status int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: status, Status: fmt.Sprint(status), Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	}
	if strings.HasSuffix(req.URL.Path, "openapi.json") {
		raw, err := os.ReadFile("../../../auth/cloudflare/testdata/api.json")
		if err != nil {
			c.t.Error(err)
		}
		return answer(200, string(raw))
	}
	if req.Header.Get("Authorization") != "Bearer the-cloudflare-token" {
		return answer(401, `{"success":false,"errors":[{"code":10000,"message":"Authentication error"}]}`)
	}
	path := strings.TrimPrefix(req.URL.Path, "/client/v4")
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	if req.Method != http.MethodGet {
		c.sent = append(c.sent, req.Method+" "+path+" "+string(body))
	}
	ok := func(value any) (*http.Response, error) {
		raw, err := json.Marshal(map[string]any{"success": true, "errors": []any{}, "result": value})
		if err != nil {
			return nil, err
		}
		return answer(200, string(raw))
	}
	const records = "/zones/z1/dns_records"
	id := strings.TrimPrefix(strings.TrimPrefix(path, records), "/")
	switch {
	case path == "/accounts":
		return ok([]any{map[string]any{"id": "acc1", "name": "Me"}})
	case path == "/accounts/acc1/cfd_tunnel" && req.Method == http.MethodPost:
		return ok(map[string]any{"id": "t1", "name": "blog", "token": "eyJhIjoidHVubmVsLXNlY3JldCJ9"})
	case path == "/zones" && req.URL.Query().Get("name") == "denied.example":
		return answer(403, `{"success":false,"errors":[{"code":9109,"message":"Unauthorized to access requested resource"}]}`)
	case path == "/zones":
		return ok([]any{map[string]any{"id": "z1", "name": "example.com", "status": "active", "plan": map[string]any{"name": "Free"}}})
	case path == records && req.Method == http.MethodPost:
		var record map[string]any
		if err := json.Unmarshal(body, &record); err != nil {
			return nil, err
		}
		record["id"] = fmt.Sprintf("r%d", len(c.records)+1)
		c.records[record["id"].(string)] = record
		return ok(record)
	case strings.HasPrefix(path, records+"/"):
		record := c.records[id]
		if record == nil {
			return answer(404, `{"success":false,"errors":[{"code":81044,"message":"Record does not exist."}]}`)
		}
		switch req.Method {
		case http.MethodPatch:
			if err := json.Unmarshal(body, &record); err != nil {
				return nil, err
			}
		case http.MethodDelete:
			delete(c.records, id)
		}
		return ok(record)
	}
	return answer(404, `{"success":false,"errors":[{"code":7003,"message":"Could not route"}]}`)
}

type keys string

func (k keys) Secret(string) (string, bool, error) { return string(k), k != "", nil }

// person answers every question with the first choice, or with rollback.
type person struct {
	asked  []string
	answer func(title string, options []string) string
}

func (p *person) HasUI() bool { return true }
func (p *person) Select(_ context.Context, title string, options []string) (string, bool) {
	p.asked = append(p.asked, title)
	if p.answer != nil {
		return p.answer(title, options), true
	}
	return options[0], true
}
func (*person) AskSecret(context.Context, string) (string, bool) { return "", false }
func (*person) Notify(string, string)                            {}
func (*person) Go(func(context.Context)) bool                    { return false }

func signedIn(t *testing.T) (*System, *cloud, *person) {
	t.Helper()
	c := &cloud{t: t, records: map[string]map[string]any{"r1": {"id": "r1", "type": "A", "name": "www.example.com", "content": "192.0.2.1"}}}
	p := &person{}
	vault := secrets.NewKeeper(p, t.TempDir(), slog.New(slog.DiscardHandler))
	return New(adapter.Deps{AgentDir: t.TempDir(), Doer: c, Secrets: keys("the-cloudflare-token"), Vault: vault}), c, p
}

func call(t *testing.T, s *System, args string) (string, bool) {
	t.Helper()
	result, err := s.Tool().Run(t.Context(), json.RawMessage(args), nil)
	if err != nil {
		t.Fatal(err)
	}
	return result.Text, result.IsError
}

func apply(t *testing.T, s *System, p *person, c change.Change) (string, bool, string) {
	t.Helper()
	logs := t.TempDir()
	c.Target = Target
	result, err := change.New(change.Deps{Approver: p, AuditDir: logs, Systems: map[string]change.System{Target: s}}).Apply(t.Context(), c, nil)
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(logs, "*"))
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		log.Write(data)
	}
	return result.Text, result.IsError, log.String()
}

func TestReadingTheAccount(t *testing.T) {
	s, _, _ := signedIn(t)
	for args, want := range map[string]string{
		`{"action":"find","query":"dns record"}`:                               "PATCH /zones/{zone_id}/dns_records/{dns_record_id}",
		`{"action":"describe","call":"POST /zones/{zone_id}/dns_records"}`:     "DNS Write",
		`{"action":"get","path":"/zones","fields":["id","name","plan.name"]}`:  `{"id":"z1","name":"example.com","plan.name":"Free"}`,
		`{"action":"get","path":"/zones?nam=example.com"}`:                     "no query parameter nam",
		`{"action":"get","path":"/zones?name=denied.example"}`:                 "permissions Zone Zone Read",
		`{"action":"get","path":"/accounts/{account_id}/cfd_tunnel/t1/token"}`: "no model may see",
		`{"action":"get","path":"/zones/{zone_id}/dns_records"}`:               "still has a placeholder",
		`{"action":"get","path":"/zones/z1 {\"a\":1}"}`:                        "takes no body",
	} {
		if text, _ := call(t, s, args); !strings.Contains(text, want) {
			t.Errorf("%s: no %q in\n%s", args, want, text)
		}
	}
	out := New(adapter.Deps{AgentDir: t.TempDir(), Doer: &cloud{t: t}, Secrets: keys("")})
	if text, failed := call(t, out, `{"action":"get","path":"/zones"}`); !failed || !strings.Contains(text, "/login cloudflare") {
		t.Errorf("not signed in: %s", text)
	}
}

func TestAChangeReachesTheAccount(t *testing.T) {
	s, c, p := signedIn(t)
	text, failed, log := apply(t, s, p, change.Change{Why: "Point www at the new server", Command: `PATCH /zones/z1/dns_records/r1 {"content":"192.0.2.9"}`,
		Check: `GET /zones/z1/dns_records/r1 expect {"content":"192.0.2.9"}`, Rollback: `PATCH /zones/z1/dns_records/r1 {"content":"192.0.2.1"}`})
	if failed || c.records["r1"]["content"] != "192.0.2.9" {
		t.Fatalf("%s\n%v", text, c.records)
	}
	if !strings.Contains(p.asked[0], "on cloudflare") || !strings.Contains(p.asked[0], "PATCH /zones/z1/dns_records/r1") {
		t.Errorf("the user saw\n%s", p.asked[0])
	}
	if !strings.Contains(log, `"phase":"before"`) || !strings.Contains(log, "192.0.2.1") || strings.Contains(log, "the-cloudflare-token") {
		t.Errorf("log:\n%s", log)
	}
}

func TestAFailedCheckOffersTheRollback(t *testing.T) {
	s, c, p := signedIn(t)
	p.answer = func(title string, options []string) string {
		if strings.Contains(title, "Roll it back") {
			return "Roll back"
		}
		return options[0]
	}
	text, failed, _ := apply(t, s, p, change.Change{Why: "Add the API", Command: `POST /zones/z1/dns_records {"type":"A","name":"api.example.com","content":"192.0.2.10"}`,
		Check: `GET /zones/z1/dns_records/{{run.id}} expect {"name":"other.example.com"}`, Rollback: `DELETE /zones/z1/dns_records/{{run.id}}`})
	if !failed || !strings.Contains(text, "the result does not have") || !strings.Contains(text, "rolled back") || len(c.records) != 1 {
		t.Fatalf("%s\n%v", text, c.records)
	}
	p.answer = nil
	if text, failed, _ = apply(t, s, p, change.Change{Why: "Remove www", Command: "DELETE /zones/z1/dns_records/r1", Check: "GET /zones/z1/dns_records/r1 expect gone"}); failed || len(c.records) != 0 {
		t.Fatalf("%s\n%v", text, c.records)
	}
}

func TestAWrongChangeNeverReachesTheUser(t *testing.T) {
	s, c, p := signedIn(t)
	const good = `GET /zones/z1/dns_records/r1 expect {"content":"x"}`
	for _, wrong := range []change.Change{
		{Command: `PATCH /zones/z1/dns_records/r1 {"contnt":"x"}`, Check: good},
		{Command: `PATCH /zones/z1/dns_records/r1 {"content":"x"}`, Check: `GET /zones/z1/dns_records/r1`},
		{Command: `PATCH /zones/z1/dns_records/r1 {"content":"x"}`, Check: good, Rollback: `GET /zones`},
		{Command: `PATCH /zones/z1/dns_records/{{run.id}} {"content":"x"}`, Check: good},
		{Command: `GET /zones`, Check: good},
		{Command: `curl -X DELETE https://api.cloudflare.com/client/v4/zones/z1`, Check: good},
	} {
		wrong.Why = "try"
		if text, failed, _ := apply(t, s, p, wrong); !failed || !strings.Contains(text, "was not asked") {
			t.Errorf("%s: %s", wrong.Command, text)
		}
	}
	if len(p.asked) > 0 || len(c.sent) > 0 {
		t.Fatalf("asked %q, sent %q", p.asked, c.sent)
	}
}

func TestAWorkerMayNotDeleteAZone(t *testing.T) {
	s, _, p := signedIn(t)
	applier := change.New(change.Deps{Approver: p, Gate: change.WorkerGate, Systems: map[string]change.System{Target: s}})
	result, err := applier.Apply(t.Context(), change.Change{Target: Target, Why: "x", Command: "DELETE /zones/z1", Check: "GET /zones/z1 expect gone"}, nil)
	if err != nil || !strings.Contains(result.Text, "too risky for a worker") || len(p.asked) > 0 {
		t.Errorf("a worker may delete a zone: %v, %s", err, result.Text)
	}
}

func TestNewCredentialsStayHidden(t *testing.T) {
	s, _, _ := signedIn(t)
	result, err := s.Run(t.Context(), `POST /accounts/{account_id}/cfd_tunnel {"name":"blog","config_src":"cloudflare"}`, "")
	if err != nil || !result.OK() || strings.Contains(result.Stdout, "eyJh") || !strings.Contains(result.Stdout, "{{secret:cloudflare_token}}") {
		t.Fatalf("%v, %+v", err, result)
	}
	if value, ok := s.vault.Value("cloudflare_token"); !ok || value != "eyJhIjoidHVubmVsLXNlY3JldCJ9" {
		t.Errorf("a later step cannot use it: %q", value)
	}
	body, err := s.withSecrets([]byte(`{"a":"{{secret:cloudflare_token}}"}`))
	if err != nil || string(body) != `{"a":"eyJhIjoidHVubmVsLXNlY3JldCJ9"}` {
		t.Errorf("%s, %v", body, err)
	}
}

func execOnAccount(t *testing.T, s *System, p *person, args string) (string, bool) {
	t.Helper()
	applier := change.New(change.Deps{Approver: p, Systems: map[string]change.System{Target: s}})
	tools := opstools.New(opstools.Deps{Systems: map[string]string{Target: "the account"}}).Tools(applier)
	exec := tools[slices.IndexFunc(tools, func(tool toolkit.Tool) bool { return tool.Spec.Name == opstools.ExecName })]
	result, err := exec.Run(t.Context(), json.RawMessage(args), func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	return result.Text, result.IsError
}

func TestOpsExecChangesTheAccount(t *testing.T) {
	s, c, p := signedIn(t)
	text, failed := execOnAccount(t, s, p, `{"target":"cloudflare","why":"move www","command":"PATCH /zones/z1/dns_records/r1 {\"content\":\"192.0.2.9\"}","check":"GET /zones/z1/dns_records/r1 expect {\"content\":\"192.0.2.9\"}"}`)
	if failed || len(p.asked) != 1 || c.records["r1"]["content"] != "192.0.2.9" {
		t.Fatalf("result %q, asked %q, records %v, want one approval and the new content", text, p.asked, c.records)
	}
}

func TestOpsExecAsksForWhyAndCheckOfAnAccountRequest(t *testing.T) {
	s, c, p := signedIn(t)
	text, failed := execOnAccount(t, s, p, `{"target":"cloudflare","command":"DELETE /zones/z1/dns_records/r1"}`)
	if !failed || !strings.Contains(text, "why, command and check") || len(p.asked) != 0 || len(c.sent) != 0 {
		t.Fatalf("result %q, asked %q, sent %q, want a refusal that asks for why and check", text, p.asked, c.sent)
	}
}
