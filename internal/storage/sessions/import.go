package sessions

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/migrate"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/stream"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

func importJournals(log *stream.Log, dir string) error {
	var imported []stream.ID
	_, err := migrate.Sessions(tier1.RootContext{}, log.DB(), dir, migrate.Destination[migrate.Session]{
		Write: func(tx *sql.Tx, legacy migrate.Session) error {
			imported = append(imported, streamID(legacy.ID))
			return importJournal(log.Writer(tx), legacy)
		},
		Count: func(tx *sql.Tx) (int, error) { return log.Writer(tx).Count(family) },
	})
	log.TryCompact(imported...)
	return err
}

func importJournal(w stream.Writer, legacy migrate.Session) error {
	data := append(bytes.Join(legacy.Lines, []byte("\n")), '\n')
	parsed, valid := parseLog(data)
	if parsed.Header.ID == "" {
		valid = len(data)
	}
	meta, err := json.Marshal(parsed.Header)
	if err != nil {
		return err
	}
	id := streamID(legacy.ID)
	if err := w.SetMeta(id, meta); err != nil {
		return err
	}
	_, err = w.Append(id, data[:valid], lastRecordTime(legacy.Lines))
	return err
}

func lastRecordTime(lines [][]byte) time.Time {
	for i := len(lines) - 1; i >= 0; i-- {
		var record closeRecord
		if json.Unmarshal(lines[i], &record) == nil && !record.T.IsZero() {
			return record.T
		}
	}
	return time.Unix(0, 0)
}
