package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/artifact"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/cold"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

const (
	userKey       = "user"
	scopeSep      = "/"
	versionKey    = "version"
	metaPrefix    = "repo/"
	trustPrefix   = "trust/"
	journalPrefix = "journal/"
	trustYes      = "yes"
	trustNo       = "no"

	topicRun   = "memory"
	topicStage = "topic"

	stateBucketPrefix = "agent-state/"
)

const (
	selectStateKeys  = `SELECT key FROM kv_state WHERE bucket = ? AND instr(key, ?) = 1 ORDER BY key`
	countOtherStates = `SELECT COUNT(*) FROM kv_state WHERE bucket = ? AND key != ?`
	putState         = `INSERT INTO kv_state (bucket, key, value, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(bucket, key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`
	deleteStates = `DELETE FROM kv_state WHERE bucket = ?`
)

const (
	selectInstructions = `SELECT audience, content FROM memory_instructions WHERE scope = ?`
	putInstructions    = `INSERT INTO memory_instructions (scope, audience, content, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(scope, audience) DO UPDATE SET content = excluded.content, updated_at = excluded.updated_at`
	deleteInstructions = `DELETE FROM memory_instructions WHERE scope = ? AND audience = ?`
	selectRules        = `SELECT name, category, globs, content, updated_at, provenance FROM memory_rules WHERE scope = ? ORDER BY name`
	putRule            = `INSERT INTO memory_rules (scope, name, category, globs, content, updated_at, provenance) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(scope, name) DO UPDATE SET category = excluded.category, globs = excluded.globs, content = excluded.content, updated_at = excluded.updated_at, provenance = excluded.provenance`
	deleteRule   = `DELETE FROM memory_rules WHERE scope = ? AND name = ?`
	selectTopics = `SELECT slug, title, kind, content, updated_at, provenance FROM memory_topics WHERE scope = ? ORDER BY slug`
	putTopic     = `INSERT INTO memory_topics (scope, slug, title, kind, content, updated_at, provenance) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(scope, slug) DO UPDATE SET title = excluded.title, kind = excluded.kind, content = excluded.content, updated_at = excluded.updated_at, provenance = excluded.provenance`
	selectTopic      = `SELECT slug, title, kind, content, updated_at, provenance FROM memory_topics WHERE scope = ? AND slug = ?`
	countOtherTopics = `SELECT COUNT(*) FROM memory_topics WHERE scope = ? AND slug != ?`
	deleteTopic      = `DELETE FROM memory_topics WHERE scope = ? AND slug = ?`
	selectMeta       = `SELECT value FROM memory_meta WHERE key = ?`
	putMetaRow       = `INSERT INTO memory_meta (key, value, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`
	deleteMeta  = `DELETE FROM memory_meta WHERE key = ?`
	bumpCounter = `INSERT INTO memory_meta (key, value, updated_at) VALUES (?, 1, ?)
		ON CONFLICT(key) DO UPDATE SET value = CAST(memory_meta.value AS INTEGER) + 1, updated_at = excluded.updated_at
		RETURNING value`
)

var errNoStore = errors.New("memory: no store")

type IndexEntry struct {
	Slug  string `json:"slug"`
	Title string `json:"title"`
	Hook  string `json:"hook,omitempty"`

	Provenance Provenance `json:"-"`
}

type Snapshot struct {
	UserRules    []Rule
	RepoRules    []Rule
	UserIndex    []IndexEntry
	RepoIndex    []IndexEntry
	JournalBytes int
	Version      uint64
}

type Store struct {
	engine *storage.Engine
	ctx    context.Context
	repo   RepoIdentity
	now    func() time.Time

	mu       sync.Mutex
	ver      uint64
	consolMu sync.Mutex
	snapMu   sync.Mutex
	snap     Snapshot
	snapRepo string
	snapped  bool
	embedder cold.Embedder
}

