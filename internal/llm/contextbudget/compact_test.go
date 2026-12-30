package contextbudget_test

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/contextbudget"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
)

const outputBytes = 8 << 10

var savedPath = regexp.MustCompile("is saved at `([^`]+)`")

func useSpill(t testing.TB) {
	t.Helper()
	spill.Use(spill.Dir(t.TempDir()))
}

func readTurn(i, size int) []llm.Message {
	id := fmt.Sprintf("call_%d", i)
	return []llm.Message{
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: id, Name: "read_file", Arguments: fmt.Sprintf(`{"path":"f%d.go"}`, i)}}},
		{Role: "tool", ToolCallID: id, Content: fmt.Sprintf("result %d ", i) + strings.Repeat("x", size)},
	}
}

func readHistory(turns int) []llm.Message {
	messages := []llm.Message{{Role: "system", Content: "You are a worker."}, {Role: "user", Content: "Do the stage."}}
	for i := range turns {
		messages = append(messages, readTurn(i, outputBytes)...)
	}
	return messages
}

func savedText(t *testing.T, content string) string {
	t.Helper()
	match := savedPath.FindStringSubmatch(content)
	if match == nil {
		t.Fatalf("content = %q, want it to name the saved whole", content)
	}
	data, err := os.ReadFile(match[1])
	must.OK(t, err)
	return string(data)
}

func assertPaired(t *testing.T, messages []llm.Message) {
	t.Helper()
	open := map[string]bool{}
	for i, message := range messages {
		for _, call := range message.ToolCalls {
			open[call.ID] = true
		}
		if message.Role == "tool" && !open[message.ToolCallID] {
			t.Fatalf("message %d answers %s, which no kept message called", i, message.ToolCallID)
		}
		if message.Role == "tool" {
			delete(open, message.ToolCallID)
		}
	}
	if len(open) > 0 {
		t.Fatalf("calls %v lost their results", open)
	}
}

func contents(messages []llm.Message) []string {
	out := make([]string, len(messages))
	for i, message := range messages {
		out[i] = message.Content
	}
	return out
}

func TestMaskedOutputNamesItsCallAndCanBeReadBack(t *testing.T) {
	useSpill(t)
	history := readHistory(8)
	policy := contextbudget.Policy{Source: func(call llm.ToolCall) string { return "source of " + call.ID }}
	out := policy.Compact(history, contextbudget.MessageBytes(history)-outputBytes/2)
	if len(out) != len(history) {
		t.Fatalf("messages = %d, want all %d kept once masking reaches the target", len(out), len(history))
	}
	masked := out[3].Content
	if !strings.HasPrefix(masked, contextbudget.CompactedOutput+" source of call_0\n") {
		t.Fatalf("masked output = %q, want it to name its call", masked)
	}
	if got := savedText(t, masked); got != history[3].Content {
		t.Fatalf("saved output = %d bytes, want the original %d", len(got), len(history[3].Content))
	}
	if !slices.Equal(contents(out[4:]), contents(history[4:])) {
		t.Fatal("output after the first result changed, want masking to stop at the target")
	}
}

func TestMaskingNeverSavesWhatTheScreenRemoves(t *testing.T) {
	useSpill(t)
	const secret = "hunter2-token"
	history := readHistory(8)
	history[3].Content = secret + history[3].Content
	policy := contextbudget.Policy{Screen: func(_, text string) string { return strings.ReplaceAll(text, secret, "{{hidden}}") }}
	out := policy.Compact(history, contextbudget.MessageBytes(history)-outputBytes/2)
	if got := savedText(t, out[3].Content); strings.Contains(got, secret) || !strings.HasPrefix(got, "{{hidden}}") {
		t.Fatalf("saved output starts %q, want the secret hidden", got[:40])
	}
}

func TestMaskedOutputIsNotMaskedAgain(t *testing.T) {
	useSpill(t)
	history := readHistory(5)
	history[3].Failed = true
	target := contextbudget.MessageBytes(history) - outputBytes/2
	once := contextbudget.Policy{}.Compact(history, target)
	retry := readTurn(5, outputBytes)
	retry[0].ToolCalls[0].Arguments = history[2].ToolCalls[0].Arguments
	once = append(once, retry...)
	twice := contextbudget.Policy{}.Compact(once, contextbudget.MessageBytes(once)-outputBytes/2)
	if twice[3].Content != once[3].Content {
		t.Fatalf("masked output = %q, want %q so its reference stays direct", twice[3].Content, once[3].Content)
	}
	if !strings.HasPrefix(twice[5].Content, contextbudget.CompactedOutput) {
		t.Fatal("precondition: the second compaction masked nothing")
	}
}

