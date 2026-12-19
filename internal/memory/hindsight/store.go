package hindsight

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

const (
	permFile = 0o600
	permDir  = 0o700
)

// Path is the rule file of one repository under the agent directory.
func Path(agentDir, repoID string) string {
	name := repoID
	if name == "" {
		name = "default"
	}
	return filepath.Join(agentDir, "hindsight", name+".json")
}

// Store is the rule file of one repository. It is not safe for concurrent use;
// the engine serializes access.
type Store struct {
	path     string
	rules    []Rule
	compiled map[string]*regexp.Regexp
	mod      time.Time
	now      func() time.Time
}

type storeFile struct {
	Rules []Rule `json:"rules"`
}

// Load reads a store from path. A missing file is an empty store.
func Load(path string) (*Store, error) {
	s := &Store{path: path, now: time.Now}
	if err := s.read(); err != nil {
		return nil, err
	}
	return s, nil
}

// read replaces the in-memory rules with the file contents and records its
// mtime. A missing file empties the store.
func (s *Store) read() error {
	info, err := os.Stat(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		s.rules = nil
		s.compiled = map[string]*regexp.Regexp{}
		s.mod = time.Time{}
		return nil
	}
	if err != nil {
		return fmt.Errorf("hindsight: stat %s: %w", s.path, err)
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return fmt.Errorf("hindsight: read %s: %w", s.path, err)
	}
	var file storeFile
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &file); err != nil {
			return fmt.Errorf("hindsight: parse %s: %w", s.path, err)
		}
	}
	s.rules = file.Rules
	s.compiled = make(map[string]*regexp.Regexp, len(s.rules))
	for i := range s.rules {
		re, err := regexp.Compile(s.rules[i].ArgPattern)
		if err != nil {
			// A pattern the user broke stays visible in the list but never matches.
			s.rules[i].Enabled = false
			continue
		}
		s.compiled[s.rules[i].ID] = re
	}
	s.mod = info.ModTime()
	return nil
}

// Save writes the rules atomically with owner-only permissions.
func (s *Store) Save() error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, permDir); err != nil {
		return fmt.Errorf("hindsight: create %s: %w", dir, err)
	}
	data, err := json.MarshalIndent(storeFile{Rules: s.rules}, "", "  ")
	if err != nil {
		return fmt.Errorf("hindsight: encode rules: %w", err)
	}
	if err := fileio.WriteAtomic(s.path, append(data, '\n'), permFile); err != nil {
		return fmt.Errorf("hindsight: write %s: %w", s.path, err)
	}
	if err := fileio.RestrictPerm(s.path, permFile); err != nil {
		return fmt.Errorf("hindsight: restrict %s: %w", s.path, err)
	}
	info, err := os.Stat(s.path)
	if err != nil {
		return fmt.Errorf("hindsight: stat %s: %w", s.path, err)
	}
	s.mod = info.ModTime()
	return nil
}

// Reload re-reads the file when another process changed it, so an edit made
// through the /hindsight command reaches a running engine.
func (s *Store) Reload() error {
	info, err := os.Stat(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		if s.mod.IsZero() {
			return nil
		}
		return s.read()
	}
	if err != nil {
		return fmt.Errorf("hindsight: stat %s: %w", s.path, err)
	}
	if info.ModTime().Equal(s.mod) {
		return nil
	}
	return s.read()
}

// Upsert adds a rule or folds it into the existing rule with the same ID.
// Auto-retire counters live in the store and are not reset by a new sighting.
func (s *Store) Upsert(r Rule) Rule {
	if r.ID == "" {
		r.ID = RuleID(r.Tool, r.ArgPattern, r.Signature)
	}
	seen := r.Seen
	if seen < 1 {
		seen = 1
	}
	now := s.now()
	if i := slices.IndexFunc(s.rules, func(existing Rule) bool { return existing.ID == r.ID }); i >= 0 {
		cur := &s.rules[i]
		cur.Seen += seen
		cur.UpdatedAt = now
		if r.Hint != "" {
			cur.Hint = r.Hint
		}
		return *cur
	}
	if r.Action == "" {
		r.Action = ActionWarn
	}
	r.Seen = seen
	r.UpdatedAt = now
	if re, err := regexp.Compile(r.ArgPattern); err != nil {
		r.Enabled = false
	} else {
		if s.compiled == nil {
			s.compiled = map[string]*regexp.Regexp{}
		}
		s.compiled[r.ID] = re
	}
	s.rules = append(s.rules, r)
	s.evict()
	return r
}

// evict drops the rules least recently updated down to maxRules.
func (s *Store) evict() {
	if len(s.rules) <= maxRules {
		return
	}
	slices.SortStableFunc(s.rules, func(a, b Rule) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	for _, dropped := range s.rules[maxRules:] {
		delete(s.compiled, dropped.ID)
	}
	s.rules = s.rules[:maxRules]
}

// Set enables, disables or changes the action of a rule and marks it as
// user-edited so auto-retire leaves it alone.
func (s *Store) Set(id string, enabled bool, action string) error {
	switch action {
	case "", ActionWarn, ActionRefuse:
	default:
		return fmt.Errorf("hindsight: bad action %q", action)
	}
	r := s.rule(id)
	if r == nil {
		return fmt.Errorf("hindsight: no rule %q", id)
	}
	if enabled {
		if _, ok := s.compiled[id]; !ok {
			re, err := regexp.Compile(r.ArgPattern)
			if err != nil {
				return fmt.Errorf("hindsight: rule %q has an invalid pattern: %w", id, err)
			}
			s.compiled[id] = re
		}
	}
	r.Enabled = enabled
	if action != "" {
		r.Action = action
	}
	r.UserSet = true
	r.UpdatedAt = s.now()
	return nil
}

// Delete removes a rule by ID.
func (s *Store) Delete(id string) error {
	i := slices.IndexFunc(s.rules, func(r Rule) bool { return r.ID == id })
	if i < 0 {
		return fmt.Errorf("hindsight: no rule %q", id)
	}
	s.rules = slices.Delete(s.rules, i, i+1)
	delete(s.compiled, id)
	return nil
}

// Rules returns a copy of the rules, most recently updated first.
func (s *Store) Rules() []Rule {
	out := slices.Clone(s.rules)
	slices.SortStableFunc(out, func(a, b Rule) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	return out
}

// rule returns a pointer to the stored rule with id so callers can update its
// counters in place.
func (s *Store) rule(id string) *Rule {
	i := slices.IndexFunc(s.rules, func(r Rule) bool { return r.ID == id })
	if i < 0 {
		return nil
	}
	return &s.rules[i]
}

// match reports whether arg matches the rule's compiled pattern.
func (s *Store) match(r *Rule, arg string) bool {
	re, ok := s.compiled[r.ID]
	if !ok {
		return false
	}
	return re.MatchString(arg)
}
