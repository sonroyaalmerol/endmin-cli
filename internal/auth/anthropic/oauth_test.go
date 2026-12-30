package anthropic_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/auth"
	"github.com/sonroyaalmerol/endmin-cli/internal/auth/anthropic"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

type fakeDoer struct {
	requests []*http.Request
	bodies   []string
	reply    func(*http.Request, string) (*http.Response, error)
}

func (f *fakeDoer) Do(req *http.Request) (*http.Response, error) {
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	if err := req.Body.Close(); err != nil {
		return nil, err
	}
	f.requests = append(f.requests, req)
	f.bodies = append(f.bodies, string(raw))
	if f.reply != nil {
		return f.reply(req, string(raw))
	}
	return jsonResponse(http.StatusOK, `{}`), nil
}

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func newOAuth(doer spec.Doer) *anthropic.OAuth {
	return &anthropic.OAuth{
		Doer:     doer,
		TokenURL: "https://token.test/v1/oauth/token",
		Now:      func() time.Time { return time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC) },
	}
}

// begin runs Start and returns the attempt with the state the authorize link
// carries as both PKCE verifier and state.
func begin(t *testing.T, o *anthropic.OAuth) (*anthropic.SignIn, string) {
	t.Helper()
	s, link := o.Start()
	at, err := url.Parse(link)
	must.OK(t, err)
	if at.Scheme+"://"+at.Host+at.Path != "https://claude.ai/oauth/authorize" {
		t.Fatalf("link = %s, want the Claude authorize page", link)
	}
	q := at.Query()
	want := map[string]string{
		"code":                  "true",
		"client_id":             "9d1c250a-e61b-44d9-88ed-5944d1962f5e",
		"response_type":         "code",
		"redirect_uri":          "https://console.anthropic.com/oauth/code/callback",
		"scope":                 "org:create_api_key user:profile user:inference",
		"code_challenge_method": "S256",
	}
	for key, value := range want {
		if got := q.Get(key); got != value {
			t.Errorf("%s = %q, want %q", key, got, value)
		}
	}
	state := q.Get("state")
	if state == "" {
		t.Fatalf("link = %s, want a random PKCE verifier used as state", link)
	}
	sum := sha256.Sum256([]byte(state))
	if want := base64.RawURLEncoding.EncodeToString(sum[:]); q.Get("code_challenge") != want {
		t.Fatalf("code_challenge = %q, want S256 of the state verifier %q", q.Get("code_challenge"), want)
	}
	return s, state
}

func TestStartBuildsAuthorizeLinkWithPKCEState(t *testing.T) {
	begin(t, newOAuth(&fakeDoer{}))
}

func TestCompleteExchangesCodeAndStateFromPaste(t *testing.T) {
	doer := &fakeDoer{reply: func(*http.Request, string) (*http.Response, error) {
		return jsonResponse(http.StatusOK, `{"access_token":"access-1","refresh_token":"refresh-1","expires_in":3600,"token_type":"bearer"}`), nil
	}}
	o := newOAuth(doer)
	s, state := begin(t, o)
	grant, err := s.Complete(t.Context(), "  the-code#"+state+"  ")
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if len(doer.requests) != 1 {
		t.Fatalf("requests = %d, want 1 token exchange", len(doer.requests))
	}
	req := doer.requests[0]
	if req.Method != http.MethodPost || req.URL.String() != o.TokenURL {
		t.Fatalf("request = %s %s, want POST %s", req.Method, req.URL, o.TokenURL)
	}
	if got := req.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	if got := req.Header.Get("Accept"); got != "application/json" {
		t.Errorf("Accept = %q, want application/json", got)
	}
	var body map[string]string
	if err := json.Unmarshal([]byte(doer.bodies[0]), &body); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	for key, value := range map[string]string{
		"grant_type":    "authorization_code",
		"code":          "the-code",
		"state":         state,
		"client_id":     "9d1c250a-e61b-44d9-88ed-5944d1962f5e",
		"redirect_uri":  "https://console.anthropic.com/oauth/code/callback",
		"code_verifier": state,
	} {
		if body[key] != value {
			t.Errorf("body %s = %q, want %q", key, body[key], value)
		}
	}
	if grant.Access != "access-1" || grant.Refresh != "refresh-1" {
		t.Fatalf("grant = %+v, want access-1 and refresh-1", grant)
	}
	if want := o.Now().Add(time.Hour); !grant.Expires.Equal(want) {
		t.Fatalf("Expires = %v, want %v", grant.Expires, want)
	}
}

