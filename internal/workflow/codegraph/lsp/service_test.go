package lsp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/jsonrpc"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph/lsp"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/codegraph/lsp/fake"
)

func TestMain(m *testing.M) {
	fake.Main()
	os.Exit(m.Run())
}

func workspace(t *testing.T) (lsp.Command, lsp.Position) {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "a.go")
	if err := os.WriteFile(path, []byte("package a\n\nfunc Old() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return lsp.Command{Root: root}, lsp.Position{Path: path, Point: lsp.Point{Line: 2, Character: 5}}
}

func script(t *testing.T, replies map[string]string) fake.Script {
	t.Helper()
	made := fake.Script{Replies: map[string]json.RawMessage{}, Log: filepath.Join(t.TempDir(), "log")}
	for method, body := range replies {
		made.Replies[method] = json.RawMessage(body)
	}
	return made
}

type idleClock struct{ fire []func() }

func (c *idleClock) after(_ time.Duration, fire func()) func() {
	c.fire = append(c.fire, fire)
	return func() {}
}

func service(t *testing.T, served fake.Script, config lsp.Config) (*lsp.Service, *int) {
	t.Helper()
	started := new(int)
	launch := served.Launcher(lsp.Process)
	config.Launch = func(ctx context.Context, command lsp.Command) (io.ReadWriteCloser, error) {
		*started++
		return launch(ctx, command)
	}
	made := lsp.NewService(config)
	t.Cleanup(func() {
		if err := made.Close(); err != nil {
			t.Errorf("Close = %v, want the server stopped cleanly", err)
		}
	})
	return made, started
}

func methods(t *testing.T, served fake.Script) []string {
	t.Helper()
	received, err := served.Received()
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range received {
		received[i], _, _ = strings.Cut(line, " ")
	}
	return received
}

func waitFor(t *testing.T, served fake.Script, method string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !slices.Contains(methods(t, served), method) {
		if time.Now().After(deadline) {
			t.Fatalf("server never received %s", method)
		}
		runtime.Gosched()
	}
}

func TestReferencesComeFromOneServerInPathAndLineOrder(t *testing.T) {
	command, at := workspace(t)
	uri := lsp.URI(at.Path)
	served := script(t, map[string]string{"textDocument/references": `[
		{"uri":"` + uri + `","range":{"start":{"line":7,"character":1},"end":{"line":7,"character":4}}},
		{"uri":"` + uri + `","range":{"start":{"line":2,"character":5},"end":{"line":2,"character":8}}}]`})
	asked, started := service(t, served, lsp.Config{})
	want := []lsp.Location{{Path: at.Path, Line: 3, Column: 6}, {Path: at.Path, Line: 8, Column: 2}}
	for range 2 {
		got, err := asked.References(t.Context(), command, at)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("References = %v (%v), want %v", got, err, want)
		}
	}
	if *started != 1 {
		t.Fatalf("servers started = %d, want the first one reused", *started)
	}
}

func TestAChangedFileIsReportedBeforeTheNextQuestion(t *testing.T) {
	command, at := workspace(t)
	served := script(t, nil)
	asked, _ := service(t, served, lsp.Config{})
	if _, err := asked.References(t.Context(), command, at); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(command.Root, "b.go"), []byte("package a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := asked.References(t.Context(), command, at); err != nil {
		t.Fatal(err)
	}
	got := methods(t, served)
	want := []string{"initialize", "initialized", "textDocument/references", "textDocument/didOpen", "workspace/didChangeWatchedFiles", "textDocument/references"}
	if !slices.Equal(got, want) {
		t.Fatalf("server received %v, want %v so that it rereads the new file", got, want)
	}
}

func TestAnIdleServerIsStoppedAndTheNextQuestionStartsOne(t *testing.T) {
	command, at := workspace(t)
	served := script(t, nil)
	clock := &idleClock{}
	asked, started := service(t, served, lsp.Config{After: clock.after})
	if _, err := asked.References(t.Context(), command, at); err != nil {
		t.Fatal(err)
	}
	clock.fire[0]()
	if got := methods(t, served); !slices.Contains(got, "shutdown") {
		t.Fatalf("server received %v after being idle, want shutdown", got)
	}
	if _, err := asked.References(t.Context(), command, at); err != nil || *started != 2 {
		t.Fatalf("after idling, References = %v and servers started = %d, want a second one", err, *started)
	}
}

func TestAnIdleTimerFromBeforeALaterUseLeavesTheServerRunning(t *testing.T) {
	command, at := workspace(t)
	clock := &idleClock{}
	asked, started := service(t, script(t, nil), lsp.Config{After: clock.after})
	for range 2 {
		if _, err := asked.References(t.Context(), command, at); err != nil {
			t.Fatal(err)
		}
	}
	clock.fire[0]()
	if _, err := asked.References(t.Context(), command, at); err != nil || *started != 1 {
		t.Fatalf("References = %v and servers started = %d, want the used server kept", err, *started)
	}
}

