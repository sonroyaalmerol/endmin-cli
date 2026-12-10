package worker_test

import (
	"bytes"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
)

func askpassRequest(t *testing.T, sock, prompt string) string {
	t.Helper()
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(conn, prompt+"\n"); err != nil {
		t.Fatalf("write prompt: %v", err)
	}
	reply, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("read reply: %v", err)
	}
	return string(reply)
}

func TestAskpassServesOnce(t *testing.T) {
	runtimeDir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	sock, stop, err := worker.StartAskpass("s3cret-pass")
	if err != nil {
		t.Fatalf("StartAskpass: %v", err)
	}
	if !strings.HasPrefix(filepath.Dir(sock), runtimeDir) {
		t.Fatalf("socket %q is outside %q", sock, runtimeDir)
	}
	if got := askpassRequest(t, sock, "user@host's password: "); got != "s3cret-pass\n" {
		t.Fatalf("first reply = %q", got)
	}
	if got := askpassRequest(t, sock, "user@host's password: "); got != "" {
		t.Fatalf("second reply = %q, want empty", got)
	}
	stop()
	if _, err := os.Stat(filepath.Dir(sock)); !os.IsNotExist(err) {
		t.Fatalf("askpass dir still exists: %v", err)
	}
	stop()
}

func TestAskpassRejectsOtherPrompts(t *testing.T) {
	sock, stop, err := worker.StartAskpass("s3cret-pass")
	if err != nil {
		t.Fatalf("StartAskpass: %v", err)
	}
	defer stop()
	for _, prompt := range []string{
		"Enter passphrase for key '/home/u/.ssh/id_ed25519': ",
		"Are you sure you want to continue connecting (yes/no/[fingerprint])? ",
		"Verification code: ",
		"Continue? ",
	} {
		if got := askpassRequest(t, sock, prompt); got != "" {
			t.Fatalf("prompt %q reply = %q, want empty", prompt, got)
		}
	}
	if got := askpassRequest(t, sock, "Password: "); got != "s3cret-pass\n" {
		t.Fatalf("denied prompts consumed the secret: %q", got)
	}
	if got := askpassRequest(t, sock, "Password: "); got != "" {
		t.Fatalf("third reply = %q, want empty", got)
	}
}

func TestAskpassClient(t *testing.T) {
	sock, stop, err := worker.StartAskpass("s3cret-pass")
	if err != nil {
		t.Fatalf("StartAskpass: %v", err)
	}
	defer stop()
	var out bytes.Buffer
	if code := worker.AskpassClient(sock, "user@host's password: ", &out); code != 0 {
		t.Fatalf("AskpassClient = %d, want 0", code)
	}
	if out.String() != "s3cret-pass\n" {
		t.Fatalf("client output = %q", out.String())
	}
	var denied bytes.Buffer
	if code := worker.AskpassClient(sock, "user@host's password: ", &denied); code == 0 {
		t.Fatalf("second AskpassClient = 0, want non-zero")
	}
	if denied.Len() != 0 {
		t.Fatalf("denied output = %q", denied.String())
	}
}

func TestAskpassClientRejectsNonSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-a-socket")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	var out bytes.Buffer
	if code := worker.AskpassClient(path, "Password: ", &out); code == 0 {
		t.Fatalf("regular file = 0, want non-zero")
	}
	if out.Len() != 0 {
		t.Fatalf("regular file output = %q", out.String())
	}
	if code := worker.AskpassClient(filepath.Join(t.TempDir(), "missing"), "Password: ", &out); code == 0 {
		t.Fatalf("missing socket = 0, want non-zero")
	}
	if out.Len() != 0 {
		t.Fatalf("missing socket output = %q", out.String())
	}
}
