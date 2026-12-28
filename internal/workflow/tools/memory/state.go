package memory

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

const (
	opGet    = "get"
	opSet    = "set"
	opDelete = "delete"
	opList   = "list"

	bucketRule        = "rule"
	bucketInstruction = "instruction"
	bucketTopic       = "topic"
	bucketState       = "state"
)

const (
	ErrScope        = "memory: scope must be user or repo."
	ErrUserScope    = "memory: a worker reads only repository memory."
	ErrBucket       = "memory: bucket must be rule, instruction, topic or state."
	ErrKey          = "memory: this op needs a key."
	ErrOp           = "memory: op must be get, set, delete or list."
	ErrInstructions = "memory: the instructions are the user's own, which only they change with /instructions. Keep a rule instead."
	ErrCategory     = "memory: a rule needs a category: code, design, workflow, systems or decisions."
	ErrRulePayload  = `memory: a rule value is an object {"category", "content", "globs"}.`
	ErrTopicPayload = `memory: a topic value is an object {"title", "content"}.`
	ErrStateValue   = "memory: set needs a value."

	relatedRules = " These saved rules are about the same thing. Delete or rewrite any that the new one replaces or contradicts:"
)

type ruleValue struct {
	Category string   `json:"category"`
	Content  string   `json:"content"`
	Globs    []string `json:"globs"`
	memory.Provenance
}

type topicValue struct {
	Title   string `json:"title"`
	Content string `json:"content"`
	memory.Provenance
}

type stateParams struct {
	Op     string          `json:"op"`
	Scope  string          `json:"scope"`
	Bucket string          `json:"bucket"`
	Key    string          `json:"key"`
	Value  json.RawMessage `json:"value"`
}

func (s Session) state(params json.RawMessage) (string, error) {
	var asked stateParams
	if err := toolkit.Decode(params, &asked); err != nil {
		return "", err
	}
	asked.Scope = cmp.Or(asked.Scope, memory.ScopeRepo)
	if asked.Scope != memory.ScopeRepo && asked.Scope != memory.ScopeUser {
		return "", errors.New(ErrScope)
	}
	if s.ReadOnly && asked.Scope != memory.ScopeRepo {
		return "", errors.New(ErrUserScope)
	}
	switch asked.Bucket {
	case bucketRule, bucketInstruction, bucketTopic, bucketState:
	default:
		return "", errors.New(ErrBucket)
	}
	asked.Key = strings.TrimSpace(asked.Key)
	switch asked.Op {
	case opList:
		return s.list(asked)
	case opGet:
		if asked.Key == "" && asked.Bucket != bucketInstruction {
			return "", errors.New(ErrKey)
		}
		return s.get(asked)
	case opSet, opDelete:
	default:
		return "", errors.New(ErrOp)
	}
	switch {
	case s.ReadOnly:
		return "", errors.New(ErrReadOnly)
	case asked.Bucket == bucketInstruction:
		return "", errors.New(ErrInstructions)
	case asked.Key == "":
		return "", errors.New(ErrKey)
	case asked.Op == opDelete:
		return s.remove(asked)
	}
	return s.set(asked)
}

func (s Session) instructions(scope string) (string, error) {
	text, err := s.Store.Instructions(scope)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(text) != "" {
		return text, nil
	}
	return fmt.Sprintf("No %s instructions are stored.", scope), nil
}

func (s Session) list(asked stateParams) (string, error) {
	switch asked.Bucket {
	case bucketInstruction:
		return s.instructions(asked.Scope)
	case bucketRule:
		rules, err := s.Store.Rules(asked.Scope)
		if err != nil {
			return "", err
		}
		if len(rules) == 0 {
			return fmt.Sprintf("No %s rules are stored.", asked.Scope), nil
		}
		lines := make([]string, 0, len(rules))
		for _, rule := range rules {
			lines = append(lines, rule.Line())
		}
		return strings.Join(lines, "\n") + "\n", nil
	case bucketTopic:
		return s.topicIndex(asked.Scope)
	}
	keys, err := s.Store.StateKeys(asked.Scope, asked.Key)
	if err != nil {
		return "", err
	}
	if len(keys) == 0 {
		return fmt.Sprintf("No %s state is stored.", asked.Scope), nil
	}
	return strings.Join(keys, "\n") + "\n", nil
}

