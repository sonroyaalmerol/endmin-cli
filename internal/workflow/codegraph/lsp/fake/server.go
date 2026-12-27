// Package fake runs a scripted language server over stdio in a copy of the
// test binary, so that clients are tested without one installed.
package fake

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph/lsp"
)

const scriptVariable = "ENDMIN_LSPTEST_SCRIPT"

type Script struct {
	Replies map[string]json.RawMessage `json:"replies"`
	Errors  map[string]string          `json:"errors"`
	Silent  []string                   `json:"silent"`
	Exits   []string                   `json:"exits"`
	Log     string                     `json:"log"`
}

type request struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type reply struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *replyError     `json:"error,omitempty"`
}

type replyError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func Main() {
	encoded, scripted := os.LookupEnv(scriptVariable)
	if !scripted {
		return
	}
	var script Script
	if err := json.Unmarshal([]byte(encoded), &script); err != nil {
		os.Exit(2)
	}
	if err := script.serve(os.Stdin, os.Stdout); err != nil && !errors.Is(err, io.EOF) {
		os.Exit(1)
	}
	os.Exit(0)
}

func (s Script) Launcher(launch lsp.Launcher) lsp.Launcher {
	return func(ctx context.Context, command lsp.Command) (io.ReadWriteCloser, error) {
		encoded, err := json.Marshal(s)
		if err != nil {
			return nil, err
		}
		command.Argv = []string{os.Args[0]}
		command.Env = append(os.Environ(), scriptVariable+"="+string(encoded))
		return launch(ctx, command)
	}
}

func (s Script) Received() ([]string, error) {
	data, err := os.ReadFile(s.Log)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n"), err
}

func (s Script) serve(in io.Reader, out io.Writer) error {
	reader := bufio.NewReader(in)
	for {
		asked, err := read(reader)
		if err != nil {
			return err
		}
		if err := s.record(asked); err != nil {
			return err
		}
		switch {
		case slices.Contains(s.Exits, asked.Method):
			return nil
		case asked.ID == nil || slices.Contains(s.Silent, asked.Method):
			continue
		}
		answer := reply{JSONRPC: "2.0", ID: asked.ID, Result: s.Replies[asked.Method]}
		if message, failed := s.Errors[asked.Method]; failed {
			answer.Error = &replyError{Code: 1, Message: message}
		} else if answer.Result == nil {
			answer.Result = json.RawMessage("null")
		}
		body, err := json.Marshal(answer)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(out, "Content-Length: %d\r\n\r\n%s", len(body), body); err != nil {
			return err
		}
	}
}

func (s Script) record(asked request) (err error) {
	if s.Log == "" {
		return nil
	}
	file, err := os.OpenFile(s.Log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	_, err = fmt.Fprintf(file, "%s %s\n", asked.Method, asked.Params)
	return err
}

func read(reader *bufio.Reader) (request, error) {
	length := 0
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return request{}, err
		}
		header := strings.TrimSpace(line)
		if header == "" {
			break
		}
		if value, found := strings.CutPrefix(header, "Content-Length:"); found {
			if length, err = strconv.Atoi(strings.TrimSpace(value)); err != nil {
				return request{}, err
			}
		}
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(reader, body); err != nil {
		return request{}, err
	}
	var asked request
	return asked, json.Unmarshal(body, &asked)
}
