package client

import (
	"context"
	"fmt"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/cborx"
	"github.com/sonroyaalmerol/endmin-cli/internal/daemon/wire"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

// RPC is the client as what the JSON-RPC server runs on, so a program on
// stdin and stdout is one more frontend of the daemon. Unlike the terminal,
// it waits for each write: its caller wants to know how it went.
func (c *Client) RPC() core.RPCBackend { return rpcBackend{c} }

type rpcBackend struct{ c *Client }

func (b rpcBackend) StartRun(ctx context.Context, task core.Task) (core.RPCRun, error) {
	run, err := b.c.Start(ctx, task)
	if err != nil {
		return nil, err
	}
	return rpcRun{run}, nil
}

func (b rpcBackend) Run(id string) (core.RPCRun, error) {
	if run := b.c.run(id); run != nil {
		return rpcRun{run}, nil
	}
	ctx, cancel := context.WithTimeout(b.c.ctx, readTimeout)
	defer cancel()
	run, err := b.c.Attach(ctx, id)
	if err != nil {
		return nil, err
	}
	return rpcRun{run}, nil
}

func (b rpcBackend) States() []core.State { return b.c.Runs() }

func (b rpcBackend) Models(ctx context.Context) ([]core.Model, error) {
	return backend(b).Models(ctx)
}

type rpcRun struct{ *Run }

func (r rpcRun) Subscribe() core.RPCStream { return r.Run.Subscribe() }

func (r rpcRun) SetSteeringMode(ctx context.Context, mode string) error {
	return r.c.Call(ctx, wire.RunSteeringMode, wire.ValueParams{RunID: r.id, Value: mode}, nil)
}

func (r rpcRun) SetFollowUpMode(ctx context.Context, mode string) error {
	return r.c.Call(ctx, wire.RunFollowUpMode, wire.ValueParams{RunID: r.id, Value: mode}, nil)
}

// RespondPermission waits for the daemon, unlike the terminal's.
func (r rpcRun) RespondPermission(requestID, optionID string) error {
	ctx, cancel := context.WithTimeout(r.c.ctx, readTimeout)
	defer cancel()
	return r.c.Call(ctx, wire.RunPermit, wire.PermitParams{RunID: r.id, RequestID: requestID, OptionID: optionID}, nil)
}

// RespondUI waits for the daemon, unlike the terminal's.
func (r rpcRun) RespondUI(id, value string, ok bool) error {
	ctx, cancel := context.WithTimeout(r.c.ctx, readTimeout)
	defer cancel()
	return r.c.Call(ctx, wire.RunAnswer, wire.AnswerParams{RunID: r.id, ID: id, Value: value, OK: ok}, nil)
}

// RPCSettings is the client as the settings the JSON-RPC server reads and
// writes.
func (c *Client) RPCSettings() core.RPCSettings { return rpcSettings{c} }

type rpcSettings struct{ c *Client }

func (s rpcSettings) call(method string, params, out any) error {
	ctx, cancel := context.WithTimeout(s.c.ctx, readTimeout)
	defer cancel()
	return s.c.Call(ctx, method, params, out)
}

func (s rpcSettings) Entries() ([]settings.Entry, error) {
	return config{s.c}.Settings()
}

func (s rpcSettings) Get(key string) (settings.Entry, error) {
	entries, err := s.Entries()
	if err != nil {
		return settings.Entry{}, err
	}
	for _, entry := range entries {
		if entry.Key == key {
			return entry, nil
		}
	}
	return settings.Entry{}, fmt.Errorf("settings: unknown key %q", key)
}

// Set waits until the daemon stored the value and its settings show it.
func (s rpcSettings) Set(key, raw string) error {
	if err := s.call(wire.ConfigSet, wire.KeyValue{Key: key, Value: raw}, nil); err != nil {
		return err
	}
	return s.refresh()
}

func (s rpcSettings) Unset(key string) error {
	if err := s.call(wire.ConfigUnset, wire.KeyValue{Key: key}, nil); err != nil {
		return err
	}
	return s.refresh()
}

// refresh takes the settings again, so a read right after a write sees it.
func (s rpcSettings) refresh() error {
	s.c.mu.Lock()
	m := s.c.mirrors[mirrorKey(wire.TopicConfig, "")]
	s.c.mu.Unlock()
	if m == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(s.c.ctx, readTimeout)
	defer cancel()
	return s.c.subscribe(ctx, m)
}

func (s rpcSettings) SecretStatuses() (map[string]string, error) {
	return s.c.Config().Secrets, nil
}

func (s rpcSettings) SecretStatus(name string) (bool, string) {
	hint, ok := s.c.Config().Secrets[name]
	return ok, hint
}

func (s rpcSettings) SetSecret(name, value string) error {
	if err := s.call(wire.ConfigSecretSet, wire.KeyValue{Key: name, Value: value}, nil); err != nil {
		return err
	}
	return s.refresh()
}

func (s rpcSettings) DeleteSecret(name string) error {
	if err := s.call(wire.ConfigSecretDelete, wire.KeyValue{Key: name}, nil); err != nil {
		return err
	}
	return s.refresh()
}

func (s rpcSettings) ModelConfigDoc() ([]byte, error) {
	var doc string
	err := s.call(wire.ConfigModelsGet, nil, &doc)
	return []byte(doc), err
}

func (s rpcSettings) SetModelConfig(raw []byte) error {
	return s.call(wire.ConfigModelsSet, wire.ValueParams{Value: string(raw)}, nil)
}

// PlainEvent is event with data a JSON encoder writes as it is: data that
// came from the daemon still encoded is decoded into plain values.
func PlainEvent(event core.Event) any {
	raw, ok := event.Data.(cborx.Raw)
	if !ok {
		return event
	}
	var value any
	if err := cborx.Unmarshal(raw, &value); err != nil {
		value = nil
	}
	event.Data = value
	return event
}
