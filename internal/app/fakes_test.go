package app

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

type fakeBackend struct {
	live       []core.State
	stored     []core.StoredRun
	mu         sync.Mutex
	startCalls []core.Task
	startErr   error
	run        *fakeRun
	models     []core.Model
	modelsErr  error
	modelsCall int
	quota      []core.Quota
	quotaAsked [][]string
}

func (b *fakeBackend) StartRun(ctx context.Context, task core.Task) (Runner, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.startCalls = append(b.startCalls, task)
	if b.startErr != nil {
		return nil, b.startErr
	}
	return b.run, nil
}

func (b *fakeBackend) Models(ctx context.Context) ([]core.Model, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.modelsCall++
	return b.models, b.modelsErr
}

func (b *fakeBackend) Quota(ctx context.Context, models []string, fresh bool) ([]core.Quota, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.quotaAsked = append(b.quotaAsked, slices.Clone(models))
	var out []core.Quota
	for _, quota := range b.quota {
		if slices.Contains(models, quota.Model) {
			out = append(out, quota)
		}
	}
	return out, nil
}

func (b *fakeBackend) Live() []core.State { return b.live }

func (b *fakeBackend) Attach(context.Context, string) (Runner, error) { return b.run, nil }

func (b *fakeBackend) Stored(string, bool) []core.StoredRun { return b.stored }

func (b *fakeBackend) Restore(context.Context, string) (Runner, error) { return b.run, nil }

func (b *fakeBackend) starts() []core.Task {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]core.Task(nil), b.startCalls...)
}

type fakeUICall struct {
	id    string
	value string
	ok    bool
}

type fakeRun struct {
	past        []core.Event
	titles      []string
	mu          sync.Mutex
	bus         *base.Bus[core.Event]
	sub         *core.Subscription
	steers      []string
	follows     []string
	followErrs  []error
	aborts      int
	permissions [][2]string
	uiCalls     []fakeUICall
	models      []string
	unpins      int
	efforts     []string
	closeCalls  int
	clearCalls  int
	queue       core.Queue
	ops         []string
	state       core.State
	activity    core.Activity
	images      []llm.Image
	files       []core.Attachment
	checkpoint  core.Checkpoint
}

func newFakeRun() *fakeRun {
	bus := base.NewBus[core.Event](64)
	return &fakeRun{bus: bus, sub: bus.Subscribe()}
}

func (r *fakeRun) Attach() ([]core.Event, Stream) { return r.past, r.sub }

func (r *fakeRun) ID() string { return "run-1" }

func (r *fakeRun) SetTitle(title string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.titles = append(r.titles, title)
}

func (r *fakeRun) Steer(ctx context.Context, text string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.steers = append(r.steers, text)
	return nil
}

func (r *fakeRun) FollowUp(ctx context.Context, text string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.follows = append(r.follows, text)
	r.followErrs = append(r.followErrs, ctx.Err())
	return nil
}

func (r *fakeRun) SteerWith(ctx context.Context, text string, with core.Attached) error {
	r.mu.Lock()
	r.images = append(r.images, with.Images...)
	r.files = append(r.files, with.Files...)
	r.mu.Unlock()
	return r.Steer(ctx, text)
}

func (r *fakeRun) FollowUpWith(ctx context.Context, text string, with core.Attached) error {
	r.mu.Lock()
	r.images = append(r.images, with.Images...)
	r.files = append(r.files, with.Files...)
	r.mu.Unlock()
	return r.FollowUp(ctx, text)
}

func (r *fakeRun) ClearQueue(ctx context.Context) (core.Queue, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.clearCalls++
	r.ops = append(r.ops, "clear")
	queue := r.queue
	r.queue = core.Queue{Steering: []string{}, FollowUp: []string{}}
	return queue, nil
}

func (r *fakeRun) setQueue(queue core.Queue) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.queue = queue
}

func (r *fakeRun) Abort(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.aborts++
	r.ops = append(r.ops, "abort")
	return nil
}

func (r *fakeRun) RespondPermission(requestID, optionID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.permissions = append(r.permissions, [2]string{requestID, optionID})
	return nil
}

func (r *fakeRun) RespondUI(id, value string, ok bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.uiCalls = append(r.uiCalls, fakeUICall{id: id, value: value, ok: ok})
	return nil
}

