package worker

import (
	"bufio"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	AskpassEnv         = "SNRY_MWP_ASKPASS"
	askpassPromptLimit = 1024
	askpassTimeout     = 10 * time.Second
	askpassDialTimeout = 5 * time.Second
	askpassDirPrefix   = "snry-mwp-askpass-"
	askpassSocketName  = "s"
)

var (
	askpassNoPeer = errors.New(AskpassNoPeer)
)

type askpassServer struct {
	mu     sync.Mutex
	served bool
	secret string
}

func StartAskpass(secret string) (string, func(), error) {
	dir, err := os.MkdirTemp(askpassRuntimeDir(), askpassDirPrefix)
	if err != nil {
		return "", nil, err
	}
	cleanup := func() {
		if err := os.RemoveAll(dir); err != nil {
			return
		}
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		cleanup()
		return "", nil, err
	}
	sock := filepath.Join(dir, askpassSocketName)
	listener, err := net.Listen("unix", sock)
	if err != nil {
		cleanup()
		return "", nil, err
	}
	server := &askpassServer{secret: secret}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go server.handle(conn)
		}
	}()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			if err := listener.Close(); err != nil {
				return
			}
			cleanup()
		})
	}
	return sock, stop, nil
}

func (s *askpassServer) handle(conn net.Conn) {
	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			return
		}
	}()
	uid, err := peerUID(conn)
	if err != nil || uid != os.Getuid() {
		return
	}
	if err := conn.SetDeadline(time.Now().Add(askpassTimeout)); err != nil {
		return
	}
	reader := bufio.NewReader(io.LimitReader(conn, askpassPromptLimit))
	prompt, err := reader.ReadString('\n')
	if err != nil || !askpassPromptAllowed(prompt) {
		return
	}
	s.mu.Lock()
	if s.served {
		s.mu.Unlock()
		return
	}
	s.served = true
	secret := s.secret
	s.mu.Unlock()
	if _, err := io.WriteString(conn, secret+"\n"); err != nil {
		return
	}
}

func askpassPromptAllowed(prompt string) bool {
	lower := strings.ToLower(prompt)
	if !strings.Contains(lower, "password") {
		return false
	}
	return !strings.Contains(lower, "passphrase") &&
		!strings.Contains(lower, "verification") &&
		!strings.Contains(lower, "yes/no")
}

func askpassRuntimeDir() string {
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		return dir
	}
	return os.TempDir()
}

func AskpassClient(sock, prompt string, out io.Writer) int {
	if sock == "" {
		return 1
	}
	info, err := os.Stat(sock)
	if err != nil || info.Mode()&os.ModeSocket == 0 {
		return 1
	}
	conn, err := net.DialTimeout("unix", sock, askpassDialTimeout)
	if err != nil {
		return 1
	}
	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			return
		}
	}()
	if err := conn.SetDeadline(time.Now().Add(askpassTimeout)); err != nil {
		return 1
	}
	if _, err := io.WriteString(conn, prompt+"\n"); err != nil {
		return 1
	}
	reply, err := io.ReadAll(io.LimitReader(conn, askpassPromptLimit))
	if err != nil && len(reply) == 0 {
		return 1
	}
	if len(reply) == 0 {
		return 1
	}
	if out != nil {
		if _, err := out.Write(reply); err != nil {
			return 1
		}
	}
	return 0
}
