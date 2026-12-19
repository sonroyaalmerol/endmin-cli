package conversation

import (
	"regexp"
	"strings"
)

// Models ask for passwords in the chat, where they would be read and kept.
// A fixed rule finds the sentences that may, and the classifier only strikes
// out those that plainly do not.

var (
	secretNouns = regexp.MustCompile(`(?i)\b(passwords?|passphrases?|passcodes?|api[ _-]?keys?|access[ _-]?keys?|secret[ _-]?keys?|private[ _-]?keys?|(?:api|access|auth|bearer|github|personal|refresh|session|jmap)[ _-]?tokens?|credentials?|secrets?|bearer)\b`)
	askVerbs    = regexp.MustCompile(`(?i)\b(provide|paste|enter|give|send|share|supply|type|tell|need|what(?:'s| is| are)|please)\b`)
	sentenceEnd = regexp.MustCompile(`[.?!\n]+`)
)

// SecretAsks are the sentences of text that name a secret, when text also
// asks the user for something: a list of what to give often names the
// secrets apart from the request.
func SecretAsks(text string) []string {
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