func TestAServerThatDoesNotAnswerInTimeIsUnavailable(t *testing.T) {
	command, at := workspace(t)
	served := script(t, nil)
	served.Silent = []string{"textDocument/references"}
	asked, _ := service(t, served, lsp.Config{Timeout: time.Second})
	if _, err := asked.References(t.Context(), command, at); !errors.Is(err, lsp.ErrUnavailable) {
		t.Fatalf("References = %v, want ErrUnavailable after the timeout", err)
	}
}

func TestAServerThatExitsIsUnavailable(t *testing.T) {
	command, at := workspace(t)
	served := script(t, nil)
	served.Exits = []string{"textDocument/references"}
	asked, _ := service(t, served, lsp.Config{})
	if _, err := asked.References(t.Context(), command, at); !errors.Is(err, lsp.ErrUnavailable) {
		t.Fatalf("References = %v, want ErrUnavailable when the server exits", err)
	}
}

func TestAMissingServerIsUnavailable(t *testing.T) {
	command, at := workspace(t)
	command.Argv = []string{filepath.Join(command.Root, "no-such-server")}
	asked := lsp.NewService(lsp.Config{Launch: lsp.Process})
	if _, err := asked.References(t.Context(), command, at); !errors.Is(err, lsp.ErrUnavailable) {
		t.Fatalf("References = %v, want ErrUnavailable without a server program", err)
	}
}

func TestACancelledQuestionReportsTheCancellationAndKeepsTheServer(t *testing.T) {
	command, at := workspace(t)
	served := script(t, nil)
	served.Silent = []string{"textDocument/implementation"}
	asked, started := service(t, served, lsp.Config{})
	if _, err := asked.References(t.Context(), command, at); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := asked.Implementations(ctx, command, at)
		done <- err
	}()
	waitFor(t, served, "textDocument/implementation")
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) || errors.Is(err, lsp.ErrUnavailable) {
		t.Fatalf("cancelled Implementations = %v, want context.Canceled and not ErrUnavailable", err)
	}
	if _, err := asked.References(t.Context(), command, at); err != nil || *started != 1 {
		t.Fatalf("after cancelling, References = %v and servers started = %d, want the same server", err, *started)
	}
}

type tappedTransport struct {
	io.ReadWriteCloser
	closed  chan struct{}
	close   sync.Once
	onWrite func(frame []byte, write func() (int, error), closed <-chan struct{}) (int, error)
}

func (w *tappedTransport) Write(frame []byte) (int, error) {
	return w.onWrite(frame, func() (int, error) { return w.ReadWriteCloser.Write(frame) }, w.closed)
}

func (w *tappedTransport) Close() error {
	w.close.Do(func() { close(w.closed) })
	return w.ReadWriteCloser.Close()
}

func TestCancellingWhileTheQuestionIsWritten(t *testing.T) {
	const asked = "textDocument/implementation"
	for name, tc := range map[string]struct {
		stuck   bool
		servers int
	}{
		"a write that ends keeps the server":     {servers: 1},
		"a write that is stuck costs the server": {stuck: true, servers: 2},
	} {
		t.Run(name, func(t *testing.T) {
			command, at := workspace(t)
			served := script(t, nil)
			served.Silent = []string{asked}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			started := 0
			launch := served.Launcher(lsp.Process)
			questions := lsp.NewService(lsp.Config{Launch: func(ctx context.Context, command lsp.Command) (io.ReadWriteCloser, error) {
				started++
				transport, err := launch(ctx, command)
				if err != nil {
					return nil, err
				}
				return &tappedTransport{ReadWriteCloser: transport, closed: make(chan struct{}), onWrite: func(frame []byte, write func() (int, error), closed <-chan struct{}) (int, error) {
					if !bytes.Contains(frame, []byte(asked)) {
						return write()
					}
					cancel()
					if tc.stuck {
						<-closed
						return 0, io.ErrClosedPipe
					}
					time.Sleep(20 * time.Millisecond)
					return write()
				}}, nil
			}})
			t.Cleanup(func() {
				if err := questions.Close(); err != nil {
					t.Errorf("Close = %v", err)
				}
			})
			if _, err := questions.Implementations(ctx, command, at); !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled Implementations = %v, want context.Canceled", err)
			}
			if _, err := questions.References(t.Context(), command, at); err != nil || started != tc.servers {
				t.Fatalf("after cancelling, References = %v and servers started = %d, want %d", err, started, tc.servers)
			}
		})
	}
}

