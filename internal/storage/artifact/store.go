package artifact

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"

	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/glossary"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/segment"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

var (
	ErrRevConflict = errors.New("artifact: the revision has moved on")
	ErrNotFound    = errors.New("artifact: no such artifact or revision")
	ErrNoHeading   = errors.New("artifact: no such heading")
)

var removals = []string{
	`DELETE FROM artifacts WHERE uri = ?`,
	`DELETE FROM artifacts_fts WHERE uri = ?`,
	`DELETE FROM stream_index WHERE stream = ?`,
}

const (
	latestRevision   = `SELECT rev FROM artifacts WHERE uri = ?`
	latestLocation   = `SELECT rev, segment_id, content_offset, content_length FROM artifacts WHERE uri = ?`
	revisionLocation = `SELECT seq, segment_id, offset, length FROM stream_index WHERE stream = ? AND seq = ?`
)

type database interface {
	Path() string
	View(context.Context, func(*sql.Tx) error) error
	Update(context.Context, func(*sql.Tx) error) error
}

type Archive interface {
	Read(context.Context, segment.Location, func(segment.Record) error) error
}

type Store struct {
	db      database
	log     *segment.Log
	archive Archive
}

func New(db *tier1.DB, log *segment.Log, archive Archive) *Store {
	return &Store{db: db, log: log, archive: archive}
}

type Change struct {
	URI          URI
	Content      []byte
	ExpectedRev  int64
	GlossaryRoot string
}

type Revision struct {
	URI          URI
	Rev          int64
	GlossaryHash string
	ContentHash  string
	At           time.Time
}

type Document struct {
	Revision
	Content []byte
}

type Section struct {
	Document
	Heading     Heading
	Occurrences int
}

type Contents struct {
	Revision
	Headings []Heading
}

func (r Revision) Stale(glossaryRoot string) (bool, error) {
	current, err := glossaryHash(glossaryRoot)
	return err == nil && current != r.GlossaryHash, err
}

func glossaryHash(root string) (string, error) {
	if root == "" {
		return "", nil
	}
	return glossary.Hash(root)
}

