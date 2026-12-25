// Package github is the github tool: pull requests, checks, issues and the
// rest of GitHub's API, as the user. Nothing has to be installed for it, and
// no model sees the sign-in: where there is none yet, the user is asked for
// it on the spot and the tool goes on. Reading is free; what others can see
// is put to the user first.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/auth/github"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/prosecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/classifier"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// Name is the tool's name.
const Name = "github"

// maxText bounds what one call returns.
const maxText = 20000

// Prompt tells a model when to use the tool.
var Prompt = prompt.New("tools/github", "GitHub: the {{tool \"github\"}} tool works on GitHub as the user: it opens pull requests, shows why checks fail, and reads and changes anything else its REST API has. "+
	"Use it rather than gh, curl or a web page; it needs neither a program nor a token, and asks the user to sign in when that is due. git push and clone sign in by themselves the same way.")

var schema = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["action"],"properties":{` +
	`"action":{"type":"string","enum":["open_pull_request","checks","api"],"description":` +
	`"open_pull_request: from the current branch, which has to be pushed. checks: how the checks of a commit, branch or pull request went, with the end of the log of each that failed. api: any request of the REST API"},` +
	`"repository":{"type":"string","description":"owner/name; by default that of the project's origin remote"},` +
	`"title":{"type":"string"},"body":{"type":"string","description":"open_pull_request: the description, in Markdown"},` +
	`"base":{"type":"string","description":"open_pull_request: the branch to merge into; by default the repository's default branch"},` +
	`"draft":{"type":"boolean"},` +
	`"ref":{"type":"string","description":"checks: a branch, a commit or a pull request's number; by default the current branch"},` +
	`"method":{"type":"string","enum":["GET","POST","PATCH","PUT","DELETE"],"description":"api: GET by default"},` +
	`"path":{"type":"string","description":"api: such as /repos/{owner}/{repo}/pulls/12/comments?per_page=50; {owner} and {repo} are filled in"},` +
	`"json":{"type":"object","description":"api: the body of the request"}}}`)

// Lending gives every workflow the tool.
func Lending() adapter.Lending {
	return adapter.Lending{Tool: Tool}
}

type args struct {
	Action     string          `json:"action"`
	Repository string          `json:"repository"`
	Title      string          `json:"title"`
	Body       string          `json:"body"`
	Base       string          `json:"base"`
	Draft      bool            `json:"draft"`
	Ref        string          `json:"ref"`
	Method     string          `json:"method"`
	Path       string          `json:"path"`
	JSON       json.RawMessage `json:"json"`
}

// hub is GitHub for one call of the tool.
type hub struct {
	deps adapter.Deps
	why  string
	repo string // owner/name
}

var description = prompt.New("tools/github/description", "Work on GitHub as the user: open a pull request, see why checks fail, or send any request of the REST API, such as to read or answer reviews and issues, start workflows or make releases. "+
	"Answers leave out what is of no use to you, such as links to other API pages. The user is asked before anything changes.")

var toolSpec = adapter.Register(adapter.ToolSpec{
	Name: Name, Label: "Work on GitHub", Description: description.Text(), Parameters: schema, Prompt: Prompt.Text(),
})

func Tool(deps adapter.Deps) toolkit.Tool {
	return toolkit.Tool{
		Spec: toolSpec,
		Run: func(ctx context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			var a args
			if err := toolkit.Decode(params, &a); err != nil {
				return toolkit.Fail("%v", err), nil
			}
			if deps.GitHub == nil {
				return toolkit.Fail("GitHub is reached through the endmin daemon, which this session does not run in"), nil
			}
			h := &hub{deps: deps, repo: strings.Trim(a.Repository, "/")}
			var text string
			var err error
			switch a.Action {
			case "open_pull_request":
				text, err = h.openPullRequest(ctx, a)
			case "checks":
				text, err = h.checks(ctx, a.Ref)
			case "api":
				text, err = h.api(ctx, a)
			default:
				err = fmt.Errorf("unknown action %q", a.Action)
			}
			if err != nil {
				return toolkit.Fail("%s", explain(err)), nil
			}
			return toolkit.Text(text), nil
		},
	}
}

func explain(err error) string {
	var failure *github.Failure
	if errors.As(err, &failure) && (failure.Status == http.StatusNotFound || failure.Status == http.StatusForbidden) {
		return err.Error() + ". It is not there, or the user's sign-in may not see or do this; they can sign in with more rights in /setup, under GitHub."
	}
	return err.Error()
}

var remotePattern = regexp.MustCompile(`github\.com[:/]+([\w.-]+)/([\w.-]+?)(?:\.git)?/?$`)

// repository is the one meant, by default that of the project.
func (h *hub) repository(ctx context.Context) (string, error) {
	if h.repo != "" {
		if owner, name, ok := strings.Cut(h.repo, "/"); !ok || owner == "" || name == "" || strings.ContainsAny(h.repo, " ?#%") || strings.Contains(name, "/") {
			return "", fmt.Errorf("%q is not owner/name", h.repo)
		}
		return h.repo, nil
	}
	if h.deps.Host == nil {
		return "", errors.New("name the repository")
	}
	origin := git.Open(h.deps.Host.Cwd(), git.WithEnv(h.deps.Env)).Remote(ctx, "origin")
	if origin == "" {
		return "", errors.New("the project has no origin remote; name the repository")
	}
	found := remotePattern.FindStringSubmatch(strings.TrimSpace(origin))
	if found == nil {
		return "", fmt.Errorf("origin is %s, which is not on GitHub; name the repository", origin)
	}
	h.repo = found[1] + "/" + found[2]
	return h.repo, nil
}

func (h *hub) get(ctx context.Context, path string, out any) error {
	answer, err := h.deps.GitHub.Call(ctx, h.reason("look at GitHub"), http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	return json.Unmarshal(answer.Body, out)
}

func (h *hub) reason(what string) string {
	if h.why == "" {
		h.why = "a model is to " + what
		if h.repo != "" {
			h.why += " for " + h.repo
		}
	}
	return h.why
}

func (h *hub) branch(ctx context.Context) (string, error) {
	if h.deps.Host == nil {
		return "", errors.New("name the branch")
	}
	branch := git.BranchName(ctx, h.deps.Host.Cwd())
	if branch == "" {
		return "", errors.New("no branch is checked out")
	}
	return branch, nil
}

// agree puts a change to the user.
func (h *hub) agree(ctx context.Context, level risk.Level, question, yes string) error {
	if h.deps.Host == nil || !h.deps.Host.HasUI() {
		return errors.New("nobody is there to agree to this")
	}
	verdict := risk.Ask(ctx, h.deps.Host, level, question, yes, "Don't")
	if verdict != risk.Approved {
		return errors.New(verdict.Told("The user said no to this. Do not try it another way; ask them what they want instead."))
	}
	return nil
}

func (h *hub) openPullRequest(ctx context.Context, a args) (string, error) {
	repo, err := h.repository(ctx)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(a.Title) == "" {
		return "", errors.New("a pull request needs a title")
	}
	head, err := h.branch(ctx)
	if err != nil {
		return "", err
	}
	h.reason("open a pull request")
	into := a.Base
	if into == "" {
		var about struct {
			Default string `json:"default_branch"`
		}
		if err := h.get(ctx, "/repos/"+repo, &about); err != nil {
			return "", err
		}
		into = about.Default
	}
	if head == into {
		return "", fmt.Errorf("%s is checked out, which is what to merge into: commit to a branch of its own and push that first", head)
	}
	var there struct {
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	if err := h.get(ctx, "/repos/"+repo+"/branches/"+url.PathEscape(head), &there); err != nil {
		var failure *github.Failure
		if errors.As(err, &failure) && failure.Status == http.StatusNotFound {
			return "", fmt.Errorf("%s is not on GitHub yet: push it first, with git push -u origin %s", head, head)
		}
		return "", err
	}
	owner, _, _ := strings.Cut(repo, "/")
	var open []struct {
		Number int    `json:"number"`
		URL    string `json:"html_url"`
	}
	if err := h.get(ctx, "/repos/"+repo+"/pulls?state=open&head="+url.QueryEscape(owner+":"+head), &open); err != nil {
		return "", err
	}
	if len(open) > 0 {
		return fmt.Sprintf("There is one for %s already: #%d, %s. What is pushed to the branch joins it.", head, open[0].Number, open[0].URL), nil
	}
	var revised string
	a.Title, a.Body, revised = h.unslop(ctx, a.Title, a.Body)
	kind := "pull request"
	if a.Draft {
		kind = "draft pull request"
	}
	if err := h.agree(ctx, risk.High, fmt.Sprintf("Open a %s in %s, from %s into %s?\n\n%s\n\n%s", kind, repo, head, into, a.Title, a.Body), "Open it"); err != nil {
		return "", err
	}
	body, err := json.Marshal(map[string]any{"title": a.Title, "body": a.Body, "head": head, "base": into, "draft": a.Draft})
	if err != nil {
		return "", err
	}
	answer, err := h.deps.GitHub.Call(ctx, h.why, http.MethodPost, "/repos/"+repo+"/pulls", body)
	if err != nil {
		return "", err
	}
	var made struct {
		Number int    `json:"number"`
		URL    string `json:"html_url"`
	}
	if err := json.Unmarshal(answer.Body, &made); err != nil {
		return "", err
	}
	return fmt.Sprintf("Opened #%d: %s", made.Number, made.URL) + revised, nil
}

const (
	unslopRewroteFmt = "\n\nA reviewer rewrote %d passages of the title and description by the unslop and technical writing rules."
	unslopLeftFmt    = "\n\nWhat the reviewer left as it was:\n%s"
	unslopFailedFmt  = "\n\nThe reviewer could not finish, so some of the text has only the fixes that need no judgement: %v"
)

// unslop revises a pull request's title and description before the user is
// asked to open it, and says what it did.
func (h *hub) unslop(ctx context.Context, title, body string) (string, string, string) {
	if h.deps.Setting != nil && h.deps.Setting(prosecheck.Setting) == "false" {
		return title, body, ""
	}
	var rewrite prosecheck.Rewrite
	if h.deps.Models != nil && h.deps.Host != nil {
		rewrite = classifier.NewLiveScopeChecker(h.deps.Models, h.deps.Host).Rewrite
	}
	titles, t, titleErr := prosecheck.ReviseMessages(ctx, []string{title}, rewrite)
	b, bodyErr := prosecheck.ReviseText(ctx, body, rewrite)
	var note base.TextBuffer
	if n := t.Rewritten + b.Rewritten; n > 0 {
		note.Addf(unslopRewroteFmt, n)
	}
	if err := errors.Join(titleErr, bodyErr); err != nil {
		note.Addf(unslopFailedFmt, err)
	} else if left := append(t.Left, b.Left...); len(left) > 0 {
		note.Addf(unslopLeftFmt, prosecheck.List(left))
	}
	return titles[0], b.Text, note.String()
}

const (
	maxLogLines = 60
	maxLogs     = 4
)

type checkRun struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	URL        string `json:"html_url"`
	App        struct {
		Slug string `json:"slug"`
	} `json:"app"`
	Output struct {
		Title string `json:"title"`
	} `json:"output"`
}

// checkRuns are the checks of a commit. A token made for picked repositories
// may not read checks, but the jobs of the workflows behind most of them.
func (h *hub) checkRuns(ctx context.Context, repo, ref string) ([]checkRun, error) {
	var checks struct {
		Runs []checkRun `json:"check_runs"`
	}
	err := h.get(ctx, "/repos/"+repo+"/commits/"+url.PathEscape(ref)+"/check-runs?per_page=100", &checks)
	var failure *github.Failure
	if err == nil || !errors.As(err, &failure) || failure.Status != http.StatusForbidden {
		return checks.Runs, err
	}
	var commit struct {
		SHA string `json:"sha"`
	}
	if err := h.get(ctx, "/repos/"+repo+"/commits/"+url.PathEscape(ref), &commit); err != nil {
		return nil, err
	}
	var flows struct {
		Runs []struct {
			ID int64 `json:"id"`
		} `json:"workflow_runs"`
	}
	if err := h.get(ctx, "/repos/"+repo+"/actions/runs?per_page=30&head_sha="+commit.SHA, &flows); err != nil {
		return nil, err
	}
	var out []checkRun
	for _, flow := range flows.Runs {
		var jobs struct {
			Jobs []checkRun `json:"jobs"`
		}
		if err := h.get(ctx, fmt.Sprintf("/repos/%s/actions/runs/%d/jobs?per_page=100", repo, flow.ID), &jobs); err != nil {
			return nil, err
		}
		for _, job := range jobs.Jobs {
			job.App.Slug = "github-actions"
			out = append(out, job)
		}
	}
	return out, nil
}

func (h *hub) checks(ctx context.Context, ref string) (string, error) {
	repo, err := h.repository(ctx)
	if err != nil {
		return "", err
	}
	ref = strings.TrimPrefix(strings.TrimSpace(ref), "#")
	if ref == "" {
		if ref, err = h.branch(ctx); err != nil {
			return "", err
		}
	}
	if number, err := strconv.Atoi(ref); err == nil && len(ref) < 7 {
		var pull struct {
			Head struct {
				SHA string `json:"sha"`
			} `json:"head"`
		}
		if err := h.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), &pull); err != nil {
			return "", err
		}
		ref = pull.Head.SHA
	}
	runs, err := h.checkRuns(ctx, repo, ref)
	if err != nil {
		return "", err
	}
	if len(runs) == 0 {
		return "There are no checks for " + ref + ", or none started yet.", nil
	}
	var b base.TextBuffer
	logs := 0
	for _, run := range runs {
		state := run.Conclusion
		if run.Status != "completed" {
			state = run.Status
		}
		b.Addf("%s: %s\n", run.Name, state)
		if !slices.Contains([]string{"failure", "timed_out", "cancelled", "action_required"}, run.Conclusion) {
			continue
		}
		b.Addf("  %s\n", run.URL)
		if run.Output.Title != "" {
			b.Addf("  %s\n", run.Output.Title)
		}
		if run.App.Slug != "github-actions" || run.Conclusion == "cancelled" || logs == maxLogs {
			continue
		}
		logs++
		answer, err := h.deps.GitHub.Call(ctx, h.why, http.MethodGet, fmt.Sprintf("/repos/%s/actions/jobs/%d/logs", repo, run.ID), nil)
		if err != nil {
			b.Addf("  its log cannot be read: %v\n", err)
			continue
		}
		b.Addf("%s\n", failing(string(answer.Body)))
	}
	return clip(b.String()), nil
}

var stamp = regexp.MustCompile(`(?m)^\x{FEFF}?\d{4}-\d\d-\d\dT[\d:.]+Z ?`)

// failing is the part of a job's log that tells why it failed: what comes
// before its last error, or its end.
func failing(log string) string {
	lines := strings.Split(strings.TrimSpace(stamp.ReplaceAllString(log, "")), "\n")
	end := len(lines)
	for i, line := range slices.Backward(lines) {
		if strings.Contains(line, "##[error]") {
			end = i + 1
			break
		}
	}
	start := max(end-maxLogLines, 0)
	var b base.TextBuffer
	for _, line := range lines[start:end] {
		b.Addf("  | %s\n", strings.TrimRight(line, "\r"))
	}
	return strings.TrimRight(b.String(), "\n")
}

func (h *hub) api(ctx context.Context, a args) (string, error) {
	method := strings.ToUpper(a.Method)
	if method == "" {
		method = http.MethodGet
	}
	path := "/" + strings.TrimLeft(strings.TrimPrefix(a.Path, "https://api.github.com"), "/")
	if strings.Contains(path, "{owner}") || strings.Contains(path, "{repo}") {
		repo, err := h.repository(ctx)
		if err != nil {
			return "", err
		}
		owner, name, _ := strings.Cut(repo, "/")
		path = strings.NewReplacer("{owner}", owner, "{repo}", name).Replace(path)
	}
	where, _, _ := strings.Cut(path, "?")
	if strings.ContainsAny(where, "{}") || strings.Contains(where, "..") {
		return "", fmt.Errorf("%s still has a placeholder, or is no path", where)
	}
	if gives(where) {
		return "", errors.New("this answers with a credential, which no model gets to see")
	}
	body := []byte(a.JSON)
	if bytes.Equal(bytes.TrimSpace(body), []byte("null")) {
		body = nil
	}
	if !reads(method, where, body) {
		level := risk.High
		if method == http.MethodDelete || strings.HasSuffix(where, "/merge") || strings.Contains(where, "/actions/secrets") || strings.HasSuffix(where, "/transfer") {
			level = risk.Extreme
		}
		question := "Send this to GitHub?\n\n" + method + " " + path
		if len(body) > 0 {
			var pretty bytes.Buffer
			if err := json.Indent(&pretty, body, "", "  "); err != nil {
				return "", err
			}
			question += "\n" + pretty.String()
		}
		if err := h.agree(ctx, level, question, "Send it"); err != nil {
			return "", err
		}
	}
	answer, err := h.deps.GitHub.Call(ctx, h.reason("work on GitHub"), method, path, body)
	if err != nil {
		return "", err
	}
	if len(bytes.TrimSpace(answer.Body)) == 0 {
		return "Done.", nil
	}
	text := string(answer.Body)
	var value any
	dec := json.NewDecoder(bytes.NewReader(answer.Body))
	dec.UseNumber()
	if dec.Decode(&value) == nil {
		slim, err := json.Marshal(trim(value))
		if err != nil {
			return "", err
		}
		text = string(slim)
	}
	text = clip(text)
	if answer.More {
		text += "\nThere is more: ask with &page=2, and so on."
	}
	return text, nil
}

// reads says whether a request changes nothing.
func reads(method, path string, body []byte) bool {
	if method == http.MethodGet {
		return true
	}
	if method == http.MethodPost && path == "/graphql" {
		var ask struct {
			Query string `json:"query"`
		}
		if json.Unmarshal(body, &ask) != nil {
			return false
		}
		// A document may hold several operations; none may change anything.
		return ask.Query != "" && !strings.Contains(ask.Query, "mutation") && !strings.Contains(ask.Query, "subscription")
	}
	return method == http.MethodPost && (path == "/markdown" || path == "/markdown/raw")
}

// gives says whether an answer has a credential in it.
func gives(path string) bool {
	return strings.Contains(path, "/access_tokens") || strings.HasSuffix(path, "/registration-token") ||
		strings.HasSuffix(path, "/remove-token") || strings.Contains(path, "/generate-jitconfig") || strings.HasPrefix(path, "/applications/")
}

// trim leaves out what only a program follows: of a person it keeps the
// login, and of links those a person can open.
func trim(value any) any {
	switch v := value.(type) {
	case []any:
		for i := range v {
			v[i] = trim(v[i])
		}
	case map[string]any:
		if login, ok := v["login"].(string); ok && v["avatar_url"] != nil && v["bio"] == nil {
			return login
		}
		for name, one := range v {
			switch {
			case one == nil, name == "node_id", name == "url", name == "_links", name == "gravatar_id",
				strings.HasSuffix(name, "_url") && name != "html_url" && name != "clone_url":
				delete(v, name)
			default:
				v[name] = trim(one)
			}
		}
	}
	return value
}

func clip(text string) string {
	if len(text) <= maxText {
		return text
	}
	return strings.ToValidUTF8(text[:maxText], "") + fmt.Sprintf("\n… %d more bytes; ask for less, such as with per_page or a narrower path.", len(text)-maxText)
}
