package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/daemon/wire"
	"github.com/sonroyaalmerol/endmin-cli/internal/gitx"
	"github.com/sonroyaalmerol/endmin-cli/internal/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/preview"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

var (
	errNoConfig   = errors.New("the daemon has no settings")
	errNoSessions = errors.New("the daemon keeps no sessions")
	errNoMetrics  = errors.New("the daemon keeps no metrics")
	errNoJournal  = errors.New("no such journal")
	errNoLogin    = errors.New("no such sign-in")
)

func (c *conn) handle(ctx context.Context, frame wire.Frame) (any, error) {
	s := c.s
	switch frame.Method {
	case wire.Hello:
		p, err := decode[wire.HelloParams](frame)
		if err != nil {
			return nil, err
		}
		if p.Version != wire.Version {
			return nil, fmt.Errorf("%w: %d, the frontend %d", wire.ErrVersion, wire.Version, p.Version)
		}
		if c.local {
			c.viewer = preview.Viewer{Kind: preview.Local}
			if at, ok := preview.FromSSH(p.SSH); ok {
				c.viewer = at
			} else if p.SSH != "" {
				// The browser is elsewhere, and cannot come the way ssh did.
				c.viewer = preview.Viewer{Kind: preview.Tailnet}
			}
		}
		c.mu.Lock()
		c.hello = true
		c.mu.Unlock()
		return wire.HelloResult{Version: wire.Version, Build: s.opts.Build, AgentDir: s.opts.AgentDir, Home: s.opts.Home, Local: c.local}, nil
	case wire.Ping:
		return struct{}{}, nil
	case wire.Stop:
		if s.opts.Stop == nil {
			return nil, errors.New("this daemon is not stopped from a frontend")
		}
		// dispatch stops the daemon once the answer is on its way.
		return struct{}{}, nil
	case wire.Cancel:
		p, err := decode[wire.CancelParams](frame)
		if err != nil {
			return nil, err
		}
		c.mu.Lock()
		cancel := c.inflight[p.ID]
		c.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return struct{}{}, nil
	case wire.Subscribe:
		p, err := decode[wire.TopicParams](frame)
		if err != nil {
			return nil, err
		}
		return s.hub.join(c, p)
	case wire.Unsubscribe:
		p, err := decode[wire.TopicParams](frame)
		if err != nil {
			return nil, err
		}
		c.leave(p)
		return struct{}{}, nil
	}
	if strings.HasPrefix(frame.Method, "run.") {
		return c.handleRun(ctx, frame)
	}
	if strings.HasPrefix(frame.Method, "config.") {
		return c.handleConfig(ctx, frame)
	}
	if strings.HasPrefix(frame.Method, "setup.") {
		return c.handleSetup(ctx, frame)
	}
	if strings.HasPrefix(frame.Method, "git.") {
		return c.handleGit(ctx, frame)
	}
	if strings.HasPrefix(frame.Method, "metrics.") {
		return c.handleMetrics(frame)
	}
	switch frame.Method {
	case wire.ModelsList:
		return s.opts.Core.Models(ctx)
	case wire.ModelsQuota:
		p, err := decode[wire.QuotaParams](frame)
		if err != nil {
			return nil, err
		}
		return s.opts.Core.Quota(ctx, p.Models, p.Fresh)
	case wire.FSFiles:
		p, err := decode[wire.PathParams](frame)
		if err != nil {
			return nil, err
		}
		return gitx.ListFiles(ctx, p.Path, maxFiles)
	case wire.SessionsCreate, wire.SessionsOpen, wire.JournalWrite, wire.JournalClose:
		return c.handleSessions(frame)
	}
	return nil, fmt.Errorf("no method %q", frame.Method)
}

