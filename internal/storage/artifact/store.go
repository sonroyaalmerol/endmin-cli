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
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/packed"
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
	latestRevision = `SELECT rev FROM artifacts WHERE uri = ?`
	selectRecord   = `SELECT payload FROM stream_index WHERE stream = ? AND seq = ?`
)

type database interface {
	Path() string
	View(context.Context, func(*sql.Tx) error) error
	Update(context.Context, func(*sql.Tx) error) error
}

type Store struct{ db database }

func New(db *tier1.DB) *Store { return &Store{db: db} }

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
	record, err := encodeRecord(head, change.Content)
	if err != nil {
		return Revision{}, err
	}
	err = s.db.Update(ctx, func(tx *sql.Tx) error {
		if err := lockForWriting(ctx, tx); err != nil {
			return err
		}
		current, err := revisionOf(ctx, tx, head.URI)
		if err != nil {
			return err
		}
		if current != change.ExpectedRev {
			return fmt.Errorf("%w: %s is at revision %d, not %d", ErrRevConflict, head.URI, current, change.ExpectedRev)
		}
		return index(ctx, tx, head, change.Content, record)
	})
	if err != nil {
		return Revision{}, fmt.Errorf("artifact: commit %s: %w", head.URI, err)
	}
	return head.revision(change.URI, change.Content), nil
}

type Writer struct{ glossaryHash string }

func (s *Store) Writer() *Writer { return &Writer{} }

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
	current, err := revisionOf(ctx, tx, uri.String())
	if err != nil {
		return err
	}
	head := header{URI: uri.String(), Rev: current + 1, GlossaryHash: w.glossaryHash, At: time.Now().Unix()}
	record, err := encodeRecord(head, content)
	if err != nil {
		return err
	}
	return index(ctx, tx, head, content, record)
}

// revisionOf is the latest revision of an artifact, 0 when there is none.
func revisionOf(ctx context.Context, tx *sql.Tx, name string) (rev int64, err error) {
	err = tx.QueryRowContext(ctx, latestRevision, name).Scan(&rev)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return rev, err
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
	return s.read(ctx, s.db.View, uri, rev, whole)
}

func (s *Store) ReadIn(ctx context.Context, tx *sql.Tx, uri URI) (Document, error) {
	within := func(_ context.Context, fn func(*sql.Tx) error) error { return fn(tx) }
	return s.read(ctx, within, uri, 0, whole)
}

func whole(content []byte) ([]byte, error) { return content, nil }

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
	var payload []byte
	err := view(ctx, func(tx *sql.Tx) (err error) {
		if rev == 0 {
			if rev, err = revisionOf(ctx, tx, name); err != nil {
				return err
			}
		}
		payload, err = packed.Read(ctx, tx, payload[:0], selectRecord, name, rev)
		return err
	})
	if errors.Is(err, sql.ErrNoRows) && rev != 0 {
		return Document{}, fmt.Errorf("%w: %s rev %d", ErrNotFound, name, rev)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return Document{}, fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	if err != nil {
		return Document{}, fmt.Errorf("artifact: read %s: %w", name, err)
	}
	head, content, err := decodeRecord(payload)
	if err != nil {
		return Document{}, fmt.Errorf("artifact: read %s: %w", name, err)
	}
	if head.URI != name || head.Rev != rev {
		return Document{}, fmt.Errorf("%w: the index points at %s revision %d", packed.ErrCorrupt, head.URI, head.Rev)
	}
	document := Document{Revision: head.revision(uri, content)}
	if document.Content, err = keep(content); err != nil {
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
