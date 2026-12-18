// Package cloudflare lets ops work on a Cloudflare account: a tool that
// looks calls up in Cloudflare's own description of its API and reads with
// them, and the requests that change plans make. A request is checked against
// that description before anyone sees it, and no model sees the token or a
// credential in an answer.
package cloudflare

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/auth/cloudflare"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/changeplan"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

const (
	// Name is the tool's name.
	Name = "cloudflare"
	// Target is what a step of a change plan names to change the account.
	Target = "cloudflare"

	// Introduction tells a technician what the target is.
	Introduction = "Target cloudflare: the user's Cloudflare account, through its API. Read it with the cloudflare tool; it is no host, so ops_exec and ops_manual do not work on it."

	maxFound = 25
	maxText  = 20000
)

var errSignIn = errors.New("the user is not signed in to Cloudflare; ask them to run /login cloudflare, which takes a minute, and go on after it")

// System is the Cloudflare account of a session.
type System struct {
	client  *cloudflare.Client
	library *cloudflare.Library
	vault   secrets.Vault
	address string // of its models, which has the account in it

	mu      sync.Mutex
	account string
}

// New is the account the user signed in to.
func New(deps adapter.Deps) *System {
	keys := llm.KeyResolver{Providers: deps.ModelConfig().Providers, AgentDir: deps.AgentDir, Secrets: deps.Secrets}
	var doer cloudflare.Doer = http.DefaultClient
	if deps.Doer != nil {
		doer = deps.Doer
	}
	provider, _ := spec.LookupProvider(deps.ModelConfig().Providers, spec.ProviderCloudflare)
	return &System{
		vault: deps.Vault, address: provider.BaseURL,
		library: cloudflare.NewLibrary(filepath.Join(deps.AgentDir, "cloudflare"), "", deps.Doer),
		client: &cloudflare.Client{Doer: doer, Token: func(ctx context.Context) (string, error) {
			key, err := keys.APIKey(ctx, spec.ProviderCloudflare)
			if errors.Is(err, llm.ErrNoKey) {
				return "", errSignIn
			}
			return key, err
		}},
	}
}

// accountID is the account of the sign-in.
func (s *System) accountID(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.account != "" {
		return s.account, nil
	}
	if s.account = cloudflare.AccountOf(s.address); s.account != "" {
		return s.account, nil
	}
	accounts, err := s.client.Accounts(ctx)
	switch {
	case err != nil:
		return "", err
	case len(accounts) == 1:
		s.account = accounts[0].ID
		return s.account, nil
	}
	names := make([]string, len(accounts))
	for i, a := range accounts {
		names[i] = a.ID + " (" + a.Name + ")"
	}
	return "", fmt.Errorf("the token reaches %d accounts; write the ID of the one that is meant instead of {account_id}: %s", len(accounts), strings.Join(names, ", "))
}

// read parses a request and checks it.
func (s *System) read(ctx context.Context, text string) (cloudflare.Request, *cloudflare.Call, error) {
	if strings.Contains(text, "{account_id}") {
		account, err := s.accountID(ctx)
		if err != nil {
			return cloudflare.Request{}, nil, err
		}
		text = strings.ReplaceAll(text, "{account_id}", account)
	}
	r, err := cloudflare.ParseRequest(text)
	if err != nil {
		return r, nil, err
	}
	path, _, _ := strings.Cut(r.Path, "?")
	if strings.ContainsAny(strings.ReplaceAll(strings.ReplaceAll(path, "{{", ""), "}}", ""), "{}") {
		return r, nil, fmt.Errorf("%s still has a placeholder; look the ID up and write it", path)
	}
	catalog, err := s.library.Catalog(ctx)
	if err != nil {
		return r, nil, err
	}
	call, err := catalog.Check(r)
	return r, call, err
}

// Check says what is wrong with a step before the user sees the plan.
func (s *System) Check(ctx context.Context, step changeplan.Step) error {
	if _, err := s.client.Token(ctx); err != nil {
		return err
	}
	if strings.Contains(step.Run, "{{run.") {
		return errors.New("{{run.FIELD}} is what the step's own run returned, so only check and rollback can have it")
	}
	for _, part := range []struct {
		name, text string
		reads      bool
	}{{"run", step.Run, false}, {"check", step.Check, true}, {"rollback", step.Rollback, false}} {
		if strings.TrimSpace(part.text) == "" {
			continue
		}
		r, _, err := s.read(ctx, part.text)
		switch {
		case err != nil:
			return fmt.Errorf("its %s: %w", part.name, err)
		case part.reads && (r.Method != http.MethodGet || len(r.Expect) == 0 && !r.Gone):
			return errors.New(`its check has to be a GET that says what it has to find: GET /zones/ID/dns_records/ID expect {"content":"192.0.2.1"}, or expect gone after a deletion`)
		case !part.reads && r.Method == http.MethodGet:
			return fmt.Errorf("its %s is a GET, which changes nothing", part.name)
		case strings.Contains(r.Path, "{{secret:"):
			return errors.New("a secret can only be in the body of a request")
		}
	}
	return nil
}

