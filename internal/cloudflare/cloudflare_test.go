package cloudflare

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/risk"
)

func catalog(t testing.TB) *Catalog {
	t.Helper()
	f, err := os.Open("testdata/api.json")
	if err != nil {
		t.Fatal(err)
	}
	c, err := ParseCatalog(f)
	if err := errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestRequestsAreCheckedAgainstTheAPI(t *testing.T) {
	c := catalog(t)
	for request, want := range map[string]string{
		`POST /zones/z/dns_records {"type":"A","name":"www.example.com","content":"192.0.2.1","ttl":1,"proxied":true}`:                                  "",
		`POST /zones/z/dns_records {"type":"SRV","name":"_sip._tcp.example.com","data":{"port":5060,"priority":1,"target":"a.test","weight":1}}`:        "",
		`POST /zones/z/dns_records {"type":"A","name":"www.example.com","content":"{{secret:address}}"}`:                                                "",
		`POST /zones/z/dns_records {"type":"A","name":"a","content":"192.0.2.1","priorty":3}`:                                                           "the body has no field priorty; it has comment, content",
		`POST /zones/z/dns_records {"type":"AX","name":"a","content":"192.0.2.1"}`:                                                                      "type is AX and has to be one of A",
		`PATCH /zones/z/dns_records/r {"content":"192.0.2.2"}`:                                                                                          "",
		`PATCH /zones/z/dns_records/r {"proxied":"yes"}`:                                                                                                "proxied is string and has to be boolean",
		`PUT /accounts/a/cfd_tunnel/t/configurations {"config":{"ingress":[{"hostname":"a.test","service":"http://b"},{"service":"http_status:404"}]}}`: "",
		`GET /zones?name=example.com&per_page=50`:                                                                                                       "",
		`GET /zones/z/dns_records?name.contains=www`:                                                                                                    "",
		`GET /zones?nam=example.com`:                  "no query parameter nam",
		`GET /zonez`:                                  "no such call",
		`PUT /zones/z/dns_records`:                    "this path takes",
		`GET /zones expect {"name":"example.com"}`:    "",
		`GET /zones/z/dns_records/r expect gone`:      "",
		`GET /zones {"name":"example.com"}`:           "a GET takes no body",
		`GET https://example.com/zones`:               "one of the API",
		`GET /zones/../user/tokens`:                   "one of the API",
		`POST /zones/z/dns_records {"type":"A"} more`: "one JSON value",
		`curl /zones`:                                 "a request starts with GET",
	} {
		r, err := ParseRequest(request)
		if err == nil {
			_, err = c.Check(r)
		}
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s\n   %v, want %q", request, err, want)
		}
	}
}

func TestCallsAreFoundAndDescribed(t *testing.T) {
	c := catalog(t)
	if hits := c.Find("create dns record", 5); len(hits) != 1 || hits[0].Name() != "POST /zones/{zone_id}/dns_records" {
		t.Fatalf("hits = %v", hits)
	}
	if len(c.Find("toaster", 5)) != 0 {
		t.Error("a toaster was found")
	}
	text := c.Describe(c.Find("create dns record", 1)[0])
	for _, want := range []string{"The token needs one of: DNS Write", "path zone_id", "JSON body:", "SRV", "proxied (boolean)"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in\n%s", want, text)
		}
	}
}

func TestRiskAndCredentials(t *testing.T) {
	for request, want := range map[string]risk.Level{
		"GET /zones": risk.Low, "PATCH /zones/z/dns_records/r": risk.High, "DELETE /zones/z/dns_records/r": risk.High,
		"DELETE /zones/z": risk.Extreme, "DELETE /accounts/a/r2/buckets/b": risk.Extreme, "POST /accounts/a/d1/database/d/query": risk.Extreme,
		"POST /accounts/a/tokens": risk.Extreme,
	} {
		r, err := ParseRequest(request)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := r.Risk(); got != want {
			t.Errorf("%s is %v, want %v", request, got, want)
		}
	}
	for path, want := range map[string]bool{"/accounts/a/cfd_tunnel/t/token": true, "/accounts/a/storage/kv/namespaces/n/keys": false, "/zones": false} {
		if got := (Request{Method: "GET", Path: path}).GivesAway(); got != want {
			t.Errorf("%s gives away: %v", path, got)
		}
	}
}

func TestAResultHoldsWhatACheckExpects(t *testing.T) {
	for _, c := range []struct {
		result, want string
		holds        bool
	}{
		{`{"content":"192.0.2.1","ttl":1,"meta":{"a":1}}`, `{"content":"192.0.2.1"}`, true},
		{`{"content":"192.0.2.1"}`, `{"content":"192.0.2.2"}`, false},
		{`[{"name":"a"},{"name":"b","ttl":300}]`, `{"name":"b","ttl":300}`, true},
		{`[{"name":"a"}]`, `{"name":"b"}`, false},
		{`{"tags":["x","y"],"n":1.0}`, `{"tags":["y"],"n":1}`, true},
		{`{}`, `{"paused":false}`, false},
		{`[]`, `[]`, true},
		{`[1]`, `[]`, false},
	} {
		if got, err := Holds(json.RawMessage(c.result), json.RawMessage(c.want)); err != nil || got != c.holds {
			t.Errorf("%s holds %s: %v, %v", c.result, c.want, got, err)
		}
	}
}

