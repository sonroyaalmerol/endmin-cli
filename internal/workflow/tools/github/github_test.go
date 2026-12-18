package github

import (
	"context"
	"encoding/json"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/auth/github"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

// user is a host in dir whose user agrees, or does not.
type user struct {
	spec.Host
	dir   string
	yes   bool
	asked []string
	level risk.Level
}

func (u *user) HasUI() bool { return true }
func (u *user) Cwd() string { return u.dir }
func (u *user) Select(ctx context.Context, question string, options []string) (string, bool) {
	u.asked, u.level = append(u.asked, question), risk.Of(ctx)
	if u.yes {
		return options[0], true
	}
	return options[1], true
}

// hubSite answers what is asked of it, and notes it.
type hubSite struct {
	answers map[string]string
	sent    []string
	// forbidden are paths the sign-in may not read.
	forbidden []string
}

func (h *hubSite) Call(_ context.Context, _, method, path string, body []byte) (github.Answer, error) {
	h.sent = append(h.sent, strings.TrimSpace(method+" "+path+" "+string(body)))
	if slices.Contains(h.forbidden, path) {
		return github.Answer{Status: 403}, &github.Failure{Status: http.StatusForbidden, Message: "Resource not accessible by personal access token"}
	}
	answer, ok := h.answers[method+" "+path]
	if !ok {
		return github.Answer{Status: 404}, &github.Failure{Status: http.StatusNotFound, Message: "Not Found"}
	}
	return github.Answer{Status: 200, Body: []byte(answer)}, nil
}

func (h *hubSite) changed() []string {
	return slices.DeleteFunc(slices.Clone(h.sent), func(one string) bool { return strings.HasPrefix(one, "GET ") })
}

func run(t *testing.T, host *user, site *hubSite, params string) string {
	t.Helper()
	result, err := Tool(adapter.Deps{Host: host, GitHub: site}).Run(t.Context(), json.RawMessage(params), nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func checkout(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", "fix"}, {"remote", "add", "origin", "git@github.com:acme/app.git"},
		{"-c", "user.name=a", "-c", "user.email=a@b.c", "commit", "-q", "--allow-empty", "-m", "one"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("git %v: %v %s", args, err, out)
		}
	}
	return dir
}

func TestAPullRequestIsOpenedFromTheBranchWithTheUsersYes(t *testing.T) {
	site := &hubSite{answers: map[string]string{
		"GET /repos/acme/app":                                  `{"default_branch":"main"}`,
		"GET /repos/acme/app/branches/fix":                     `{"commit":{"sha":"abc"}}`,
		"GET /repos/acme/app/pulls?state=open&head=acme%3Afix": `[]`,
		"POST /repos/acme/app/pulls":                           `{"number":12,"html_url":"https://github.com/acme/app/pull/12"}`,
	}}
	host := &user{dir: checkout(t)}
	const ask = `{"action":"open_pull_request","title":"Fix it","body":"Because."}`
	if got := run(t, host, site, ask); !strings.Contains(got, "The user said no") || len(site.changed()) != 0 {
		t.Fatalf("after a no: %s, sent %q", got, site.changed())
	}
	if !strings.Contains(host.asked[0], "acme/app, from fix into main") || !strings.Contains(host.asked[0], "Because.") {
		t.Errorf("the user was asked %q", host.asked[0])
	}
	host.yes = true
	if got := run(t, host, site, ask); !strings.Contains(got, "Opened #12: https://github.com/acme/app/pull/12") {
		t.Fatalf("told %s", got)
	}
	if sent := site.changed(); len(sent) != 1 || !strings.Contains(sent[0], `"base":"main"`) || !strings.Contains(sent[0], `"head":"fix"`) {
		t.Fatalf("sent %q", sent)
	}
	delete(site.answers, "GET /repos/acme/app/branches/fix")
	if got := run(t, host, site, ask); !strings.Contains(got, "git push -u origin fix") {
		t.Errorf("a branch that is not pushed: %s", got)
	}
}

func TestChecksShowWhyAJobFailed(t *testing.T) {
	log := strings.Repeat("2026-01-02T03:04:05.1234567Z fine\n", 500) +
		"2026-01-02T03:04:05.1234567Z --- FAIL: TestX\n2026-01-02T03:04:05.1234567Z ##[error]Process completed with exit code 1.\n" +
		strings.Repeat("2026-01-02T03:04:05.1234567Z cleaning\n", 100)
	site := &hubSite{answers: map[string]string{
		"GET /repos/acme/app/pulls/7":                                 `{"head":{"sha":"abcdef1"}}`,
		"GET /repos/acme/app/commits/abcdef1/check-runs?per_page=100": `{"check_runs":[{"id":1,"name":"lint","status":"completed","conclusion":"success"},{"id":2,"name":"test","status":"completed","conclusion":"failure","app":{"slug":"github-actions"}}]}`,
		"GET /repos/acme/app/actions/jobs/2/logs":                     log,
	}}
	got := run(t, &user{}, site, `{"action":"checks","repository":"acme/app","ref":"#7"}`)
	for _, want := range []string{"lint: success", "test: failure", "FAIL: TestX", "exit code 1"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in %s", want, got)
		}
	}
	if strings.Contains(got, "cleaning") || strings.Contains(got, "2026-01") || strings.Count(got, "fine") > maxLogLines {
		t.Errorf("the log is not cut to what matters: %d bytes", len(got))
	}
}

func TestOnlyReadingIsFree(t *testing.T) {
	for _, one := range []struct {
		params string
		asks   bool
		level  risk.Level
	}{
		{`{"action":"api","path":"/repos/acme/app/issues"}`, false, 0},
		{`{"action":"api","path":"graphql","method":"POST","json":{"query":"query { viewer { login } }"}}`, false, 0},
		{`{"action":"api","path":"graphql","method":"POST","json":{"query":"mutation { x }"}}`, true, risk.High},
		{`{"action":"api","path":"/repos/acme/app/issues/1/comments","method":"POST","json":{"body":"hi"}}`, true, risk.High},
		{`{"action":"api","path":"/repos/acme/app/pulls/1/merge","method":"PUT"}`, true, risk.Extreme},
		{`{"action":"api","path":"/repos/acme/app","method":"DELETE"}`, true, risk.Extreme},
	} {
		host, site := &user{}, &hubSite{}
		run(t, host, site, one.params)
		if asked := len(host.asked) == 1; asked != one.asks || asked && host.level != one.level {
			t.Errorf("%s: asked %v at %v", one.params, host.asked, host.level)
		}
		if one.asks && len(site.sent) != 0 {
			t.Errorf("%s was sent after a no: %q", one.params, site.sent)
		}
	}
}

func TestNoCredentialReachesTheModel(t *testing.T) {
	for _, path := range []string{"/repos/acme/app/actions/runners/registration-token", "/app/installations/1/access_tokens", "/repos/acme/../x", "/repos/{org}/x"} {
		site := &hubSite{}
		run(t, &user{yes: true}, site, `{"action":"api","method":"POST","path":"`+path+`"}`)
		if len(site.sent) != 0 {
			t.Errorf("%s was sent", path)
		}
	}
}

func TestAnswersLeaveOutWhatOnlyProgramsFollow(t *testing.T) {
	site := &hubSite{answers: map[string]string{
		"GET /repos/acme/app/issues/1": `{"title":"T","html_url":"https://h","comments_url":"https://c","node_id":"n","number":12345678901234567,"closed_at":null,"user":{"login":"ada","avatar_url":"x","id":1}}`,
	}}
	got := run(t, &user{}, site, `{"action":"api","repository":"acme/app","path":"/repos/{owner}/{repo}/issues/1"}`)
	var told struct{ Text string }
	if err := json.Unmarshal([]byte(got), &told); err != nil {
		t.Fatalf("%v: %s", err, got)
	}
	if want := `{"html_url":"https://h","number":12345678901234567,"title":"T","user":"ada"}`; told.Text != want {
		t.Fatalf("told %s, want %s", told.Text, want)
	}
}

func TestChecksWorkWithATokenThatMayOnlyReadWorkflows(t *testing.T) {
	site := &hubSite{
		forbidden: []string{"/repos/acme/app/commits/fix/check-runs?per_page=100"},
		answers: map[string]string{
			"GET /repos/acme/app/commits/fix":                           `{"sha":"abc"}`,
			"GET /repos/acme/app/actions/runs?per_page=30&head_sha=abc": `{"workflow_runs":[{"id":5}]}`,
			"GET /repos/acme/app/actions/runs/5/jobs?per_page=100":      `{"jobs":[{"id":2,"name":"test","status":"completed","conclusion":"failure"}]}`,
			"GET /repos/acme/app/actions/jobs/2/logs":                   "boom",
		},
	}
	if got := run(t, &user{}, site, `{"action":"checks","repository":"acme/app","ref":"fix"}`); !strings.Contains(got, "test: failure") || !strings.Contains(got, "boom") {
		t.Fatalf("told %s", got)
	}
}

func TestAPullRequestGoesOutWithTheFixesTheUserSaw(t *testing.T) {
	site := &hubSite{answers: map[string]string{
		"GET /repos/acme/app":                                  `{"default_branch":"main"}`,
		"GET /repos/acme/app/branches/fix":                     `{"commit":{"sha":"abc"}}`,
		"GET /repos/acme/app/pulls?state=open&head=acme%3Afix": `[]`,
		"POST /repos/acme/app/pulls":                           `{"number":12,"html_url":"https://github.com/acme/app/pull/12"}`,
	}}
	host := &user{dir: checkout(t), yes: true}
	const ask = `{"action":"open_pull_request","title":"Utilize the cache","body":"It is “fast”. Run ` + "`utilize`" + ` in order to see."}`
	told := run(t, host, site, ask)
	want := `It is \"fast\". Run ` + "`utilize`" + ` to see.`
	if !strings.Contains(host.asked[0], "Use the cache") || !strings.Contains(host.asked[0], `It is "fast". Run `+"`utilize`"+` to see.`) {
		t.Fatalf("the user was asked %q", host.asked[0])
	}
	if sent := site.changed(); len(sent) != 1 || !strings.Contains(sent[0], `"title":"Use the cache"`) || !strings.Contains(sent[0], want) {
		t.Fatalf("sent %q, told %s", sent, told)
	}
}