// Risk says how risky a request of a plan is.
func (s *System) Risk(request string) (risk.Level, string) {
	r, err := cloudflare.ParseRequest(request)
	if err != nil {
		return risk.Extreme, "cannot be read"
	}
	return r.Risk()
}

// Before is what a request is about to change.
func (s *System) Before(ctx context.Context, request string) string {
	r, _, err := s.read(ctx, request)
	if err != nil || r.Method == http.MethodPost {
		return ""
	}
	path, _, _ := strings.Cut(r.Path, "?")
	was, _, err := s.read(ctx, http.MethodGet+" "+path)
	if err != nil || was.GivesAway() {
		return ""
	}
	reply, err := s.client.Do(ctx, was.Method, was.Path, nil)
	if err != nil {
		return ""
	}
	return string(s.hide(was, reply.Result))
}

// Run sends a request of a plan.
func (s *System) Run(ctx context.Context, request, ran string) (remote.Result, error) {
	request, err := fill(request, ran)
	if err != nil {
		return remote.Result{Code: 1, Stderr: err.Error()}, nil
	}
	r, call, err := s.read(ctx, request)
	if err != nil {
		return remote.Result{}, err
	}
	body, err := s.withSecrets(r.Body)
	if err != nil {
		return remote.Result{}, err
	}
	reply, err := s.client.Do(ctx, r.Method, r.Path, body)
	switch {
	case r.Gone && (reply.Status == http.StatusNotFound || err == nil && len(bytes.Trim(reply.Result, "[]{}null \n")) == 0):
		return remote.Result{Stdout: "gone"}, nil
	case err != nil && reply.Status == 0:
		return remote.Result{}, err
	case err != nil:
		return remote.Result{Code: 1, Stderr: s.redact(explain(err, call).Error())}, nil
	}
	out := remote.Result{Stdout: string(s.hide(r, reply.Result))}
	switch {
	case r.Gone:
		out.Code, out.Stderr = 1, "it is still there"
	case len(r.Expect) > 0:
		holds, err := cloudflare.Holds(reply.Result, r.Expect)
		if err != nil {
			return out, err
		}
		if !holds {
			out.Code, out.Stderr = 1, "the result does not have "+string(r.Expect)
		}
	}
	return out, nil
}

// explain adds which permission is missing, as the API does not say.
func explain(err error, call *cloudflare.Call) error {
	if errors.Is(err, cloudflare.ErrNotAllowed) && call != nil && len(call.Permissions) > 0 {
		return fmt.Errorf("%w. It needs one of the permissions %s; the user can add it to the token in the Cloudflare dashboard, or make another with /login cloudflare", err, strings.Join(call.Permissions, ", "))
	}
	if errors.Is(err, cloudflare.ErrRefused) {
		return fmt.Errorf("%w; the user has to sign in again with /login cloudflare", err)
	}
	return err
}

var (
	runField   = regexp.MustCompile(`\{\{run\.([A-Za-z0-9_.-]+)\}\}`)
	secretName = regexp.MustCompile(`\{\{secret:([A-Za-z0-9_]+)\}\}`)
)

// fill puts what the run returned where {{run.FIELD}} stands.
func fill(request, ran string) (string, error) {
	// What goes into the path is escaped for it, and what goes into the JSON
	// after it for that.
	method, rest, _ := strings.Cut(strings.TrimSpace(request), " ")
	path, body, _ := strings.Cut(strings.TrimSpace(rest), " ")
	path, err := fillIn(path, ran, url.PathEscape)
	if err != nil {
		return "", err
	}
	body, err = fillIn(body, ran, func(text string) string {
		quoted, err := marshal(text)
		if err != nil {
			return ""
		}
		return string(quoted[1 : len(quoted)-1])
	})
	return method + " " + path + " " + body, err
}

