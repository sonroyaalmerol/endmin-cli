package memory

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/kv"
)

// DBName is the single file that holds every scope of persistent memory. It
// lives under the agent directory, never inside a project repository.
const DBName = "memory.db"

// Buckets of the one memory log.
const (
	bucketMeta         = "meta"
	bucketInstructions = "instructions"
	bucketRules        = "rules"
	bucketTopics       = "memory"
	bucketJournal      = "journal"

	userKey      = "user"
	scopeSep     = "/"
	versionKey   = "version"
	metaPrefix   = "repo/"
	indexSuffix  = "/index"
	topicPrefix  = "/topic/"
	journalPath  = "repo/"
	journalName  = "/pending"
	filePermBase = 0o600
	permDir      = 0o700
)

// IndexEntry is one line of the auto-learned memory index. It names a topic so
// the agent can pull the full entry with memory_read.
type IndexEntry struct {
	Slug  string `json:"slug"`
	Title string `json:"title"`
	Hook  string `json:"hook,omitempty"`
}

// Snapshot is one consistent read of everything the renderer needs. It is taken
// in a single View transaction so a concurrent consolidation can never make the
// injected block mix two versions of the store.
type Snapshot struct {
	UserRules    []Rule
	RepoRules    []Rule
	UserIndex    []IndexEntry
	RepoIndex    []IndexEntry
	JournalBytes int
	Version      uint64
}

// Store is the persistent memory of one agent directory, viewed through one
// repository identity. It is safe for concurrent use.
type Store struct {
	db   *kv.DB
	path string
	repo RepoIdentity
	now  func() time.Time

	mu  sync.Mutex
	ver uint64
	// consolMu serializes consolidation passes inside this process; the
	// RepoMeta lease covers the same guarantee across processes.
	consolMu sync.Mutex
	// snap is the last snapshot and the file it was read from: a tool call
	// asks for the rules every time, and they rarely change.
	snapMu   sync.Mutex
	snap     Snapshot
	snapFile os.FileInfo
}

// Open opens (and creates on first use) <agentDir>/memory.db. repo is the
// identity repo-scoped memory is addressed by; a zero identity is fine for a
// user-scope-only reader.
func Open(agentDir string, repo RepoIdentity) (*Store, error) {
	dir := strings.TrimSpace(agentDir)
	if dir == "" {
		return nil, errors.New("memory: the agent directory is required")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("memory: resolve %s: %w", dir, err)
	}
	if err := os.MkdirAll(abs, permDir); err != nil {
		return nil, fmt.Errorf("memory: create %s: %w", abs, err)
	}
	path := filepath.Join(abs, DBName)
	db, err := kv.Open(path)
	if err != nil {
		return nil, fmt.Errorf("memory: open %s: %w", path, err)
	}
	if err := fileio.RestrictPerm(path, filePermBase); err != nil {
		return nil, errors.Join(fmt.Errorf("memory: restrict %s: %w", path, err), db.Close())
	}
	store := &Store{db: db, path: path, repo: repo, now: time.Now}
	if err := store.dropRecentWork(); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	store.ver = store.readVersion()
	return store, nil
}

// dropRecentWork removes the topic that versions up to 0.5.1 filled with the
// first lines of run reports.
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

// Close releases the store's database handle.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Path is the single file the store owns.
func (s *Store) Path() string {
	if s == nil {
		return ""
	}
	return s.path
}

// Repo is the identity repo-scoped memory is addressed by.
func (s *Store) Repo() RepoIdentity {
	if s == nil {
		return RepoIdentity{}
	}
	return s.repo
}

// SetRepo swaps the repository identity, which is what a session does when it
// is opened against a different working tree.
func (s *Store) SetRepo(repo RepoIdentity) {
	if s == nil {
		return
	}
	s.repo = repo
}

// Version is a counter that advances on every write, so a caller can tell
// whether the memory it injected is still current.
func (s *Store) Version() uint64 {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ver
}

func (s *Store) readVersion() uint64 {
	var version uint64
	err := s.db.View(func(tx *kv.Tx) error {
		raw, ok := tx.Get(bucketMeta, versionKey)
		if !ok {
			return nil
		}
		parsed, err := strconv.ParseUint(string(raw), 10, 64)
		if err != nil {
			return nil
		}
		version = parsed
		return nil
	})
	if err != nil {
		return 0
	}
	return version
}

