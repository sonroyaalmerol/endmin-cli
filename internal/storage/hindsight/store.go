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

func Path(agentDir, repoID string) string {
	name := repoID
	if name == "" {
		name = "default"
	}
	return filepath.Join(agentDir, "hindsight", name+".json")
}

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

func Load(path string) (*Store, error) {
	s := &Store{path: path, now: time.Now}
	if err := s.read(); err != nil {
		return nil, err
	}
	return s, nil
}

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
			s.rules[i].Enabled = false
			continue
		}
		s.compiled[s.rules[i].ID] = re
	}
	s.mod = info.ModTime()
	return nil
}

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

func (s *Store) Delete(id string) error {
	i := slices.IndexFunc(s.rules, func(r Rule) bool { return r.ID == id })
	if i < 0 {
		return fmt.Errorf("hindsight: no rule %q", id)
	}
	s.rules = slices.Delete(s.rules, i, i+1)
	delete(s.compiled, id)
	return nil
}

func (s *Store) Rules() []Rule {
	out := slices.Clone(s.rules)
	slices.SortStableFunc(out, func(a, b Rule) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	return out
}

func (s *Store) rule(id string) *Rule {
	i := slices.IndexFunc(s.rules, func(r Rule) bool { return r.ID == id })
	if i < 0 {
		return nil
	}
	return &s.rules[i]
}

func (s *Store) match(r *Rule, arg string) bool {
	re, ok := s.compiled[r.ID]
	if !ok {
		return false
	}
	return re.MatchString(arg)
}