func TestErrorsOfTheAPISayWhy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/denied":
			w.WriteHeader(http.StatusForbidden)
		case "/refused":
			w.WriteHeader(http.StatusUnauthorized)
		}
		if _, err := io.WriteString(w, `{"success":false,"errors":[{"code":10000,"message":"Authentication error"}]}`); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	c := &Client{Doer: srv.Client(), Site: srv.URL, Token: func(context.Context) (string, error) { return "t", nil }}
	for path, want := range map[string]error{"/denied": ErrNotAllowed, "/refused": ErrRefused, "/other": ErrAPI} {
		if _, err := c.Do(t.Context(), "GET", path, nil); !errors.Is(err, want) || !strings.Contains(err.Error(), "Authentication error (code 10000)") {
			t.Errorf("%s: %v", path, err)
		}
	}
}

func TestSigningInWithTheBrowser(t *testing.T) {
	var forms []url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		forms = append(forms, r.PostForm)
		w.Header().Set("Content-Type", "application/json")
		if r.PostForm.Get("refresh_token") == "used-up" {
			w.WriteHeader(http.StatusBadRequest)
			if _, err := io.WriteString(w, `{"error":"invalid_grant","error_description":"sent used-up"}`); err != nil {
				t.Error(err)
			}
			return
		}
		if _, err := io.WriteString(w, `{"access_token":"new-access","refresh_token":"new-refresh","expires_in":3600,"token_type":"bearer"}`); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	o := OAuth{Client: "client-1", Scopes: []string{"ai.read", "offline_access"}, Doer: srv.Client(), TokenURL: srv.URL}
	s, link := o.Start(t.Context())
	at, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	q := at.Query()
	if q.Get("client_id") != "client-1" || q.Get("code_challenge_method") != "S256" || q.Get("redirect_uri") != CallbackURL || q.Get("scope") != "ai.read offline_access" || strings.Contains(link, s.verifier) {
		t.Fatalf("link = %s", link)
	}
	if _, err := s.Finish(t.Context(), CallbackURL+"?code=x&state=other"); !errors.Is(err, ErrOtherSignIn) {
		t.Errorf("another sign-in: %v", err)
	}
	if _, err := s.Finish(t.Context(), CallbackURL+"?error=access_denied&state="+s.state); !errors.Is(err, ErrDenied) {
		t.Errorf("a denied sign-in: %v", err)
	}
	came := CallbackURL + "?code=the-code&state=" + s.state
	if s.listener != nil { // another program may have the port
		back := make(chan string, 1)
		go func() {
			got, err := s.Wait(t.Context())
			if err != nil {
				t.Error(err)
			}
			back <- got
		}()
		for _, link := range []string{CallbackURL + "?code=evil&state=guess", came} {
			resp, err := http.Get(link)
			if err != nil {
				t.Fatal(err)
			}
			if err := resp.Body.Close(); err != nil {
				t.Fatal(err)
			}
		}
		came = <-back
	}
	g, err := s.Finish(t.Context(), came)
	if err != nil || g.Access != "new-access" || g.Refresh != "new-refresh" || time.Until(g.Expires) < 50*time.Minute || g.Client != "client-1" {
		t.Fatalf("%+v, %v", g, err)
	}
	if form := forms[0]; form.Get("code") != "the-code" || form.Get("code_verifier") != s.verifier || form.Get("client_id") != "client-1" || form.Has("client_secret") {
		t.Fatalf("form = %v", form)
	}
	if g, err = o.Renew(t.Context(), g); err != nil || g.Access != "new-access" || forms[1].Get("grant_type") != "refresh_token" {
		t.Fatalf("%+v, %v", g, err)
	}
	if _, err = o.Renew(t.Context(), Grant{Client: "client-1", Refresh: "used-up"}); !errors.Is(err, ErrEnded) || strings.Contains(err.Error(), "used-up") {
		t.Fatalf("a used-up sign-in: %v", err)
	}
}

func TestTheTokenPageHasThePermissionsFilledIn(t *testing.T) {
	models, err := TokenURL(false)
	if err != nil {
		t.Fatal(err)
	}
	ops, err := TokenURL(true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(models, "a92d2450e05d4e7bb7d0a64968f83d11") || strings.Contains(models, "dns") || !strings.Contains(ops, "%22dns%22%2C%22type%22%3A%22edit%22") {
		t.Fatalf("%s\n%s", models, ops)
	}
}

func TestTheAccountAndItsModels(t *testing.T) {
	if AccountOf(ModelsURL("abc")) != "abc" || AccountOf("https://api.openai.com/v1") != "" {
		t.Error("the account is not found")
	}
	names := TextModels([]byte(`{"result":[{"name":"@cf/meta/llama","task":{"name":"Text Generation"}},{"name":"@cf/baai/bge","task":{"name":"Text Embeddings"}}]}`))
	if len(names) != 1 || names[0] != "@cf/meta/llama" {
		t.Errorf("models = %q", names)
	}
}

func BenchmarkCheck(b *testing.B) {
	c := catalog(b)
	r, err := ParseRequest(`PATCH /zones/z/dns_records/r {"content":"192.0.2.2","proxied":true}`)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := c.Check(r); err != nil {
			b.Fatal(err)
		}
	}
}
