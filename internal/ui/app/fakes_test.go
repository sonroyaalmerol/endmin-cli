package app

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/pubsub"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings/agy"
)

type fakeBackend struct {
	live         []core.State
	stored       []core.StoredRun
	mu           sync.Mutex
	startCalls   []core.Task
	startErr     error
	run          *fakeRun
	runs         map[string]*fakeRun
	models       []core.Model
	modelsErr    error
	modelsCall   int
	quota        []core.Quota
	plans        map[string]core.ProviderQuota
	quotaAsked   [][]string
	accountCalls [][2]string
	accounts     map[string]string
	windows      map[string]int64
}

func (b *fakeBackend) StartRun(ctx context.Context, task core.Task) (Runner, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.startCalls = append(b.startCalls, task)
	if b.startErr != nil {
		return nil, b.startErr
	}
	b.run.start(task)
	return b.run, nil
}

func (b *fakeBackend) Models(ctx context.Context) ([]core.Model, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.modelsCall++
	return b.models, b.modelsErr
}

func (b *fakeBackend) ProviderQuota(_ context.Context, provider, account string, _ bool) (core.ProviderQuota, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if plan, ok := b.plans[provider+"/"+account]; ok {
		return plan, nil
	}
	return b.plans[provider], nil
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

func (b *fakeBackend) UseAccount(provider, account string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.accountCalls = append(b.accountCalls, [2]string{provider, account})
	if b.accounts == nil {
		b.accounts = map[string]string{}
	}
	if account == "" {
		delete(b.accounts, provider)
	} else {
		b.accounts[provider] = account
	}
	return nil
}

func (b *fakeBackend) Accounts() map[string]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return maps.Clone(b.accounts)
}

func (b *fakeBackend) ContextWindow(model string) int64 { return b.windows[model] }

func (b *fakeBackend) Live() []core.State { return b.live }

func (b *fakeBackend) Attach(_ context.Context, runID string) (Runner, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if run := b.runs[runID]; run != nil {
		return run, nil
	}
	return b.run, nil
}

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
	id          string
	past        []core.Event
	titles      []string
	mu          sync.Mutex
	bus         *pubsub.Bus[core.Event]
	live        atomic.Int64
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
	// status, workflow and stage are kept as the host keeps them.
	status          core.ModelStatus
	workflow, stage string
	images          []llm.Image
	files           []core.Attachment
	checkpoint      core.Checkpoint
}

func newFakeRun() *fakeRun {
	return &fakeRun{id: "run-1", bus: pubsub.New[core.Event](64)}
}

type fakeStream struct {
	Stream
	live *atomic.Int64
	once sync.Once
}

func (s *fakeStream) Unsubscribe() {
	s.once.Do(func() {
		s.Stream.Unsubscribe()
		s.live.Add(-1)
	})
}

func (r *fakeRun) Attach() ([]core.Event, Stream) {
	r.live.Add(1)
	return r.past, &fakeStream{Stream: r.bus.SubscribeStream(), live: &r.live}
}

func (r *fakeRun) ID() string { return r.id }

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
	r.status.Current, r.status.Lead, r.status.Pinned = model, model, model
	return nil
}

func (r *fakeRun) Unpin(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.unpins++
	r.status.Pinned = ""
	return nil
}

// start is the run taking a task's choices, as the host does.
func (r *fakeRun) start(task core.Task) {
	r.mu.Lock()
	defer r.mu.Unlock()
	model := cmp.Or(task.Pin, task.Model)
	r.status = core.ModelStatus{Current: model, Lead: model, Pinned: task.Pin, Effort: task.Effort, EffortSet: task.Effort != ""}
	r.workflow = cmp.Or(task.WorkflowType, "coding")
}

// observe changes the run as the host does before it sends an event.
func (r *fakeRun) observe(data any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch value := data.(type) {
	case turnStartData:
		r.status.Current = cmp.Or(value.Model, r.status.Current)
	case modelUpdateData:
		r.status.Current = cmp.Or(value.Model, r.status.Current)
	case effortUpdateData:
		r.status.Effort = cmp.Or(value.Effort, r.status.Effort)
	case workerActivityData:
		r.status.Worker = cmp.Or(value.Model, r.status.Worker)
	case stageUpdateData:
		r.stage = value.Name
	case workflowUpdateData:
		r.workflow, r.stage = value.Name, ""
	case accountUpdateData:
		if value.Account == "" {
			delete(r.status.Accounts, value.Provider)
			return
		}
		if r.status.Accounts == nil {
			r.status.Accounts = map[string]string{}
		}
		r.status.Accounts[value.Provider] = value.Account
	}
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
	r.status.Effort, r.status.EffortSet = effort, true
	return nil
}