func TestUnsolvedFailureOutlivesRoutineOutput(t *testing.T) {
	useSpill(t)
	history := readHistory(8)
	history[3].Failed = true
	out := contextbudget.Policy{}.Compact(history, contextbudget.MessageBytes(history)-outputBytes/2)
	if out[3].Content != history[3].Content {
		t.Fatalf("failure = %q, want it whole while routine output can still give way", out[3].Content[:80])
	}
	if !strings.HasPrefix(out[5].Content, contextbudget.CompactedOutput) {
		t.Fatalf("routine output = %q, want it masked before the older failure", out[5].Content[:80])
	}
}

func TestMaskedFailureKeepsAnExcerpt(t *testing.T) {
	useSpill(t)
	history := readHistory(5)
	history[3].Content = "first failure: TestDiscountBoundary\n" + history[3].Content
	history[3].Failed = true
	out := contextbudget.Policy{}.Compact(history, contextbudget.MessageBytes(history)-outputBytes/2)
	if got := out[3].Content; !strings.HasPrefix(got, contextbudget.CompactedOutput) || !strings.Contains(got, "TestDiscountBoundary") {
		t.Fatalf("masked failure = %q, want a summary that names what failed", got)
	}
	if got := savedText(t, out[3].Content); got != history[3].Content {
		t.Fatalf("saved failure = %d bytes, want the original %d", len(got), len(history[3].Content))
	}
}

func TestFailureFollowedByARetryGivesWayAsRoutineOutput(t *testing.T) {
	useSpill(t)
	history := readHistory(8)
	history[3].Failed = true
	history[4].ToolCalls[0].Arguments = history[2].ToolCalls[0].Arguments
	out := contextbudget.Policy{}.Compact(history, contextbudget.MessageBytes(history)-outputBytes/2)
	if !strings.HasPrefix(out[3].Content, contextbudget.CompactedOutput) {
		t.Fatalf("superseded failure = %q, want it masked first", out[3].Content[:80])
	}
}

func TestDroppedTurnsKeepUserMessagesAndPairings(t *testing.T) {
	useSpill(t)
	const correction = "Do not change the public API."
	history := readHistory(4)
	history = append(history, llm.Message{Role: "user", Content: correction}, llm.Message{Role: "assistant", Content: "Understood."}, llm.Message{Role: "user", Content: "Continue."})
	for i := 4; i < 40; i++ {
		history = append(history, readTurn(i, outputBytes)...)
	}
	const target = 6 << 10
	out := contextbudget.Policy{}.Compact(history, target)
	if got := contextbudget.MessageBytes(out); got > target {
		t.Fatalf("compacted history = %d bytes, want at most %d", got, target)
	}
	assertPaired(t, out)
	texts := contents(out)
	if texts[0] != history[0].Content || texts[1] != history[1].Content || !slices.Contains(texts, correction) {
		t.Fatalf("messages = %q, want the system prompt, the task and the correction kept", texts)
	}
	if last := out[len(out)-1]; last.ToolCallID != "call_39" {
		t.Fatalf("last message answers %q, want the newest turn kept", last.ToolCallID)
	}
}

func TestDroppedTurnsLeaveOneReadableNote(t *testing.T) {
	useSpill(t)
	history := readHistory(40)
	const target = 6 << 10
	out := contextbudget.Policy{}.Compact(history, target)
	for i := 40; i < 60; i++ {
		out = append(out, readTurn(i, outputBytes)...)
	}
	out = contextbudget.Policy{}.Compact(out, target)
	var notes []string
	for _, message := range out {
		if strings.HasPrefix(message.Content, contextbudget.CompactedTurns) {
			notes = append(notes, message.Content)
		}
	}
	if len(notes) != 1 {
		t.Fatalf("notes = %d, want one that stands for every dropped turn", len(notes))
	}
	transcript := savedText(t, notes[0])
	if !strings.Contains(transcript, "f41.go") {
		t.Fatalf("transcript = %q, want the calls of the turns dropped last", transcript[:200])
	}
	if earlier := savedText(t, transcript); !strings.Contains(earlier, "f0.go") {
		t.Fatalf("earlier transcript = %q, want the calls of the turns dropped first", earlier[:200])
	}
}

