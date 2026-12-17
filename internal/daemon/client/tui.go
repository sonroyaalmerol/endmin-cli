package client

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/comeback"
	"github.com/sonroyaalmerol/endmin-cli/internal/daemon/wire"
	"github.com/sonroyaalmerol/endmin-cli/internal/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui"
)

// readTimeout bounds a read the terminal waits for, such as a metrics page.
const readTimeout = 10 * time.Second

// Backend is the client as the terminal UI's backend.
func (c *Client) Backend() tui.Backend { return backend{c} }

var (
	_ tui.Attacher = backend{}
	_ tui.Detacher = runner{}
	_ tui.Renamer  = runner{}
)

type backend struct{ c *Client }

func (b backend) StartRun(ctx context.Context, task core.Task) (tui.Runner, error) {
	run, err := b.c.Start(ctx, task)
	if err != nil {
		return nil, err
	}
	return runner{run}, nil
}

// Live are the daemon's runs, as it last said.
func (b backend) Live() []core.State { return b.c.Runs() }

func (b backend) Attach(ctx context.Context, runID string) (tui.Runner, error) {
	run, err := b.c.Attach(ctx, runID)
	if err != nil {
		return nil, err
	}
	return runner{run}, nil
}

// Stored are the saved runs, as the daemon last said.
func (b backend) Stored(cwd string, all bool) []core.StoredRun {
	if all {
		return b.c.Sessions().Runs
	}
	return b.c.Workspace(cwd).Runs
}

func (b backend) Restore(ctx context.Context, runID string) (tui.Runner, error) {
	run, err := b.c.Restore(ctx, runID)
	if err != nil {
		return nil, err
	}
	return runner{run}, nil
}

func (b backend) Models(ctx context.Context) ([]core.Model, error) {
	var models []core.Model
	err := b.c.Call(ctx, wire.ModelsList, nil, &models)
	return models, err
}

func (b backend) Quota(ctx context.Context, models []string, fresh bool) ([]core.Quota, error) {
	var quota []core.Quota
	err := b.c.Call(ctx, wire.ModelsQuota, wire.QuotaParams{Models: models, Fresh: fresh}, &quota)
	return quota, err
}

// Runner is run as the terminal UI's runner.
func Runner(run *Run) tui.Runner { return runner{run} }

type runner struct{ *Run }

func (r runner) Subscribe() tui.Stream { return r.Run.Subscribe() }

// Files lists the files of a folder of the daemon's machine.
func (c *Client) Files(ctx context.Context, cwd string) ([]string, error) {
	var files []string
	err := c.Call(ctx, wire.FSFiles, wire.PathParams{Path: cwd}, &files)
	return files, err
}

// Branch is the branch checked out in cwd, as the daemon last said.
func (c *Client) Branch(_ context.Context, cwd string) string {
	return c.Workspace(cwd).Branch
}

// Skills are the skills that become slash commands in cwd.
func (c *Client) Skills(cwd string) []core.SkillCommand {
	return c.Workspace(cwd).Skills
}

// ConfigService is the client as the terminal UI's settings. What it reads
// is what the daemon pushed last; what it writes shows at once and is sent
// on, and a write the daemon refuses comes back as a notice.
func (c *Client) ConfigService() tui.Config { return config{c} }

type config struct{ c *Client }

func (s config) held() wire.Config { return s.c.Config() }

func (s config) heldErr(part string) error {
	if msg, ok := s.held().Errors[part]; ok {
		return errors.New(msg)
	}
	return nil
}

// change shows edit in the settings at once and sends the write on.
func (s config) change(method string, params any, edit func(wire.Config) wire.Config) {
	s.c.mu.Lock()
	m := s.c.mirrors[mirrorKey(wire.TopicConfig, "")]
	s.c.mu.Unlock()
	answered := func(error) {}
	if m != nil {
		answered = m.edit(func(v any) any {
			cfg, _ := v.(wire.Config)
			return edit(cloneConfig(cfg))
		})
	}
	refused := func(err error) {
		answered(err)
		s.c.notice("error", err.Error())
	}
	_, err := s.c.send(s.c.ctx, method, params, func(f wire.Frame) {
		if f.Error != nil {
			refused(f.Error)
			return
		}
		answered(nil)
	})
	if err != nil {
		refused(err)
	}
}

