package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// Consolidation cadence and limits. A repository consolidates after a handful of
// finished runs and at most once an hour, or immediately when the journal grew
// large enough that folding it is cheaper than keeping it.
const (
	ConsolidateMinRuns    = 3
	ConsolidateMinAge     = time.Hour
	ConsolidateJournalCap = 16 << 10
	// ConsolidateLease debounces two sessions of the same repository: the second
	// one sees a live lease and skips instead of paying for a duplicate pass.
	ConsolidateLease = 5 * time.Minute
	// MaxLearnedTopics bounds what is kept of a repository's runs.
	MaxLearnedTopics = 12
)

// ConsolidateRequest is the read-only input of one consolidation pass. It never
// carries instructions or rules: a model pass may reorganize learned topics, but
// curated memory is the operator's.
type ConsolidateRequest struct {
	RepoID  string        `json:"repoId"`
	Topics  []Topic       `json:"topics"`
	Index   []IndexEntry  `json:"index"`
	Journal []Observation `json:"journal"`
}

// ConsolidatePlan is what a Consolidator answers: the complete new topic set.
type ConsolidatePlan struct {
	Topics []Topic `json:"topics"`
}

// Consolidator turns pending observations into topic entries. The orchestrator
// backs it with the spec.Compactor model chain; without one, the observations stay in the
// journal.
type Consolidator interface {
	Consolidate(ctx context.Context, req ConsolidateRequest) (ConsolidatePlan, error)
}

// ConsolidationDue reports whether the repository should consolidate now: enough
// finished runs and enough time since the last pass, or a journal that outgrew
// the cap. It only reads, so a caller can use it before spawning a pass.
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

// Consolidate folds the pending journal and the learned topics into a new topic
// set. Only the memory bucket, the topic index, the journal and the repository
// record move: instructions and rules are never read back for rewriting and never
// written, so a consolidation pass cannot lose curated memory.
//
// repoID may be empty, which addresses the store's own repository. A live lease
// or an in-process pass makes this a no-op, so concurrent sessions cost nothing.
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
	if !s.acquireLease(target, now) {
		// Another session is already consolidating this repository.
		return nil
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

// acquireLease takes the repository lease for this pass, and reports false when a
// live lease already exists.
func (s *Store) acquireLease(repoID string, now time.Time) bool {
	taken := false
	err := s.db.Update(func(tx *base.Tx) error {
		current, ok := readMeta(tx, repoID)
		if !ok {
			current = RepoMeta{ID: repoID, CanonicalRoot: s.repo.CanonicalRoot}
		}
		if current.Leased(now) {
			return nil
		}
		current.LeaseUntil = now.Add(ConsolidateLease)
		current.LastSeen = now
		if err := putMeta(tx, current); err != nil {
			return err
		}
		taken = true
		return nil
	})
	return err == nil && taken
}

// releaseLease drops this pass's lease so the next one need not wait for it to
// expire. A failure is returned alongside the pass's own error: the lease is a
// debounce, not a lock, so it expires on its own either way.
func (s *Store) releaseLease(repoID string) error {
	return s.db.Update(func(tx *base.Tx) error {
		current, ok := readMeta(tx, repoID)
		if !ok || current.LeaseUntil.IsZero() {
			return nil
		}
		current.LeaseUntil = time.Time{}
		// The runs stay in the journal, and the next try waits its turn.
		current.LastConsolidatedAt = s.now().UTC()
		return putMeta(tx, current)
	})
}

// consolidationInput reads the index, the topics and the journal in one
// transaction so the pass sees one version of the learned memory.
func (s *Store) consolidationInput(repoID string) (ConsolidateRequest, error) {
	req := ConsolidateRequest{RepoID: repoID}
	err := s.db.View(func(tx *base.Tx) error {
		prefix := ScopeRepo + scopeSep + repoID
		req.Index = readIndex(tx, prefix)
		req.Journal = readJournal(tx, repoID)
		return tx.Scan(bucketTopics, prefix+topicPrefix, func(_ string, value []byte) error {
			var topic Topic
			if err := json.Unmarshal(value, &topic); err != nil {
				// A record from an older schema is skipped instead of failing the
				// whole pass.
				return nil
			}
			req.Topics = append(req.Topics, topic)
			return nil
		})
	})
	return req, err
}

// plan asks the consolidator for a new set of learned topics. What was written
// on purpose is not the pass's to change: it neither sees nor replaces it.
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
		topic.Kind = TopicObserved
		if len(out) < MaxTopics && !slices.ContainsFunc(written, func(t Topic) bool { return t.Slug == topic.Slug }) {
			out = append(out, topic)
		}
	}
	slices.SortFunc(out, func(a, b Topic) int { return strings.Compare(a.Slug, b.Slug) })
	return out, nil
}

// validatePlan enforces the stored caps on a model answer. A reply that breaks
// any of them is rejected wholesale, so that nothing changes instead of half the
// answer landing in the store.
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

// indexFor builds the topic index and enforces its line and byte caps.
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

// commitConsolidation writes the new topics, the new index, the empty journal and
// the reset bookkeeping in one transaction, so no reader ever sees a half-finished
// pass.
func (s *Store) commitConsolidation(repoID string, topics []Topic, now time.Time) error {
	entries, err := indexFor(topics)
	if err != nil {
		return err
	}
	prefix := ScopeRepo + scopeSep + repoID
	return s.db.Update(func(tx *base.Tx) error {
		var stale []string
		if err := tx.Scan(bucketTopics, prefix+topicPrefix, func(key string, _ []byte) error {
			stale = append(stale, key)
			return nil
		}); err != nil {
			return err
		}
		for _, key := range stale {
			if err := tx.Delete(bucketTopics, key); err != nil {
				return err
			}
		}
		for _, topic := range topics {
			data, err := json.Marshal(topic)
			if err != nil {
				return err
			}
			if err := tx.Put(bucketTopics, topicKey(prefix, topic.Slug), data); err != nil {
				return err
			}
		}
		if len(entries) == 0 {
			if err := tx.Delete(bucketTopics, indexKey(prefix)); err != nil {
				return err
			}
		} else {
			data, err := json.Marshal(entries)
			if err != nil {
				return err
			}
			if err := tx.Put(bucketTopics, indexKey(prefix), data); err != nil {
				return err
			}
		}
		if err := tx.Delete(bucketJournal, journalPath+repoID+journalName); err != nil {
			return err
		}
		meta, ok := readMeta(tx, repoID)
		if !ok {
			meta = RepoMeta{ID: repoID}
		}
		meta.CanonicalRoot = s.repo.CanonicalRoot
		meta.LastSeen = now
		meta.RunsSinceConsolidate = 0
		meta.LastConsolidatedAt = now
		meta.LeaseUntil = time.Time{}
		if err := putMeta(tx, meta); err != nil {
			return err
		}
		return s.bumpVersion(tx)
	})
}