func fillIn(text, ran string, escape func(string) string) (string, error) {
	var missing error
	out := runField.ReplaceAllStringFunc(text, func(match string) string {
		name := runField.FindStringSubmatch(match)[1]
		dec := json.NewDecoder(strings.NewReader(ran))
		dec.UseNumber()
		var at any
		if err := dec.Decode(&at); err != nil {
			missing = fmt.Errorf("the run returned nothing to take %s from", name)
			return match
		}
		for part := range strings.SplitSeq(name, ".") {
			switch v := at.(type) {
			case map[string]any:
				at = v[part]
			case []any:
				n, err := strconv.Atoi(part)
				if err != nil || n < 0 || n >= len(v) {
					at = nil
				} else {
					at = v[n]
				}
			default:
				at = nil
			}
		}
		switch at.(type) {
		case string, json.Number, bool:
			return escape(fmt.Sprint(at))
		}
		missing = fmt.Errorf("what the run returned has no value %s", name)
		return match
	})
	return out, missing
}

func (s *System) withSecrets(body []byte) ([]byte, error) {
	var missing error
	out := secretName.ReplaceAllFunc(body, func(match []byte) []byte {
		name := string(secretName.FindSubmatch(match)[1])
		value, ok := "", false
		if s.vault != nil {
			value, ok = s.vault.Value(name)
		}
		if !ok {
			missing = fmt.Errorf("the session has no secret %s; ask for it with secret_request", name)
			return match
		}
		quoted, err := json.Marshal(value)
		if err != nil {
			missing = err
			return match
		}
		return quoted[1 : len(quoted)-1]
	})
	return out, missing
}

func (s *System) redact(text string) string {
	if s.vault == nil {
		return text
	}
	return s.vault.Redact(text)
}

// secretFields hold credentials wherever they are.
var secretFields = []string{"token", "secret", "client_secret", "tunnel_secret", "secret_access_key", "secretaccesskey", "sessiontoken", "session_token", "api_key", "private_key", "password", "credentials_file", "service_token", "hmac_key"}

// hide replaces credentials in an answer by placeholders that later steps can
// use, where there is a vault to keep them in.
func (s *System) hide(r cloudflare.Request, result json.RawMessage) json.RawMessage {
	dec := json.NewDecoder(bytes.NewReader(result))
	dec.UseNumber()
	var value any
	if dec.Decode(&value) != nil {
		return json.RawMessage(s.redact(string(result)))
	}
	if text, ok := value.(string); ok && (r.GivesAway() || r.Method != http.MethodGet) {
		value = s.conceal("credential", text)
	}
	s.conceals(value, strings.Contains(r.Path, "/tokens"))
	out, err := marshal(value)
	if err != nil {
		return json.RawMessage(`"(hidden)"`)
	}
	return json.RawMessage(s.redact(string(out)))
}

func (s *System) conceals(value any, tokens bool) {
	switch v := value.(type) {
	case map[string]any:
		for name, one := range v {
			if text, ok := one.(string); ok && text != "" && (slices.Contains(secretFields, strings.ToLower(name)) || tokens && name == "value") {
				v[name] = s.conceal(name, text)
				continue
			}
			s.conceals(one, tokens)
		}
	case []any:
		for _, one := range v {
			s.conceals(one, tokens)
		}
	}
}

func (s *System) conceal(name, value string) string {
	if keeper, ok := s.vault.(interface {
		Keep(name, value string) (string, bool)
	}); ok {
		if placeholder, ok := keeper.Keep("cloudflare_"+name, value); ok {
			return placeholder
		}
	}
	return "(hidden)"
}

func marshal(value any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSpace(b.Bytes()), nil
}