func (c *conn) leave(p wire.TopicParams) {
	id := p.Topic + "\x00" + p.Key
	c.mu.Lock()
	var gone *topic
	for i, t := range c.topics {
		if t.id == id {
			gone = t
			c.topics = slices.Delete(c.topics, i, i+1)
			break
		}
	}
	c.mu.Unlock()
	if gone != nil {
		gone.leave(c)
	}
}

func (c *conn) handleRun(ctx context.Context, frame wire.Frame) (any, error) {
	s := c.s
	switch frame.Method {
	case wire.RunStart:
		p, err := decode[wire.Task](frame)
		if err != nil {
			return nil, err
		}
		run, err := s.opts.Core.StartRun(context.WithoutCancel(ctx), p.Core())
		if err != nil {
			return nil, err
		}
		return c.attach(wire.AttachParams{RunID: run.ID()})
	case wire.RunAttach:
		p, err := decode[wire.AttachParams](frame)
		if err != nil {
			return nil, err
		}
		return c.attach(p)
	case wire.RunRestore:
		p, err := decode[wire.RunID](frame)
		if err != nil {
			return nil, err
		}
		run, err := s.opts.Core.Restore(context.WithoutCancel(ctx), p.RunID)
		if err != nil {
			return nil, err
		}
		return c.attach(wire.AttachParams{RunID: run.ID()})
	case wire.RunForget:
		p, err := decode[wire.RunID](frame)
		if err != nil {
			return nil, err
		}
		defer s.hub.kick(wire.TopicSessions, "")
		defer s.hub.kickAll(wire.TopicWorkspace)
		return struct{}{}, s.opts.Core.ForgetRun(p.RunID)
	case wire.RunDetach:
		p, err := decode[wire.RunID](frame)
		if err != nil {
			return nil, err
		}
		c.detach(p.RunID)
		return struct{}{}, nil
	}
	p, err := decode[runParams](frame)
	if err != nil {
		return nil, err
	}
	run, err := s.opts.Core.Run(p.RunID)
	if errors.Is(err, core.ErrNotFound) {
		// A daemon that just started may not have this run going again yet.
		if kept, restoreErr := s.opts.Core.Restore(context.WithoutCancel(ctx), p.RunID); restoreErr == nil {
			run, err = kept, nil
		}
	}
	if err != nil {
		return nil, err
	}
	switch frame.Method {
	case wire.RunSteer, wire.RunFollowUp:
		with := core.Attached{Images: p.Images, Files: p.Files}
		if frame.Method == wire.RunSteer {
			return struct{}{}, run.SteerWith(ctx, p.Text, with)
		}
		return struct{}{}, run.FollowUpWith(ctx, p.Text, with)
	case wire.RunClear:
		return run.ClearQueue(ctx)
	case wire.RunAbort:
		return struct{}{}, run.Abort(context.WithoutCancel(ctx))
	case wire.RunClose:
		c.detach(run.ID())
		return struct{}{}, run.Close(context.WithoutCancel(ctx))
	case wire.RunPermit:
		return struct{}{}, run.RespondPermission(p.RequestID, p.OptionID)
	case wire.RunAnswer:
		return struct{}{}, run.RespondUI(p.ID, p.Value, p.OK)
	case wire.RunModel:
		return struct{}{}, run.SetModel(ctx, p.Value)
	case wire.RunUnpin:
		return struct{}{}, run.Unpin(ctx)
	case wire.RunEffort:
		return struct{}{}, run.SetEffort(ctx, p.Value)
	case wire.RunRename:
		run.SetTitle(p.Value)
		return struct{}{}, nil
	case wire.RunSteeringMode:
		return struct{}{}, run.SetSteeringMode(ctx, p.Value)
	case wire.RunFollowUpMode:
		return struct{}{}, run.SetFollowUpMode(ctx, p.Value)
	}
	return nil, fmt.Errorf("no method %q", frame.Method)
}

// runParams are the fields every request about one run may carry.
type runParams struct {
	wire.InputParams
	RequestID string `json:"requestId"`
	OptionID  string `json:"optionId"`
	ID        string `json:"id"`
	Value     string `json:"value"`
	OK        bool   `json:"ok"`
}