func (s Session) topicIndex(scope string) (string, error) {
	entries, err := s.Store.Index(scope)
	if err != nil {
		return "", err
	}
	if len(entries) == 0 {
		return fmt.Sprintf("No %s memory index entries yet.", scope), nil
	}
	lines := make([]string, 0, len(entries)+1)
	lines = append(lines, fmt.Sprintf("%s memory index (%d topics); read one with %s op=get bucket=topic:", scope, len(entries), StateName))
	for _, entry := range entries {
		lines = append(lines, entry.Line())
	}
	return strings.Join(lines, "\n") + "\n", nil
}

func (s Session) get(asked stateParams) (string, error) {
	switch asked.Bucket {
	case bucketInstruction:
		return s.instructions(asked.Scope)
	case bucketRule:
		rules, err := s.Store.Rules(asked.Scope)
		if err != nil {
			return "", err
		}
		for _, rule := range rules {
			if rule.Name == asked.Key {
				return rule.Line(), nil
			}
		}
		return "", fmt.Errorf("memory: no %s rule named %q.", asked.Scope, asked.Key)
	case bucketTopic:
		topic, found, err := s.Store.Topic(asked.Scope, asked.Key)
		if err != nil {
			return "", err
		}
		if found {
			return "# " + topic.Title + topic.Mark() + "\n\n" + topic.Content, nil
		}
		return "", fmt.Errorf("memory: no %s topic named %q; list the topics first.", asked.Scope, memory.Slug(asked.Key))
	}
	value, found, err := s.Store.State(asked.Scope, asked.Key)
	if err != nil {
		return "", err
	}
	if found {
		return value, nil
	}
	return "", fmt.Errorf("memory: no %s state named %q.", asked.Scope, asked.Key)
}

func (s Session) remove(asked stateParams) (string, error) {
	remove := s.Store.DeleteState
	switch asked.Bucket {
	case bucketRule:
		remove = s.Store.DeleteRule
	case bucketTopic:
		remove = s.Store.DeleteTopic
	}
	if err := remove(asked.Scope, asked.Key); err != nil {
		return "", err
	}
	return fmt.Sprintf("Deleted the %s %s %q.", asked.Scope, asked.Bucket, asked.Key), nil
}

func (s Session) set(asked stateParams) (string, error) {
	var err error
	var related []memory.Rule
	switch asked.Bucket {
	case bucketRule:
		rule, decodeErr := decodeValue[ruleValue](asked.Value)
		if decodeErr != nil {
			return "", errors.New(ErrRulePayload)
		}
		if rule.Category == "" {
			return "", errors.New(ErrCategory)
		}
		saved := memory.Rule{Name: asked.Key, Category: rule.Category, Globs: rule.Globs, Content: rule.Content, Provenance: rule.Provenance}
		if err = s.Store.SetRule(asked.Scope, saved); err == nil {
			var rules []memory.Rule
			rules, err = s.Store.Rules(asked.Scope)
			related = memory.SameSubject(saved, rules)
		}
	case bucketTopic:
		topic, decodeErr := decodeValue[topicValue](asked.Value)
		if decodeErr != nil {
			return "", errors.New(ErrTopicPayload)
		}
		asked.Key = memory.Slug(asked.Key)
		err = s.Store.SetTopic(asked.Scope, memory.Topic{Slug: asked.Key, Title: topic.Title, Content: topic.Content, Kind: memory.TopicCurated, Provenance: topic.Provenance})
	default:
		if len(asked.Value) == 0 {
			return "", errors.New(ErrStateValue)
		}
		var text string
		if json.Unmarshal(asked.Value, &text) != nil {
			text = string(asked.Value)
		}
		err = s.Store.SetState(asked.Scope, asked.Key, text)
	}
	if err != nil {
		return "", err
	}
	text := fmt.Sprintf("Saved the %s %s %q.", asked.Scope, asked.Bucket, asked.Key)
	if len(related) > 0 {
		text += relatedRules
		for _, rule := range related {
			text += "\n" + rule.Line()
		}
	}
	return text, nil
}

func decodeValue[T any](value json.RawMessage) (T, error) {
	var text string
	if json.Unmarshal(value, &text) == nil {
		value = json.RawMessage(text)
	}
	var decoded T
	err := json.Unmarshal(value, &decoded)
	return decoded, err
}