func TestAnEarlierNoteIsCountedOnceWithItsReplacement(t *testing.T) {
	useSpill(t)
	const kept = "second reply"
	history := []llm.Message{
		{Role: "user", Content: "the task"},
		{Role: "user", Content: contextbudget.CompactedTurns + strings.Repeat("n", 2000)},
		{Role: "assistant", Content: strings.Repeat("a", 700)},
		{Role: "assistant", Content: kept + strings.Repeat("b", 700)},
	}
	for range 4 {
		history = append(history, llm.Message{Role: "assistant", Content: "ok"})
	}
	out := contextbudget.Policy{}.Compact(history, contextbudget.MessageBytes(history)-900)
	if !slices.ContainsFunc(out, func(message llm.Message) bool { return strings.HasPrefix(message.Content, kept) }) {
		t.Fatalf("messages = %q, want the second reply kept because the new note replaces the old one", contents(out))
	}
}

func TestManyUserMessagesDropOldestFirst(t *testing.T) {
	useSpill(t)
	history := []llm.Message{{Role: "user", Content: "the task"}}
	for i := range 400 {
		history = append(history, llm.Message{Role: "user", Content: fmt.Sprintf("request %d", i)}, llm.Message{Role: "assistant", Content: "ok"})
	}
	const target = 6 << 10
	out := contextbudget.Policy{}.Compact(history, target)
	if got := contextbudget.MessageBytes(out); got > target {
		t.Fatalf("compacted history = %d bytes, want at most %d", got, target)
	}
	texts := contents(out)
	if texts[0] != "the task" || !slices.Contains(texts, "request 398") || slices.Contains(texts, "request 0") {
		t.Fatalf("messages = %q, want the task and the newest requests", texts)
	}
}

func TestUserTurnsAreKeptOnceTheHistoryFits(t *testing.T) {
	useSpill(t)
	const userTurns, target = 12, 4000
	history := []llm.Message{{Role: "system", Content: "sys"}}
	for i := range userTurns {
		history = append(history, llm.Message{Role: "user", Content: fmt.Sprintf("%02d", i) + strings.Repeat("u", 178)})
	}
	for i := range 5 {
		history = append(history, readTurn(i, outputBytes)...)
	}
	history[len(history)-1].Content = "ok"
	out := contextbudget.Policy{}.Compact(history, target)
	kept := 0
	for _, message := range out {
		if message.Role == "user" && !strings.HasPrefix(message.Content, contextbudget.CompactedTurns) {
			kept++
		}
	}
	if got := contextbudget.MessageBytes(out); got > target || kept != userTurns {
		t.Fatalf("compacted history = %d bytes with %d user turns, want all %d within %d bytes", got, kept, userTurns, target)
	}
}

func fakeToken() string { return "ghp_" + strings.Repeat("a1B2c3D4", 5) }

func TestMaskedOutputIsSavedWithoutItsSecrets(t *testing.T) {
	useSpill(t)
	history := readHistory(8)
	history[3].Content = fakeToken() + " " + history[3].Content
	out := contextbudget.Policy{}.Compact(history, contextbudget.MessageBytes(history)-outputBytes/2)
	if got := savedText(t, out[3].Content); strings.Contains(got, fakeToken()) || !strings.Contains(got, "github_token") {
		t.Fatalf("saved output starts %q, want the token replaced by its name", got[:60])
	}
}

func TestClippedArgumentsAreSavedWithoutTheirSecrets(t *testing.T) {
	useSpill(t)
	history := writeCallHistory(encodedArguments(t, map[string]any{"path": writtenPath, "content": fakeToken() + " " + strings.Repeat("x", 12000)}))
	out := compactedToTokens(history, 400)
	got := decodedArguments(t, out[1].ToolCalls[0].Arguments)["content"].(string)
	if saved := savedText(t, got); strings.Contains(got+saved, fakeToken()) || !strings.Contains(saved, "github_token") {
		t.Fatalf("clipped content = %q, want the token in neither the history nor the saved text", got)
	}
}

func TestMaskedImagesAreReportedAsLost(t *testing.T) {
	useSpill(t)
	history := readHistory(5)
	history[3].Images = []llm.Image{{Data: []byte("image")}}
	out := contextbudget.Policy{}.Compact(history, contextbudget.MessageBytes(history)-1)
	if got := out[3].Content; !strings.Contains(got, "not recoverable: 1") {
		t.Fatalf("masked output = %q, want it to say that an image is gone", got)
	}
}