var parameters = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["action"],"properties":{` +
	`"action":{"type":"string","enum":["find","describe","get"],"description":"find: the calls of the API about query. describe: the parameters, body and permissions of call. get: send a GET and return its result"},` +
	`"query":{"type":"string","description":"find: a few words, such as dns records or tunnel configuration"},` +
	`"call":{"type":"string","description":"describe: a call as find lists it, such as PATCH /zones/{zone_id}/dns_records/{dns_record_id}"},` +
	`"path":{"type":"string","description":"get: the path with its query, such as /zones?name=example.com. {account_id} is filled in"},` +
	`"fields":{"type":"array","items":{"type":"string"},"description":"get: only these fields of the result or of each item, such as id, name, settings.ssl. Give them whenever you know what you look for"}}}`)

// Tool reads the account.
func (s *System) Tool() toolkit.Tool {
	return toolkit.Tool{
		Spec: adapter.ToolSpec{
			Name: Name, Label: "Read the Cloudflare account", ExecutionMode: adapter.ExecutionParallel, Parameters: parameters,
			Description: "The user's Cloudflare account: DNS, zones, tunnels, Workers, R2, rules, Zero Trust and all else its API has. It only reads. " +
				"Never write a call from memory: find it, then describe it. " +
				`Change things with change_plan and target cloudflare, where run and rollback are requests such as PATCH /zones/ID/dns_records/ID {"content":"192.0.2.1"}, ` +
				`and check is a GET that says what it has to find: GET /zones/ID/dns_records/ID expect {"content":"192.0.2.1"}, or expect gone. ` +
				"{{run.id}} in a check or rollback is the id of what the step's run made.",
		},
		Run: func(ctx context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			var args struct {
				Action string   `json:"action"`
				Query  string   `json:"query"`
				Call   string   `json:"call"`
				Path   string   `json:"path"`
				Fields []string `json:"fields"`
			}
			if err := toolkit.Decode(params, &args); err != nil {
				return toolkit.Fail("%v", err), nil
			}
			var text string
			var err error
			switch args.Action {
			case "find":
				text, err = s.find(ctx, args.Query)
			case "describe":
				text, err = s.describe(ctx, args.Call)
			case "get":
				text, err = s.get(ctx, args.Path, args.Fields)
			default:
				err = fmt.Errorf("there is no action %q", args.Action)
			}
			if ctx.Err() != nil {
				return adapter.ToolResult{}, ctx.Err()
			}
			if err != nil {
				return toolkit.Fail("%v", err), nil
			}
			return toolkit.Text(text), nil
		},
	}
}

func (s *System) find(ctx context.Context, query string) (string, error) {
	if strings.TrimSpace(query) == "" {
		return "", errors.New("find needs query, a few words")
	}
	catalog, err := s.library.Catalog(ctx)
	if err != nil {
		return "", err
	}
	calls := catalog.Find(query, maxFound+1)
	if len(calls) == 0 {
		return "", fmt.Errorf("no call has all of %q; try fewer or other words", query)
	}
	var b base.TextBuffer
	for _, call := range calls[:min(len(calls), maxFound)] {
		b.Addf("%s: %s", call.Name(), call.Summary)
		if call.Deprecated {
			b.Add(" (deprecated)")
		}
		b.Add("\n")
	}
	if len(calls) > maxFound {
		b.Add("There are more; add a word to narrow it down.\n")
	}
	return b.String(), nil
}

func (s *System) describe(ctx context.Context, name string) (string, error) {
	method, path, _ := strings.Cut(strings.TrimSpace(name), " ")
	catalog, err := s.library.Catalog(ctx)
	if err != nil {
		return "", err
	}
	call, err := catalog.Match(strings.ToUpper(method), strings.TrimSpace(path))
	if err != nil {
		return "", err
	}
	return catalog.Describe(call), nil
}

func (s *System) get(ctx context.Context, path string, fields []string) (string, error) {
	r, call, err := s.read(ctx, http.MethodGet+" "+strings.TrimSpace(path))
	switch {
	case err != nil:
		return "", err
	case len(r.Expect) > 0 || r.Gone:
		return "", errors.New("expect is for the checks of a plan; leave it out")
	case r.GivesAway():
		return "", errors.New("this call returns a credential, which no model may see; the user can look it up in the Cloudflare dashboard")
	}
	reply, err := s.client.Do(ctx, r.Method, r.Path, nil)
	if err != nil {
		return "", explain(err, call)
	}
	return show(s.hide(r, reply.Result), fields, reply)
}

// show puts each item of a list on a line of its own, without what nobody
// asked for.
func show(result json.RawMessage, fields []string, reply cloudflare.Reply) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(result))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return base.Clip(string(result), maxText), nil
	}
	items, list := value.([]any)
	if !list {
		items = []any{value}
	}
	if len(items) == 0 {
		return "The list is empty.", nil
	}
	var b base.TextBuffer
	size := 0
	for i, item := range items {
		if len(fields) > 0 {
			item = pick(item, fields)
		}
		line, err := marshal(item)
		if err != nil {
			return "", err
		}
		if size += len(line) + 1; size > maxText {
			if i == 0 {
				return base.Clip(string(line), maxText) + "\nIt is cut off here; ask for the fields you need.", nil
			}
			b.Addf("%d of %d items are shown; ask for fewer fields or filter in the query.\n", i, len(items))
			break
		}
		b.Add(string(line) + "\n")
	}
	if p := reply.Pages; p.TotalPages > 1 {
		b.Addf("This is page %d of %d, %d items in all; page=%d has the next.\n", p.Page, p.TotalPages, p.TotalCount, p.Page+1)
	} else if p.Cursor != "" {
		b.Addf("There is more: cursor=%s\n", p.Cursor)
	}
	return b.String(), nil
}

func pick(item any, fields []string) any {
	out := map[string]any{}
	for _, field := range fields {
		at := item
		for part := range strings.SplitSeq(field, ".") {
			object, ok := at.(map[string]any)
			if !ok {
				at = nil
				break
			}
			at = object[part]
		}
		if at != nil {
			out[field] = at
		}
	}
	if len(out) == 0 {
		return item
	}
	return out
}
