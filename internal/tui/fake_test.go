package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/configops"
	"github.com/sonroyaalmerol/endmin-cli/internal/pubsub"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

type fakeBackend struct {
	mu         sync.Mutex
	startCalls []core.Task
	startErr   error
	run        *fakeRun
	models     []core.Model
	modelsErr  error
	modelsCall int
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
	mu          sync.Mutex
	bus         *pubsub.Bus[core.Event]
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
	checkpoint  core.Checkpoint
}

func newFakeRun() *fakeRun {
	bus := pubsub.New[core.Event](64)
	return &fakeRun{bus: bus, sub: bus.Subscribe()}
}

func (r *fakeRun) Subscribe() *core.Subscription {
	return r.sub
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

func (r *fakeRun) recordedClearCalls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.clearCalls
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

func (r *fakeRun) send(ev core.Event) {
	r.bus.Publish(ev)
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

func (r *fakeRun) recordedFollowErrs() []error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]error(nil), r.followErrs...)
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
	mu         sync.Mutex
	entries    map[string]settings.Entry
	chains     []configops.Slot
	providers  []configops.ProviderStatus
	catalog    []configops.Model
	catalogErr error
	stored     []string
	token      string
	identity   string
	connected  bool
	agyReady   bool
	agyURL     string
	agyEmail   string
	calls      []string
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
	f.chains = append(f.chains, configops.Slot{Name: name, List: append([]string(nil), list...)})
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

func (f *fakeConfig) Set(key, value string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("set " + key + "=" + value)
	def, ok := settings.Lookup(key)
	if !ok {
		return false, fmt.Errorf("unknown setting %q", key)
	}
	f.entries[key] = settings.Entry{Def: def, Value: value, Source: settings.SourceDB}
	return def.Apply == settings.ApplyRestart, nil
}

func (f *fakeConfig) Unset(key string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("unset " + key)
	def, ok := settings.Lookup(key)
	if !ok {
		return false, fmt.Errorf("unknown setting %q", key)
	}
	delete(f.entries, key)
	return def.Apply == settings.ApplyRestart, nil
}

func (f *fakeConfig) Chains() ([]configops.Slot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]configops.Slot(nil), f.chains...), nil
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

func (f *fakeConfig) Providers() ([]configops.ProviderStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]configops.ProviderStatus(nil), f.providers...), nil
}

func (f *fakeConfig) Catalog(context.Context) ([]configops.Model, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("catalog")
	return append([]configops.Model(nil), f.catalog...), f.catalogErr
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

func (f *fakeConfig) AgyLoginAvailable() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.agyReady
}

func (f *fakeConfig) AgyStart() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("agystart")
	return f.agyURL, nil
}

func (f *fakeConfig) AgyComplete(ctx context.Context, code string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("agycomplete " + code)
	return f.agyEmail, nil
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
