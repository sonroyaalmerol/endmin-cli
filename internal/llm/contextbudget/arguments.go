package contextbudget

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
)

const (
	compactMemberBytes    = minCompactBytes / 2
	compactedArgumentsKey = "compacted_arguments"
	jsonWhitespace        = " \t\r\n"
)

type stringLiteral struct {
	start, end  int
	replacement string
}

func (p Policy) clipArguments(source, arguments string, limit int) string {
	if !json.Valid([]byte(arguments)) {
		return p.markCompacted(source, arguments, nil)
	}
	if shortened := p.shortenLongStrings(source, arguments, limit); len(shortened) < len(arguments) {
		return shortened
	}
	return p.markCompacted(source, arguments, smallMembers(arguments))
}

func (p Policy) shortenLongStrings(source, arguments string, limit int) string {
	literals := longStrings(arguments)
	if len(literals) == 0 {
		return arguments
	}
	slices.SortFunc(literals, func(a, b stringLiteral) int {
		return cmp.Compare(b.end-b.start, a.end-a.start)
	})
	excess := len(arguments) - limit
	for i := range literals {
		original := arguments[literals[i].start:literals[i].end]
		literals[i].replacement = original
		if excess > 0 {
			literals[i].replacement = p.shortenString(source, original, max(len(original)-excess, 0))
			excess -= len(original) - len(literals[i].replacement)
		}
	}
	slices.SortFunc(literals, func(a, b stringLiteral) int { return cmp.Compare(a.start, b.start) })
	pieces := make([]string, 0, 2*len(literals)+1)
	copied := 0
	for _, literal := range literals {
		pieces = append(pieces, arguments[copied:literal.start], literal.replacement)
		copied = literal.end
	}
	return strings.Join(append(pieces, arguments[copied:]), "")
}

func longStrings(validJSON string) []stringLiteral {
	var found []stringLiteral
	identifying := false
	for i := 0; i < len(validJSON); i++ {
		if validJSON[i] != '"' {
			continue
		}
		start := i
		for i++; validJSON[i] != '"'; i++ {
			if validJSON[i] == '\\' {
				i++
			}
		}
		end := i + 1
		if strings.HasPrefix(strings.TrimLeft(validJSON[end:], jsonWhitespace), ":") {
			identifying = identifiesTarget(validJSON[start+1 : i])
			continue
		}
		if !identifying && end-start > minCompactBytes {
			found = append(found, stringLiteral{start: start, end: end})
		}
	}
	return found
}

func identifiesTarget(key string) bool {
	singular := strings.TrimSuffix(strings.ToLower(key), "s")
	return strings.HasSuffix(singular, "path") || strings.HasSuffix(singular, "id")
}

func (p Policy) shortenString(source, literal string, limit int) string {
	var text string
	if err := json.Unmarshal([]byte(literal), &text); err != nil {
		return literal
	}
	screened := p.screen(source, text)
	for room := limit * len(text) / len(literal); ; room /= 2 {
		shortened, err := encodeArguments(spill.Clip(screened, room))
		if err != nil {
			return literal
		}
		if len(shortened) > limit && room > 0 {
			continue
		}
		if len(shortened) >= len(literal) {
			return literal
		}
		return shortened
	}
}

func smallMembers(arguments string) map[string]json.RawMessage {
	var members map[string]json.RawMessage
	if err := json.Unmarshal([]byte(arguments), &members); err != nil {
		return nil
	}
	keys := slices.SortedFunc(maps.Keys(members), func(a, b string) int {
		if identifiesTarget(a) != identifiesTarget(b) {
			if identifiesTarget(a) {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(len(members[a]), len(members[b])), cmp.Compare(a, b))
	})
	small := make(map[string]json.RawMessage)
	room := compactMemberBytes
	for _, key := range keys {
		size := len(key) + len(members[key])
		if size > room {
			continue
		}
		small[key] = members[key]
		room -= size
	}
	return small
}

func (p Policy) markCompacted(source, arguments string, kept map[string]json.RawMessage) string {
	note, err := encodeArguments(p.saveAndClip(source, arguments, 0))
	if err != nil {
		return arguments
	}
	marked := map[string]json.RawMessage{}
	maps.Copy(marked, kept)
	marked[compactedArgumentsKey] = json.RawMessage(note)
	marker, err := encodeArguments(marked)
	if err != nil || len(marker) >= len(arguments) {
		return arguments
	}
	return marker
}

func encodeArguments[T string | map[string]json.RawMessage](value T) (string, error) {
	var out strings.Builder
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return "", err
	}
	return strings.TrimSuffix(out.String(), "\n"), nil
}
