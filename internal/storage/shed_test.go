package storage_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
)

func TestShedRemovesTheOldestUntilTheRestFits(t *testing.T) {
	now := time.Now()
	for name, test := range map[string]struct {
		limit   int64
		removed []string
		held    int64
	}{
		"it all fits":             {100, nil, 50},
		"the oldest goes first":   {40, []string{"old"}, 40},
		"one in use is passed by": {25, []string{"old", "week"}, 20},
		"what is recent stays":    {1, []string{"old", "week"}, 20},
	} {
		t.Run(name, func(t *testing.T) {
			var removed []string
			item := func(name string, days int, err error) storage.Kept {
				return storage.Kept{At: now.AddDate(0, 0, -days), Bytes: 10, Remove: func() error {
					if err == nil {
						removed = append(removed, name)
					}
					return err
				}}
			}
			items := []storage.Kept{item("today", 0, nil), item("week", 7, nil), item("old", 90, nil), item("open", 30, storage.ErrInUse)}
			items[1].Bytes = 20
			freed, held, err := storage.Shed(items, test.limit, now.Add(-time.Hour))
			if err != nil || !slices.Equal(removed, test.removed) || held != test.held || freed.Removed != len(test.removed) {
				t.Fatalf("removed %v, holds %d, freed %+v, %v", removed, held, freed, err)
			}
		})
	}
	failed := errors.New("failed")
	if _, _, err := storage.Shed([]storage.Kept{{Bytes: 2, Remove: func() error { return failed }}}, 1, now); !errors.Is(err, failed) {
		t.Fatalf("err = %v", err)
	}
}