func cloneConfig(cfg wire.Config) wire.Config {
	cfg.Settings = slices.Clone(cfg.Settings)
	cfg.Chains = slices.Clone(cfg.Chains)
	return cfg
}

func (s config) Settings() ([]settings.Entry, error) {
	return s.held().Settings, s.heldErr("settings")
}

func (s config) Set(key, value string) (bool, error) {
	normalized, err := settings.Normalize(key, value)
	if err != nil {
		return false, err
	}
	def, _ := settings.Lookup(key)
	s.change(wire.ConfigSet, wire.KeyValue{Key: key, Value: value}, func(cfg wire.Config) wire.Config {
		for i, entry := range cfg.Settings {
			if entry.Key == key && entry.Source != settings.SourceFlag {
				cfg.Settings[i].Value, cfg.Settings[i].Source = normalized, settings.SourceDB
			}
		}
		return cfg
	})
	return def.Apply == settings.ApplyRestart, nil
}

func (s config) Unset(key string) (bool, error) {
	value, err := settings.DefaultValue(key)
	if err != nil {
		return false, err
	}
	def, _ := settings.Lookup(key)
	s.change(wire.ConfigUnset, wire.KeyValue{Key: key}, func(cfg wire.Config) wire.Config {
		for i, entry := range cfg.Settings {
			if entry.Key == key && entry.Source == settings.SourceDB {
				cfg.Settings[i].Value, cfg.Settings[i].Source = value, settings.SourceDefault
			}
		}
		return cfg
	})
	return def.Apply == settings.ApplyRestart, nil
}

func (s config) Chains() ([]settings.ConfigSlot, error) {
	return s.held().Chains, s.heldErr("chains")
}

func (s config) setChain(name string, list []string, reset bool) {
	method, params := wire.ConfigSetChain, wire.ChainParams{Name: name, List: slices.Clone(list)}
	if reset {
		method = wire.ConfigResetChain
	}
	s.change(method, params, func(cfg wire.Config) wire.Config {
		for i, slot := range cfg.Chains {
			if slot.Name == name && !reset {
				cfg.Chains[i] = settings.ConfigSlot{Name: name, List: slices.Clone(list)}
			}
		}
		return cfg
	})
}

func (s config) SetChain(name string, list []string) error {
	s.setChain(name, list, false)
	return nil
}

func (s config) ResetChain(name string) error {
	s.setChain(name, nil, true)
	return nil
}

func (s config) ResetAllChains() error {
	s.c.Go(wire.ConfigResetChains, nil, nil)
	return nil
}

func (s config) Providers() ([]settings.ProviderStatus, error) {
	return s.held().Providers, s.heldErr("providers")
}

func (s config) Catalog(ctx context.Context) ([]settings.ConfigModel, error) {
	var models []settings.ConfigModel
	err := s.c.Call(ctx, wire.ConfigCatalog, nil, &models)
	return models, err
}

func (s config) StoredProviders() ([]string, error) {
	return s.held().Stored, s.heldErr("stored")
}

func (s config) write(method string, params any) error {
	ctx, cancel := context.WithTimeout(s.c.ctx, readTimeout)
	defer cancel()
	return s.c.Call(ctx, method, params, nil)
}

func (s config) Login(provider, key string) error {
	return s.write(wire.ConfigLogin, wire.KeyValue{Key: provider, Value: key})
}

func (s config) Logout(provider string) error {
	return s.write(wire.ConfigLogout, wire.KeyValue{Key: provider})
}

func (s config) OAuthLogins() []settings.OAuthLogin {
	held := s.held().OAuth
	out := make([]settings.OAuthLogin, 0, len(held))
	for _, login := range held {
		l := &oauth{c: s.c, info: login}
		switch {
		case !login.Returns:
			out = append(out, l)
		case s.c.Local():
			out = append(out, returning{l})
		default:
			out = append(out, &returningHere{oauth: l})
		}
	}
	return out
}

func (s config) AgySaveToken(raw string) error {
	return s.write(wire.ConfigAgyToken, wire.ValueParams{Value: raw})
}

func (s config) AgyConnected() bool { return s.held().Agy.Connected }

func (s config) AgyIdentity() string { return s.held().Agy.Identity }

