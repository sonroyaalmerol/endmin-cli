package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

func longOutput() string {
	var long strings.Builder
	for line := 1; line <= 80; line++ {
		fmt.Fprintf(&long, "long output line %03d: the workflow read returned a wide result row\n", line)
	}
	return long.String()
}

func expandSteps() []step {
	block := acpContent(longOutput())
	return []step{
		{Update: textChunk("agent_message_chunk", "EXPAND-DEMO the tool output follows.")},
		{Update: update("tool_call", map[string]any{
			"toolCallId": "exp-1",
			"title":      "Run mcp_workflow_workflow_read",
			"status":     "in_progress",
			"rawInput":   map[string]any{"path": "big.log"},
			"content":    block,
		})},
		{DelayMS: 60000},
	}
}

func thinkSteps() []step {
	thought := strings.Repeat("THINKTOGGLE-ALPHA reasoning about the repository layout in detail. ", 8) + "THINKTOGGLE-OMEGA"
	return []step{
		{Update: textChunk("agent_thought_chunk", thought)},
		{DelayMS: 60000},
	}
}

func idleSteps() []step {
	return []step{
		{Update: textChunk("agent_thought_chunk", "INTERRUPT-ALPHA the turn is running before the interrupt.")},
		{DelayMS: 60000},
	}
}

func acpContent(text string) []any {
	return []any{map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": text}}}
}

type envelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   any             `json:"error,omitempty"`
}

type step struct {
	DelayMS int             `json:"delay_ms,omitempty"`
	Update  json.RawMessage `json:"update,omitempty"`
	Stop    string          `json:"stop,omitempty"`
}

type server struct {
	mu        sync.Mutex
	out       *bufio.Writer
	trace     *os.File
	session   int
	steps     []step
	cancel    chan struct{}
	canceled  bool
	replayed  bool
	failFirst bool
	failed    bool
}

func main() {
	if len(os.Args) > 2 && os.Args[1] == "--emit-script" {
		variant := ""
		if len(os.Args) > 3 {
			variant = os.Args[3]
		}
		if err := writeScript(os.Args[2], variant); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	steps, err := loadScript(os.Getenv("FAKEACP_SCRIPT"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakeacp:", err)
		os.Exit(1)
	}
	s := &server{
		out:       bufio.NewWriter(os.Stdout),
		steps:     steps,
		failFirst: os.Getenv("FAKEACP_FAIL_FIRST") != "",
	}
	if path := os.Getenv("FAKEACP_TRACE"); path != "" {
		file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			fmt.Fprintln(os.Stderr, "fakeacp:", err)
			os.Exit(1)
		}
		s.trace = file
		defer file.Close()
	}
	if err := s.serve(); err != nil {
		fmt.Fprintln(os.Stderr, "fakeacp:", err)
		os.Exit(1)
	}
}

func loadScript(path string) ([]step, error) {
	if strings.TrimSpace(path) == "" {
		return defaultSteps(), nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(data), "\n")
	steps := make([]step, 0, len(lines))
	for index, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var item step
		if err := json.Unmarshal([]byte(line), &item); err != nil {
			return nil, fmt.Errorf("script line %d: %w", index+1, err)
		}
		steps = append(steps, item)
	}
	return steps, nil
}

func writeScript(path, variant string) error {
	steps := defaultSteps()
	switch variant {
	case "expand":
		steps = expandSteps()
	case "think":
		steps = thinkSteps()
	case "idle":
		steps = idleSteps()
	}
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	writer := bufio.NewWriter(file)
	for _, item := range steps {
		data, err := json.Marshal(item)
		if err != nil {
			file.Close()
			return err
		}
		if _, err := writer.Write(append(data, '\n')); err != nil {
			file.Close()
			return err
		}
	}
	if err := writer.Flush(); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}

func update(kind string, payload map[string]any) json.RawMessage {
	body := map[string]any{"sessionUpdate": kind}
	for key, value := range payload {
		body[key] = value
	}
	data, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	return data
}

func textChunk(kind, text string) json.RawMessage {
	return update(kind, map[string]any{"content": map[string]any{"type": "text", "text": text}})
}

func toolContent(text string) []any {
	return []any{map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": text}}}
}

func defaultSteps() []step {
	thought := strings.Repeat("THINK-ALPHA reasoning about the repository layout in detail. ", 9) + "THINK-OMEGA"
	message := "STREAM-ALPHA Streaming the answer token by token as the agent runs. " +
		strings.Repeat("The quick brown fox audits the repository and writes down what it finds. ", 18) +
		"\n\nSTREAM-OMEGA"
	var long strings.Builder
	for line := 1; line <= 80; line++ {
		fmt.Fprintf(&long, "long output line %03d: the workflow read returned a wide result row\n", line)
	}
	failure := "That file does not exist. Check the path and try again."
	return []step{
		{Update: textChunk("agent_thought_chunk", thought)},
		{DelayMS: 3000, Update: textChunk("agent_message_chunk", message)},
		{DelayMS: 500, Update: update("tool_call", map[string]any{
			"title":    "Run mcp_workflow_workflow_read",
			"status":   "pending",
			"rawInput": map[string]any{"path": "README.md"},
		})},
		{DelayMS: 400, Update: update("tool_call_update", map[string]any{
			"toolCallId": "tc-1",
			"status":     "in_progress",
		})},
		{DelayMS: 3000, Update: update("tool_call_update", map[string]any{
			"toolCallId": "tc-1",
			"status":     "completed",
			"content":    toolContent("i need you to check for bugs"),
			"rawOutput":  map[string]any{"output": "i need you to check for bugs"},
		})},
		{DelayMS: 300, Update: update("tool_call", map[string]any{
			"toolCallId": "tc-2",
			"title":      "Run mcp_workflow_workflow_read",
			"status":     "failed",
			"rawInput":   map[string]any{"path": "missing.md"},
			"content":    toolContent(failure),
			"rawOutput":  map[string]any{"output": failure},
		})},
		{DelayMS: 300, Update: update("tool_call", map[string]any{
			"toolCallId": "tc-3",
			"title":      "Run mcp_workflow_workflow_read",
			"status":     "completed",
			"rawInput":   map[string]any{"path": "big.log"},
			"content":    toolContent(long.String()),
			"rawOutput":  map[string]any{"output": long.String()},
		})},
		{DelayMS: 300, Update: textChunk("agent_message_chunk", "The demo turn is complete.")},
		{Stop: "end_turn"},
	}
}

func (s *server) serve() error {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var msg envelope
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			continue
		}
		if len(msg.ID) == 0 {
			if msg.Method == "session/cancel" {
				s.cancelPrompt()
			}
			continue
		}
		s.handle(&msg)
	}
	return scanner.Err()
}