// bumpVersion advances the persisted counter inside tx and mirrors it in memory,
// so one write never costs a second transaction.
func (s *Store) bumpVersion(tx *kv.Tx) error {
	current := s.readVersionIn(tx)
	next := current + 1
	if err := tx.Put(bucketMeta, versionKey, []byte(strconv.FormatUint(next, 10))); err != nil {
		return err
	}
	s.mu.Lock()
	if next > s.ver {
		s.ver = next
	}
	s.mu.Unlock()
	return nil
}

func (s *Store) readVersionIn(tx *kv.Tx) uint64 {
	raw, ok := tx.Get(bucketMeta, versionKey)
	if !ok {
		return 0
	}
	version, err := strconv.ParseUint(string(raw), 10, 64)
	if err != nil {
		return 0
	}
	return version
}

func scopeKey(scope, repoID string) (string, error) {
	switch scope {
	case ScopeUser:
		return userKey, nil
	case ScopeRepo:
		if strings.TrimSpace(repoID) == "" {
			return "", ErrNoRepoID
		}
		return ScopeRepo + scopeSep + repoID, nil
	}
	return "", fmt.Errorf("%w: %q", ErrNoScope, scope)
}

func (s *Store) scopeKey(scope string) (string, error) {
	if s == nil {
		return "", errors.New("memory: no store")
	}
	return scopeKey(scope, s.repo.ID)
}

func ruleKey(prefix, name string) string {
	return prefix + scopeSep + name
}

func topicKey(prefix, slug string) string {
	return prefix + topicPrefix + slug
}

func indexKey(prefix string) string {
	return prefix + indexSuffix
}

// Instructions are standing instructions the user wrote. Those of the empty
// audience are for every model; an audience such as "workflow:ops" or
// "role:technician" narrows them to the sessions of one workflow type or the
// workers of one role.

// Audience prefixes.
const (
	AudienceWorkflow = "workflow:"
	AudienceRole     = "role:"
	audienceSep      = "#"
)

func audienceKey(key, audience string) string {
	if audience == "" {
		return key
	}
	return key + audienceSep + audience
}

// Instructions returns the curated instructions of one scope for every model.
func (s *Store) Instructions(scope string) (string, error) {
	return s.InstructionsFor(scope, "")
}

// InstructionsFor returns the curated instructions of one scope for one
// audience.
func (s *Store) InstructionsFor(scope, audience string) (string, error) {
	key, err := s.scopeKey(scope)
	if err != nil {
		return "", err
	}
	var text string
	err = s.db.View(func(tx *kv.Tx) error {
		raw, ok := tx.Get(bucketInstructions, audienceKey(key, audience))
		if ok {
			text = string(raw)
		}
		return nil
	})
	return text, err
}

// AllInstructions are the instructions of one scope by audience.
func (s *Store) AllInstructions(scope string) (map[string]string, error) {
	key, err := s.scopeKey(scope)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	err = s.db.View(func(tx *kv.Tx) error {
		if raw, ok := tx.Get(bucketInstructions, key); ok {
			out[""] = string(raw)
		}
		return tx.Scan(bucketInstructions, key+audienceSep, func(found string, value []byte) error {
			out[strings.TrimPrefix(found, key+audienceSep)] = string(value)
			return nil
		})
	})
	return out, err
}

// SetInstructions replaces the curated instructions of one scope for every
// model. An empty text deletes them.
func (s *Store) SetInstructions(scope, text string) error {
	return s.SetInstructionsFor(scope, "", text)
}

// SetInstructionsFor replaces the curated instructions of one scope for one
// audience. An empty text deletes them.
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
	key = audienceKey(key, audience)
	return s.db.Update(func(tx *kv.Tx) error {
		if strings.TrimSpace(text) == "" {
			if err := tx.Delete(bucketInstructions, key); err != nil {
				return err
			}
		} else if err := tx.Put(bucketInstructions, key, []byte(text)); err != nil {
			return err
		}
		return s.bumpVersion(tx)
	})
}

// trustKey is where the user's answer about the repository's own guidance is
// kept.
func (s *Store) trustKey() (string, error) {
	if s == nil || s.repo.ID == "" {
		return "", ErrNoRepoID
	}
	return "trust/" + s.repo.ID, nil
}