func (c *conn) handleConfig(ctx context.Context, frame wire.Frame) (any, error) {
	svc := c.s.opts.Config
	if svc == nil {
		return nil, errNoConfig
	}
	defer c.s.hub.kick(wire.TopicConfig, "")
	switch frame.Method {
	case wire.ConfigSet, wire.ConfigUnset:
		p, err := decode[wire.KeyValue](frame)
		if err != nil {
			return nil, err
		}
		var restart bool
		if frame.Method == wire.ConfigSet {
			restart, err = svc.Set(p.Key, p.Value)
		} else {
			restart, err = svc.Unset(p.Key)
		}
		return restart, err
	case wire.ConfigSetChain, wire.ConfigResetChain:
		p, err := decode[wire.ChainParams](frame)
		if err != nil {
			return nil, err
		}
		if frame.Method == wire.ConfigSetChain {
			return struct{}{}, svc.SetChain(p.Name, p.List)
		}
		return struct{}{}, svc.ResetChain(p.Name)
	case wire.ConfigResetChains:
		return struct{}{}, svc.ResetAllChains()
	case wire.ConfigCatalog:
		return svc.Catalog(ctx)
	case wire.ConfigLogin, wire.ConfigLogout:
		p, err := decode[wire.KeyValue](frame)
		if err != nil {
			return nil, err
		}
		if frame.Method == wire.ConfigLogin {
			return struct{}{}, svc.Login(p.Key, p.Value)
		}
		return struct{}{}, svc.Logout(p.Key)
	case wire.ConfigAgyToken:
		p, err := decode[wire.ValueParams](frame)
		if err != nil {
			return nil, err
		}
		return struct{}{}, svc.AgySaveToken(p.Value)
	case wire.ConfigAgyLogout:
		return struct{}{}, svc.AgyLogout()
	case wire.ConfigAgyUpdate:
		return svc.AgyUpdateNow(ctx)
	case wire.ConfigSecretSet, wire.ConfigSecretDelete:
		p, err := decode[wire.KeyValue](frame)
		if err != nil {
			return nil, err
		}
		if frame.Method == wire.ConfigSecretSet {
			return struct{}{}, svc.Store.SetSecret(p.Key, p.Value)
		}
		return struct{}{}, svc.Store.DeleteSecret(p.Key)
	case wire.ConfigModelsGet:
		doc, err := svc.Store.ModelConfigDoc()
		return string(doc), err
	case wire.ConfigModelsSet:
		p, err := decode[wire.ValueParams](frame)
		if err != nil {
			return nil, err
		}
		if err := svc.Store.SetModelConfig([]byte(p.Value)); err != nil {
			return nil, err
		}
		doc, err := svc.Store.ModelConfigDoc()
		return string(doc), err
	case wire.ConfigOAuthStart, wire.ConfigOAuthComplete, wire.ConfigOAuthWait, wire.ConfigOAuthPick:
		return c.oauth(ctx, frame)
	}
	return nil, fmt.Errorf("no method %q", frame.Method)
}

