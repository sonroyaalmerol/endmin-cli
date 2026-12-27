package settings

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

// WatchInterval is how often Watch looks at the settings.
const WatchInterval = 2 * time.Second

// Watch calls onChange with the keys whose values changed, looking every
// interval until ctx ends. It reads the database, so a value written by any
// process, such as endmin config set, is seen.
func Watch(ctx context.Context, store *Store, interval time.Duration, logger *slog.Logger, onChange func(keys []string)) {
	if interval <= 0 {
		interval = WatchInterval
	}
	last, err := values(store)
	if err != nil {
		logger.Warn("settings: read for watching", "error", err)
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		now, err := values(store)
		if err != nil {
			logger.Debug("settings: read for watching", "error", err)
			continue
		}
		if last == nil {
			last = now
			continue
		}
		var changed []string
		for key, value := range now {
			if last[key] != value {
				changed = append(changed, key)
			}
		}
		last = now
		if len(changed) > 0 {
			slices.Sort(changed)
			onChange(changed)
		}
	}
}

func values(store *Store) (map[string]string, error) {
	entries, err := store.Entries()
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(entries))
	for _, entry := range entries {
		out[entry.Key] = entry.Value
	}
	return out, nil
}

type notifier struct {
	mu   sync.Mutex
	next int
	subs map[int]func()
}

// OnChange has fn called after every write to the settings of this process.
// Writes from elsewhere reach Watch instead. The returned func stops it.
func (s *Store) OnChange(fn func()) (stop func()) {
	n := s.changes
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.subs == nil {
		n.subs = map[int]func(){}
	}
	id := n.next
	n.next++
	n.subs[id] = fn
	return func() {
		n.mu.Lock()
		delete(n.subs, id)
		n.mu.Unlock()
	}
}

func (n *notifier) notify() {
	n.mu.Lock()
	subs := make([]func(), 0, len(n.subs))
	for _, fn := range n.subs {
		subs = append(subs, fn)
	}
	n.mu.Unlock()
	for _, fn := range subs {
		fn()
	}
}

// write is a write to the settings that the subscribers hear of.
func (s *Store) write(fn func(tx *tier1.Tx) error) error {
	if err := s.db.UpdateTx(rootContext{}, fn); err != nil {
		return err
	}
	s.changes.notify()
	return nil
}