func Open(ctx context.Context, agentDir string, repo RepoIdentity) (*Store, error) {
	if ctx == nil {
		return nil, errors.New("memory: nil context")
	}
	dir := strings.TrimSpace(agentDir)
	if dir == "" {
		return nil, errors.New("memory: the agent directory is required")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("memory: resolve %s: %w", dir, err)
	}
	engine, err := storage.OpenEngine(ctx, abs)
	if err != nil {
		return nil, fmt.Errorf("memory: open %s: %w", abs, err)
	}
	store := &Store{engine: engine, ctx: context.WithoutCancel(ctx), repo: repo, now: time.Now}
	if err := store.importLegacy(ctx, filepath.Join(abs, legacyDBName)); err != nil {
		return nil, errors.Join(err, store.Close())
	}
	if err := store.dropRecentWork(); err != nil {
		return nil, errors.Join(err, store.Close())
	}
	if err := store.view(func(tx *sql.Tx) error {
		store.ver, err = store.readVersion(tx)
		return err
	}); err != nil {
		return nil, errors.Join(err, store.Close())
	}
	return store, nil
}

func (s *Store) dropRecentWork() error {
	if strings.TrimSpace(s.repo.ID) == "" {
		return nil
	}
	topic, found, err := s.Topic(ScopeRepo, "recent-work")
	if err != nil || !found || topic.Kind != TopicObserved || !strings.HasPrefix(topic.Content, "Observations from finished runs:") {
		return err
	}
	return s.DeleteTopic(ScopeRepo, topic.Slug)
}

func (s *Store) Close() error {
	if s == nil || s.engine == nil {
		return nil
	}
	return s.engine.Close()
}

func (s *Store) Path() string {
	if s == nil {
		return ""
	}
	return s.engine.DB.Path()
}

func (s *Store) Artifacts() *artifact.Store {
	if s == nil {
		return nil
	}
	return s.engine.Artifacts
}

func (s *Store) SetEmbedder(e cold.Embedder) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.embedder = e
}

func (s *Store) Recall() *cold.Recall {
	if s == nil || s.engine == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return cold.NewRecall(s.engine.DB, filepath.Dir(s.engine.DB.Path()), s.embedder)
}

func (s *Store) TopicScope(uri artifact.URI) (scope string, isTopic bool) {
	if uri.RunID != topicRun || uri.Stage != topicStage {
		return "", false
	}
	for _, candidate := range []string{ScopeUser, ScopeRepo} {
		if key, err := s.scopeKey(candidate); err == nil && topicURI(key, uri.Name).Scope == uri.Scope {
			return candidate, true
		}
	}
	return "", true
}

func (s *Store) stateBucket(scope string) (string, error) {
	key, err := s.scopeKey(scope)
	return stateBucketPrefix + key, err
}

func (s *Store) State(scope, key string) (value string, found bool, err error) {
	bucket, err := s.stateBucket(scope)
	if err != nil {
		return "", false, err
	}
	err = s.engine.DB.ViewTx(s.ctx, func(tx *tier1.Tx) error {
		var raw []byte
		raw, found, err = tx.Get(bucket, key)
		value = string(raw)
		return err
	})
	return value, found, err
}

func (s *Store) StateKeys(scope, prefix string) (keys []string, err error) {
	bucket, err := s.stateBucket(scope)
	if err != nil {
		return nil, err
	}
	err = s.view(func(tx *sql.Tx) error {
		keys = keys[:0]
		return s.rows(tx, func(rows *sql.Rows) error {
			var key string
			if err := rows.Scan(&key); err != nil {
				return err
			}
			keys = append(keys, key)
			return nil
		}, selectStateKeys, bucket, prefix)
	})
	return keys, err
}

func (s *Store) SetState(scope, key, value string) error {
	bucket, err := s.stateBucket(scope)
	if err != nil {
		return err
	}
	if key == "" {
		return fmt.Errorf("%w: a state value needs a key", ErrInvalid)
	}
	if len(key) > RuleNameMax {
		return fmt.Errorf("%w: the state key is longer than %d bytes", ErrTooLarge, RuleNameMax)
	}
	if len(value) > MaxTopicBytes {
		return fmt.Errorf("%w: state %q is larger than %d bytes", ErrTooLarge, key, MaxTopicBytes)
	}
	return s.update(func(tx *sql.Tx) error {
		var others int
		if err := tx.QueryRowContext(s.ctx, countOtherStates, bucket, key).Scan(&others); err != nil {
			return err
		}
		if others+1 > MaxTopics {
			return fmt.Errorf("%w: more than %d state values in one scope", ErrTooLarge, MaxTopics)
		}
		return s.exec(tx, putState, bucket, key, []byte(value), s.now().Unix())
	})
}