func TestCompleteAcceptsBareCode(t *testing.T) {
	doer := &fakeDoer{reply: func(*http.Request, string) (*http.Response, error) {
		return jsonResponse(http.StatusOK, `{"access_token":"access-1","expires_in":60}`), nil
	}}
	s, state := begin(t, newOAuth(doer))
	grant, err := s.Complete(t.Context(), "bare-code")
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	var body map[string]string
	if err := json.Unmarshal([]byte(doer.bodies[0]), &body); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	if body["code"] != "bare-code" || body["state"] != state {
		t.Fatalf("body = %v, want code bare-code and the attempt state", body)
	}
	if grant.Refresh != "" || grant.Access != "access-1" {
		t.Fatalf("grant = %+v, want no refresh when the answer omits one", grant)
	}
}

func TestCompleteRejectsCodeFromAnotherSignIn(t *testing.T) {
	doer := &fakeDoer{}
	s, _ := begin(t, newOAuth(doer))
	if _, err := s.Complete(t.Context(), "the-code#someone-elses-state"); !errors.Is(err, anthropic.ErrOtherSignIn) {
		t.Fatalf("Complete = %v, want ErrOtherSignIn", err)
	}
	if len(doer.requests) != 0 {
		t.Fatalf("requests = %d, want none for another sign-in", len(doer.requests))
	}
}

func TestCompleteRejectsEmptyPaste(t *testing.T) {
	doer := &fakeDoer{}
	s, _ := begin(t, newOAuth(doer))
	if _, err := s.Complete(t.Context(), "   "); !errors.Is(err, anthropic.ErrDenied) {
		t.Fatalf("Complete = %v, want ErrDenied", err)
	}
	if len(doer.requests) != 0 {
		t.Fatalf("requests = %d, want none for an empty paste", len(doer.requests))
	}
}

func TestCompleteMapsInvalidGrantToEnded(t *testing.T) {
	doer := &fakeDoer{reply: func(*http.Request, string) (*http.Response, error) {
		return jsonResponse(http.StatusBadRequest, `{"error":"invalid_grant","error_description":"sent used-up"}`), nil
	}}
	s, _ := begin(t, newOAuth(doer))
	if _, err := s.Complete(t.Context(), "the-code"); !errors.Is(err, auth.ErrEnded) {
		t.Fatalf("Complete = %v, want auth.ErrEnded", err)
	}
}

func TestCompleteMapsAccessDeniedObjectToDenied(t *testing.T) {
	doer := &fakeDoer{reply: func(*http.Request, string) (*http.Response, error) {
		return jsonResponse(http.StatusForbidden, `{"error":{"code":"access_denied","message":"no"}}`), nil
	}}
	s, _ := begin(t, newOAuth(doer))
	if _, err := s.Complete(t.Context(), "the-code"); !errors.Is(err, anthropic.ErrDenied) {
		t.Fatalf("Complete = %v, want ErrDenied", err)
	}
}

