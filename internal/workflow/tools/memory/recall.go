package memory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/artifact"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/cold"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

const (
	kindArtifact = "artifact"
	kindTopic    = "topic"
	kindRule     = "rule"

	defaultRecallLimit = 10
	maxRecallLimit     = 50

	noMatches = "Nothing matches."
)

type recallParams struct {
	Query string   `json:"query"`
	Scope string   `json:"scope"`
	Kinds []string `json:"kinds"`
	Limit int      `json:"limit"`

	Stage   string   `json:"stage"`
	Symbols []string `json:"symbols"`
	Paths   []string `json:"paths"`
}

func (p recallParams) wants(kind string) bool {
	return len(p.Kinds) == 0 || slices.Contains(p.Kinds, kind)
}

func (s Session) recall(ctx context.Context, params json.RawMessage) (string, error) {
	var asked recallParams
	if err := toolkit.Decode(params, &asked); err != nil {
		return "", err
	}
	scopes := []string{memory.ScopeRepo, memory.ScopeUser}
	if s.ReadOnly {
		scopes = scopes[:1]
	}
	if s.ReadOnly && asked.Scope == memory.ScopeUser {
		return "", errors.New(ErrUserScope)
	}
	if asked.Scope != "" {
		if !slices.Contains(scopes, asked.Scope) {
			return "", errors.New(ErrScope)
		}
		scopes = []string{asked.Scope}
	}
	if asked.Limit <= 0 {
		asked.Limit = defaultRecallLimit
	}
	var hits []cold.Hit
	if asked.wants(kindArtifact) || asked.wants(kindTopic) {
		terms := slices.Concat([]string{asked.Query}, asked.Symbols, asked.Paths)
		var err error
		if hits, err = s.Store.Recall().Search(ctx, strings.Join(terms, " "), maxRecallLimit); err != nil {
			return "", err
		}
	}
	var artifacts []string
	topicHits := map[string]int{}
	for rank, hit := range hits {
		uri, err := artifact.ParseURI(hit.URI)
		if err != nil {
			return "", err
		}
		if _, isTopic := s.Store.TopicScope(uri); isTopic {
			topicHits[hit.URI] = rank
		} else if asked.wants(kindArtifact) {
			artifacts = append(artifacts, "- "+hit.URI+": "+hit.Title)
		}
	}
	lines, err := s.remembered(asked, scopes, topicHits)
	if err != nil {
		return "", err
	}
	lines = append(lines, artifacts...)
	if len(lines) == 0 {
		return noMatches, nil
	}
	return strings.Join(lines[:min(asked.Limit, maxRecallLimit, len(lines))], "\n") + "\n", nil
}

type recalled struct {
	score int
	rank  int
	line  string
}

func (s Session) remembered(asked recallParams, scopes []string, topicHits map[string]int) ([]string, error) {
	need := memory.Need{Task: asked.Query, Stage: asked.Stage, Symbols: asked.Symbols, Paths: asked.Paths}
	var found []recalled
	for _, scope := range scopes {
		rules, err := s.matchingRules(asked, need, scope)
		var topics []recalled
		if err == nil {
			topics, err = s.matchingTopics(asked, need, scope, topicHits)
		}
		if errors.Is(err, memory.ErrNoRepoID) {
			continue
		}
		if err != nil {
			return nil, err
		}
		found = append(append(found, rules...), topics...)
	}
	slices.SortStableFunc(found, func(a, b recalled) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.rank, b.rank))
	})
	lines := make([]string, 0, len(found))
	for _, one := range found {
		lines = append(lines, one.line)
	}
	return lines, nil
}

func (s Session) matchingRules(asked recallParams, need memory.Need, scope string) ([]recalled, error) {
	if !asked.wants(kindRule) {
		return nil, nil
	}
	rules, err := s.Store.Rules(scope)
	if err != nil {
		return nil, err
	}
	var found []recalled
	for _, rule := range rules {
		if score := need.Score(rule.Name+" "+rule.Content, rule.Globs, rule.Provenance); score > 0 {
			found = append(found, recalled{score: score, rank: -1, line: rule.Line() + " [" + scope + " rule]"})
		}
	}
	return found, nil
}

func (s Session) matchingTopics(asked recallParams, need memory.Need, scope string, topicHits map[string]int) ([]recalled, error) {
	if !asked.wants(kindTopic) {
		return nil, nil
	}
	topics, err := s.Store.Topics(scope)
	if err != nil {
		return nil, err
	}
	var found []recalled
	for _, topic := range topics {
		uri, err := s.Store.TopicURI(scope, topic.Slug)
		if err != nil {
			return nil, err
		}
		rank, hit := topicHits[uri.String()]
		if !hit {
			rank = maxRecallLimit
		}
		score := need.Score(topic.Slug+" "+topic.Title+" "+topic.Content, nil, topic.Provenance)
		if score > 0 || hit {
			found = append(found, recalled{score: score, rank: rank, line: "- " + uri.String() + ": " + topic.Title + topic.Mark()})
		}
	}
	return found, nil
}