func (s *Store) DeleteState(scope, key string) error {
	bucket, err := s.stateBucket(scope)
	if err != nil {
		return err
	}
	return s.engine.DB.UpdateTx(s.ctx, func(tx *tier1.Tx) error {
		return tx.Delete(bucket, key)
	})
}

func (s *Store) Repo() RepoIdentity {
	if s == nil {
		return RepoIdentity{}
	}
	return s.repo
}

func (s *Store) SetRepo(repo RepoIdentity) {
	if s == nil {
		return
	}
	s.repo = repo
}

func (s *Store) Version() uint64 {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ver
}

func (s *Store) sawVersion(version uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if version > s.ver {
		s.ver = version
	}
}

func (s *Store) view(fn func(*sql.Tx) error) error {
	return s.engine.DB.View(s.ctx, fn)
}

func (s *Store) update(fn func(*sql.Tx) error) error {
	return s.engine.DB.Update(s.ctx, fn)
}

func (s *Store) change(fn func(*sql.Tx) error) error {
	var version uint64
	if err := s.update(func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(s.ctx, bumpCounter, versionKey, s.now().Unix()).Scan(&version); err != nil {
			return err
		}
		return fn(tx)
	}); err != nil {
		return err
	}
	s.sawVersion(version)
	return nil
}

func (s *Store) exec(tx *sql.Tx, query string, args ...any) error {
	_, err := tx.ExecContext(s.ctx, query, args...)
	return err
}

func (s *Store) rows(tx *sql.Tx, scan func(*sql.Rows) error, query string, args ...any) error {
	rows, err := tx.QueryContext(s.ctx, query, args...)
	if err != nil {
		return err
	}
	for rows.Next() {
		if err := scan(rows); err != nil {
			return errors.Join(err, rows.Close())
		}
	}
	return errors.Join(rows.Err(), rows.Close())
}

