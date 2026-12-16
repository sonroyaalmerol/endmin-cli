package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// SecretCase is a string a scanner took for a secret, described without the
// string itself.
type SecretCase struct {
	ID int
	// Kind is why the scanner flagged it, such as "value of DB_PASSWORD".
	Kind string
	// Source is where the text came from: a file, a command, a page.
	Source string
	// Looks describes the string: its length, its characters, how random.
	Looks string
	// Context is the text around it, with the string as ‹THE STRING› and
	// other suspects as ‹OTHER›.
	Context string
}

// SecretRuling is the classifier's answer about one case.
type SecretRuling struct {
	ID int
	// Secret is "yes", "no" or "unsure".
	Secret string
	Reason string
}

const (
	secretTool            = "submit_rulings"
	secretToolDescription = "Submit whether each flagged string is a secret."
	secretSchemaName      = "secret_rulings"
	secretRepairFmt       = "Your previous reply was rejected: %s. Reply again with only the JSON object {\"rulings\":[{\"id\":1,\"secret\":\"yes|no|unsure\",\"reason\":\"...\"}]}, one ruling for every case."
	secretMaxTokens       = 2000
	secretContextChars    = 1500

	// SecretSystemPrompt asks the classifier to rule out what is plainly no
	// secret, without seeing the strings.
	SecretSystemPrompt = `A scanner flags strings that may be secrets before a coding agent reads them, and it flags too much on purpose. You decide, for each flagged string, whether it is a secret. You never see the string: it is ‹THE STRING› in its context, described by its length, characters and randomness.
A secret gives access or must stay private: a password, an API key or token, a private key, a session cookie, a connection string with a password, a signing or encryption key, a webhook URL with a token.
No secret, typically: a reference to a secret instead of the secret (a variable, ${VAR}, an env var name, a Kubernetes secretKeyRef or Secret name, a file path, a vault path); a placeholder or example in docs, templates, tests or fixtures; an identifier, a name, a type, a setting such as a mode, size, count or duration; a hash or checksum of content (a Git commit, an image digest, a lockfile integrity hash); a public key or certificate; a UUID or other ID; a version; a value of a field whose name only sounds like a secret, such as token_count, max_tokens, password_policy or secret_name; text in prose.
Answer "no" only when the context plainly shows it is not a secret. When a real credential is plausible, answer "yes". When the context does not tell, answer "unsure": the user is asked then, and nothing is lost.
Reply JSON only: {"rulings":[{"id":<case id>,"secret":"yes"|"no"|"unsure","reason":"<at most 200 characters>"}]}, one ruling for every case.`
)

var secretSchema = `{"type":"object","additionalProperties":false,"required":["rulings"],"properties":{"rulings":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["id","secret","reason"],"properties":{"id":{"type":"integer"},"secret":{"type":"string","enum":["yes","no","unsure"]},"reason":{"type":"string","maxLength":200}}}}}}`

// Secrets asks the classifier about flagged strings. It fails when no
// classifier is configured or none answers: the caller then asks the user.
func (c *ScopeChecker) Secrets(ctx context.Context, cases []SecretCase) ([]SecretRuling, error) {
	if c == nil || c.Models == nil {
		return nil, errors.New("no classifier")
	}
	list := c.list()
	if len(list) == 0 {
		return nil, errors.New("no classifier model is configured")
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout()*2)
	defer cancel()
	ids := make([]int, len(cases))
	for i, one := range cases {
		ids[i] = one.ID
	}
	var rulings []SecretRuling
	_, err := FailoverWalk(ctx, FailoverWalkOptions{
		Slot:     ScopeSlot,
		List:     list,
		Runnable: c.Runnable,
		Ledger:   c.ledger(),
		Try: func(model string) error {
			req := c.request(model, SecretSystemPrompt, secretContent(cases), secretSchemaName, secretSchema)
			req.MaxTokens = spec.CapMaxTokens(c.Models, req.Model, secretMaxTokens)
			// Telling a password from a placeholder is worth some thought.
			req.Reasoning = ""
			return c.ask(ctx, func(ctx context.Context) error {
				var got []SecretRuling
				var err error
				if IsDecisionModel(model) {
					got, err = c.secretsDecided(ctx, model, cases)
				} else {
					got, _, err = exchange(c, ctx, req, secretTool, secretToolDescription, secretRepairFmt, parseRulings(ids))
				}
				if err == nil {
					rulings = got
				}
				return err
			})
		},
	})
	return rulings, err
}

func secretContent(cases []SecretCase) string {
	parts := make([]string, 0, len(cases))
	for _, one := range cases {
		context := one.Context
		if len(context) > secretContextChars {
			context = ScopeTruncatePrompt(context, secretContextChars)
		}
		parts = append(parts, fmt.Sprintf("Case %d\nFlagged as: %s\nWhere: %s\nThe string: %s\nContext:\n%s", one.ID, one.Kind, one.Source, one.Looks, context))
	}
	return strings.Join(parts, "\n\n")
}

func parseRulings(ids []int) func(string) ([]SecretRuling, string, error) {
	return func(body string) ([]SecretRuling, string, error) {
		object, ok := firstJSONObject(body)
		if !ok {
			return nil, "", errors.New("the reply holds no JSON object")
		}
		var parsed struct {
			Rulings []struct {
				ID     *int   `json:"id"`
				Secret string `json:"secret"`
				Reason string `json:"reason"`
			} `json:"rulings"`
		}
		dec := json.NewDecoder(strings.NewReader(object))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&parsed); err != nil {
			return nil, "", fmt.Errorf("the reply is not the rulings object: %w", err)
		}
		out := make([]SecretRuling, 0, len(parsed.Rulings))
		seen := map[int]bool{}
		for _, r := range parsed.Rulings {
			switch {
			case r.ID == nil || !slices.Contains(ids, *r.ID) || seen[*r.ID]:
				return nil, "", errors.New("a ruling names no case that was asked about")
			case r.Secret != "yes" && r.Secret != "no" && r.Secret != "unsure":
				return nil, "", fmt.Errorf("%q is not yes, no or unsure", r.Secret)
			case utf8.RuneCountInString(r.Reason) > ScopeReasonMaxRunes:
				return nil, "", errors.New("a reason is too long")
			}
			seen[*r.ID] = true
			out = append(out, SecretRuling{ID: *r.ID, Secret: r.Secret, Reason: strings.TrimSpace(r.Reason)})
		}
		if len(out) != len(ids) {
			return nil, "", fmt.Errorf("%d rulings for %d cases", len(out), len(ids))
		}
		return out, "", nil
	}
}