// oauth does a sign-in step by step; one connection keeps the sign-in it
// started, so the steps after Start find what Start set up.
func (c *conn) oauth(ctx context.Context, frame wire.Frame) (any, error) {
	p, err := decode[wire.OAuthParams](frame)
	if err != nil {
		return nil, err
	}
	login := c.login(p.Name)
	if login == nil {
		return nil, fmt.Errorf("%w: %s", errNoLogin, p.Name)
	}
	explain := func(err error) error {
		if err == nil || errors.Is(err, context.Canceled) {
			return err
		}
		return errors.New(login.Explain(err))
	}
	switch frame.Method {
	case wire.ConfigOAuthStart:
		link, err := login.Start(context.WithoutCancel(c.ctx))
		if page, ok := login.(settings.SelfReturning); ok && err == nil && !c.local {
			// The browser comes back on the frontend's machine, not here: give
			// up the address this sign-in listens at, for the next one.
			ended, cancel := context.WithCancel(ctx)
			cancel()
			if _, err := page.Wait(ended); err != nil && !errors.Is(err, context.Canceled) {
				c.s.log.Debug("daemon: stop waiting for a browser", "error", err)
			}
		}
		return link, explain(err)
	case wire.ConfigOAuthWait:
		page, ok := login.(settings.SelfReturning)
		if !ok {
			return nil, errors.New("this sign-in does not come back by itself")
		}
		code, err := page.Wait(ctx)
		return code, explain(err)
	case wire.ConfigOAuthComplete:
		done, err := login.Complete(ctx, p.Code)
		if err != nil {
			return nil, explain(err)
		}
		out := wire.SignedIn{Account: done.Account}
		for _, choice := range done.Choices {
			out.Choices = append(out.Choices, choice.Label)
		}
		c.mu.Lock()
		c.choices[p.Name] = done.Choices
		c.mu.Unlock()
		return out, nil
	case wire.ConfigOAuthPick:
		c.mu.Lock()
		choices := c.choices[p.Name]
		c.mu.Unlock()
		if p.Choice < 0 || p.Choice >= len(choices) {
			return nil, errors.New("no such account to pick")
		}
		account, err := choices[p.Choice].Pick(ctx)
		return wire.SignedIn{Account: account}, explain(err)
	}
	return nil, fmt.Errorf("no method %q", frame.Method)
}

func (c *conn) login(name string) settings.OAuthLogin {
	c.mu.Lock()
	defer c.mu.Unlock()
	if login, ok := c.logins[name]; ok {
		return login
	}
	for _, login := range c.s.opts.Config.OAuthLogins() {
		c.logins[login.Name()] = login
	}
	return c.logins[name]
}

// config reads everything the settings pages show. A part that cannot be
// read is left empty and named in Errors.
func (s *Server) config(_ context.Context) wire.Config {
	svc := s.opts.Config
	out := wire.Config{Errors: map[string]string{}}
	if s.opts.Tailnet != nil {
		out.Tailnet = s.opts.Tailnet()
	}
	if svc == nil {
		out.Errors["settings"] = errNoConfig.Error()
		return out
	}
	note := func(part string, err error) {
		if err != nil {
			out.Errors[part] = err.Error()
		}
	}
	var err error
	out.Settings, err = svc.Settings()
	note("settings", err)
	out.Chains, err = svc.Chains()
	note("chains", err)
	out.Providers, err = svc.Providers()
	note("providers", err)
	out.Stored, err = svc.StoredProviders()
	note("stored", err)
	for _, login := range svc.OAuthLogins() {
		todo, secret := login.Todo()
		_, returns := login.(settings.SelfReturning)
		out.OAuth = append(out.OAuth, wire.OAuthLogin{Name: login.Name(), Label: login.Label(), Todo: todo, Secret: secret, Returns: returns})
	}
	out.Agy = wire.AgyStatus{Connected: svc.AgyConnected(), Identity: svc.AgyIdentity()}
	if svc.Store != nil {
		out.Secrets, err = svc.Store.SecretStatuses()
		note("secrets", err)
	}
	if len(out.Errors) == 0 {
		out.Errors = nil
	}
	return out
}