func (s *server) handle(msg *envelope) {
	s.log("request " + msg.Method + " " + string(msg.Params))
	switch msg.Method {
	case "initialize":
		s.reply(msg.ID, map[string]any{
			"protocolVersion": 1,
			"agentCapabilities": map[string]any{
				"loadSession":        false,
				"promptCapabilities": map[string]any{},
				"sessionCapabilities": map[string]any{
					"close": map[string]any{},
				},
			},
			"agentInfo":   map[string]any{"name": "agy", "version": "1.5.22"},
			"authMethods": []any{},
		})
	case "session/new":
		s.mu.Lock()
		s.session++
		id := fmt.Sprintf("fake-acp-session-%d", s.session)
		s.mu.Unlock()
		s.reply(msg.ID, map[string]any{"sessionId": id, "models": fakeModels()})
	case "session/prompt":
		var params struct {
			SessionID string `json:"sessionId"`
		}
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			params.SessionID = "fake-acp-session-1"
		}
		s.startPrompt(msg.ID, params.SessionID)
	case "session/cancel":
		s.cancelPrompt()
	case "session/set_model", "session/set_mode", "session/set_config_option":
		s.reply(msg.ID, map[string]any{})
	case "session/load", "session/resume":
		s.reply(msg.ID, map[string]any{"sessionId": "fake-acp-session-1"})
	case "session/close", "authenticate":
		s.reply(msg.ID, map[string]any{})
	default:
		s.reply(msg.ID, map[string]any{})
	}
}

func fakeModels() map[string]any {
	return map[string]any{
		"availableModels": []any{
			map[string]any{"modelId": "gemini-4-neon-medium", "name": "Gemini 4 Neon Medium"},
			map[string]any{"modelId": "gemini-4-neon-high", "name": "Gemini 4 Neon High"},
		},
		"currentModelId": "gemini-4-neon-medium",
	}
}

func (s *server) startPrompt(id json.RawMessage, session string) {
	s.mu.Lock()
	s.cancel = make(chan struct{})
	s.canceled = false
	fail := s.failFirst && !s.failed
	if fail {
		s.failed = true
	}
	full := !s.replayed && !fail
	if !fail {
		s.replayed = true
	}
	cancel := s.cancel
	s.mu.Unlock()
	if fail {
		s.failPrompt(id)
		return
	}
	go s.replay(id, session, cancel, full)
}

func (s *server) failPrompt(id json.RawMessage) {
	s.write(envelope{JSONRPC: "2.0", ID: id, Error: map[string]any{"code": -32000, "message": "rate limit exceeded"}})
}

func (s *server) cancelPrompt() {
	s.mu.Lock()
	if s.cancel != nil && !s.canceled {
		s.canceled = true
		close(s.cancel)
	}
	s.mu.Unlock()
}

func (s *server) replay(id json.RawMessage, session string, cancel chan struct{}, full bool) {
	steps := s.steps
	if !full {
		steps = []step{{Update: textChunk("agent_message_chunk", "Stage complete.")}, {Stop: "end_turn"}}
	}
	for _, item := range steps {
		if item.DelayMS > 0 {
			timer := time.NewTimer(time.Duration(item.DelayMS) * time.Millisecond)
			select {
			case <-timer.C:
			case <-cancel:
				timer.Stop()
				s.finish(id, "cancelled")
				return
			}
		}
		select {
		case <-cancel:
			s.finish(id, "cancelled")
			return
		default:
		}
		if len(item.Update) > 0 {
			s.log("update " + string(item.Update))
			s.notify("session/update", map[string]any{
				"sessionId": session,
				"update":    item.Update,
			})
		}
		if item.Stop != "" {
			s.finish(id, item.Stop)
			return
		}
	}
	s.finish(id, "end_turn")
}

func (s *server) finish(id json.RawMessage, stop string) {
	s.mu.Lock()
	if s.canceled && stop != "cancelled" {
		stop = "cancelled"
	}
	s.mu.Unlock()
	s.reply(id, map[string]any{"stopReason": stop})
}

func (s *server) log(text string) {
	if s.trace == nil {
		return
	}
	s.mu.Lock()
	s.trace.WriteString(text + "\n")
	s.mu.Unlock()
}

func (s *server) reply(id json.RawMessage, result any) {
	s.write(envelope{JSONRPC: "2.0", ID: id, Result: result})
}

func (s *server) notify(method string, params any) {
	s.write(envelope{JSONRPC: "2.0", Method: method, Params: mustRaw(params)})
}

func mustRaw(value any) json.RawMessage {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return data
}

func (s *server) write(msg envelope) {
	data, err := json.Marshal(msg)
	if err != nil {
		return
	}
	s.mu.Lock()
	s.out.Write(append(data, '\n'))
	s.out.Flush()
	s.mu.Unlock()
}