func TestAServerErrorIsNotUnavailability(t *testing.T) {
	command, at := workspace(t)
	served := script(t, nil)
	served.Errors = map[string]string{"textDocument/rename": "cannot rename a builtin"}
	asked, _ := service(t, served, lsp.Config{})
	_, err := asked.Rename(t.Context(), command, at, "New")
	var refused *jsonrpc.Error
	if !errors.As(err, &refused) || errors.Is(err, lsp.ErrUnavailable) {
		t.Fatalf("Rename = %v, want the server's refusal", err)
	}
}

func TestDiagnosticsNameFilesFromTheRootWithOneBasedPositions(t *testing.T) {
	command, at := workspace(t)
	served := script(t, map[string]string{"textDocument/diagnostic": `{"items":[{"range":{"start":{"line":2,"character":5},"end":{"line":2,"character":8}},"message":"unused"}]}`})
	asked, _ := service(t, served, lsp.Config{})
	got, err := asked.Diagnostics(t.Context(), command, []string{at.Path})
	want := []projectcheck.Diagnostic{{File: "a.go", Line: 3, Col: 6, Msg: "unused"}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("Diagnostics = %v (%v), want %v", got, err, want)
	}
}

func TestARenameThatMovesAFileIsRefused(t *testing.T) {
	command, at := workspace(t)
	served := script(t, map[string]string{"textDocument/rename": `{"documentChanges":[{"kind":"rename","oldUri":"file:///a","newUri":"file:///b"}]}`})
	asked, _ := service(t, served, lsp.Config{})
	if _, err := asked.Rename(t.Context(), command, at, "New"); !errors.Is(err, lsp.ErrFileOperation) {
		t.Fatalf("Rename = %v, want ErrFileOperation because files are not moved", err)
	}
}

func edit(line, from, to int, text string) lsp.TextEdit {
	return lsp.TextEdit{Range: lsp.Range{Start: lsp.Point{Line: line, Character: from}, End: lsp.Point{Line: line, Character: to}}, NewText: text}
}

func TestApplyCountsColumnsInUTF16Units(t *testing.T) {
	got, err := lsp.Apply("a\n\"😀é\" + old + old\n", []lsp.TextEdit{edit(1, 14, 17, "second"), edit(1, 8, 11, "first")})
	want := "a\n\"😀é\" + first + second\n"
	if err != nil || got != want {
		t.Fatalf("Apply = %q (%v), want %q with the emoji counted as two units", got, err, want)
	}
}

func TestApplyRefusesEditsThatDoNotFitTheText(t *testing.T) {
	for name, edits := range map[string][]lsp.TextEdit{
		"a line past the end":   {edit(3, 0, 0, "x")},
		"a column past the end": {edit(0, 4, 5, "x")},
		"inside a surrogate":    {edit(1, 1, 2, "x")},
		"overlapping":           {edit(0, 0, 2, "x"), edit(0, 1, 3, "y")},
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := lsp.Apply("abc\n😀\n", edits); !errors.Is(err, lsp.ErrBadEdit) {
				t.Fatalf("Apply = %q (%v), want ErrBadEdit", got, err)
			}
		})
	}
}

func TestLiveGoplsFindsAReference(t *testing.T) {
	if _, err := exec.LookPath("gopls"); err != nil {
		t.Skip("gopls is not installed")
	}
	command, at := workspace(t)
	for name, content := range map[string]string{"go.mod": "module a\n\ngo 1.22\n", "b.go": "package a\n\nfunc use() { Old() }\n"} {
		if err := os.WriteFile(filepath.Join(command.Root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := filepath.EvalSymlinks(command.Root)
	if err != nil {
		t.Fatal(err)
	}
	command.Root, command.Argv, at.Path = root, []string{"gopls", "serve"}, filepath.Join(root, "a.go")
	asked := lsp.NewService(lsp.Config{Launch: lsp.Process})
	defer func() {
		if err := asked.Close(); err != nil {
			t.Errorf("Close = %v", err)
		}
	}()
	found, err := asked.References(t.Context(), command, at)
	if err != nil || len(found) != 2 {
		t.Fatalf("References = %v (%v), want the declaration and its use", found, err)
	}
	renamed, err := asked.Rename(t.Context(), command, at, "New")
	if err != nil || len(renamed) != 2 {
		t.Fatalf("Rename = %v (%v), want edits for both files", renamed, err)
	}
	if err := os.WriteFile(at.Path, []byte("package a\n\nfunc Old() { missing() }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	problems, err := asked.Diagnostics(t.Context(), command, []string{at.Path})
	if err != nil || len(problems) == 0 || !strings.Contains(problems[0].Msg, "missing") {
		t.Fatalf("Diagnostics = %v (%v), want the undefined name", problems, err)
	}
}
