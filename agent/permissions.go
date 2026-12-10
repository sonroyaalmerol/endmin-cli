package agent

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
)

type pendingPermission struct {
	id        string
	sessionID string
	options   []acp.PermissionOption
	ch        chan acp.PermissionOutcome
}

type permissionBroker struct {
	timeout time.Duration
	done    <-chan struct{}
	emit    func(Event)

	seq atomic.Uint64

	mu      sync.Mutex
	pending map[string]*pendingPermission
	closed  bool
}

func newPermissionBroker(timeout time.Duration, done <-chan struct{}, emit func(Event)) *permissionBroker {
	return &permissionBroker{
		timeout: timeout,
		done:    done,
		emit:    emit,
		pending: make(map[string]*pendingPermission),
	}
}

func (b *permissionBroker) nextID() uint64 {
	return b.seq.Add(1)
}

func (b *permissionBroker) requestID() string {
	return fmt.Sprintf("perm-%d", b.nextID())
}

func (b *permissionBroker) ask(ctx context.Context, requestID string, req PermissionRequest) (acp.PermissionOutcome, error) {
	pending := &pendingPermission{
		id:        requestID,
		sessionID: req.SessionID,
		options:   req.Request.Options,
		ch:        make(chan acp.PermissionOutcome, 1),
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return acp.Cancelled(), ErrClosed
	}
	b.pending[requestID] = pending
	b.mu.Unlock()
	b.emit(Event{
		Type:      EventPermissionRequest,
		SessionID: req.SessionID,
		Data: PermissionPrompt{
			RequestID: requestID,
			SessionID: req.SessionID,
			ToolCall:  req.Request.ToolCall,
			Options:   req.Request.Options,
		},
	})
	timer := time.NewTimer(b.timeout)
	defer timer.Stop()
	select {
	case outcome := <-pending.ch:
		return outcome, nil
	case <-timer.C:
		b.forget(requestID)
		option, ok := req.Request.RejectOption()
		if !ok {
			b.resolve(pending, acp.Cancelled())
			return acp.Cancelled(), nil
		}
		outcome := acp.Selected(option.OptionID)
		b.resolve(pending, outcome)
		return outcome, nil
	case <-ctx.Done():
		b.forget(requestID)
		return acp.Cancelled(), ctx.Err()
	case <-b.done:
		b.forget(requestID)
		return acp.Cancelled(), ErrClosed
	}
}

func (b *permissionBroker) respond(requestID, optionID string) error {
	b.mu.Lock()
	pending := b.pending[requestID]
	if pending == nil {
		b.mu.Unlock()
		return fmt.Errorf("%w: permission request %s", ErrNotFound, requestID)
	}
	if optionID != "" {
		if _, ok := acp.FindOption(pending.options, optionID); !ok {
			b.mu.Unlock()
			return fmt.Errorf("%w: %s", ErrInvalidOption, optionID)
		}
	}
	delete(b.pending, requestID)
	b.mu.Unlock()
	outcome := acp.Cancelled()
	if optionID != "" {
		outcome = acp.Selected(optionID)
	}
	b.resolve(pending, outcome)
	return nil
}

func (b *permissionBroker) forget(requestID string) {
	b.mu.Lock()
	delete(b.pending, requestID)
	b.mu.Unlock()
}

func (b *permissionBroker) resolveSession(sessionID string) {
	b.mu.Lock()
	var resolved []*pendingPermission
	for id, pending := range b.pending {
		if pending.sessionID != sessionID {
			continue
		}
		delete(b.pending, id)
		resolved = append(resolved, pending)
	}
	b.mu.Unlock()
	for _, pending := range resolved {
		b.resolve(pending, acp.Cancelled())
	}
}

func (b *permissionBroker) resolve(pending *pendingPermission, outcome acp.PermissionOutcome) {
	data := PermissionResolved{
		RequestID: pending.id,
		SessionID: pending.sessionID,
		OptionID:  outcome.OptionID,
		Cancelled: outcome.OptionID == "",
	}
	if option, ok := acp.FindOption(pending.options, outcome.OptionID); ok {
		data.Kind = option.Kind
	}
	b.emit(Event{Type: EventPermissionResolved, SessionID: pending.sessionID, Data: data})
	select {
	case pending.ch <- outcome:
	default:
	}
}

func (b *permissionBroker) close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	pending := b.pending
	b.pending = make(map[string]*pendingPermission)
	b.mu.Unlock()
	for _, waiter := range pending {
		b.resolve(waiter, acp.Cancelled())
	}
}