func (c *conn) handleMetrics(frame wire.Frame) (any, error) {
	c0 := c.s.opts.Core
	collector := c0.Metrics()
	if collector == nil {
		return nil, errNoMetrics
	}
	p, err := decode[wire.ScopeParams](frame)
	if err != nil {
		return nil, err
	}
	switch frame.Method {
	case wire.MetricsSnapshot:
		return collector.Snapshot(), nil
	case wire.MetricsRun, wire.MetricsSession:
		var snap metrics.ScopeSnapshot
		var ok bool
		if frame.Method == wire.MetricsRun {
			snap, ok = collector.RunSnapshot(p.ID)
		} else {
			snap, ok = collector.SessionSnapshot(p.ID)
		}
		if !ok {
			return nil, fmt.Errorf("%w: %s", core.ErrNotFound, p.ID)
		}
		return snap, nil
	case wire.MetricsRunIDs:
		return collector.RunIDs(), nil
	case wire.MetricsSessionIDs:
		return collector.SessionIDs(), nil
	case wire.MetricsEvents:
		scope, err := decode[metrics.CallScope](frame)
		if err != nil {
			return nil, err
		}
		return collector.Events(scope), nil
	case wire.MetricsStored:
		return c0.ListMetricRuns()
	case wire.MetricsReadRun:
		return c0.ReadRunMetrics(p.ID)
	}
	return nil, fmt.Errorf("no method %q", frame.Method)
}

func (c *conn) handleSessions(frame wire.Frame) (any, error) {
	store := c.s.opts.Sessions
	if store == nil {
		return nil, errNoSessions
	}
	defer c.s.hub.kickAll(wire.TopicWorkspace)
	defer c.s.hub.kick(wire.TopicSessions, "")
	switch frame.Method {
	case wire.SessionsCreate:
		p, err := decode[wire.SessionCreate](frame)
		if err != nil {
			return nil, err
		}
		journal, err := store.Create(p.Cwd, p.AddDirs, p.Title)
		if err != nil {
			return nil, err
		}
		return c.keepJournal(journal), nil
	case wire.SessionsOpen:
		p, err := decode[wire.PathParams](frame)
		if err != nil {
			return nil, err
		}
		journal, log, err := store.Open(p.Path)
		if err != nil {
			return nil, err
		}
		if cwd := log.Header.Cwd; cwd != "" {
			if info, statErr := os.Stat(cwd); statErr != nil || !info.IsDir() {
				return nil, errors.Join(fmt.Errorf("%w: %s", wire.ErrGone, cwd), journal.Close(false))
			}
		}
		return wire.SessionOpened{JournalRef: c.keepJournal(journal), Log: log}, nil
	case wire.JournalWrite:
		p, err := decode[wire.JournalWriteParams](frame)
		if err != nil {
			return nil, err
		}
		journal := c.journal(p.Journal)
		if journal == nil {
			return nil, errNoJournal
		}
		switch p.Kind {
		case wire.JournalBlock:
			err = journal.AppendBlock(p.Raw)
		case wire.JournalCheckpoint:
			err = journal.AppendCheckpoint(p.Raw)
		case wire.JournalTurnStart:
			err = journal.TurnStart()
		case wire.JournalTurnEnd:
			err = journal.TurnEnd()
		case wire.JournalName:
			err = journal.SetName(p.Title)
		default:
			err = fmt.Errorf("no journal write %q", p.Kind)
		}
		return struct{}{}, err
	case wire.JournalClose:
		p, err := decode[wire.JournalCloseParams](frame)
		if err != nil {
			return nil, err
		}
		c.mu.Lock()
		journal := c.journals[p.Journal]
		delete(c.journals, p.Journal)
		c.mu.Unlock()
		if journal == nil {
			return struct{}{}, nil
		}
		return struct{}{}, journal.Close(p.Clean)
	}
	return nil, fmt.Errorf("no method %q", frame.Method)
}

func (c *conn) keepJournal(journal *settings.SessionJournal) wire.JournalRef {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextJournal++
	c.journals[c.nextJournal] = journal
	return wire.JournalRef{Journal: c.nextJournal, Path: journal.Path(), ID: journal.ID()}
}

func (c *conn) journal(id uint64) *settings.SessionJournal {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.journals[id]
}

// maxFiles bounds the file list a frontend completes paths from.
const maxFiles = 20000
