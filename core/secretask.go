package core

import (
	"context"
	"regexp"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/classifier"
)

// Models ask for passwords in the chat, where they would be read and kept.
// A fixed rule finds the sentences that may, and the classifier only strikes
// out those that plainly do not.

const secretsInChat = "Passwords, tokens and keys are never asked for in the chat, where every model reads them and the conversation keeps them. Ask for each with secret_request and write {{secret:NAME}} where it goes. Where you have no secret_request, hand the work that needs it to ops_task, whose technician asks for it that way."

var (
	secretNouns = regexp.MustCompile(`(?i)\b(passwords?|passphrases?|passcodes?|api[ _-]?keys?|access[ _-]?keys?|secret[ _-]?keys?|private[ _-]?keys?|(?:api|access|auth|bearer|github|personal|refresh|session|jmap)[ _-]?tokens?|credentials?|secrets?|bearer)\b`)
	askVerbs    = regexp.MustCompile(`(?i)\b(provide|paste|enter|give|send|share|supply|type|tell|need|what(?:'s| is| are)|please)\b`)
	sentenceEnd = regexp.MustCompile(`[.?!\n]+`)
)

// secretAsks are the sentences of text that name a secret, when text also
// asks the user for something: a list of what to give often names the
// secrets apart from the request.
func secretAsks(text string) []string {
	if !askVerbs.MatchString(text) {
		return nil
	}
	var found []string
	for _, sentence := range sentenceEnd.Split(text, -1) {
		if sentence = strings.TrimSpace(sentence); secretNouns.MatchString(sentence) {
			found = append(found, sentence)
		}
	}
	return found
}

// asksForSecrets says whether text asks the user to put a secret in the chat.
func (h *Host) asksForSecrets(ctx context.Context, text string) bool {
	found := secretAsks(text)
	if len(found) == 0 {
		return false
	}
	struck, err := classifier.NewScopeChecker(h.models(), h).NotSecretAsks(ctx, text, found)
	if err != nil {
		return true
	}
	for _, s := range struck {
		if !s {
			return true
		}
	}
	return false
}

// keepSecretsOutOfChat has the model ask again the safe way when its turn
// ended asking for a secret in the chat.
func (h *Host) keepSecretsOutOfChat(reply string) {
	if len(secretAsks(reply)) == 0 {
		return
	}
	h.spawn(func() {
		if h.asksForSecrets(h.driverCtx, reply) {
			h.enqueue(queueItem{text: secretsInChat, governance: true})
		}
	})
}
