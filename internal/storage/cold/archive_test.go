package cold_test

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/parquet-go/parquet-go"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/artifact"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/cold"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/segment"
)

func (f fixture) append(t *testing.T, kind byte, texts ...string) []segment.Location {
	t.Helper()
	var written []segment.Location
	_, err := f.log.Write(func(batch *segment.Batch) error {
		for _, text := range texts {
			at, err := batch.Append(kind, 0, []byte(text))
			if err != nil {
				return err
			}
			written = append(written, at)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	return written
}

func archived(t *testing.T, exporter *cold.Exporter, at segment.Location) string {
	t.Helper()
	var payload string
	err := exporter.Read(t.Context(), at, func(record segment.Record) error {
		payload = string(record.Payload)
		return nil
	})
	if err != nil {
		t.Fatalf("read %v from the archive: %v", at, err)
	}
	return payload
}

func TestPartitionsAreCompressedWithZstd(t *testing.T) {
	f := open(t)
	f.append(t, artifact.RecordKind, "first")
	f.append(t, artifact.RecordKind, "tail")
	name := f.export(t)[0]
	file, err := os.Open(filepath.Join(f.dir, "cold", name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	})
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}

	opened, err := parquet.OpenFile(file, info.Size())
	if err != nil {
		t.Fatal(err)
	}

	var codecs []string
	for _, group := range opened.Metadata().RowGroups {
		for _, column := range group.Columns {
			codecs = append(codecs, column.MetaData.Codec.String())
		}
	}
	if len(codecs) == 0 || slices.ContainsFunc(codecs, func(codec string) bool { return codec != parquet.Zstd.String() }) {
		t.Fatalf("column codecs %v, expected %s on every column", codecs, parquet.Zstd.String())
	}
}

func TestEachKindIsExportedToItsOwnPartition(t *testing.T) {
	f := open(t)
	other := artifact.RecordKind + 1
	exporter := cold.NewExporter(f.db, f.log, f.dir, map[byte]string{artifact.RecordKind: "artifact", other: "other"})
	first := f.append(t, artifact.RecordKind, "of artifacts")[0]
	second := f.append(t, other, "of others")[0]
	f.append(t, artifact.RecordKind, "tail")

	names, err := exporter.Export(t.Context(), later, 0)

	if err != nil || len(names) != 2 {
		t.Fatalf("exported %v, %v; expected a partition for each kind", names, err)
	}
	if got := []string{archived(t, exporter, first), archived(t, exporter, second)}; !slices.Equal(got, []string{"of artifacts", "of others"}) {
		t.Fatalf("read back %q", got)
	}
}

func TestARecordPastTheFirstReadBatchIsFound(t *testing.T) {
	f := open(t)
	texts := make([]string, 40)
	for i := range texts {
		texts[i] = fmt.Sprintf("record %d", i)
	}
	written := f.append(t, artifact.RecordKind, texts...)
	f.append(t, artifact.RecordKind, "tail")
	f.export(t)

	got := archived(t, f.exporter, written[len(written)-1])

	if got != "record 39" {
		t.Fatalf("read %q, expected the last record of the partition", got)
	}
}

func TestReadingARecordNoPartitionHoldsReportsIt(t *testing.T) {
	f := open(t)
	written := f.append(t, artifact.RecordKind, "first")[0]
	f.append(t, artifact.RecordKind, "tail")
	f.export(t)
	written.Offset++

	err := f.exporter.Read(t.Context(), written, func(segment.Record) error { return nil })

	if !errors.Is(err, cold.ErrNotArchived) {
		t.Fatalf("got %v, expected ErrNotArchived", err)
	}
}

func TestConcurrentExportsArchiveEachRecordOnce(t *testing.T) {
	f := open(t)
	const sealed, exports = 30, 6
	for range sealed + 1 {
		f.append(t, artifact.RecordKind, "text")
	}
	start := make(chan struct{})
	failures := make([]error, exports)
	var running sync.WaitGroup
	for i := range exports {
		running.Go(func() {
			<-start
			_, failures[i] = f.exporter.Export(t.Context(), later, 0)
		})
	}

	close(start)
	running.Wait()

	if err := errors.Join(failures...); err != nil {
		t.Fatalf("export: %v", err)
	}
	var partitions, rows int
	if err := f.db.View(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(), `SELECT COUNT(*), SUM(rows) FROM cold_partitions`).Scan(&partitions, &rows)
	}); err != nil {
		t.Fatal(err)
	}
	if partitions != 1 || rows != sealed {
		t.Fatalf("%d partitions with %d rows, expected one with %d", partitions, rows, sealed)
	}
}
