package memory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	ConsolidateMinRuns    = 3
	ConsolidateMinAge     = time.Hour
	ConsolidateJournalCap = 16 << 10
	ConsolidateLease      = 5 * time.Minute
	MaxLearnedTopics      = 12
)

type ConsolidateRequest struct {
	RepoID  string        `json:"repoId"`
	Topics  []Topic       `json:"topics"`
	Index   []IndexEntry  `json:"index"`
	Journal []Observation `json:"journal"`
}

type ConsolidatePlan struct {
	Topics []Topic `json:"topics"`
}

type Consolidator interface {
	Consolidate(ctx context.Context, req ConsolidateRequest) (ConsolidatePlan, error)
}

func (s *Store) ConsolidationDue(now time.Time) (bool, error) {
	if s == nil {
		return false, errors.New("memory: no store")
	}
	if strings.TrimSpace(s.repo.ID) == "" {
		return false, ErrNoRepoID
	}
	snap, err := s.Snapshot()
	if err != nil {
		return false, err
	}
	meta, _, err := s.ReadMeta()
	if err != nil {
		return false, err
	}
	if snap.JournalBytes >= ConsolidateJournalCap && !now.Before(meta.LastConsolidatedAt.Add(ConsolidateMinAge)) {
		return true, nil
	}
	return meta.Due(now, ConsolidateMinRuns, ConsolidateMinAge), nil
}

func (s *Store) Consolidate(ctx context.Context, repoID string, c Consolidator) error {
	if s == nil {
		return errors.New("memory: no store")
	}
	if ctx == nil {
		return errors.New("memory: nil context")
	}
	target := strings.TrimSpace(repoID)
	if target == "" {
		target = s.repo.ID
	}
	if target == "" {
		return ErrNoRepoID
	}
	if target != s.repo.ID && strings.TrimSpace(s.repo.ID) != "" {
		return fmt.Errorf("%w: %q is not this store's repository", ErrInvalid, target)
	}
	s.consolMu.Lock()
	defer s.consolMu.Unlock()

	now := s.now().UTC()
	taken, err := s.acquireLease(target, now)
	if err != nil || !taken {
		return err
	}
	req, err := s.consolidationInput(target)
	if err != nil {
		return errors.Join(err, s.releaseLease(target))
	}
	topics, err := s.plan(ctx, req, c, now)
	if err != nil {
		return errors.Join(err, s.releaseLease(target))
	}
	if err := s.commitConsolidation(target, topics, now); err != nil {
		return errors.Join(err, s.releaseLease(target))
	}
	return nil
}

func (s *Store) acquireLease(repoID string, now time.Time) (bool, error) {
	taken := false
	err := s.update(func(tx *sql.Tx) error {
		current, found, err := s.readMeta(tx, repoID)
		if err != nil || current.Leased(now) {
			return err
		}
		if !found {
			current = RepoMeta{ID: repoID, CanonicalRoot: s.repo.CanonicalRoot}
		}
		current.LeaseUntil = now.Add(ConsolidateLease)
		current.LastSeen = now
		taken = true
		return s.writeMeta(tx, current)
	})
	return err == nil && taken, err
}

func (s *Store) releaseLease(repoID string) error {
	return s.update(func(tx *sql.Tx) error {
		current, found, err := s.readMeta(tx, repoID)
		if err != nil || !found || current.LeaseUntil.IsZero() {
			return err
		}
		current.LeaseUntil = time.Time{}
		current.LastConsolidatedAt = s.now().UTC()
		return s.writeMeta(tx, current)
	})
}

func (s *Store) consolidationInput(repoID string) (ConsolidateRequest, error) {
	req := ConsolidateRequest{RepoID: repoID}
	err := s.view(func(tx *sql.Tx) (err error) {
		if req.Topics, err = s.readTopics(tx, repoKey(repoID)); err != nil {
			return err
		}
		req.Index = indexOf(req.Topics)
		req.Journal, _, err = s.readJournal(tx, repoID)
		return err
	})
	return req, err
}

