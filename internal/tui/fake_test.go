package tui

import (
	"context"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/pubsub"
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
	efforts     []string
	closeCalls  int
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

func (r *fakeRun) Abort(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.aborts++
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

func (r *fakeRun) setCheckpoint(cp core.Checkpoint) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.checkpoint = cp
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