func (r *fakeRun) Busy() bool { return r.Activity().Busy }

func (r *fakeRun) Activity() core.Activity {
	r.mu.Lock()
	defer r.mu.Unlock()
	activity := r.activity
	if activity.Models.Current == "" {
		activity.Models = r.status
		activity.Models.Accounts = maps.Clone(r.status.Accounts)
	}
	activity.Workflow = cmp.Or(activity.Workflow, r.workflow)
	activity.Stage = cmp.Or(activity.Stage, r.stage)
	return activity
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
	agyUpdate   agy.Update
	mu          sync.Mutex
	entries     map[string]settings.Entry
	chains      []settings.ConfigSlot
	providers   []settings.ProviderStatus
	catalog     []settings.ConfigModel
	catalogErr  error
	stored      []string
	accounts    map[string][]settings.AccountStatus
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
	return &fakeConfig{entries: map[string]settings.Entry{}, accounts: map[string][]settings.AccountStatus{}}
}

func (f *fakeConfig) seedAccount(provider, slug, name string, connected, isDefault bool) *fakeConfig {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.accounts == nil {
		f.accounts = map[string][]settings.AccountStatus{}
	}
	list := f.accounts[provider]
	if isDefault {
		for i := range list {
			list[i].Default = false
		}
	}
	found := -1
	for i := range list {
		if list[i].Slug == slug {
			found = i
			break
		}
	}
	if found >= 0 {
		list[found].Name = name
		list[found].Connected = connected
		if isDefault {
			list[found].Default = true
		}
		f.accounts[provider] = list
		return f
	}
	status := settings.AccountStatus{Slug: slug, Name: name, Connected: connected, Default: isDefault}
	if !slices.ContainsFunc(list, func(account settings.AccountStatus) bool { return account.Default }) {
		status.Default = true
	}
	f.accounts[provider] = append(list, status)
	return f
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

func (f *fakeConfig) stubSecretHint(key string) string {
	key = strings.TrimSpace(key)
	if len(key) <= 4 {
		return key
	}
	return key[len(key)-4:]
}

func (f *fakeConfig) Login(provider, key string) error {
	return f.LoginAccount(provider, settings.DefaultAccount, key)
}

func (f *fakeConfig) LoginAccount(provider, slug, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := "login " + provider
	if slug != "" && slug != settings.DefaultAccount {
		call += " " + slug
	}
	f.record(call)
	if f.accounts == nil {
		f.accounts = map[string][]settings.AccountStatus{}
	}
	if slug == "" {
		slug = settings.DefaultAccount
	}
	list := f.accounts[provider]
	hasDefault := slices.ContainsFunc(list, func(account settings.AccountStatus) bool { return account.Default })
	found := false
	for i := range list {
		if list[i].Slug == slug {
			list[i].Connected = true
			list[i].Hint = f.stubSecretHint(key)
			found = true
		}
	}
	if !found {
		list = append(list, settings.AccountStatus{Slug: slug, Connected: true, Hint: f.stubSecretHint(key), Default: !hasDefault})
	}
	f.accounts[provider] = list
	if !slices.Contains(f.stored, provider) {
		f.stored = append(f.stored, provider)
		slices.Sort(f.stored)
	}
	return nil
}

func (f *fakeConfig) Accounts(provider string) ([]settings.AccountStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	list := append([]settings.AccountStatus(nil), f.accounts[provider]...)
	slices.SortStableFunc(list, func(a, b settings.AccountStatus) int {
		switch {
		case a.Default == b.Default:
			return 0
		case a.Default:
			return -1
		}
		return 1
	})
	return list, nil
}

func (f *fakeConfig) SetDefaultAccount(provider, slug string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("setdefault " + provider + " " + slug)
	list := f.accounts[provider]
	found := false
	for i := range list {
		if list[i].Slug == slug {
			list[i].Default = true
			found = true
		} else {
			list[i].Default = false
		}
	}
	if !found {
		return fmt.Errorf("no account %s for %s", slug, provider)
	}
	f.accounts[provider] = list
	return nil
}

func (f *fakeConfig) RenameAccount(provider, oldSlug, newSlug string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("rename " + provider + " " + oldSlug + " " + newSlug)
	list := f.accounts[provider]
	if slices.ContainsFunc(list, func(account settings.AccountStatus) bool { return account.Slug == newSlug }) {
		return fmt.Errorf("account %s already exists", newSlug)
	}
	for i := range list {
		if list[i].Slug == oldSlug {
			list[i].Slug = newSlug
			f.accounts[provider] = list
			return nil
		}
	}
	return fmt.Errorf("no account %s for %s", oldSlug, provider)
}

func (f *fakeConfig) ForgetAccount(provider, slug string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("forget " + provider + " " + slug)
	list := f.accounts[provider]
	wasDefault := false
	kept := make([]settings.AccountStatus, 0, len(list))
	for _, account := range list {
		if account.Slug == slug {
			wasDefault = account.Default
			continue
		}
		kept = append(kept, account)
	}
	if wasDefault && len(kept) > 0 {
		kept[0].Default = true
	}
	f.accounts[provider] = kept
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
	delete(f.accounts, provider)
	return nil
}

func (f *fakeConfig) SignIns() []settings.SignIn {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []settings.SignIn
	if f.agyReady {
		out = append(out, fakeLogin{f: f})
	}
	if f.claudeReady {
		out = append(out, fakeNamedLogin{f: f, name: "claude-oauth", text: "Claude subscription"}, fakeNamedLogin{f: f, name: "claude-oauth-token", text: "Claude OAuth token", secret: true})
	}
	return out
}

// fakeNamedLogin is a sign-in under its own provider name.
type fakeNamedLogin struct {
	f          *fakeConfig
	name, text string
	secret     bool
	account    string
}

func (l fakeNamedLogin) Name() string           { return l.name }
func (l fakeNamedLogin) Label() string          { return l.text }
func (fakeNamedLogin) Explain(err error) string { return err.Error() }
func (l fakeNamedLogin) For(account string) settings.SignIn {
	l.account = account
	return l
}
func (l fakeNamedLogin) Todo() (string, bool) {
	return "Sign in there, then paste the code it shows.", l.secret
}
func (l fakeNamedLogin) Start(context.Context) (string, error) {
	l.f.mu.Lock()
	defer l.f.mu.Unlock()
	l.f.record(l.name + "start")
	if l.account != "" {
		l.f.record(l.name + " account " + l.account)
	}
	return l.f.agyURL, nil
}
func (l fakeNamedLogin) Complete(_ context.Context, code string) (settings.SignedIn, error) {
	l.f.mu.Lock()
	defer l.f.mu.Unlock()
	l.f.record(l.name + "complete " + code)
	l.f.recordSignIn(settings.SignInProvider(l.name), l.account, "")
	return settings.SignedIn{}, nil
}

// fakeLogin is a sign-in of any provider.
type fakeLogin struct {
	f       *fakeConfig
	account string
}

func (fakeLogin) Name() string             { return "antigravity" }
func (fakeLogin) Label() string            { return "Example account" }
func (fakeLogin) Explain(err error) string { return err.Error() }
func (l fakeLogin) For(account string) settings.SignIn {
	l.account = account
	return l
}

func (fakeLogin) Todo() (string, bool) {
	return "Sign in there, then paste the code it shows.", false
}

func (l fakeLogin) Start(context.Context) (string, error) {
	l.f.mu.Lock()
	defer l.f.mu.Unlock()
	l.f.record("agystart")
	if l.account != "" {
		l.f.record("agyaccount " + l.account)
	}
	return l.f.agyURL, nil
}

func (l fakeLogin) Complete(_ context.Context, code string) (settings.SignedIn, error) {
	l.f.mu.Lock()
	defer l.f.mu.Unlock()
	l.f.record("agycomplete " + code)
	l.f.recordSignIn("antigravity", l.account, l.f.agyEmail)
	return settings.SignedIn{Account: l.f.agyEmail}, nil
}

func (f *fakeConfig) recordSignIn(provider, slug, name string) {
	if f.accounts == nil {
		f.accounts = map[string][]settings.AccountStatus{}
	}
	if slug == "" {
		slug = settings.DefaultAccount
	}
	list := f.accounts[provider]
	hasDefault := slices.ContainsFunc(list, func(account settings.AccountStatus) bool { return account.Default })
	found := false
	for i := range list {
		if list[i].Slug == slug {
			list[i].Connected = true
			if name != "" {
				list[i].Name = name
			}
			found = true
		}
	}
	if !found {
		list = append(list, settings.AccountStatus{Slug: slug, Name: name, Connected: true, Default: !hasDefault})
	}
	f.accounts[provider] = list
	if !slices.Contains(f.stored, provider) {
		f.stored = append(f.stored, provider)
		slices.Sort(f.stored)
	}
}

func (f *fakeConfig) AgySaveToken(raw, account string) error {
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

func (f *fakeConfig) AgyConnected(account string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connected
}

func (f *fakeConfig) AgyUpdateNow(context.Context) (agy.Update, error) {
	return f.agyUpdate, nil
}

func (f *fakeConfig) AgyIdentity(account string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.identity
}
