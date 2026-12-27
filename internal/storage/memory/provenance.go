package memory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/git"
)

const (
	BasisFactual    = "factual"
	BasisPreference = "preference"

	MaxSources            = 16
	MaxSourceBytes        = 256
	MaxApplicability      = 16
	MaxApplicabilityBytes = 128

	staleMark = " [stale: its sources changed, verify before relying on it]"
)

type Provenance struct {
	Basis         string    `json:"basis,omitempty"`
	Sources       []string  `json:"sources,omitempty"`
	Applicability []string  `json:"applicability,omitempty"`
	VerifiedRef   string    `json:"verifiedRef,omitempty"`
	VerifiedAt    time.Time `json:"verifiedAt,omitzero"`
	Stale         bool      `json:"-"`
}

func (p Provenance) Mark() string {
	if p.Stale {
		return staleMark
	}
	return ""
}

func (p Provenance) encode() (string, error) {
	data, err := json.Marshal(p)
	if err != nil || string(data) == "{}" {
		return "", err
	}
	return string(data), nil
}

func (p *Provenance) decode(raw string) error {
	if raw == "" {
		return nil
	}
	return json.Unmarshal([]byte(raw), p)
}

func normalizeProvenance(p Provenance) (Provenance, error) {
	var err error
	if p.Sources, err = trimmedList("source", p.Sources, MaxSources, MaxSourceBytes); err != nil {
		return Provenance{}, err
	}
	if p.Applicability, err = trimmedList("applicability", p.Applicability, MaxApplicability, MaxApplicabilityBytes); err != nil {
		return Provenance{}, err
	}
	for i, source := range p.Sources {
		local := filepath.Clean(filepath.FromSlash(source))
		if !filepath.IsLocal(local) {
			return Provenance{}, fmt.Errorf("%w: the source %q is not a path inside the repository", ErrInvalid, source)
		}
		p.Sources[i] = filepath.ToSlash(local)
	}
	switch p.Basis {
	case BasisFactual, BasisPreference:
	case "":
		if len(p.Sources) > 0 {
			p.Basis = BasisFactual
		}
	default:
		return Provenance{}, fmt.Errorf("%w: the basis is %s or %s, not %q", ErrInvalid, BasisFactual, BasisPreference, p.Basis)
	}
	return p, nil
}

func trimmedList(kind string, values []string, maxCount, maxBytes int) ([]string, error) {
	var out []string
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			continue
		}
		if len(trimmed) > maxBytes {
			return nil, fmt.Errorf("%w: a %s entry is longer than %d bytes", ErrTooLarge, kind, maxBytes)
		}
		out = append(out, trimmed)
	}
	if len(out) > maxCount {
		return nil, fmt.Errorf("%w: more than %d %s entries", ErrTooLarge, maxCount, kind)
	}
	return out, nil
}

func (s *Store) verify(scope string, p *Provenance, now time.Time) error {
	p.VerifiedRef, p.VerifiedAt, p.Stale = "", time.Time{}, false
	if scope != ScopeRepo || p.Basis != BasisFactual || len(p.Sources) == 0 {
		return nil
	}
	ref, err := s.digestSources(p.Sources)
	if err != nil {
		return fmt.Errorf("%w: verify the sources: %w", ErrInvalid, err)
	}
	p.VerifiedRef, p.VerifiedAt = ref, now
	return nil
}

func (s *Store) Stale(p Provenance) bool {
	if p.VerifiedRef == "" {
		return false
	}
	ref, err := s.digestSources(p.Sources)
	return err != nil || ref != p.VerifiedRef
}

func (s *Store) Revalidated(snap Snapshot) Snapshot {
	snap.RepoRules = slices.Clone(snap.RepoRules)
	for i := range snap.RepoRules {
		snap.RepoRules[i].Stale = s.Stale(snap.RepoRules[i].Provenance)
	}
	snap.RepoIndex = slices.Clone(snap.RepoIndex)
	for i := range snap.RepoIndex {
		snap.RepoIndex[i].Provenance.Stale = s.Stale(snap.RepoIndex[i].Provenance)
	}
	return snap
}

func (s *Store) workTree() (*os.Root, error) {
	dir := s.repo.CanonicalRoot
	if s.repo.IsGit {
		top, err := git.Open(dir).Toplevel(s.ctx)
		if err != nil {
			return nil, err
		}
		dir = top
	}
	return os.OpenRoot(dir)
}

func (s *Store) digestSources(sources []string) (string, error) {
	root, err := s.workTree()
	if err != nil {
		return "", err
	}
	sum := sha256.New()
	for _, source := range sources {
		if err = hashSource(sum, root, source); err != nil {
			break
		}
	}
	if err = errors.Join(err, root.Close()); err != nil {
		return "", err
	}
	return "sha256:" + hex.EncodeToString(sum.Sum(nil)), nil
}

func hashSource(sum hash.Hash, root *os.Root, source string) (err error) {
	info, err := root.Stat(source)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", source)
	}
	file, err := root.Open(source)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	content := sha256.New()
	if _, err := io.Copy(content, file); err != nil {
		return err
	}
	_, err = fmt.Fprintf(sum, "%s\x00%x\n", source, content.Sum(nil))
	return err
}