func (r *fakeRun) SetModel(ctx context.Context, model string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.models = append(r.models, model)
	return nil
}

func (r *fakeRun) Unpin(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.unpins++
	return nil
}

func (r *fakeRun) recordedUnpins() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.unpins
}

func (r *fakeRun) SetEffort(ctx context.Context, effort string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.efforts = append(r.efforts, effort)
	return nil
}

func (r *fakeRun) Activity() core.Activity {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.activity
}

func (r *fakeRun) setActivity(activity core.Activity) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.activity = activity
}

func (r *fakeRun) State() core.State {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state
}

func (r *fakeRun) Checkpoint() core.Checkpoint {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.checkpoint
}

func (r *fakeRun) Close(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closeCalls++
	r.bus.Close()
	return nil
}

func (r *fakeRun) sendClosed() {
	r.bus.Close()
}

func (r *fakeRun) recorded() (steers, follows, models, efforts []string, aborts int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.steers...), append([]string(nil), r.follows...),
		append([]string(nil), r.models...), append([]string(nil), r.efforts...), r.aborts
}

func (r *fakeRun) recordedOps() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.ops...)
}

func (r *fakeRun) recordedPermissions() [][2]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([][2]string(nil), r.permissions...)
}

func (r *fakeRun) recordedUI() []fakeUICall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]fakeUICall(nil), r.uiCalls...)
}

var _ Backend = (*fakeBackend)(nil)
var _ Runner = (*fakeRun)(nil)

type fakeConfig struct {
	agyUpdate   settings.AgyUpdate
	mu          sync.Mutex
	entries     map[string]settings.Entry
	chains      []settings.ConfigSlot
	providers   []settings.ProviderStatus
	catalog     []settings.ConfigModel
	catalogErr  error
	stored      []string
	token       string
	identity    string
	connected   bool
	agyReady    bool
	claudeReady bool
	agyURL      string
	agyEmail    string
	calls       []string
}

func newFakeConfig() *fakeConfig {
	return &fakeConfig{entries: map[string]settings.Entry{}}
}

func (f *fakeConfig) seed(key, value string) *fakeConfig {
	def, ok := settings.Lookup(key)
	if !ok {
		panic("unknown setting " + key)
	}
	f.entries[key] = settings.Entry{Def: def, Value: value, Source: settings.SourceDB}
	return f
}

func (f *fakeConfig) seedDefault(key string) *fakeConfig {
	def, ok := settings.Lookup(key)
	if !ok {
		panic("unknown setting " + key)
	}
	f.entries[key] = settings.Entry{Def: def, Source: settings.SourceDefault}
	return f
}

func (f *fakeConfig) seedFlag(key, value, flag string) *fakeConfig {
	def, ok := settings.Lookup(key)
	if !ok {
		panic("unknown setting " + key)
	}
	f.entries[key] = settings.Entry{Def: def, Value: value, Source: settings.SourceFlag}
	return f
}

func (f *fakeConfig) seedChain(name string, list ...string) *fakeConfig {
	f.chains = append(f.chains, settings.ConfigSlot{Name: name, List: append([]string(nil), list...)})
	return f
}

func (f *fakeConfig) record(call string) {
	f.calls = append(f.calls, call)
}

func (f *fakeConfig) callsMade() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeConfig) value(key string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.entries[key].Value
}

func (f *fakeConfig) Settings() ([]settings.Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]settings.Entry, 0, len(f.entries))
	for _, entry := range f.entries {
		out = append(out, entry)
	}
	slices.SortFunc(out, func(a, b settings.Entry) int { return strings.Compare(a.Key, b.Key) })
	return out, nil
}

func (f *fakeConfig) Set(key, value string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("set " + key + "=" + value)
	def, ok := settings.Lookup(key)
	if !ok {
		return fmt.Errorf("unknown setting %q", key)
	}
	f.entries[key] = settings.Entry{Def: def, Value: value, Source: settings.SourceDB}
	return nil
}

func (f *fakeConfig) Unset(key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("unset " + key)
	if _, ok := settings.Lookup(key); !ok {
		return fmt.Errorf("unknown setting %q", key)
	}
	delete(f.entries, key)
	return nil
}

func (f *fakeConfig) Chains() ([]settings.ConfigSlot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]settings.ConfigSlot(nil), f.chains...), nil
}