func (s config) AgyLogout() error { return s.write(wire.ConfigAgyLogout, nil) }

func (s config) AgyUpdateNow(ctx context.Context) (settings.AgyUpdate, error) {
	var update settings.AgyUpdate
	err := s.c.Call(ctx, wire.ConfigAgyUpdate, nil, &update)
	return update, err
}

// oauth is a sign-in the daemon does, step by step.
type oauth struct {
	c    *Client
	info wire.OAuthLogin
}

func (o *oauth) Name() string { return o.info.Name }

func (o *oauth) Label() string { return o.info.Label }

func (o *oauth) Todo() (string, bool) { return o.info.Todo, o.info.Secret }

func (o *oauth) Start(ctx context.Context) (string, error) {
	var link string
	err := o.c.Call(ctx, wire.ConfigOAuthStart, wire.OAuthParams{Name: o.info.Name}, &link)
	return link, err
}

func (o *oauth) Complete(ctx context.Context, code string) (settings.SignedIn, error) {
	var done wire.SignedIn
	if err := o.c.Call(ctx, wire.ConfigOAuthComplete, wire.OAuthParams{Name: o.info.Name, Code: code}, &done); err != nil {
		return settings.SignedIn{}, err
	}
	out := settings.SignedIn{Account: done.Account}
	for i, label := range done.Choices {
		out.Choices = append(out.Choices, settings.AccountChoice{Label: label, Pick: func(ctx context.Context) (string, error) {
			var picked wire.SignedIn
			err := o.c.Call(ctx, wire.ConfigOAuthPick, wire.OAuthParams{Name: o.info.Name, Choice: i}, &picked)
			return picked.Account, err
		}})
	}
	return out, nil
}

// Explain gets errors the daemon explained already.
func (o *oauth) Explain(err error) string { return err.Error() }

// returning is a sign-in whose page comes back to the daemon by itself,
// which it can only when the browser is on the daemon's machine too.
type returning struct{ *oauth }

func (r returning) Wait(ctx context.Context) (string, error) {
	var code string
	err := r.c.Call(ctx, wire.ConfigOAuthWait, wire.OAuthParams{Name: r.info.Name}, &code)
	return code, err
}

// returningHere is a sign-in of a daemon on another machine: the browser is
// on this one, so its page comes back here, and what it came with goes on to
// the daemon.
type returningHere struct {
	*oauth
	back *comeback.Return
}

func (r *returningHere) Start(ctx context.Context) (string, error) {
	link, err := r.oauth.Start(ctx)
	if err != nil {
		return "", err
	}
	r.back, err = comeback.ListenFor(ctx, link, r.info.Label)
	if err != nil {
		r.c.log.Info("daemon client: the sign-in is to be pasted", "error", err)
	}
	return link, nil
}

