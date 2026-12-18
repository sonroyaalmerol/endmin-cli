package classifier

import (
	"context"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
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
	secretContextChars = 1500

	// secretClear and secretSure bound the probability of a secret: below the
	// first the string is ruled out, from the second on it is a secret, in
	// between the user is asked.
	secretClear = 0.3
	secretSure  = 0.5
)

// Secrets asks the classifier about flagged strings. It fails when there is
// none or it does not answer: the caller then asks the user.
func (c *ScopeChecker) Secrets(ctx context.Context, cases []SecretCase) ([]SecretRuling, error) {
	questions := make([]llm.DecideQuestion, len(cases))
	for i, one := range cases {
		questions[i] = llm.DecideQuestion{
			Name: fmt.Sprintf("case_%d", one.ID), Type: llm.DecideYesNo,
			Instructions: fmt.Sprintf("Is ‹THE STRING› of case %d a secret: a password, key, token or other credential that gives access or must stay private? It is no secret when the context shows a reference to a secret, a placeholder or example, an identifier or setting, a hash of content, a public key, an ID or a version.", one.ID),
			Yes:          "A real credential or private value.",
			No:           "Plainly no secret.",
		}
	}
	answers, err := c.Answer(ctx, Case{About: secretAbout.Text(), State: secretContent(cases), Questions: questions})
	if err != nil {
		return nil, err
	}
	rulings := make([]SecretRuling, len(cases))
	for i, a := range answers {
		ruling := "unsure"
		switch {
		case a.Yes < secretClear:
			ruling = "no"
		case a.Yes >= secretSure:
			ruling = "yes"
		}
		rulings[i] = SecretRuling{ID: cases[i].ID, Secret: ruling, Reason: fmt.Sprintf("a secret with probability %.2f", a.Yes)}
	}
	return rulings, nil
}

func secretContent(cases []SecretCase) string {
	parts := make([]string, 0, len(cases))
	for _, one := range cases {
		context := one.Context
		if len(context) > secretContextChars {
			context = truncatePrompt(context, secretContextChars)
		}
		parts = append(parts, fmt.Sprintf("Case %d\nFlagged as: %s\nWhere: %s\nThe string: %s\nContext:\n%s", one.ID, one.Kind, one.Source, one.Looks, context))
	}
	return strings.Join(parts, "\n\n")
}

// secretAbout tells the classifier to rule out what is plainly no
// secret, without seeing the strings.
var secretAbout = prompt.New("classifier/secretAbout", `A scanner flags strings that may be secrets before a coding agent reads them, and it flags too much on purpose. You decide, for each flagged string, whether it is a secret. You never see the string: it is ‹THE STRING› in its context, described by its length, characters and randomness.
A secret gives access or must stay private: a password, an API key or token, a private key, a session cookie, a connection string with a password, a signing or encryption key, a webhook URL with a token.
No secret, typically: a reference to a secret instead of the secret (a variable, ${VAR}, an env var name, a Kubernetes secretKeyRef or Secret name, a file path, a vault path); a placeholder or example in docs, templates, tests or fixtures; an identifier, a name, a type, a setting such as a mode, size, count or duration; a hash or checksum of content (a Git commit, an image digest, a lockfile integrity hash); a public key or certificate; a UUID or other ID; a version; a value of a field whose name only sounds like a secret, such as {{lit "token_count"}}, {{lit "max_tokens"}}, {{lit "password_policy"}} or {{lit "secret_name"}}; text in prose.
Answer "no" only when the context plainly shows it is not a secret. When a real credential is plausible, answer "yes". When the context does not tell, be unsure: the user is asked then, and nothing is lost.`)
