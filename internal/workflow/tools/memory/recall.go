package memory

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/artifact"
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
	lines, err := s.matchingRules(asked, scopes)
	if err != nil {
		return "", err
	}
	if asked.wants(kindArtifact) || asked.wants(kindTopic) {
		hits, err := s.Store.Recall().Search(ctx, asked.Query, maxRecallLimit)
		if err != nil {
			return "", err
		}
		for _, hit := range hits {
			uri, err := artifact.ParseURI(hit.URI)
			if err != nil {
				return "", err
			}
			scope, isTopic := s.Store.TopicScope(uri)
			kind := kindArtifact
			if isTopic {
				kind = kindTopic
			}
			if !asked.wants(kind) || isTopic && !slices.Contains(scopes, scope) {
				continue
			}
			lines = append(lines, "- "+hit.URI+": "+hit.Title)
		}
	}
	if len(lines) == 0 {
		return noMatches, nil
	}
	return strings.Join(lines[:min(asked.Limit, maxRecallLimit, len(lines))], "\n") + "\n", nil
}

func (s Session) matchingRules(asked recallParams, scopes []string) ([]string, error) {
	if !asked.wants(kindRule) {
		return nil, nil
	}
	words := strings.Fields(strings.ToLower(asked.Query))
	var lines []string
	for _, scope := range scopes {
		rules, err := s.Store.Rules(scope)
		if errors.Is(err, memory.ErrNoRepoID) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, rule := range rules {
			text := strings.ToLower(rule.Name + " " + rule.Content)
			if slices.ContainsFunc(words, func(word string) bool { return strings.Contains(text, word) }) {
				lines = append(lines, rule.Line()+" ["+scope+" rule]")
			}
		}
	}
	return lines, nil
}
