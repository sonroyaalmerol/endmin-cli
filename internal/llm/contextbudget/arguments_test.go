package contextbudget_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/contextbudget"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

const (
	writtenPath = "internal/billing/pricing.go"
	savedNote   = "is saved at"
)

func compactedToTokens(history []llm.Message, tokens int) []llm.Message {
	const bytesPerToken = 4
	return contextbudget.Policy{}.Compact(history, tokens*bytesPerToken)
}

func writeCallHistory(arguments string) []llm.Message {
	return []llm.Message{
		{Role: "user", Content: "write it"},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "call_7", Name: "write", Arguments: arguments}}},
		{Role: "tool", ToolCallID: "call_7", Content: "written"},
	}
}

func encodedArguments(t *testing.T, arguments map[string]any) string {
	t.Helper()
	encoded, err := json.Marshal(arguments)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func decodedArguments(t *testing.T, arguments string) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal([]byte(arguments), &decoded); err != nil {
		t.Fatalf("compacted arguments are not a JSON object: %v\n%s", err, arguments)
	}
	return decoded
}

func TestCompactedArgumentsKeepMetadataAndTypes(t *testing.T) {
	arguments := `{"count":12345678901234567890, "path":"` + writtenPath + `","content":"` + strings.Repeat("x", 12000) + `","options":{"force":true,"tags":["a",null]}}`
	history := writeCallHistory(arguments)
	out := compactedToTokens(history, 400)
	compacted := out[1].ToolCalls[0]
	if got := contextbudget.PromptTokens(out, nil); got > 400 {
		t.Fatalf("compacted history = %d tokens, want at most the target of 400", got)
	}
	decoded := decodedArguments(t, compacted.Arguments)
	if decoded["path"] != writtenPath {
		t.Fatalf("path = %v, want %s so the model knows which file it wrote", decoded["path"], writtenPath)
	}
	if content, ok := decoded["content"].(string); !ok || !strings.Contains(content, savedNote) {
		t.Fatalf("content = %v, want a string that says where the whole is saved", decoded["content"])
	}
	for _, untouched := range []string{`{"count":12345678901234567890, "path"`, `"options":{"force":true,"tags":["a",null]}}`} {
		if !strings.Contains(compacted.Arguments, untouched) {
			t.Fatalf("arguments = %s, want %s kept byte for byte", compacted.Arguments, untouched)
		}
	}
	if compacted.ID != "call_7" || compacted.Name != "write" || out[2].ToolCallID != "call_7" {
		t.Fatalf("call = %+v, want its ID, name and result association kept", compacted)
	}
	if history[1].ToolCalls[0].Arguments != arguments {
		t.Fatal("the original history was changed")
	}
}

func TestCompactedArgumentsStayValidWithEscapesAndUnicode(t *testing.T) {
	for name, content := range map[string]string{
		"escapes":    strings.Repeat("\"\\\n\t<&>", 2000),
		"control":    strings.Repeat("\x01", 4000),
		"multibyte":  strings.Repeat("héllo 世界 🎉", 1000),
		"separators": strings.Repeat("\u2028", 4000),
	} {
		t.Run(name, func(t *testing.T) {
			out := compactedToTokens(writeCallHistory(encodedArguments(t, map[string]any{"path": writtenPath, "content": content})), 600)
			decoded := decodedArguments(t, out[1].ToolCalls[0].Arguments)
			compacted, ok := decoded["content"].(string)
			if !ok || !strings.Contains(compacted, savedNote) || !utf8.ValidString(compacted) || strings.ContainsRune(compacted, utf8.RuneError) {
				t.Fatalf("content = %q, want valid text cut on rune boundaries", compacted)
			}
			if got := contextbudget.PromptTokens(out, nil); got > 600 {
				t.Fatalf("compacted history = %d tokens, want at most the target of 600", got)
			}
		})
	}
}

func TestLongIdentifyingArgumentsAreNotCut(t *testing.T) {
	path := strings.Repeat("nested/", 500) + "file.go"
	out := compactedToTokens(writeCallHistory(encodedArguments(t, map[string]any{"path": path, "content": strings.Repeat("x", 3000)})), 1100)
	if got := decodedArguments(t, out[1].ToolCalls[0].Arguments)["path"]; got != path {
		t.Fatalf("path = %v, want the whole path since a cut one names no file", got)
	}
}