func (s *Store) plan(ctx context.Context, req ConsolidateRequest, c Consolidator, now time.Time) ([]Topic, error) {
	if c == nil {
		return nil, errors.New("memory: no model to consolidate with")
	}
	written := slices.DeleteFunc(slices.Clone(req.Topics), func(t Topic) bool { return t.Kind == TopicObserved })
	req.Topics = slices.DeleteFunc(slices.Clone(req.Topics), func(t Topic) bool { return t.Kind != TopicObserved })
	answer, err := c.Consolidate(ctx, req)
	if err != nil {
		return nil, err
	}
	topics, err := validatePlan(answer.Topics, now)
	if err != nil {
		return nil, err
	}
	out := written
	for _, topic := range topics[:min(len(topics), MaxLearnedTopics)] {
		topic.Kind, topic.Provenance = TopicObserved, Provenance{}
		if len(out) < MaxTopics && !slices.ContainsFunc(written, func(t Topic) bool { return t.Slug == topic.Slug }) {
			out = append(out, topic)
		}
	}
	slices.SortFunc(out, func(a, b Topic) int { return strings.Compare(a.Slug, b.Slug) })
	return out, nil
}

func validatePlan(topics []Topic, now time.Time) ([]Topic, error) {
	if len(topics) > MaxTopics {
		return nil, fmt.Errorf("%w: the plan holds more than %d topics", ErrTooLarge, MaxTopics)
	}
	out := make([]Topic, 0, len(topics))
	seen := make(map[string]bool, len(topics))
	for _, topic := range topics {
		normalized, err := normalizeTopic(topic)
		if err != nil {
			return nil, err
		}
		if seen[normalized.Slug] {
			return nil, fmt.Errorf("%w: the plan repeats the topic %q", ErrInvalid, normalized.Slug)
		}
		seen[normalized.Slug] = true
		if normalized.UpdatedAt.IsZero() {
			normalized.UpdatedAt = now
		}
		out = append(out, normalized)
	}
	if _, err := indexFor(out); err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b Topic) int { return strings.Compare(a.Slug, b.Slug) })
	return out, nil
}

func indexFor(topics []Topic) ([]IndexEntry, error) {
	if len(topics) > MaxIndexLines {
		return nil, fmt.Errorf("%w: more than %d index lines", ErrTooLarge, MaxIndexLines)
	}
	entries := make([]IndexEntry, 0, len(topics))
	size := 0
	for _, topic := range topics {
		entry := entryFor(topic)
		size += len(entry.Slug) + len(entry.Title) + len(entry.Hook) + 8
		if size > MaxIndexBytes {
			return nil, fmt.Errorf("%w: the index is larger than %d bytes", ErrTooLarge, MaxIndexBytes)
		}
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(a, b IndexEntry) int { return strings.Compare(a.Slug, b.Slug) })
	return entries, nil
}

func (t Topic) sameAs(other Topic) bool {
	return t.Slug == other.Slug && t.Title == other.Title && t.Kind == other.Kind && t.Content == other.Content
}

func (s *Store) commitConsolidation(repoID string, topics []Topic, now time.Time) error {
	if _, err := indexFor(topics); err != nil {
		return err
	}
	key := repoKey(repoID)
	artifacts := s.engine.Artifacts.Writer()
	return s.change(func(tx *sql.Tx) error {
		stale, err := s.readTopics(tx, key)
		if err != nil {
			return err
		}
		for _, topic := range stale {
			if slices.ContainsFunc(topics, func(t Topic) bool { return t.Slug == topic.Slug }) {
				continue
			}
			if err := s.removeTopic(tx, key, topic.Slug); err != nil {
				return err
			}
		}
		for _, topic := range topics {
			if slices.ContainsFunc(stale, topic.sameAs) {
				continue
			}
			if err := s.writeTopic(tx, artifacts, key, topic); err != nil {
				return err
			}
		}
		if err := s.exec(tx, deleteMeta, journalPrefix+repoID); err != nil {
			return err
		}
		meta, found, err := s.readMeta(tx, repoID)
		if err != nil {
			return err
		}
		if !found {
			meta = RepoMeta{ID: repoID}
		}
		meta.CanonicalRoot = s.repo.CanonicalRoot
		meta.LastSeen = now
		meta.RunsSinceConsolidate = 0
		meta.LastConsolidatedAt = now
		meta.LeaseUntil = time.Time{}
		return s.writeMeta(tx, meta)
	})
}
