package main

import (
	"bufio"
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// bridgeListener publishes the bridge endpoint the test binary dials. Unix hosts
// get a filesystem socket under a temp dir; Windows has no Unix domain sockets in
// the standard library, so the bridge is published on loopback TCP and the
// endpoint is the listener's host:port address.
func bridgeListener(t *testing.T) (endpoint string, ln net.Listener) {
	t.Helper()
	if runtime.GOOS == "windows" {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		return ln.Addr().String(), ln
	}
	socket := filepath.Join(t.TempDir(), "bridge.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	return socket, ln
}

func buildBinary(t *testing.T) string {
	t.Helper()
	name := "endmin-cli"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	bin := filepath.Join(t.TempDir(), name)
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v: %s", err, out)
	}
	return bin
}

func TestBinary(t *testing.T) {
	bin := buildBinary(t)
	t.Run("version", func(t *testing.T) {
		out, err := exec.Command(bin, "version").CombinedOutput()
		if err != nil {
			t.Fatalf("version: %v: %s", err, out)
		}
		if !strings.HasPrefix(strings.TrimSpace(string(out)), "endmin-cli ") {
			t.Fatalf("version output = %q", out)
		}
	})
	t.Run("mcp-bridge", func(t *testing.T) {
		socket, listener := bridgeListener(t)
		defer func() { _ = listener.Close() }()
		const token = "test-token"
		serverErr := make(chan error, 1)
		go func() {
			conn, err := listener.Accept()
			if err != nil {
				serverErr <- err
				return
			}
			defer func() { _ = conn.Close() }()
			if err := conn.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
				serverErr <- err
				return
			}
			reader := bufio.NewReader(conn)
			line, err := reader.ReadString('\n')
			if err != nil {
				serverErr <- fmt.Errorf("read token: %w", err)
				return
			}
			if strings.TrimSpace(line) != token {
				serverErr <- fmt.Errorf("token = %q", strings.TrimSpace(line))
				return
			}
			payload, err := reader.ReadString('\n')
			if err != nil {
				serverErr <- fmt.Errorf("read payload: %w", err)
				return
			}
			if _, err := fmt.Fprintf(conn, "echo: %s", payload); err != nil {
				serverErr <- err
				return
			}
			serverErr <- nil
		}()

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, "mcp-bridge", "--socket", socket)
		cmd.Env = append(os.Environ(), "ENDMIN_BRIDGE_TOKEN="+token)
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(stdin, "hello\n"); err != nil {
			t.Fatal(err)
		}
		if err := stdin.Close(); err != nil {
			t.Fatal(err)
		}
		output, err := bufio.NewReader(stdout).ReadString('\n')
		if err != nil {
			t.Fatalf("read stdout: %v: %s", err, stderr.String())
		}
		if output != "echo: hello\n" {
			t.Fatalf("output = %q", output)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatalf("wait: %v: %s", err, stderr.String())
		}
		if err := <-serverErr; err != nil {
			t.Fatal(err)
		}
	})
}

func TestChooseMode(t *testing.T) {
	tests := []struct {
		name      string
		rpc       bool
		tui       bool
		stdinTTY  bool
		stdoutTTY bool
		want      serveMode
		wantErr   bool
	}{
		{name: "rpc flag", rpc: true, want: serveRPC},
		{name: "tui flag", tui: true, want: serveTUI},
		{name: "conflict", rpc: true, tui: true, wantErr: true},
		{name: "tty default", stdinTTY: true, stdoutTTY: true, want: serveTUI},
		{name: "non tty default", stdinTTY: false, stdoutTTY: false, want: serveRPC},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := chooseMode(test.rpc, test.tui, test.stdinTTY, test.stdoutTTY)
			if test.wantErr {
				if err == nil {
					t.Fatal("chooseMode returned a nil error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != test.want {
				t.Fatalf("mode = %v, want %v", got, test.want)
			}
		})
	}
}

func TestCheckResumeFlags(t *testing.T) {
	tests := []struct {
		name    string
		mode    serveMode
		cont    bool
		res     bool
		wantErr string
	}{
		{name: "none", mode: serveTUI},
		{name: "continue", mode: serveTUI, cont: true},
		{name: "resume", mode: serveTUI, res: true},
		{name: "rpc continue", mode: serveRPC, cont: true, wantErr: "--continue/--resume require the terminal UI"},
		{name: "rpc resume", mode: serveRPC, res: true, wantErr: "--continue/--resume require the terminal UI"},
		{name: "conflict", mode: serveTUI, cont: true, res: true, wantErr: "--continue and --resume are mutually exclusive"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := checkResumeFlags(test.mode, test.cont, test.res)
			if test.wantErr == "" {
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if err == nil || err.Error() != test.wantErr {
				t.Fatalf("err = %v, want %q", err, test.wantErr)
			}
		})
	}
}

func TestResumeFlagParsing(t *testing.T) {
	tests := []struct {
		name string
		args []string
		cont bool
		res  bool
	}{
		{name: "long continue", args: []string{"--continue"}, cont: true},
		{name: "short continue", args: []string{"-c"}, cont: true},
		{name: "long resume", args: []string{"--resume"}, res: true},
		{name: "short resume", args: []string{"-r"}, res: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			flags := flag.NewFlagSet(test.name, flag.ContinueOnError)
			var cont, res bool
			registerResumeFlags(flags, &cont, &res)
			if err := flags.Parse(test.args); err != nil {
				t.Fatalf("parse: %v", err)
			}
			if cont != test.cont || res != test.res {
				t.Fatalf("continue = %v, resume = %v", cont, res)
			}
		})
	}
}

func TestRunRejectsResumeFlagsInRPC(t *testing.T) {
	t.Setenv("ENDMIN_DIR", t.TempDir())
	if err := run([]string{"--rpc", "-c"}); err == nil || err.Error() != "--continue/--resume require the terminal UI" {
		t.Fatalf("err = %v", err)
	}
	if err := run([]string{"--tui", "-r", "-c"}); err == nil || err.Error() != "--continue and --resume are mutually exclusive" {
		t.Fatalf("err = %v", err)
	}
}
