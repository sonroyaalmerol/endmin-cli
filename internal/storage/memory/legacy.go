package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/artifact"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/migrate"
)

const (
	legacyDBName       = "memory.db"
	legacyMeta         = "meta"
	legacyInstructions = "instructions"
	legacyRules        = "rules"
	legacyTopics       = "memory"
	legacyJournal      = "journal"
	legacyTopicPrefix  = "topic/"
	legacyJournalName  = "pending"
	legacyKeptPrefix   = "legacy/"

	countRows = `SELECT (SELECT COUNT(*) FROM memory_instructions) + (SELECT COUNT(*) FROM memory_rules)
		+ (SELECT COUNT(*) FROM memory_topics) + (SELECT COUNT(*) FROM memory_meta)`
)

func (s *Store) importLegacy(ctx context.Context, path string) error {
	artifacts := s.engine.Artifacts.Writer()
	_, err := migrate.MemoryDB(ctx, s.engine.DB, path, migrate.Destination[migrate.Entry]{
		Write: func(tx *sql.Tx, entry migrate.Entry) error { return s.importEntry(tx, artifacts, entry) },
		Count: func(tx *sql.Tx) (count int, err error) {
			err = tx.QueryRowContext(ctx, countRows).Scan(&count)
			return count, err
		},
	})
	if err != nil {
		return fmt.Errorf("memory: import %s: %w", path, err)
	}
	return nil
}

func splitLegacyKey(key string) (scope, rest string, ok bool) {
	if rest, ok := strings.CutPrefix(key, userKey+scopeSep); ok {
		return userKey, rest, true
	}
	tail, ok := strings.CutPrefix(key, ScopeRepo+scopeSep)
	if !ok {
		return "", "", false
	}
	id, rest, ok := strings.Cut(tail, scopeSep)
	return repoKey(id), rest, ok
}

func canHoldTopic(scope, slug string) bool {
	_, err := artifact.ParseURI(topicURI(scope, slug).String())
	return err == nil
}

func (s *Store) importEntry(tx *sql.Tx, artifacts *artifact.Writer, entry migrate.Entry) error {
	scope, rest, scoped := splitLegacyKey(entry.Key)
	switch entry.Bucket {
	case legacyMeta:
		var meta RepoMeta
		if !strings.HasPrefix(entry.Key, metaPrefix) || json.Unmarshal(entry.Value, &meta) == nil {
			return s.putMeta(tx, entry.Key, entry.Value)
		}
	case legacyInstructions:
		key, audience, _ := strings.Cut(entry.Key, audienceSep)
		return s.exec(tx, putInstructions, key, audience, string(entry.Value), s.now().Unix())
	case legacyRules:
		var rule Rule
		if scoped && json.Unmarshal(entry.Value, &rule) == nil {
			rule.Name = rest
			return s.writeRule(tx, scope, rule)
		}
	case legacyTopics:
		slug, isTopic := strings.CutPrefix(rest, legacyTopicPrefix)
		var topic Topic
		if isTopic && Slug(slug) == slug && canHoldTopic(scope, slug) && json.Unmarshal(entry.Value, &topic) == nil {
			topic.Slug = slug
			return s.writeTopic(tx, artifacts, scope, topic)
		}
	case legacyJournal:
		id, inRepo := strings.CutPrefix(scope, ScopeRepo+scopeSep)
		var journal []Observation
		if inRepo && rest == legacyJournalName && json.Unmarshal(entry.Value, &journal) == nil {
			return s.putMeta(tx, journalPrefix+id, entry.Value)
		}
	}
	return s.putMeta(tx, legacyKeptPrefix+entry.Bucket+scopeSep+entry.Key, entry.Value)
}
