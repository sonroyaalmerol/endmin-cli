// Package memory stores Endmin's persistent user-level and repo-level memory.
//
// It follows Claude Code's persistent memory model: curated instructions and
// rules, an auto-learned memory index with topic entries, a journal of run
// observations that a background consolidator folds into topics, and a renderer
// whose output is injected into the system prompt so compaction cannot drop it.
//
// Two divergences are deliberate and must not be relaxed:
//
//  1. Nothing is ever written inside the project repository. The only file this
//     package owns is <agentDir>/memory.db, which lives outside every repo.
//  2. There is no file per topic or per rule. Every scope shares one base.DB
//     log, so writes are sequential appends — which is what a machine with an
//     HDD and very weak random IOPS can actually sustain.
package memory

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Scopes. User memory applies to every repository; repo memory is keyed by the
// canonical repository identity, so a worktree and its main checkout share it.
const (
	ScopeUser = "user"
	ScopeRepo = "repo"
)

// Injection budgets and store caps. Every cap keeps either the injected block
// or one stored value bounded no matter how long a repository lives.
const (
	// BudgetMain is the whole <persistent-memory> block for the orchestrating
	// session; BudgetWorker is the read-only slice a worker receives.
	BudgetMain   = 24 << 10
	BudgetWorker = 8 << 10

	RulesBudget = 8 << 10 // matching rules inside the block
	IndexBudget = 8 << 10 // auto-learned index lines inside the block

	MaxInstructionsBytes = 16 << 10 // 16 KiB instructions per scope
	MaxRulesBytes        = 16 << 10 // 16 KiB rule content per scope
	MaxRuleContentBytes  = 4 << 10  // 4 KiB per rule
	MaxIndexBytes        = 25 << 10 // 25 KiB index per scope
	MaxIndexLines        = 200      // index lines per scope
	MaxTopics            = 64       // topics per scope
	MaxTopicBytes        = 32 << 10 // 32 KiB per topic
	MaxJournalBytes      = 32 << 10 // 32 KiB pending observations per repo

	// MaxRules is the rule count per scope; RuleNameMax bounds a rule name.
	MaxRules    = 64
	RuleNameMax = 64
)

// Kind values for a Topic. Curated topics come from the operator or from
// consolidation; observed topics were promoted from the journal untouched.
const (
	TopicCurated  = "curated"
	TopicObserved = "observed"
)

var (
	// ErrTooLarge marks a write that would break one of the caps above.
	ErrTooLarge = errors.New("memory: the value exceeds the store cap")
	// ErrNoScope marks an unknown or empty scope.
	ErrNoScope = errors.New("memory: scope must be user or repo")
	// ErrNoRepoID marks repo-scoped access without a repository identity.
	ErrNoRepoID = errors.New("memory: repo memory needs a repository id")
	// ErrInvalid marks a malformed record.
	ErrInvalid = errors.New("memory: invalid record")
)

// RepoIdentity is the canonical identity of a working tree. ID is a stable
// short hash of the git common directory, so every worktree of one repository
// resolves to the same memory.
type RepoIdentity struct {
	ID            string `json:"id"`
	CanonicalRoot string `json:"root"`
	IsGit         bool   `json:"git"`
}

// RepoMeta is the per-repository bookkeeping record. RunsSinceConsolidate and
// LastConsolidatedAt drive the consolidation cadence, and LeaseUntil keeps two
// sessions from consolidating the same repository at once.
type RepoMeta struct {
	ID                   string    `json:"id"`
	CanonicalRoot        string    `json:"root"`
	LastSeen             time.Time `json:"lastSeen"`
	RunsSinceConsolidate int       `json:"runsSinceConsolidate,omitempty"`
	LastConsolidatedAt   time.Time `json:"lastConsolidatedAt,omitempty"`
	LeaseUntil           time.Time `json:"leaseUntil,omitempty"`
}

// Due reports whether the repository is due for background consolidation: at
// least minRuns finished runs and at least minAge since the last pass.
func (m RepoMeta) Due(now time.Time, minRuns int, minAge time.Duration) bool {
	if m.RunsSinceConsolidate < minRuns {
		return false
	}
	if m.LastConsolidatedAt.IsZero() {
		return true
	}
	return !now.Before(m.LastConsolidatedAt.Add(minAge))
}

// Leased reports whether another session currently holds the consolidation lease.
func (m RepoMeta) Leased(now time.Time) bool {
	return !m.LeaseUntil.IsZero() && now.Before(m.LeaseUntil)
}

// Rule is one curated instruction that applies to the paths its globs match. An
// empty Globs list means the rule always applies.
type Rule struct {
	Name      string    `json:"name"`
	Category  string    `json:"category,omitempty"` // of Categories; empty for none
	Globs     []string  `json:"globs,omitempty"`
	Content   string    `json:"content"`
	UpdatedAt time.Time `json:"updatedAt,omitempty"`
}

// Categories are what a rule can be about, in the order they are shown. The
// set is fixed, so that memory stays sorted however many models write to it.
var Categories = []Category{
	{"code", "Code", "How code is to be written: style, structure, languages, libraries, performance, tests."},
	{"design", "Design", "What looks and feels right: layout, colour, spacing, type, wording, how an interface behaves."},
	{"workflow", "Ways of working", "How to work with the user: commits, branches, releases, reviews, reports, how to talk to them, what to ask first."},
	{"systems", "Systems and setup", "Facts about machines, hosts, clusters, accounts and tools: what runs where and how it is managed."},
	{"decisions", "Decisions", "What was decided about a product or its architecture and binds later work."},
}

// Category is a subject a rule belongs to.
type Category struct{ Name, Title, About string }

// KnownCategory says whether name is one of Categories.
func KnownCategory(name string) bool {
	return slices.ContainsFunc(Categories, func(c Category) bool { return c.Name == name })
}

// Topic is one auto-learned memory entry. Slug is what memory_read resolves.
type Topic struct {
	Slug      string    `json:"slug"`
	Title     string    `json:"title"`
	Kind      string    `json:"kind,omitempty"`
	Content   string    `json:"content"`
	UpdatedAt time.Time `json:"updatedAt,omitempty"`
}

// Observation is one journal entry appended when a run finishes. Paths records
// the repository-relative paths the run touched so consolidation can attach the
// lesson to the right rules and topics.
type Observation struct {
	RunID     string    `json:"runId,omitempty"`
	Stage     string    `json:"stage,omitempty"`
	Summary   string    `json:"summary"`
	Paths     []string  `json:"paths,omitempty"`
	Timestamp time.Time `json:"timestamp,omitempty"`
}

func clipRunes(text string, limit int) string {
	if limit <= 0 || len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && text[cut]&0xC0 == 0x80 {
		cut--
	}
	return text[:cut]
}

// normalizeRule fills defaults and validates one rule against the caps.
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
	return rule, nil
}

// normalizeTopic fills defaults and validates one topic against the caps.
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
		topic.Title = clipRunes(title, 120)
	} else {
		topic.Title = topic.Slug
	}
	if topic.Kind == "" {
		topic.Kind = TopicCurated
	}
	return topic, nil
}

// Slug lowercases a topic name into the form used as a store key and rendered
// in the index: words joined by single dashes.
func Slug(name string) string {
	// A byte buffer beats strings.Builder here: nothing in this loop can fail,
	// so building a []byte keeps the hot path allocation-light and error-free.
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