// RepoTrust says whether the user let the instructions and skills the
// repository itself holds reach the models, and whether they were asked.
func (s *Store) RepoTrust() (trusted, decided bool, err error) {
	key, err := s.trustKey()
	if err != nil {
		return false, false, err
	}
	err = s.db.View(func(tx *kv.Tx) error {
		raw, ok := tx.Get(bucketMeta, key)
		decided, trusted = ok, ok && string(raw) == "yes"
		return nil
	})
	return trusted, decided, err
}

// SetRepoTrust keeps the user's answer about the repository's own guidance.
func (s *Store) SetRepoTrust(trusted bool) error {
	key, err := s.trustKey()
	if err != nil {
		return err
	}
	answer := "no"
	if trusted {
		answer = "yes"
	}
	return s.db.Update(func(tx *kv.Tx) error {
		if err := tx.Put(bucketMeta, key, []byte(answer)); err != nil {
			return err
		}
		return s.bumpVersion(tx)
	})
}

// Rules returns the rules of one scope sorted by name.
func (s *Store) Rules(scope string) ([]Rule, error) {
	key, err := s.scopeKey(scope)
	if err != nil {
		return nil, err
	}
	var out []Rule
	err = s.db.View(func(tx *kv.Tx) error {
		return tx.Scan(bucketRules, key+scopeSep, func(_ string, value []byte) error {
			var rule Rule
			if err := json.Unmarshal(value, &rule); err != nil {
				return nil
			}
			out = append(out, rule)
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b Rule) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// SetRule stores one rule in a scope. The whole rule set, the index and the
// version move in a single transaction, so a reader never sees a rule without
// its index line.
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
	return s.db.Update(func(tx *kv.Tx) error {
		if err := s.checkRuleCaps(tx, key, normalized.Name); err != nil {
			return err
		}
		data, err := json.Marshal(normalized)
		if err != nil {
			return err
		}
		if err := tx.Put(bucketRules, ruleKey(key, normalized.Name), data); err != nil {
			return err
		}
		return s.bumpVersion(tx)
	})
}

// DeleteRule removes one rule from a scope.
func (s *Store) DeleteRule(scope, name string) error {
	key, err := s.scopeKey(scope)
	if err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("%w: a rule needs a name", ErrInvalid)
	}
	return s.db.Update(func(tx *kv.Tx) error {
		if err := tx.Delete(bucketRules, ruleKey(key, name)); err != nil {
			return err
		}
		return s.bumpVersion(tx)
	})
}

// checkRuleCaps enforces the per-scope rule count and total size, ignoring the
// rule being replaced.
func (s *Store) checkRuleCaps(tx *kv.Tx, prefix, replacing string) error {
	count := 0
	size := 0
	err := tx.Scan(bucketRules, prefix+scopeSep, func(key string, value []byte) error {
		if strings.TrimPrefix(key, prefix+scopeSep) == replacing {
			return nil
		}
		count++
		size += len(value)
		return nil
	})
	if err != nil {
		return err
	}
	if count+1 > MaxRules {
		return fmt.Errorf("%w: more than %d rules in one scope", ErrTooLarge, MaxRules)
	}
	if size > MaxRulesBytes {
		return fmt.Errorf("%w: the rules are larger than %d bytes", ErrTooLarge, MaxRulesBytes)
	}
	return nil
}

// Index returns the auto-learned index of one scope.
func (s *Store) Index(scope string) ([]IndexEntry, error) {
	key, err := s.scopeKey(scope)
	if err != nil {
		return nil, err
	}
	var out []IndexEntry
	err = s.db.View(func(tx *kv.Tx) error {
		out = readIndex(tx, key)
		return nil
	})
	return out, err
}

func readIndex(tx *kv.Tx, prefix string) []IndexEntry {
	raw, ok := tx.Get(bucketTopics, indexKey(prefix))
	if !ok {
		return nil
	}
	var entries []IndexEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil
	}
	return entries
}

// Topics returns the topic entries of one scope sorted by slug.
func (s *Store) Topics(scope string) ([]Topic, error) {
	key, err := s.scopeKey(scope)
	if err != nil {
		return nil, err
	}
	var out []Topic
	err = s.db.View(func(tx *kv.Tx) error {
		return tx.Scan(bucketTopics, key+topicPrefix, func(_ string, value []byte) error {
			var topic Topic
			if err := json.Unmarshal(value, &topic); err != nil {
				return nil
			}
			out = append(out, topic)
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b Topic) int { return strings.Compare(a.Slug, b.Slug) })
	return out, nil
}

// Topic reads one topic of a scope by slug.
func (s *Store) Topic(scope, slug string) (Topic, bool, error) {
	key, err := s.scopeKey(scope)
	if err != nil {
		return Topic{}, false, err
	}
	slug = Slug(slug)
	var (
		topic Topic
		found bool
	)
	err = s.db.View(func(tx *kv.Tx) error {
		raw, ok := tx.Get(bucketTopics, topicKey(key, slug))
		if !ok {
			return nil
		}
		found = json.Unmarshal(raw, &topic) == nil
		return nil
	})
	return topic, found, err
}

// SetTopic writes one topic and its index line in a single transaction.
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
	return s.db.Update(func(tx *kv.Tx) error {
		if err := s.checkTopicCaps(tx, key, normalized.Slug); err != nil {
			return err
		}
		data, err := json.Marshal(normalized)
		if err != nil {
			return err
		}
		if err := tx.Put(bucketTopics, topicKey(key, normalized.Slug), data); err != nil {
			return err
		}
		return s.putIndex(tx, key, upsertIndex(readIndex(tx, key), entryFor(normalized)))
	})
}

// DeleteTopic removes one topic and its index line.
func (s *Store) DeleteTopic(scope, slug string) error {
	key, err := s.scopeKey(scope)
	if err != nil {
		return err
	}
	slug = Slug(slug)
	if slug == "" {
		return fmt.Errorf("%w: a topic needs a slug", ErrInvalid)
	}
	return s.db.Update(func(tx *kv.Tx) error {
		if err := tx.Delete(bucketTopics, topicKey(key, slug)); err != nil {
			return err
		}
		return s.putIndex(tx, key, removeIndex(readIndex(tx, key), slug))
	})
}

// putIndex replaces the topic index of one scope and bumps the version in the
// same transaction as the topic write that produced it.
func (s *Store) putIndex(tx *kv.Tx, prefix string, entries []IndexEntry) error {
	if len(entries) == 0 {
		if err := tx.Delete(bucketTopics, indexKey(prefix)); err != nil {
			return err
		}
		return s.bumpVersion(tx)
	}
	text, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	if err := tx.Put(bucketTopics, indexKey(prefix), text); err != nil {
		return err
	}
	return s.bumpVersion(tx)
}

// checkTopicCaps enforces the per-scope topic count, ignoring the topic being
// replaced.
func (s *Store) checkTopicCaps(tx *kv.Tx, prefix, replacing string) error {
	count := 0
	err := tx.Scan(bucketTopics, prefix+topicPrefix, func(key string, _ []byte) error {
		if strings.TrimPrefix(key, prefix+topicPrefix) != replacing {
			count++
		}
		return nil
	})
	if err != nil {
		return err
	}
	if count+1 > MaxTopics {
		return fmt.Errorf("%w: more than %d topics in one scope", ErrTooLarge, MaxTopics)
	}
	return nil
}

func entryFor(topic Topic) IndexEntry {
	return IndexEntry{Slug: topic.Slug, Title: topic.Title, Hook: hookOf(topic.Content)}
}

// hookOf is the one-line summary shown in the index: the first non-empty line,
// stripped of Markdown decoration and clipped.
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

func upsertIndex(entries []IndexEntry, next IndexEntry) []IndexEntry {
	out := make([]IndexEntry, 0, len(entries)+1)
	for _, entry := range entries {
		if entry.Slug == next.Slug {
			continue
		}
		out = append(out, entry)
	}
	out = append(out, next)
	slices.SortFunc(out, func(a, b IndexEntry) int { return strings.Compare(a.Slug, b.Slug) })
	return out
}

func removeIndex(entries []IndexEntry, slug string) []IndexEntry {
	out := make([]IndexEntry, 0, len(entries))
	for _, entry := range entries {
		if entry.Slug == slug {
			continue
		}
		out = append(out, entry)
	}
	return out
}

// UpdateMeta read-modify-writes the repository record in one transaction.
func (s *Store) UpdateMeta(patch func(*RepoMeta)) (RepoMeta, error) {
	if s == nil {
		return RepoMeta{}, errors.New("memory: no store")
	}
	if strings.TrimSpace(s.repo.ID) == "" {
		return RepoMeta{}, ErrNoRepoID
	}
	var meta RepoMeta
	err := s.db.Update(func(tx *kv.Tx) error {
		current, ok := readMeta(tx, s.repo.ID)
		if !ok {
			current = RepoMeta{ID: s.repo.ID}
		}
		current.CanonicalRoot = s.repo.CanonicalRoot
		current.LastSeen = s.now().UTC()
		if patch != nil {
			patch(&current)
		}
		if err := putMeta(tx, current); err != nil {
			return err
		}
		meta = current
		return s.bumpVersion(tx)
	})
	return meta, err
}

// ReadMeta returns the record without touching it.
func (s *Store) ReadMeta() (RepoMeta, bool, error) {
	if s == nil {
		return RepoMeta{}, false, errors.New("memory: no store")
	}
	if strings.TrimSpace(s.repo.ID) == "" {
		return RepoMeta{}, false, ErrNoRepoID
	}
	var meta RepoMeta
	found := false
	err := s.db.View(func(tx *kv.Tx) error {
		meta, found = readMeta(tx, s.repo.ID)
		return nil
	})
	return meta, found, err
}

func readMeta(tx *kv.Tx, repoID string) (RepoMeta, bool) {
	raw, ok := tx.Get(bucketMeta, metaPrefix+repoID)
	if !ok {
		return RepoMeta{}, false
	}
	var meta RepoMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return RepoMeta{}, false
	}
	return meta, true
}

func putMeta(tx *kv.Tx, meta RepoMeta) error {
	data, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	return tx.Put(bucketMeta, metaPrefix+meta.ID, data)
}

// Observations returns the journal of pending observations for the repository.
func (s *Store) Observations() ([]Observation, error) {
	if s == nil {
		return nil, errors.New("memory: no store")
	}
	if strings.TrimSpace(s.repo.ID) == "" {
		return nil, ErrNoRepoID
	}
	var out []Observation
	err := s.db.View(func(tx *kv.Tx) error {
		out = readJournal(tx, s.repo.ID)
		return nil
	})
	return out, err
}

func readJournal(tx *kv.Tx, repoID string) []Observation {
	raw, ok := tx.Get(bucketJournal, journalPath+repoID+journalName)
	if !ok {
		return nil
	}
	var out []Observation
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

// AppendObservation adds one journal entry and bumps the consolidation counter
// in the same transaction, so a run never counts without being journalled.
func (s *Store) AppendObservation(obs Observation, countRun bool) error {
	if s == nil {
		return errors.New("memory: no store")
	}
	if strings.TrimSpace(s.repo.ID) == "" {
		return ErrNoRepoID
	}
	if obs.Timestamp.IsZero() {
		obs.Timestamp = s.now().UTC()
	}
	return s.db.Update(func(tx *kv.Tx) error {
		entries := append(readJournal(tx, s.repo.ID), obs)
		if err := s.putJournal(tx, entries); err != nil {
			return err
		}
		if countRun {
			current, ok := readMeta(tx, s.repo.ID)
			if !ok {
				current = RepoMeta{ID: s.repo.ID}
			}
			current.CanonicalRoot = s.repo.CanonicalRoot
			current.LastSeen = s.now().UTC()
			current.RunsSinceConsolidate++
			if err := putMeta(tx, current); err != nil {
				return err
			}
		}
		return s.bumpVersion(tx)
	})
}

// putJournal stores the entries, keeping the newest ones that still fit the
// journal cap. Memory grows by appending, so a full journal drops the oldest
// observation instead of failing the run that wants to record one.
func (s *Store) putJournal(tx *kv.Tx, entries []Observation) error {
	key := journalPath + s.repo.ID + journalName
	for len(entries) > 0 {
		data, err := json.Marshal(entries)
		if err != nil {
			return err
		}
		if len(data) <= MaxJournalBytes {
			return tx.Put(bucketJournal, key, data)
		}
		entries = entries[1:]
	}
	return tx.Delete(bucketJournal, key)
}

// SetJournal replaces the journal wholesale, which is what a consolidation pass
// does once it folded the observations into topics.
func (s *Store) SetJournal(entries []Observation) error {
	if s == nil {
		return errors.New("memory: no store")
	}
	if strings.TrimSpace(s.repo.ID) == "" {
		return ErrNoRepoID
	}
	return s.db.Update(func(tx *kv.Tx) error {
		if len(entries) == 0 {
			if err := tx.Delete(bucketJournal, journalPath+s.repo.ID+journalName); err != nil {
				return err
			}
			return s.bumpVersion(tx)
		}
		return s.putJournal(tx, entries)
	})
}

// Snapshot reads everything the renderer needs in one transaction. While the
// file is as it was, written by no process since, the last one is returned:
// its slices are shared and must not be changed.
func (s *Store) Snapshot() (Snapshot, error) {
	if s == nil {
		return Snapshot{}, errors.New("memory: no store")
	}
	info, statErr := os.Stat(s.path)
	s.snapMu.Lock()
	cached, file := s.snap, s.snapFile
	s.snapMu.Unlock()
	if statErr == nil && file != nil && os.SameFile(info, file) && info.Size() == file.Size() && info.ModTime().Equal(file.ModTime()) {
		return cached, nil
	}
	snap, err := s.readSnapshot()
	if err == nil && statErr == nil {
		s.snapMu.Lock()
		s.snap, s.snapFile = snap, info
		s.snapMu.Unlock()
	}
	return snap, err
}

func (s *Store) readSnapshot() (Snapshot, error) {
	var snap Snapshot
	err := s.db.View(func(tx *kv.Tx) error {
		if err := scanRules(tx, userKey, &snap.UserRules); err != nil {
			return err
		}
		snap.UserIndex = readIndex(tx, userKey)
		if s.repo.ID != "" {
			prefix := ScopeRepo + scopeSep + s.repo.ID
			if err := scanRules(tx, prefix, &snap.RepoRules); err != nil {
				return err
			}
			snap.RepoIndex = readIndex(tx, prefix)
			if raw, ok := tx.Get(bucketJournal, journalPath+s.repo.ID+journalName); ok {
				snap.JournalBytes = len(raw)
			}
		}
		snap.Version = s.readVersionIn(tx)
		return nil
	})
	if err == nil {
		s.mu.Lock()
		if snap.Version > s.ver {
			s.ver = snap.Version
		}
		s.mu.Unlock()
	}
	return snap, err
}

func scanRules(tx *kv.Tx, prefix string, out *[]Rule) error {
	if err := tx.Scan(bucketRules, prefix+scopeSep, func(_ string, value []byte) error {
		var rule Rule
		if err := json.Unmarshal(value, &rule); err != nil {
			// A record written by an older schema is skipped rather than
			// failing the whole snapshot.
			return nil
		}
		*out = append(*out, rule)
		return nil
	}); err != nil {
		return err
	}
	slices.SortFunc(*out, func(a, b Rule) int { return strings.Compare(a.Name, b.Name) })
	return nil
}

// Clear empties one scope's instructions, rules, topics and index. It never
// touches another scope, so clearing the repo memory keeps the user memory.
func (s *Store) Clear(scope string) error {
	key, err := s.scopeKey(scope)
	if err != nil {
		return err
	}
	return s.db.Update(func(tx *kv.Tx) error {
		if err := tx.Delete(bucketInstructions, key); err != nil {
			return err
		}
		var keys []string
		if err := tx.Scan(bucketInstructions, key+audienceSep, func(found string, _ []byte) error {
			keys = append(keys, found)
			return nil
		}); err != nil {
			return err
		}
		for _, found := range keys {
			if err := tx.Delete(bucketInstructions, found); err != nil {
				return err
			}
		}
		for _, scan := range []struct {
			bucket string
			prefix string
		}{
			{bucketRules, key + scopeSep},
			{bucketTopics, key + topicPrefix},
		} {
			keys = keys[:0]
			if err := tx.Scan(scan.bucket, scan.prefix, func(found string, _ []byte) error {
				keys = append(keys, found)
				return nil
			}); err != nil {
				return err
			}
			for _, found := range keys {
				if err := tx.Delete(scan.bucket, found); err != nil {
					return err
				}
			}
		}
		if err := tx.Delete(bucketTopics, indexKey(key)); err != nil {
			return err
		}
		return s.bumpVersion(tx)
	})
}