func TestDroppedImagesAreReportedInTheNote(t *testing.T) {
	useSpill(t)
	history := readHistory(40)
	history[3].Images = []llm.Image{{Data: []byte("image")}}
	history[3].Content = "a screenshot"
	out := contextbudget.Policy{}.Compact(history, 6<<10)
	note := slices.IndexFunc(out, func(message llm.Message) bool {
		return strings.HasPrefix(message.Content, contextbudget.CompactedTurns)
	})
	if note < 0 || !strings.Contains(out[note].Content, "not recoverable: 1") {
		t.Fatalf("messages = %q, want a note that says an image is gone", contents(out))
	}
}

func TestNewestTurnIsClippedInsteadOfDropped(t *testing.T) {
	useSpill(t)
	history := readHistory(1)
	const target = 2 << 10
	out := contextbudget.Policy{}.Compact(history, target)
	if len(out) != len(history) || contextbudget.MessageBytes(out) > target {
		t.Fatalf("compacted history = %d messages and %d bytes, want %d messages within %d", len(out), contextbudget.MessageBytes(out), len(history), target)
	}
	if got := savedText(t, out[3].Content); got != history[3].Content {
		t.Fatalf("saved output = %d bytes, want the original %d", len(got), len(history[3].Content))
	}
	if len(history[3].Content) < outputBytes {
		t.Fatal("the caller's history was changed")
	}
}

func TestCompactedHistoryLeavesHeadroomForLaterTurns(t *testing.T) {
	useSpill(t)
	budget := contextbudget.Budget{Window: 20_000}
	out := contextbudget.Policy{}.Compact(readHistory(12), budget.Target())
	out = append(out, readTurn(12, outputBytes)...)
	if tokens := contextbudget.PromptTokens(out, nil); budget.Exceeded(tokens) {
		t.Fatalf("prompt = %d tokens one turn after compaction, want it still within the budget", tokens)
	}
}

func TestOldImagesAreMasked(t *testing.T) {
	useSpill(t)
	history := readHistory(5)
	history[1].Images = []llm.Image{{Data: []byte("image")}}
	history[3].Images = []llm.Image{{Data: []byte("image")}}
	history[3].Content = "a screenshot"
	out := contextbudget.Policy{}.Compact(history, contextbudget.MessageBytes(history)-1)
	if len(out[1].Images) != 1 || len(out[3].Images) != 0 || len(history[3].Images) != 1 {
		t.Fatalf("images = %d in the task and %d in the old result, want only the old result's gone", len(out[1].Images), len(out[3].Images))
	}
	if !strings.Contains(out[3].Content, "a screenshot") {
		t.Fatalf("masked image result = %q, want its short text kept", out[3].Content)
	}
}

func BenchmarkCompact(b *testing.B) {
	useSpill(b)
	messages := readHistory(20)
	b.ReportAllocs()
	b.SetBytes(int64(contextbudget.MessageBytes(messages)))
	for b.Loop() {
		contextbudget.Policy{}.Compact(messages, 51<<10)
	}
}

func TestReplayedReasoningCountsAgainstTheWindow(t *testing.T) {
	messages := []llm.Message{{Role: "assistant", Content: "done"}}
	before := contextbudget.MessageBytes(messages)
	messages[0].Reasoning = strings.Repeat("x", 8000)
	if got := contextbudget.MessageBytes(messages) - before; got != 8000 {
		t.Fatalf("reasoning used %d bytes, want 8000", got)
	}
}

func TestDroppedUserMessagesLeaveTheirWordsAcrossCompactions(t *testing.T) {
	useSpill(t)
	history := []llm.Message{{Role: "system", Content: "You are a worker."}, {Role: "user", Content: "Refactor authentication."}, {Role: "user", Content: "Keep the public API. " + strings.Repeat("detail ", 80)}}
	grow := func(turns int) {
		for i := range turns {
			history = append(history, llm.Message{Role: "user", Content: fmt.Sprintf("note %d %s", i, strings.Repeat("y", 600))})
		}
		history = append(history, readTurn(turns, outputBytes)...)
	}
	const target = 8000
	for round := range 2 {
		grow(16 - 8*round)
		history = contextbudget.Policy{}.Compact(history, target)
		if size := contextbudget.MessageBytes(history); size > target {
			t.Fatalf("round %d leaves %d bytes, want at most %d", round, size, target)
		}
		all := strings.Join(contents(history), "\n")
		if !strings.Contains(all, contextbudget.SaidEarlier) || strings.Count(all, contextbudget.CompactedTurns) != 1 {
			t.Fatalf("round %d kept %q, want one note with what the user said", round, all)
		}
		if round == 0 && !strings.Contains(all, "- Keep the public API.") {
			t.Fatalf("round %d lost the constraint: %q", round, all)
		}
	}
}

