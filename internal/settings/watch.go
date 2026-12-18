package settings

import (
	"context"
	"log/slog"
	"slices"
	"time"
)

// WatchInterval is how often Watch looks at the settings.
const WatchInterval = 2 * time.Second

// Watch calls onChange with the keys whose values changed, looking every
// interval until ctx ends. It reads the database, so a value written by any
// process, such as endmin-cli config set, is seen.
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