func (s *Store) getMeta(tx *sql.Tx, key string) ([]byte, bool, error) {
	var value []byte
	err := tx.QueryRowContext(s.ctx, selectMeta, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	return value, err == nil, err
}

func (s *Store) putMeta(tx *sql.Tx, key string, value []byte) error {
	return s.exec(tx, putMetaRow, key, value, s.now().Unix())
}

func (s *Store) readVersion(tx *sql.Tx) (uint64, error) {
	raw, found, err := s.getMeta(tx, versionKey)
	if err != nil || !found {
		return 0, err
	}
	version, err := strconv.ParseUint(string(raw), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("memory: the version counter: %w", err)
	}
	return version, nil
}

func scopeKey(scope, repoID string) (string, error) {
	switch scope {
	case ScopeUser:
		return userKey, nil
	case ScopeRepo:
		if strings.TrimSpace(repoID) == "" {
			return "", ErrNoRepoID
		}
		return repoKey(repoID), nil
	}
	return "", fmt.Errorf("%w: %q", ErrNoScope, scope)
}

func repoKey(repoID string) string {
	return ScopeRepo + scopeSep + repoID
}

func (s *Store) scopeKey(scope string) (string, error) {
	if s == nil {
		return "", errNoStore
	}
	return scopeKey(scope, s.repo.ID)
}

func (s *Store) requireRepo() error {
	if s == nil {
		return errNoStore
	}
	if strings.TrimSpace(s.repo.ID) == "" {
		return ErrNoRepoID
	}
	return nil
}

const (
	AudienceWorkflow = "workflow:"
	AudienceRole     = "role:"
	audienceSep      = "#"
)

func (s *Store) Instructions(scope string) (string, error) {
	return s.InstructionsFor(scope, "")
}

func (s *Store) InstructionsFor(scope, audience string) (string, error) {
	all, err := s.AllInstructions(scope)
	return all[audience], err
}

func (s *Store) AllInstructions(scope string) (map[string]string, error) {
	key, err := s.scopeKey(scope)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	err = s.view(func(tx *sql.Tx) error {
		return s.rows(tx, func(rows *sql.Rows) error {
			var audience, content string
			if err := rows.Scan(&audience, &content); err != nil {
				return err
			}
			out[audience] = content
			return nil
		}, selectInstructions, key)
	})
	return out, err
}

func (s *Store) SetInstructions(scope, text string) error {
	return s.SetInstructionsFor(scope, "", text)
}

func (s *Store) SetInstructionsFor(scope, audience, text string) error {
	key, err := s.scopeKey(scope)
	if err != nil {
		return err
	}
	if strings.Contains(audience, audienceSep) {
		return fmt.Errorf("%w: audience %q", ErrInvalid, audience)
	}
	if len(text) > MaxInstructionsBytes {
		return fmt.Errorf("%w: instructions are larger than %d bytes", ErrTooLarge, MaxInstructionsBytes)
	}
	return s.change(func(tx *sql.Tx) error {
		if strings.TrimSpace(text) == "" {
			return s.exec(tx, deleteInstructions, key, audience)
		}
		return s.exec(tx, putInstructions, key, audience, text, s.now().Unix())
	})
}

func (s *Store) trustKey() (string, error) {
	if s == nil || s.repo.ID == "" {
		return "", ErrNoRepoID
	}
	return trustPrefix + s.repo.ID, nil
}

func (s *Store) RepoTrust() (trusted, decided bool, err error) {
	key, err := s.trustKey()
	if err != nil {
		return false, false, err
	}
	err = s.view(func(tx *sql.Tx) error {
		raw, found, err := s.getMeta(tx, key)
		decided, trusted = found, found && string(raw) == trustYes
		return err
	})
	return trusted, decided, err
}

func (s *Store) SetRepoTrust(trusted bool) error {
	key, err := s.trustKey()
	if err != nil {
		return err
	}
	answer := trustNo
	if trusted {
		answer = trustYes
	}
	return s.change(func(tx *sql.Tx) error {
		return s.putMeta(tx, key, []byte(answer))
	})
}

func stamp(at time.Time) int64 {
	if at.IsZero() {
		return 0
	}
	return at.UnixNano()
}

func unstamp(nanos int64) time.Time {
	if nanos == 0 {
		return time.Time{}
	}
	return time.Unix(0, nanos).UTC()
}

func (s *Store) readRules(tx *sql.Tx, key string) ([]Rule, error) {
	var out []Rule
	err := s.rows(tx, func(rows *sql.Rows) error {
		var rule Rule
		var globs, provenance string
		var updated int64
		if err := rows.Scan(&rule.Name, &rule.Category, &globs, &rule.Content, &updated, &provenance); err != nil {
			return err
		}
		if err := rule.Provenance.decode(provenance); err != nil {
			return fmt.Errorf("memory: the provenance of rule %q: %w", rule.Name, err)
		}
		if globs != "" {
			if err := json.Unmarshal([]byte(globs), &rule.Globs); err != nil {
				return fmt.Errorf("memory: the globs of rule %q: %w", rule.Name, err)
			}
		}
		rule.UpdatedAt = unstamp(updated)
		out = append(out, rule)
		return nil
	}, selectRules, key)
	return out, err
}

func (s *Store) writeRule(tx *sql.Tx, key string, rule Rule) error {
	var globs []byte
	if len(rule.Globs) > 0 {
		var err error
		if globs, err = json.Marshal(rule.Globs); err != nil {
			return err
		}
	}
	provenance, err := rule.Provenance.encode()
	if err != nil {
		return err
	}
	return s.exec(tx, putRule, key, rule.Name, rule.Category, string(globs), rule.Content, stamp(rule.UpdatedAt), provenance)
}

func (s *Store) Rules(scope string) ([]Rule, error) {
	key, err := s.scopeKey(scope)
	if err != nil {
		return nil, err
	}
	var out []Rule
	err = s.view(func(tx *sql.Tx) error {
		out, err = s.readRules(tx, key)
		return err
	})
	if scope == ScopeRepo {
		for i := range out {
			out[i].Stale = s.Stale(out[i].Provenance)
		}
	}
	return out, err
}

func (s *Store) SetRule(scope string, rule Rule) error {
	key, err := s.scopeKey(scope)
	if err != nil {
		return err
	}
	normalized, err := normalizeRule(rule)
	if err != nil {
		return err
	}
	normalized.UpdatedAt = s.now().UTC()
	if err := s.verify(scope, &normalized.Provenance, normalized.UpdatedAt); err != nil {
		return err
	}
	return s.change(func(tx *sql.Tx) error {
		if err := s.checkRuleCaps(tx, key, normalized.Name); err != nil {
			return err
		}
		return s.writeRule(tx, key, normalized)
	})
}

func (s *Store) DeleteRule(scope, name string) error {
	key, err := s.scopeKey(scope)
	if err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("%w: a rule needs a name", ErrInvalid)
	}
	return s.change(func(tx *sql.Tx) error {
		return s.exec(tx, deleteRule, key, name)
	})
}