func TestCompleteHidesSecretsOnServerError(t *testing.T) {
	doer := &fakeDoer{reply: func(*http.Request, string) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusInternalServerError, Status: "500", Body: io.NopCloser(strings.NewReader("<html>secret-sent-code</html>"))}, nil
	}}
	s, state := begin(t, newOAuth(doer))
	_, err := s.Complete(t.Context(), "secret-sent-code")
	if err == nil {
		t.Fatal("Complete succeeded on HTTP 500")
	}
	if strings.Contains(err.Error(), "secret-sent-code") || strings.Contains(err.Error(), state) {
		t.Fatalf("error %q repeats what was sent", err)
	}
	if !strings.Contains(err.Error(), "500") {
		t.Fatalf("error = %q, want the HTTP status named", err)
	}
}

func TestCompleteWrapsMalformedJSONAnswer(t *testing.T) {
	doer := &fakeDoer{reply: func(*http.Request, string) (*http.Response, error) {
		return jsonResponse(http.StatusOK, `not json`), nil
	}}
	s, _ := begin(t, newOAuth(doer))
	_, err := s.Complete(t.Context(), "the-code")
	if err == nil || !strings.Contains(err.Error(), "unreadable") {
		t.Fatalf("Complete = %v, want an unreadable-answer error", err)
	}
}

func TestCompleteWrapsTransportError(t *testing.T) {
	doer := &fakeDoer{reply: func(*http.Request, string) (*http.Response, error) {
		return nil, errors.New("connection refused")
	}}
	s, _ := begin(t, newOAuth(doer))
	if _, err := s.Complete(t.Context(), "the-code"); err == nil || !strings.Contains(err.Error(), "could not reach") {
		t.Fatalf("Complete = %v, want a wrapped transport error", err)
	}
}

func TestRenewRefreshesAndKeepsClient(t *testing.T) {
	doer := &fakeDoer{reply: func(*http.Request, string) (*http.Response, error) {
		return jsonResponse(http.StatusOK, `{"access_token":"access-2","refresh_token":"refresh-2","expires_in":120}`), nil
	}}
	o := newOAuth(doer)
	grant, err := o.Renew(t.Context(), auth.Grant{Client: "claude", Access: "old", Refresh: "refresh-1"})
	if err != nil {
		t.Fatalf("Renew: %v", err)
	}
	var body map[string]string
	if err := json.Unmarshal([]byte(doer.bodies[0]), &body); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	if body["grant_type"] != "refresh_token" || body["refresh_token"] != "refresh-1" || body["client_id"] != "9d1c250a-e61b-44d9-88ed-5944d1962f5e" {
		t.Fatalf("body = %v, want the refresh grant", body)
	}
	if grant.Client != "claude" || grant.Access != "access-2" || grant.Refresh != "refresh-2" {
		t.Fatalf("grant = %+v, want client kept and rotated tokens adopted", grant)
	}
	if want := o.Now().Add(2 * time.Minute); !grant.Expires.Equal(want) {
		t.Fatalf("Expires = %v, want %v", grant.Expires, want)
	}
}

func TestRenewKeepsOldRefreshWhenOmitted(t *testing.T) {
	doer := &fakeDoer{reply: func(*http.Request, string) (*http.Response, error) {
		return jsonResponse(http.StatusOK, `{"access_token":"access-2","expires_in":120}`), nil
	}}
	grant, err := newOAuth(doer).Renew(t.Context(), auth.Grant{Client: "claude", Refresh: "refresh-1"})
	if err != nil {
		t.Fatalf("Renew: %v", err)
	}
	if grant.Refresh != "refresh-1" || grant.Access != "access-2" {
		t.Fatalf("grant = %+v, want the old refresh token kept", grant)
	}
}

func TestRenewMapsInvalidGrantToEnded(t *testing.T) {
	doer := &fakeDoer{reply: func(*http.Request, string) (*http.Response, error) {
		return jsonResponse(http.StatusBadRequest, `{"error":"invalid_grant"}`), nil
	}}
	if _, err := newOAuth(doer).Renew(t.Context(), auth.Grant{Refresh: "used-up"}); !errors.Is(err, auth.ErrEnded) {
		t.Fatalf("Renew = %v, want auth.ErrEnded", err)
	}
}