func (r *returningHere) Wait(ctx context.Context) (string, error) {
	if r.back == nil {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return r.back.Wait(ctx)
}

// SessionStore is the client as the terminal UI's saved sessions.
func (c *Client) SessionStore() tui.Sessions { return sessions{c} }

type sessions struct{ c *Client }

func (s sessions) Create(cwd string, addDirs []string, title string) (tui.Journal, error) {
	ctx, cancel := context.WithTimeout(s.c.ctx, readTimeout)
	defer cancel()
	var ref wire.JournalRef
	if err := s.c.Call(ctx, wire.SessionsCreate, wire.SessionCreate{Cwd: cwd, AddDirs: addDirs, Title: title}, &ref); err != nil {
		return nil, err
	}
	return &journal{c: s.c, ref: ref}, nil
}

func (s sessions) Open(path string) (tui.Journal, settings.SessionLog, error) {
	ctx, cancel := context.WithTimeout(s.c.ctx, readTimeout)
	defer cancel()
	var opened wire.SessionOpened
	if err := s.c.Call(ctx, wire.SessionsOpen, wire.PathParams{Path: path}, &opened); err != nil {
		return nil, settings.SessionLog{}, err
	}
	return &journal{c: s.c, ref: opened.JournalRef}, opened.Log, nil
}

func (s sessions) List(cwd string, all bool) ([]settings.SessionInfo, error) {
	if all {
		return s.c.Sessions().All, nil
	}
	return s.c.Workspace(cwd).Sessions, nil
}

func (s sessions) Latest(cwd string) (*settings.SessionInfo, error) {
	list := s.c.Workspace(cwd).Sessions
	if len(list) == 0 {
		return nil, nil
	}
	return &list[0], nil
}

// journal writes a session the daemon keeps. Writes are sent without
// waiting and applied in order; Err reports the first that failed.
type journal struct {
	c   *Client
	ref wire.JournalRef

	mu  sync.Mutex
	err error
}

func (j *journal) write(kind string, raw json.RawMessage, title string) error {
	j.c.Go(wire.JournalWrite, wire.JournalWriteParams{Journal: j.ref.Journal, Kind: kind, Raw: raw, Title: title}, j.fail)
	return j.Err()
}

func (j *journal) fail(err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.err == nil {
		j.err = err
	}
}

func (j *journal) AppendBlock(raw json.RawMessage) error {
	return j.write(wire.JournalBlock, raw, "")
}

func (j *journal) AppendCheckpoint(raw json.RawMessage) error {
	return j.write(wire.JournalCheckpoint, raw, "")
}

func (j *journal) TurnStart() error { return j.write(wire.JournalTurnStart, nil, "") }

func (j *journal) TurnEnd() error { return j.write(wire.JournalTurnEnd, nil, "") }

func (j *journal) SetName(title string) error { return j.write(wire.JournalName, nil, title) }

func (j *journal) Close(clean bool) error {
	j.c.Go(wire.JournalClose, wire.JournalCloseParams{Journal: j.ref.Journal, Clean: clean}, j.fail)
	return j.Err()
}

func (j *journal) Err() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.err
}

func (j *journal) Path() string { return j.ref.Path }

func (j *journal) ID() string { return j.ref.ID }

// MetricsSource is the client as the terminal UI's metrics. The metrics page
// asks when it opens, so these wait for the daemon.
func (c *Client) MetricsSource() tui.MetricsSource { return metricsSource{c} }

type metricsSource struct{ c *Client }

func ask[T any](c *Client, method string, params any) T {
	ctx, cancel := context.WithTimeout(c.ctx, readTimeout)
	defer cancel()
	var out T
	if err := c.Call(ctx, method, params, &out); err != nil {
		c.log.Debug("daemon client: metrics", "method", method, "error", err)
	}
	return out
}

func (m metricsSource) Snapshot() metrics.MetricsSnapshot {
	return ask[metrics.MetricsSnapshot](m.c, wire.MetricsSnapshot, nil)
}

func (m metricsSource) scope(method, id string) (metrics.ScopeSnapshot, bool) {
	ctx, cancel := context.WithTimeout(m.c.ctx, readTimeout)
	defer cancel()
	var snap metrics.ScopeSnapshot
	err := m.c.Call(ctx, method, wire.ScopeParams{ID: id}, &snap)
	return snap, err == nil
}

func (m metricsSource) RunSnapshot(runID string) (metrics.ScopeSnapshot, bool) {
	return m.scope(wire.MetricsRun, runID)
}

func (m metricsSource) SessionSnapshot(sessionID string) (metrics.ScopeSnapshot, bool) {
	return m.scope(wire.MetricsSession, sessionID)
}

func (m metricsSource) RunIDs() []string { return ask[[]string](m.c, wire.MetricsRunIDs, nil) }

func (m metricsSource) SessionIDs() []string {
	return ask[[]string](m.c, wire.MetricsSessionIDs, nil)
}

func (m metricsSource) Events(scope metrics.CallScope) []metrics.Envelope {
	return ask[[]metrics.Envelope](m.c, wire.MetricsEvents, scope)
}

func (m metricsSource) StoredRuns() ([]string, error) {
	ctx, cancel := context.WithTimeout(m.c.ctx, readTimeout)
	defer cancel()
	var out []string
	err := m.c.Call(ctx, wire.MetricsStored, nil, &out)
	return out, err
}

func (m metricsSource) ReadRunMetrics(runID string) ([]metrics.Envelope, error) {
	ctx, cancel := context.WithTimeout(m.c.ctx, readTimeout)
	defer cancel()
	var out []metrics.Envelope
	err := m.c.Call(ctx, wire.MetricsReadRun, wire.ScopeParams{ID: runID}, &out)
	return out, err
}
