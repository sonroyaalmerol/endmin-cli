package eval_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

type chatRequest struct {
	Model    string `json:"model"`
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
	Tools []struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	} `json:"tools"`
	bytes int
}

func (r chatRequest) offers(tool string) bool {
	for _, offered := range r.Tools {
		if offered.Function.Name == tool {
			return true
		}
	}
	return false
}

func (r chatRequest) text(role string) string {
	var out strings.Builder
	for _, message := range r.Messages {
		if message.Role == role {
			out.Write(message.Content)
			out.WriteByte('\n')
		}
	}
	return out.String()
}

func (r chatRequest) lastToolText() string {
	for _, message := range slices.Backward(r.Messages) {
		var content string
		if message.Role == "tool" && json.Unmarshal(message.Content, &content) == nil {
			return content
		}
	}
	return ""
}

type replyFunc func(turn int, request chatRequest) string

type scriptedModel struct {
	url string

	mu       sync.Mutex
	reply    replyFunc
	requests []chatRequest
}

func newScriptedModel(t *testing.T) *scriptedModel {
	t.Helper()
	m := &scriptedModel{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the model request: %v", err)
		}
		request := chatRequest{bytes: len(body)}
		if err := json.Unmarshal(body, &request); err != nil {
			t.Errorf("decode the model request: %v", err)
		}
		m.mu.Lock()
		turn := len(m.requests)
		m.requests = append(m.requests, request)
		reply := m.reply
		m.mu.Unlock()
		answer := reply(turn, request)
		w.Header().Set("Content-Type", "application/json")
		if answer == refusedReply {
			w.WriteHeader(http.StatusPaymentRequired)
		}
		if _, err := io.WriteString(w, answer); err != nil {
			t.Logf("write the model reply: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	m.url = server.URL
	return m
}

func (m *scriptedModel) script(reply replyFunc) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reply = reply
}

func (m *scriptedModel) seen() []chatRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.requests)
}

func (m *scriptedModel) answer(turn int) string {
	requests := m.seen()
	if turn >= len(requests) {
		return ""
	}
	return requests[turn].lastToolText()
}

const refusedReply = `{"error":{"message":"the allowance is used up"}}`

const doneReport = "## Changes\nDone.\n\n## Checks\nRan the project tests."

func call(name, arguments string) string {
	return testkit.LLMToolCall("call_"+name, name, arguments)
}

func readCall(path string) string {
	return call("read_file", `{"path":"`+path+`"}`)
}

func checkCall(filter string) string {
	return call("project_check", `{"kind":"test","run":"`+filter+`"}`)
}

func editCall(t *testing.T, path, old, updated string) string {
	t.Helper()
	arguments, err := json.Marshal(map[string]string{"path": path, "old": old, "new": updated})
	must.OK(t, err)
	return call("edit_file", string(arguments))
}

func submitDone() string {
	return testkit.LLMSubmit(doneReport, "done")
}

func inTurn(t *testing.T, steps ...func() string) replyFunc {
	t.Helper()
	return func(turn int, _ chatRequest) string {
		if turn >= len(steps) {
			t.Errorf("the model was asked %d times, want %d", turn+1, len(steps))
			return testkit.LLMSubmit(doneReport, "blocked")
		}
		return steps[turn]()
	}
}

func say(reply string) func() string {
	return func() string { return reply }
}