func contentHash(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func (s *Store) Commit(ctx context.Context, change Change) (Revision, error) {
	if !change.URI.valid() {
		return Revision{}, fmt.Errorf("%w: %q", ErrBadURI, change.URI)
	}
	bound, err := glossaryHash(change.GlossaryRoot)
	if err != nil {
		return Revision{}, fmt.Errorf("artifact: hash the glossary: %w", err)
	}
	head := header{URI: change.URI.String(), Rev: change.ExpectedRev + 1, GlossaryHash: bound, At: time.Now().Unix()}
	payload, err := encodeRecord(head, change.Content)
	if err != nil {
		return Revision{}, err
	}
	var at segment.Location
	var number uint64
	err = s.db.Update(ctx, func(tx *sql.Tx) error {
		if err := lockForWriting(ctx, tx); err != nil {
			return err
		}
		var current int64
		err := tx.QueryRowContext(ctx, latestRevision, head.URI).Scan(&current)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if current != change.ExpectedRev {
			return fmt.Errorf("%w: %s is at revision %d, not %d", ErrRevConflict, head.URI, current, change.ExpectedRev)
		}
		if number == 0 {
			if at, number, err = s.log.Append(RecordKind, 0, payload); err != nil {
				return err
			}
		}
		if err := index(ctx, tx, at, head, change.Content); err != nil {
			return err
		}
		return saveCheckpoint(ctx, tx, number)
	})
	if err != nil {
		return Revision{}, fmt.Errorf("artifact: commit %s: %w", head.URI, err)
	}
	return head.revision(change.URI, change.Content), nil
}

type Writer struct {
	store        *Store
	appended     map[draft]appended
	glossaryHash string
}

type draft struct {
	uri         string
	rev         int64
	contentHash string
}

type appended struct {
	head   header
	at     segment.Location
	number uint64
}

func (s *Store) Writer() *Writer {
	return &Writer{store: s, appended: map[draft]appended{}}
}

func (w *Writer) Bind(glossaryRoot string) error {
	bound, err := glossaryHash(glossaryRoot)
	w.glossaryHash = bound
	return err
}

func (w *Writer) PutIn(ctx context.Context, tx *sql.Tx, uri URI, content []byte) error {
	if !uri.valid() {
		return fmt.Errorf("%w: %q", ErrBadURI, uri)
	}
	if err := lockForWriting(ctx, tx); err != nil {
		return err
	}
	var current int64
	err := tx.QueryRowContext(ctx, latestRevision, uri.String()).Scan(&current)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	record, err := w.appendOnce(draft{uri: uri.String(), rev: current + 1, contentHash: contentHash(content)}, content)
	if err != nil {
		return err
	}
	if err := index(ctx, tx, record.at, record.head, content); err != nil {
		return err
	}
	return saveCheckpoint(ctx, tx, record.number)
}

func (w *Writer) appendOnce(key draft, content []byte) (appended, error) {
	if record, ok := w.appended[key]; ok {
		return record, nil
	}
	record := appended{head: header{URI: key.uri, Rev: key.rev, GlossaryHash: w.glossaryHash, At: time.Now().Unix()}}
	payload, err := encodeRecord(record.head, content)
	if err != nil {
		return appended{}, err
	}
	record.at, record.number, err = w.store.log.Append(RecordKind, 0, payload)
	if err != nil {
		return appended{}, err
	}
	w.appended[key] = record
	return record, nil
}

func (s *Store) RemoveIn(ctx context.Context, tx *sql.Tx, uri URI) error {
	for _, query := range removals {
		if _, err := tx.ExecContext(ctx, query, uri.String()); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Read(ctx context.Context, uri URI, rev int64) (Document, error) {
	return s.read(ctx, s.db.View, uri, rev, cloned)
}

func (s *Store) ReadIn(ctx context.Context, tx *sql.Tx, uri URI) (Document, error) {
	within := func(_ context.Context, fn func(*sql.Tx) error) error { return fn(tx) }
	return s.read(ctx, within, uri, 0, cloned)
}

func cloned(content []byte) ([]byte, error) {
	return bytes.Clone(content), nil
}

func (s *Store) ReadHeading(ctx context.Context, uri URI, rev int64, heading string) (Document, error) {
	section, err := s.ReadSection(ctx, uri, rev, heading, 1)
	return section.Document, err
}

func (s *Store) ReadSection(ctx context.Context, uri URI, rev int64, heading string, occurrence int) (Section, error) {
	var section Section
	document, err := s.read(ctx, s.db.View, uri, rev, func(content []byte) ([]byte, error) {
		found := titled(Outline(content), heading)
		if len(found) == 0 {
			return nil, fmt.Errorf("%w: %q in %s", ErrNoHeading, heading, uri)
		}
		wanted := max(occurrence, 1)
		if wanted > len(found) {
			return nil, fmt.Errorf("%w: occurrence %d of %q in %s, which has %d", ErrNoHeading, wanted, heading, uri, len(found))
		}
		section.Heading, section.Occurrences = found[wanted-1], len(found)
		return bytes.Clone(content[section.Heading.from:section.Heading.to]), nil
	})
	section.Document = document
	return section, err
}

func (s *Store) Outline(ctx context.Context, uri URI, rev int64) (Contents, error) {
	var headings []Heading
	document, err := s.read(ctx, s.db.View, uri, rev, func(content []byte) ([]byte, error) {
		headings = Outline(content)
		return nil, nil
	})
	return Contents{Revision: document.Revision, Headings: headings}, err
}

func (s *Store) read(ctx context.Context, view func(context.Context, func(*sql.Tx) error) error, uri URI, rev int64, keep func([]byte) ([]byte, error)) (Document, error) {
	name := uri.String()
	query, args := latestLocation, []any{name}
	if rev != 0 {
		query, args = revisionLocation, []any{name, rev}
	}
	var at segment.Location
	err := view(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, query, args...).Scan(&rev, &at.Segment, &at.Offset, &at.Length)
	})
	if errors.Is(err, sql.ErrNoRows) && rev != 0 {
		return Document{}, fmt.Errorf("%w: %s rev %d", ErrNotFound, name, rev)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return Document{}, fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	if err != nil {
		return Document{}, fmt.Errorf("artifact: locate %s: %w", name, err)
	}
	var document Document
	visit := func(record segment.Record) error {
		head, content, err := decodeRecord(record.Payload)
		if err != nil {
			return err
		}
		if head.URI != name || head.Rev != rev {
			return fmt.Errorf("%w: the index points at %s revision %d", segment.ErrCorrupt, head.URI, head.Rev)
		}
		document.Revision = head.revision(uri, content)
		document.Content, err = keep(content)
		return err
	}
	err = s.log.Read(at, visit)
	if errors.Is(err, segment.ErrRetired) && s.archive != nil {
		err = s.archive.Read(ctx, at, visit)
	}
	if err != nil {
		return Document{}, fmt.Errorf("artifact: read %s: %w", name, err)
	}
	return document, nil
}

func (s *Store) Diff(ctx context.Context, uri URI, fromRev, toRev int64) (string, error) {
	var from *Document
	if fromRev != 0 {
		document, err := s.Read(ctx, uri, fromRev)
		if err != nil {
			return "", err
		}
		from = &document
	}
	to, err := s.Read(ctx, uri, toRev)
	if err != nil {
		return "", err
	}
	return patch(from, to)
}

func (s *Store) DiffAcross(ctx context.Context, fromURI URI, fromRev int64, toURI URI, toRev int64) (string, error) {
	from, err := s.Read(ctx, fromURI, fromRev)
	if err != nil {
		return "", err
	}
	to, err := s.Read(ctx, toURI, toRev)
	if err != nil {
		return "", err
	}
	return patch(&from, to)
}

func patch(from *Document, to Document) (string, error) {
	blobs := map[plumbing.Hash][]byte{}
	side := func(content []byte) map[string]git.Blob {
		hash := plumbing.ComputeHash(plumbing.BlobObject, content)
		blobs[hash] = content
		return map[string]git.Blob{to.URI.path(): {Hash: hash, Mode: filemode.Regular}}
	}
	var before map[string]git.Blob
	if from != nil {
		before = side(from.Content)
	}
	text, _, err := git.Patch(before, side(to.Content), func(blob git.Blob) ([]byte, error) { return blobs[blob.Hash], nil }, "a/", "b/")
	return text, err
}