func (s *Store) checkRuleCaps(tx *sql.Tx, key, replacing string) error {
	rules, err := s.readRules(tx, key)
	if err != nil {
		return err
	}
	count, size := 0, 0
	for _, rule := range rules {
		if rule.Name == replacing {
			continue
		}
		data, err := json.Marshal(rule)
		if err != nil {
			return err
		}
		count++
		size += len(data)
	}
	if count+1 > MaxRules {
		return fmt.Errorf("%w: more than %d rules in one scope", ErrTooLarge, MaxRules)
	}
	if size > MaxRulesBytes {
		return fmt.Errorf("%w: the rules are larger than %d bytes", ErrTooLarge, MaxRulesBytes)
	}
	return nil
}

func topicURI(key, slug string) artifact.URI {
	return artifact.URI{Scope: strings.ReplaceAll(key, scopeSep, "-"), RunID: topicRun, Stage: topicStage, Name: slug}
}

func (s *Store) readTopics(tx *sql.Tx, key string) ([]Topic, error) {
	var out []Topic
	err := s.rows(tx, appendTopic(&out), selectTopics, key)
	return out, err
}

func appendTopic(out *[]Topic) func(*sql.Rows) error {
	return func(rows *sql.Rows) error {
		var topic Topic
		var updated int64
		var provenance string
		if err := rows.Scan(&topic.Slug, &topic.Title, &topic.Kind, &topic.Content, &updated, &provenance); err != nil {
			return err
		}
		if err := topic.Provenance.decode(provenance); err != nil {
			return fmt.Errorf("memory: the provenance of topic %q: %w", topic.Slug, err)
		}
		topic.UpdatedAt = unstamp(updated)
		*out = append(*out, topic)
		return nil
	}
}

func (s *Store) writeTopic(tx *sql.Tx, artifacts *artifact.Writer, key string, topic Topic) error {
	provenance, err := topic.Provenance.encode()
	if err != nil {
		return err
	}
	if err := s.exec(tx, putTopic, key, topic.Slug, topic.Title, topic.Kind, topic.Content, stamp(topic.UpdatedAt), provenance); err != nil {
		return err
	}
	return artifacts.PutIn(s.ctx, tx, topicURI(key, topic.Slug), []byte(topic.Content))
}

func (s *Store) removeTopic(tx *sql.Tx, key, slug string) error {
	if err := s.exec(tx, deleteTopic, key, slug); err != nil {
		return err
	}
	return s.engine.Artifacts.RemoveIn(s.ctx, tx, topicURI(key, slug))
}

func indexOf(topics []Topic) []IndexEntry {
	var entries []IndexEntry
	for _, topic := range topics {
		entries = append(entries, entryFor(topic))
	}
	return entries
}

func (s *Store) Index(scope string) ([]IndexEntry, error) {
	topics, err := s.Topics(scope)
	return indexOf(topics), err
}

func (s *Store) Topics(scope string) ([]Topic, error) {
	key, err := s.scopeKey(scope)
	if err != nil {
		return nil, err
	}
	var out []Topic
	err = s.view(func(tx *sql.Tx) error {
		out, err = s.readTopics(tx, key)
		return err
	})
	if scope == ScopeRepo {
		for i := range out {
			out[i].Stale = s.Stale(out[i].Provenance)
		}
	}
	return out, err
}

func (s *Store) TopicURI(scope, slug string) (artifact.URI, error) {
	key, err := s.scopeKey(scope)
	return topicURI(key, slug), err
}

func (s *Store) Topic(scope, slug string) (Topic, bool, error) {
	key, err := s.scopeKey(scope)
	if err != nil {
		return Topic{}, false, err
	}
	var found []Topic
	err = s.view(func(tx *sql.Tx) error {
		return s.rows(tx, appendTopic(&found), selectTopic, key, Slug(slug))
	})
	if err != nil || len(found) == 0 {
		return Topic{}, false, err
	}
	found[0].Stale = scope == ScopeRepo && s.Stale(found[0].Provenance)
	return found[0], true, nil
}

