package memory

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

const (
	ScopeUser = "user"
	ScopeRepo = "repo"
)

const (
	BudgetMain   = 24 << 10
	BudgetWorker = 8 << 10

	RulesBudget = 8 << 10
	IndexBudget = 8 << 10

	MaxInstructionsBytes = 16 << 10
	MaxRulesBytes        = 16 << 10
	MaxRuleContentBytes  = 4 << 10
	MaxIndexBytes        = 25 << 10
	MaxIndexLines        = 200
	MaxTopics            = 64
	MaxTopicBytes        = 32 << 10
	MaxJournalBytes      = 32 << 10

	MaxRules    = 64
	RuleNameMax = 64
)

const (
	TopicCurated  = "curated"
	TopicObserved = "observed"
)

var (
	ErrTooLarge = errors.New("memory: the value exceeds the store cap")
	ErrNoScope  = errors.New("memory: scope must be user or repo")
	ErrNoRepoID = errors.New("memory: repo memory needs a repository id")
	ErrInvalid  = errors.New("memory: invalid record")
)

type RepoIdentity struct {
	ID            string `json:"id"`
	CanonicalRoot string `json:"root"`
	IsGit         bool   `json:"git"`
}

type RepoMeta struct {
	ID                   string    `json:"id"`
	CanonicalRoot        string    `json:"root"`
	LastSeen             time.Time `json:"lastSeen"`
	RunsSinceConsolidate int       `json:"runsSinceConsolidate,omitempty"`
	LastConsolidatedAt   time.Time `json:"lastConsolidatedAt,omitempty"`
	LeaseUntil           time.Time `json:"leaseUntil,omitempty"`
}

func (m RepoMeta) Due(now time.Time, minRuns int, minAge time.Duration) bool {
	if m.RunsSinceConsolidate < minRuns {
		return false
	}
	if m.LastConsolidatedAt.IsZero() {
		return true
	}
	return !now.Before(m.LastConsolidatedAt.Add(minAge))
}

func (m RepoMeta) Leased(now time.Time) bool {
	return !m.LeaseUntil.IsZero() && now.Before(m.LeaseUntil)
}

type Rule struct {
	Name      string    `json:"name"`
	Category  string    `json:"category,omitempty"`
	Globs     []string  `json:"globs,omitempty"`
	Content   string    `json:"content"`
	UpdatedAt time.Time `json:"updatedAt,omitempty"`
	Provenance
}

var Categories = []Category{
	{"code", "Code", "How code is to be written: style, structure, languages, libraries, performance, tests."},
	{"design", "Design", "What looks and feels right: layout, colour, spacing, type, wording, how an interface behaves."},
	{"workflow", "Ways of working", "How to work with the user: commits, branches, releases, reviews, reports, how to talk to them, what to ask first."},
	{"systems", "Systems and setup", "Facts about machines, hosts, clusters, accounts and tools: what runs where and how it is managed."},
	{"decisions", "Decisions", "What was decided about a product or its architecture and binds later work."},
}

type Category struct{ Name, Title, About string }

func KnownCategory(name string) bool {
	return slices.ContainsFunc(Categories, func(c Category) bool { return c.Name == name })
}

type Topic struct {
	Slug      string    `json:"slug"`
	Title     string    `json:"title"`
	Kind      string    `json:"kind,omitempty"`
	Content   string    `json:"content"`
	UpdatedAt time.Time `json:"updatedAt,omitempty"`
	Provenance
}

type Observation struct {
	RunID     string    `json:"runId,omitempty"`
	Stage     string    `json:"stage,omitempty"`
	Summary   string    `json:"summary"`
	Paths     []string  `json:"paths,omitempty"`
	Timestamp time.Time `json:"timestamp,omitempty"`
}

func normalizeRule(rule Rule) (Rule, error) {
	rule.Name = strings.TrimSpace(rule.Name)
	if rule.Name == "" {
		return Rule{}, fmt.Errorf("%w: a rule needs a name", ErrInvalid)
	}
	if len(rule.Name) > RuleNameMax {
		return Rule{}, fmt.Errorf("%w: the rule name is longer than %d bytes", ErrTooLarge, RuleNameMax)
	}
	if len(rule.Content) > MaxRuleContentBytes {
		return Rule{}, fmt.Errorf("%w: rule %q is larger than %d bytes", ErrTooLarge, rule.Name, MaxRuleContentBytes)
	}
	if rule.Category != "" && !KnownCategory(rule.Category) {
		return Rule{}, fmt.Errorf("%w: %q is no category", ErrInvalid, rule.Category)
	}
	globs := make([]string, 0, len(rule.Globs))
	for _, glob := range rule.Globs {
		if trimmed := strings.TrimSpace(glob); trimmed != "" {
			globs = append(globs, trimmed)
		}
	}
	rule.Globs = globs
	var err error
	rule.Provenance, err = normalizeProvenance(rule.Provenance)
	return rule, err
}

func normalizeTopic(topic Topic) (Topic, error) {
	topic.Slug = Slug(topic.Slug)
	if topic.Slug == "" {
		return Topic{}, fmt.Errorf("%w: a topic needs a slug", ErrInvalid)
	}
	if len(topic.Slug) > RuleNameMax {
		return Topic{}, fmt.Errorf("%w: the topic slug is longer than %d bytes", ErrTooLarge, RuleNameMax)
	}
	if len(topic.Content) > MaxTopicBytes {
		return Topic{}, fmt.Errorf("%w: topic %q is larger than %d bytes", ErrTooLarge, topic.Slug, MaxTopicBytes)
	}
	if title := strings.TrimSpace(topic.Title); title != "" {
		topic.Title = base.Head(title, 120)
	} else {
		topic.Title = topic.Slug
	}
	if topic.Kind == "" {
		topic.Kind = TopicCurated
	}
	var err error
	topic.Provenance, err = normalizeProvenance(topic.Provenance)
	return topic, err
}

func Slug(name string) string {
	out := make([]byte, 0, len(name))
	dash := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			out = append(out, byte(r))
			dash = false
		case r == '-' || r == '_' || r == ' ' || r == '/' || r == '.':
			if !dash && len(out) > 0 {
				out = append(out, '-')
				dash = true
			}
		}
	}
	return strings.Trim(string(out), "-")
}