func TestRecentEditsRetireOnlySupersededReads(t *testing.T) {
	useSpill(t)
	history := readHistory(4)
	history[3].Content = strings.Repeat(history[3].Content, 5)
	history[7].Failed = true
	history[9].Content += "<working-context run=\"demo\">keep this</working-context>"
	calls := []llm.ToolCall{{ID: "edit", Name: "edit_file", Arguments: `{"edits":[{"path":"./f0.go"},{"path":"f2.go"},{"path":"f3.go"}]}`}, {ID: "failed", Name: "write", Arguments: `{"path":"f1.go"}`}}
	results := []llm.Message{{Role: "tool", ToolCallID: "edit", Content: "ok"}, {Role: "tool", ToolCallID: "failed", Failed: true}}
	out := (contextbudget.Policy{}).AfterEdits(history, calls, results)
	if !strings.Contains(out[3].Content, "File edited") || savedText(t, out[3].Content) != history[3].Content {
		t.Fatal("missing recoverable earlier version")
	}
	for _, i := range []int{5, 7, 9} {
		if out[i].Content != history[i].Content {
			t.Fatalf("lost result %d", i)
		}
	}
	assertPaired(t, out)
}

func TestKeepStaleReadsSkipsRetirement(t *testing.T) {
	useSpill(t)
	history := readHistory(4)
	history[3].Content = strings.Repeat(history[3].Content, 5)
	calls := []llm.ToolCall{{ID: "edit", Name: "edit_file", Arguments: `{"path":"f0.go"}`}}
	results := []llm.Message{{Role: "tool", ToolCallID: "edit", Content: "ok"}}
	out := (contextbudget.Policy{KeepStaleReads: true}).AfterEdits(history, calls, results)
	if out[3].Content != history[3].Content {
		t.Fatal("KeepStaleReads retired an earlier read")
	}
}

func TestAnEditKeepsAnEarlyReadWhoseRemovalWouldResendMoreThanItSaves(t *testing.T) {
	useSpill(t)
	history := readHistory(6)
	edited := func(path string) []llm.Message {
		calls := []llm.ToolCall{{ID: "edit", Name: "edit_file", Arguments: `{"path":"` + path + `"}`}}
		return (contextbudget.Policy{}).AfterEdits(history, calls, []llm.Message{{Role: "tool", ToolCallID: "edit", Content: "ok"}})
	}
	if out := edited("f0.go"); out[3].Content != history[3].Content {
		t.Fatal("rewrote the start of a cached prompt to drop one small read")
	}
	if out := edited("f5.go"); !strings.HasPrefix(out[13].Content, contextbudget.CompactedOutput) || out[3].Content != history[3].Content {
		t.Fatal("kept the latest read after its file changed")
	}
}

func TestAPreviewedEditRetiresNothing(t *testing.T) {
	useSpill(t)
	history := readHistory(1)
	calls := []llm.ToolCall{{ID: "edit", Name: "edit_file", Arguments: `{"path":"f0.go","preview":true}`}}
	out := (contextbudget.Policy{}).AfterEdits(history, calls, []llm.Message{{Role: "tool", ToolCallID: "edit", Content: "ok"}})
	if out[3].Content != history[3].Content {
		t.Fatal("retired a read though no file changed")
	}
}

func TestCompactionPrefersFilesNamedInTheTask(t *testing.T) {
	useSpill(t)
	history := readHistory(7)
	history[1].Content = "Fix f0.go"
	out := (contextbudget.Policy{}).Compact(history, contextbudget.MessageBytes(history)-outputBytes/2)
	if out[3].Content != history[3].Content || !strings.HasPrefix(out[5].Content, contextbudget.CompactedOutput) {
		t.Fatal("discarded the requested source before unrelated output")
	}
}