func TestUnshrinkableArgumentsBecomeAMarker(t *testing.T) {
	arguments := encodedArguments(t, map[string]any{"path": writtenPath, "operation": "insert", "values": make([]int, 6000)})
	out := compactedToTokens(writeCallHistory(arguments), 300)
	decoded := decodedArguments(t, out[1].ToolCalls[0].Arguments)
	if decoded["path"] != writtenPath || decoded["operation"] != "insert" {
		t.Fatalf("marker = %v, want the small members kept", decoded)
	}
	if _, ok := decoded["values"]; ok {
		t.Fatalf("marker = %v, want the oversized array left out rather than given another type", decoded)
	}
	assertMarkerNamesSavedText(t, decoded)
}

func TestInvalidArgumentsBecomeAMarker(t *testing.T) {
	out := compactedToTokens(writeCallHistory(`{"path":"a.go","content":"`+strings.Repeat("x", 12000)), 300)
	assertMarkerNamesSavedText(t, decodedArguments(t, out[1].ToolCalls[0].Arguments))
}

func assertMarkerNamesSavedText(t *testing.T, decoded map[string]any) {
	t.Helper()
	note, ok := decoded["compacted_arguments"].(string)
	if !ok {
		t.Fatalf("arguments = %v, want an explicit compacted marker", decoded)
	}
	saved := regexp.MustCompile("`([^`]+)`").FindStringSubmatch(note)
	if len(saved) != 2 || !spill.Readable(saved[1]) {
		t.Fatalf("marker = %q, want it to name a saved text that can be read", note)
	}
}

func TestSmallArgumentsAreNeverInflated(t *testing.T) {
	arguments := encodedArguments(t, map[string]any{"path": writtenPath, "content": strings.Repeat("x", 300)})
	out := compactedToTokens(writeCallHistory(arguments), 1)
	if got := out[1].ToolCalls[0].Arguments; got != arguments {
		t.Fatalf("arguments = %s, want them unchanged when a note would save nothing", got)
	}
}

type recordingDoer struct {
	reply string
	body  []byte
}

func (d *recordingDoer) Do(request *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	d.body = body
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(d.reply)),
		Request:    request,
	}, nil
}

func replayedRequest(t *testing.T, dialect, reply string) []byte {
	t.Helper()
	const provider = "replay"
	doer := &recordingDoer{reply: reply}
	client := llm.NewClient(spec.ModelConfig{Providers: map[string]spec.Provider{
		provider: {BaseURL: "https://replay.test/v1", API: dialect, Tools: spec.BoolPtr(true)},
	}}, testkit.Keys{provider: testkit.TestKey}, doer, nil)
	arguments := encodedArguments(t, map[string]any{"path": writtenPath, "content": strings.Repeat("\"line\"\n", 2000)})
	_, err := client.Complete(context.Background(), llm.ChatRequest{
		Provider: provider,
		Model:    "model",
		Messages: compactedToTokens(writeCallHistory(arguments), 400),
	})
	if err != nil {
		t.Fatal(err)
	}
	return doer.body
}

func TestCompactedArgumentsReplayThroughAnthropic(t *testing.T) {
	body := replayedRequest(t, spec.DialectAnthropicMessages, `{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`)
	var request struct {
		Messages []struct {
			Content []struct {
				Type  string         `json:"type"`
				ID    string         `json:"id"`
				Input map[string]any `json:"input"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatal(err)
	}
	call := request.Messages[1].Content[0]
	if call.Type != "tool_use" || call.ID != "call_7" || call.Input["path"] != writtenPath {
		t.Fatalf("replayed call = %+v, want the compacted input rather than an empty object", call)
	}
}

func TestCompactedArgumentsReplayThroughChatCompletions(t *testing.T) {
	body := replayedRequest(t, "", `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	var request struct {
		Messages []struct {
			ToolCalls []struct {
				ID       string `json:"id"`
				Function struct {
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatal(err)
	}
	call := request.Messages[1].ToolCalls[0]
	if call.ID != "call_7" || decodedArguments(t, call.Function.Arguments)["path"] != writtenPath {
		t.Fatalf("replayed call = %+v, want valid arguments that keep the path", call)
	}
}