func (s *Store) SetTopic(scope string, topic Topic) error {
	key, err := s.scopeKey(scope)
	if err != nil {
		return err
	}
	normalized, err := normalizeTopic(topic)
	if err != nil {
		return err
	}
	normalized.UpdatedAt = s.now().UTC()
	if err := s.verify(scope, &normalized.Provenance, normalized.UpdatedAt); err != nil {
		return err
	}
	artifacts := s.engine.Artifacts.Writer()
	return s.change(func(tx *sql.Tx) error {
		if err := s.checkTopicCaps(tx, key, normalized.Slug); err != nil {
			return err
		}
		return s.writeTopic(tx, artifacts, key, normalized)
	})
}

func (s *Store) DeleteTopic(scope, slug string) error {
	key, err := s.scopeKey(scope)
	if err != nil {
		return err
	}
	slug = Slug(slug)
	if slug == "" {
		return fmt.Errorf("%w: a topic needs a slug", ErrInvalid)
	}
	return s.change(func(tx *sql.Tx) error {
		return s.removeTopic(tx, key, slug)
	})
}

func (s *Store) checkTopicCaps(tx *sql.Tx, key, replacing string) error {
	var others int
	if err := tx.QueryRowContext(s.ctx, countOtherTopics, key, replacing).Scan(&others); err != nil {
		return err
	}
	if others+1 > MaxTopics {
		return fmt.Errorf("%w: more than %d topics in one scope", ErrTooLarge, MaxTopics)
	}
	return nil
}

func entryFor(topic Topic) IndexEntry {
	return IndexEntry{Slug: topic.Slug, Title: topic.Title, Hook: hookOf(topic.Content), Provenance: topic.Provenance}
}

func hookOf(content string) string {
	for line := range strings.SplitSeq(content, "\n") {
		trimmed := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#->*"))
		if trimmed == "" {
			continue
		}
		return base.Head(trimmed, 140)
	}
	return ""
}

func (s *Store) readMeta(tx *sql.Tx, repoID string) (RepoMeta, bool, error) {
	raw, found, err := s.getMeta(tx, metaPrefix+repoID)
	if err != nil || !found {
		return RepoMeta{}, false, err
	}
	var meta RepoMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return RepoMeta{}, false, fmt.Errorf("memory: the record of repository %s: %w", repoID, err)
	}
	return meta, true, nil
}

func (s *Store) writeMeta(tx *sql.Tx, meta RepoMeta) error {
	data, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	return s.putMeta(tx, metaPrefix+meta.ID, data)
}

func (s *Store) patchMeta(tx *sql.Tx, patch func(*RepoMeta)) (RepoMeta, error) {
	meta, found, err := s.readMeta(tx, s.repo.ID)
	if err != nil {
		return RepoMeta{}, err
	}
	if !found {
		meta = RepoMeta{ID: s.repo.ID}
	}
	meta.CanonicalRoot = s.repo.CanonicalRoot
	meta.LastSeen = s.now().UTC()
	if patch != nil {
		patch(&meta)
	}
	return meta, s.writeMeta(tx, meta)
}

func (s *Store) UpdateMeta(patch func(*RepoMeta)) (RepoMeta, error) {
	if err := s.requireRepo(); err != nil {
		return RepoMeta{}, err
	}
	var meta RepoMeta
	err := s.change(func(tx *sql.Tx) (err error) {
		meta, err = s.patchMeta(tx, patch)
		return err
	})
	return meta, err
}

func (s *Store) ReadMeta() (RepoMeta, bool, error) {
	if err := s.requireRepo(); err != nil {
		return RepoMeta{}, false, err
	}
	var meta RepoMeta
	found := false
	err := s.view(func(tx *sql.Tx) (err error) {
		meta, found, err = s.readMeta(tx, s.repo.ID)
		return err
	})
	return meta, found, err
}

