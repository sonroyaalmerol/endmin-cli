package classifier

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

// A fixed check finds what may break a rule in text a model wrote, and a
// reviewer rewrites only that. Every rewrite goes through the check again,
// and one that fails it, after the reviewer heard why, leaves the text as it
// was: the reviewer can only make the text better, never worse.

const (
	// RewriteTool is what a model without structured output calls to reply
	// with its rewrites.
	RewriteTool = "submit_rewrites"
	rewriteSlot = "rewrite"
	// rewriteTimeout is how long one reviewer has for one set of passages.
	rewriteTimeout = 3 * time.Minute
	rewriteSchema  = `{"type":"object","additionalProperties":false,"required":["passages"],"properties":{"passages":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["id","text"],"properties":{"id":{"type":"integer"},"text":{"type":"string"}}}}}}`
	rewriteRepair  = "Some rewrites were not kept:\n%s\nSend those passages again, fixed, or as they were. Reply with only the JSON object."
)

var rewriteAbout = prompt.New("classifier/rewrite", "Submit every passage by its id, rewritten or as it was.")

// Rewrite has a reviewer rewrite texts under rules, each with notes on what a
// check found in it. check says why a
// rewrite cannot replace its passage; unchanged says that a refusal is only
// for a rewrite that fixes nothing, which is not asked again. A passage whose
// rewrite is not kept comes back as it was, and the error says why when no
// model answered at all.
func (c *ScopeChecker) Rewrite(ctx context.Context, rules prompt.Text, texts, notes []string, check func(old, rewritten string) error, unchanged func(error) bool) ([]string, error) {
	out := slices.Clone(texts)
	list := c.rewriters()
	if c == nil || c.Models == nil || len(list) == 0 || len(texts) == 0 {
		return out, ErrNoClassifier
	}
	_, err := failover.Walk(ctx, failover.WalkOptions{
		Slot: rewriteSlot, List: list, Runnable: c.Runnable, Ledger: c.ledger(),
		Try: func(model string) error {
			ctx, cancel := context.WithTimeout(ctx, rewriteTimeout)
			defer cancel()
			err := c.rewrite(ctx, model, rules, texts, notes, check, unchanged, out)
			if err != nil && failover.Classify(err) == failover.None {
				return failover.With(failover.Unavailable, err)
			}
			return err
		},
	})
	return out, err
}

// rewriters are the reviewers, then home's models, then the model the
// session runs on.
func (c *ScopeChecker) rewriters() []string {
	if c == nil {
		return nil
	}
	cfg := c.config()
	list := slices.Concat(cfg.Chain(spec.Reviewer), cfg.Chain(spec.Home))
	if c.Models != nil {
		if key := c.Models.Current().ModelKey(); key != "" {
			list = append(list, key)
		}
	}
	return slices.DeleteFunc(list, func(key string) bool { return spec.IsPattern(key) || spec.IsAntigravity(key) })
}

func (c *ScopeChecker) rewrite(ctx context.Context, model string, rules prompt.Text, texts, notes []string, check func(old, rewritten string) error, unchanged func(error) bool, out []string) error {
	var text base.TextBuffer
	for i, t := range texts {
		text.Addf("<passage id=\"%d\">\n%s\n</passage>\n<found id=\"%d\">\n%s\n</found>\n\n", i+1, t, i+1, notes[i])
	}
	req := c.request(model, rules, text.String(), rewriteSchema)
	req.ResponseFormat.Name = RewriteTool
	req.MaxTokens = 0
	open := make([]bool, len(texts))
	for i := range open {
		open[i] = true
	}
	remaining := len(texts)
	for {
		body, err := c.call(ctx, req)
		if err != nil && !errors.Is(err, errInvalidReply) {
			return err
		}
		var problems []string
		if err == nil {
			problems = readRewrites(body, texts, check, unchanged, open, out)
		} else {
			problems = []string{err.Error()}
		}
		if len(problems) == 0 {
			return nil
		}
		stillOpen := 0
		for _, isOpen := range open {
			if isOpen {
				stillOpen++
			}
		}
		if stillOpen >= remaining {
			return nil
		}
		remaining = stillOpen
		req.Messages = append(req.Messages,
			spec.Message{Role: "assistant", Content: cmp.Or(strings.TrimSpace(body), judgePlaceholder), Timestamp: c.millis()},
			spec.Message{Role: "user", Content: fmt.Sprintf(rewriteRepair, "- "+strings.Join(problems, "\n- ")), Timestamp: c.millis()},
		)
	}
}

// readRewrites keeps each rewrite that passes check, and says what it did not
// keep and why.
func readRewrites(body string, texts []string, check func(old, rewritten string) error, unchanged func(error) bool, open []bool, out []string) []string {
	var reply struct {
		Passages []struct {
			ID   int    `json:"id"`
			Text string `json:"text"`
		} `json:"passages"`
	}
	start := strings.IndexByte(body, '{')
	if start < 0 || json.NewDecoder(strings.NewReader(body[start:])).Decode(&reply) != nil {
		return []string{"the reply is not the JSON object asked for: {\"passages\": [{\"id\": 1, \"text\": \"...\"}]}"}
	}
	var problems []string
	for _, r := range reply.Passages {
		i := r.ID - 1
		if i < 0 || i >= len(texts) || !open[i] {
			continue
		}
		err := check(texts[i], r.Text)
		switch {
		case err == nil:
			out[i], open[i] = strings.Trim(r.Text, "\n"), false
		case unchanged != nil && unchanged(err):
			open[i] = false
		default:
			problems = append(problems, fmt.Sprintf("passage %d: %v", r.ID, err))
		}
	}
	return problems
}