func (f *fakeConfig) SetChain(name string, list []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("setchain " + name + "=" + strings.Join(list, ","))
	for i := range f.chains {
		if f.chains[i].Name == name {
			f.chains[i].List = append([]string(nil), list...)
			f.chains[i].Default = false
		}
	}
	return nil
}

func (f *fakeConfig) ResetChain(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("resetchain " + name)
	for i := range f.chains {
		if f.chains[i].Name == name {
			f.chains[i].List = nil
			f.chains[i].Default = true
		}
	}
	return nil
}

func (f *fakeConfig) ResetAllChains() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("resetall")
	f.chains = nil
	return nil
}

func (f *fakeConfig) Providers() ([]settings.ProviderStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]settings.ProviderStatus(nil), f.providers...), nil
}

func (f *fakeConfig) Catalog(context.Context) ([]settings.ConfigModel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("catalog")
	return append([]settings.ConfigModel(nil), f.catalog...), f.catalogErr
}

func (f *fakeConfig) StoredProviders() ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.stored...), nil
}

func (f *fakeConfig) Login(provider, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("login " + provider)
	f.stored = append(f.stored, provider)
	slices.Sort(f.stored)
	return nil
}

func (f *fakeConfig) Logout(provider string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("logout " + provider)
	kept := f.stored[:0]
	for _, name := range f.stored {
		if name != provider {
			kept = append(kept, name)
		}
	}
	f.stored = kept
	return nil
}

func (f *fakeConfig) OAuthLogins() []settings.OAuthLogin {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []settings.OAuthLogin
	if f.agyReady {
		out = append(out, fakeLogin{f})
	}
	if f.claudeReady {
		out = append(out, fakeNamedLogin{f, "claude-oauth", "Claude subscription", false}, fakeNamedLogin{f, "claude-oauth-token", "Claude OAuth token", true})
	}
	return out
}

// fakeNamedLogin is a sign-in under its own provider name.
type fakeNamedLogin struct {
	f          *fakeConfig
	name, text string
	secret     bool
}

func (l fakeNamedLogin) Name() string           { return l.name }
func (l fakeNamedLogin) Label() string          { return l.text }
func (fakeNamedLogin) Explain(err error) string { return err.Error() }
func (l fakeNamedLogin) Todo() (string, bool) {
	return "Sign in there, then paste the code it shows.", l.secret
}
func (l fakeNamedLogin) Start(context.Context) (string, error) {
	l.f.mu.Lock()
	defer l.f.mu.Unlock()
	l.f.record(l.name + "start")
	return l.f.agyURL, nil
}
func (l fakeNamedLogin) Complete(_ context.Context, code string) (settings.SignedIn, error) {
	l.f.mu.Lock()
	defer l.f.mu.Unlock()
	l.f.record(l.name + "complete " + code)
	return settings.SignedIn{}, nil
}

// fakeLogin is a sign-in of any provider.
type fakeLogin struct{ f *fakeConfig }

func (fakeLogin) Name() string             { return "antigravity" }
func (fakeLogin) Label() string            { return "Example account" }
func (fakeLogin) Explain(err error) string { return err.Error() }

func (fakeLogin) Todo() (string, bool) {
	return "Sign in there, then paste the code it shows.", false
}

func (l fakeLogin) Start(context.Context) (string, error) {
	l.f.mu.Lock()
	defer l.f.mu.Unlock()
	l.f.record("agystart")
	return l.f.agyURL, nil
}

func (l fakeLogin) Complete(_ context.Context, code string) (settings.SignedIn, error) {
	l.f.mu.Lock()
	defer l.f.mu.Unlock()
	l.f.record("agycomplete " + code)
	return settings.SignedIn{Account: l.f.agyEmail}, nil
}

func (f *fakeConfig) AgySaveToken(raw string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("agytoken")
	if strings.TrimSpace(raw) == "" {
		return fmt.Errorf("configops: paste the antigravity token first")
	}
	f.token = raw
	f.connected = true
	return nil
}

func (f *fakeConfig) AgyConnected() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connected
}

func (f *fakeConfig) AgyUpdateNow(context.Context) (settings.AgyUpdate, error) {
	return f.agyUpdate, nil
}

func (f *fakeConfig) AgyIdentity() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.identity
}

func (f *fakeConfig) AgyLogout() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("agylogout")
	f.token = ""
	f.identity = ""
	f.connected = false
	return nil
}