func (s *Store) readJournal(tx *sql.Tx, repoID string) ([]Observation, int, error) {
	raw, found, err := s.getMeta(tx, journalPrefix+repoID)
	if err != nil || !found {
		return nil, 0, err
	}
	var out []Observation
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, 0, fmt.Errorf("memory: the journal of repository %s: %w", repoID, err)
	}
	return out, len(raw), nil
}

func (s *Store) Observations() ([]Observation, error) {
	if err := s.requireRepo(); err != nil {
		return nil, err
	}
	var out []Observation
	err := s.view(func(tx *sql.Tx) (err error) {
		out, _, err = s.readJournal(tx, s.repo.ID)
		return err
	})
	return out, err
}

func (s *Store) AppendObservation(obs Observation, countRun bool) error {
	if err := s.requireRepo(); err != nil {
		return err
	}
	if obs.Timestamp.IsZero() {
		obs.Timestamp = s.now().UTC()
	}
	return s.change(func(tx *sql.Tx) error {
		entries, _, err := s.readJournal(tx, s.repo.ID)
		if err != nil {
			return err
		}
		if err := s.putJournal(tx, append(entries, obs)); err != nil {
			return err
		}
		if !countRun {
			return nil
		}
		_, err = s.patchMeta(tx, func(meta *RepoMeta) { meta.RunsSinceConsolidate++ })
		return err
	})
}

func (s *Store) putJournal(tx *sql.Tx, entries []Observation) error {
	key := journalPrefix + s.repo.ID
	for len(entries) > 0 {
		data, err := json.Marshal(entries)
		if err != nil {
			return err
		}
		if len(data) <= MaxJournalBytes {
			return s.putMeta(tx, key, data)
		}
		entries = entries[1:]
	}
	return s.exec(tx, deleteMeta, key)
}

func (s *Store) SetJournal(entries []Observation) error {
	if err := s.requireRepo(); err != nil {
		return err
	}
	return s.change(func(tx *sql.Tx) error {
		return s.putJournal(tx, entries)
	})
}

func (s *Store) Snapshot() (Snapshot, error) {
	if s == nil {
		return Snapshot{}, errNoStore
	}
	s.snapMu.Lock()
	defer s.snapMu.Unlock()
	err := s.view(func(tx *sql.Tx) error {
		version, err := s.readVersion(tx)
		if err != nil || s.snapped && s.snap.Version == version && s.snapRepo == s.repo.ID {
			return err
		}
		snap, err := s.readSnapshot(tx, version)
		if err != nil {
			return err
		}
		s.snap, s.snapRepo, s.snapped = snap, s.repo.ID, true
		return nil
	})
	if err != nil {
		return Snapshot{}, err
	}
	s.sawVersion(s.snap.Version)
	return s.snap, nil
}

func (s *Store) readSnapshot(tx *sql.Tx, version uint64) (Snapshot, error) {
	snap := Snapshot{Version: version}
	var err error
	if snap.UserRules, err = s.readRules(tx, userKey); err != nil {
		return Snapshot{}, err
	}
	topics, err := s.readTopics(tx, userKey)
	if err != nil {
		return Snapshot{}, err
	}
	snap.UserIndex = indexOf(topics)
	if s.repo.ID == "" {
		return snap, nil
	}
	key := repoKey(s.repo.ID)
	if snap.RepoRules, err = s.readRules(tx, key); err != nil {
		return Snapshot{}, err
	}
	if topics, err = s.readTopics(tx, key); err != nil {
		return Snapshot{}, err
	}
	snap.RepoIndex = indexOf(topics)
	_, snap.JournalBytes, err = s.readJournal(tx, s.repo.ID)
	return snap, err
}

func (s *Store) Clear(scope string) error {
	key, err := s.scopeKey(scope)
	if err != nil {
		return err
	}
	return s.change(func(tx *sql.Tx) error {
		topics, err := s.readTopics(tx, key)
		if err != nil {
			return err
		}
		for _, topic := range topics {
			if err := s.removeTopic(tx, key, topic.Slug); err != nil {
				return err
			}
		}
		if err := s.exec(tx, deleteStates, stateBucketPrefix+key); err != nil {
			return err
		}
		if err := s.exec(tx, `DELETE FROM memory_instructions WHERE scope = ?`, key); err != nil {
			return err
		}
		return s.exec(tx, `DELETE FROM memory_rules WHERE scope = ?`, key)
	})
}
