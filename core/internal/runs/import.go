package runs

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/cbor"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/migrate"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/stream"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

const legacyDir = "runs"

var ErrNotMigrated = errors.New("core: the runs of an older version are not migrated yet")

func open(agentDir string) (*stream.Log, error) {
	streams, err := stream.Open(agentDir)
	if err != nil {
		return nil, err
	}
	if err := importRuns(streams, filepath.Join(agentDir, legacyDir)); err != nil {
		return nil, errors.Join(err, streams.Close())
	}
	return streams, nil
}

func Migrate(agentDir string) error {
	streams, err := open(agentDir)
	if err != nil {
		return err
	}
	return streams.Close()
}

func openReadOnly(agentDir string) (*stream.Log, error) {
	pending, err := migrate.HasLegacyRuns(filepath.Join(agentDir, legacyDir))
	if err != nil {
		return nil, err
	}
	streams, err := stream.OpenReadOnly(agentDir)
	if !pending {
		return streams, err
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrNotMigrated, agentDir, err)
	}
	applied, err := migrate.RunsApplied(tier1.RootContext{}, streams.DB())
	if err == nil && !applied {
		err = fmt.Errorf("%w: %s", ErrNotMigrated, agentDir)
	}
	if err != nil {
		return nil, errors.Join(err, streams.Close())
	}
	return streams, nil
}

func importRuns(streams *stream.Log, dir string) error {
	pending, err := migrate.HasLegacyRuns(dir)
	if err != nil || !pending {
		return err
	}
	var imported []stream.ID
	_, err = migrate.Runs(tier1.RootContext{}, streams.DB(), dir, migrate.Destination[migrate.Run]{
		Write: func(tx *sql.Tx, legacy migrate.Run) error {
			imported = append(imported, streamID(legacy.ID))
			return importRun(streams.Writer(tx), legacy)
		},
		Count: func(tx *sql.Tx) (int, error) { return streams.Writer(tx).Count(family) },
	})
	streams.TryCompact(imported...)
	return err
}

func importRun(w stream.Writer, legacy migrate.Run) error {
	id := streamID(legacy.ID)
	if err := w.SetMeta(id, append([]byte{}, legacy.Meta...)); err != nil {
		return err
	}
	events := wholeEvents(legacy.Events)
	if len(events) == 0 {
		return nil
	}
	_, err := w.Append(id, events, time.Unix(0, 0))
	return err
}

func wholeEvents(events []byte) []byte {
	dec := cbor.NewDecoder(bytes.NewReader(events))
	for {
		var kept storedEvent
		err := dec.Decode(&kept)
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return events[:dec.NumBytesRead()]
		}
		if err != nil {
			return events
		}
	}
}
