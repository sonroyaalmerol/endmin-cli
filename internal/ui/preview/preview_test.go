package preview

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// plainNode is a tailnet that is only this machine's loopback.
type plainNode struct {
	up    bool
	login string
	at    map[string]string
	fail  error
}

func (n *plainNode) Status() (bool, string, string) { return n.up, "box.tail.ts.net", n.login }
func (n *plainNode) Wanted() bool                   { return true }
func (n *plainNode) HasCertificate() bool           { return false }
func (n *plainNode) Listen(addr string) (net.Listener, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err == nil {
		n.at[addr] = ln.Addr().String()
	}
	return ln, err
}
func (n *plainNode) ListenTLS(string) (net.Listener, error) { return nil, errors.New("no TLS") }
func (n *plainNode) ListenFunnel(addr string) (net.Listener, error) {
	if n.fail != nil {
		return nil, n.fail
	}
	return n.Listen(addr)
}

func newService(t *testing.T, node Node) (*Service, *Viewers) {
	t.Helper()
	viewers := NewViewers()
	s := New(t.Context(), Options{Node: node, Viewers: viewers})
	t.Cleanup(func() { _ = s.Close() })
	return s, viewers
}

// devServer answers only to localhost, as Vite and others do, and echoes one
// line over an upgraded connection.
func devServer(t *testing.T) (port string) {
	t.Helper()
	var own string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != own || r.Header.Get("Origin") != "" && r.Header.Get("Origin") != "http://"+own {
			http.Error(w, "Blocked request. This host is not allowed: "+r.Host+" "+r.Header.Get("Origin"), http.StatusForbidden)
			return
		}
		switch {
		case r.Header.Get("Upgrade") == "websocket":
			conn, rw, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = conn.Close() }()
			_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
			_ = rw.Flush()
			line, _ := rw.ReadString('\n')
			_, _ = rw.WriteString("echo " + line)
			_ = rw.Flush()
		case r.URL.Path == "/old":
			http.Redirect(w, r, "http://"+own+"/new?a=b", http.StatusFound)
		default:
			_, _ = fmt.Fprintf(w, "app %s cookies=%d", r.URL.RequestURI(), len(r.Cookies()))
		}
	}))
	t.Cleanup(srv.Close)
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	own = "localhost:" + port
	return port
}

func fetch(t *testing.T, client *http.Client, link string, header ...string) (int, string, http.Header) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, link, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		if header[i] == "Host" {
			req.Host = header[i+1]
		}
		req.Header.Set(header[i], header[i+1])
	}
	if client == nil {
		client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body), resp.Header
}

func yours(t *testing.T, p Preview) string {
	t.Helper()
	for _, link := range p.Links {
		if link.Yours {
			return link.URL
		}
	}
	t.Fatalf("no link for the viewer: %+v", p)
	return ""
}

func TestTheLinkFitsWhereTheUserIs(t *testing.T) {
	port := devServer(t)
	node := &plainNode{up: true, at: map[string]string{}}
	s, viewers := newService(t, node)
	here := netip.MustParseAddr("127.0.0.1")
	for _, tc := range []struct {
		name   string
		viewer Viewer
		want   string
	}{
		{"on this machine", Viewer{Kind: Local}, "http://localhost:" + port + "/admin?x=1"},
		{"on the tailnet", Viewer{Kind: Tailnet}, "http://box.tail.ts.net:" + port + "/admin?x=1"},
		{"over ssh", Viewer{Kind: Direct, Client: here, Server: here}, "http://127.0.0.1:"},
	} {
		leave := viewers.Join(tc.name, tc.viewer)
		p, err := s.Open(t.Context(), tc.name, "http://localhost:"+port+"/admin?x=1", nil, false)
		if err != nil {
			t.Fatal(err)
		}
		link := yours(t, p)
		if !strings.HasPrefix(link, tc.want) || !strings.HasSuffix(link, "/admin?x=1") {
			t.Errorf("%s: link = %s, want %s…", tc.name, link, tc.want)
		}
		if tc.viewer.Kind != Tailnet {
			if status, body, _ := fetch(t, nil, link); status != http.StatusOK || !strings.HasPrefix(body, "app /admin?x=1") {
				t.Errorf("%s: %d %s", tc.name, status, body)
			}
		}
		leave()
	}
}

func TestADevServerBelievesItIsOnLocalhost(t *testing.T) {
	port := devServer(t)
	node := &plainNode{up: true, at: map[string]string{}}
	s, _ := newService(t, node)
	if _, err := s.Open(t.Context(), "r", port, nil, false); err != nil {
		t.Fatal(err)
	}
	at, name := node.at[":"+port], "box.tail.ts.net:"+port
	if status, body, _ := fetch(t, nil, "http://"+at+"/", "Host", name, "Origin", "http://"+name); status != http.StatusOK {
		t.Fatalf("the server refused its preview: %d %s", status, body)
	}
	if status, _, _ := fetch(t, nil, "http://"+at+"/", "Host", name, "Origin", "https://evil.example"); status != http.StatusForbidden {
		t.Fatalf("another site's origin was passed off as the server's own: %d", status)
	}
	if _, _, header := fetch(t, nil, "http://"+at+"/old", "Host", name); header.Get("Location") != "/new?a=b" {
		t.Fatalf("Location = %q, want it on the preview", header.Get("Location"))
	}
	conn, err := net.Dial("tcp", at)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(conn, "GET /hmr HTTP/1.1\r\nHost: %s\r\nOrigin: http://%s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", name, name); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("websocket: %v %v", resp, err)
	}
	if _, err := io.WriteString(conn, "hi\n"); err != nil {
		t.Fatal(err)
	}
	if line, err := reader.ReadString('\n'); err != nil || line != "echo hi\n" {
		t.Fatalf("over the websocket came %q, %v", line, err)
	}
}

func TestADirectLinkIsOnlyForTheUsersMachine(t *testing.T) {
	port := devServer(t)
	s, viewers := newService(t, nil)
	defer viewers.Join("r", Viewer{Kind: Direct, Client: netip.MustParseAddr("192.0.2.7"), Server: netip.MustParseAddr("127.0.0.1")})()
	p, err := s.Open(t.Context(), "r", port, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if status, _, _ := fetch(t, nil, yours(t, p)); status != http.StatusForbidden {
		t.Fatalf("a stranger got %d", status)
	}
	if !strings.Contains(p.Hint, "/setup") {
		t.Fatalf("hint = %q, want how to reach it from elsewhere", p.Hint)
	}
}

func TestAPublicLinkNeedsItsKey(t *testing.T) {
	port := devServer(t)
	node := &plainNode{up: true, at: map[string]string{}}
	s, _ := newService(t, node)
	p, err := s.Open(t.Context(), "r", "http://localhost:"+port+"/admin?x=1", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	var link *url.URL
	for _, l := range p.Links {
		if strings.HasPrefix(l.URL, "https://") {
			link, err = url.Parse(l.URL)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if link == nil || link.Host != "box.tail.ts.net:8443" {
		t.Fatalf("links = %+v, want a public one", p.Links)
	}
	at := "http://" + node.at[":8443"]
	for _, path := range []string{"/", "/admin", "/.endmin/guess/admin"} {
		if status, body, _ := fetch(t, nil, at+path); status != http.StatusNotFound || strings.Contains(body, "app") {
			t.Errorf("%s without the key: %d %s", path, status, body)
		}
	}
	status, _, header := fetch(t, nil, at+link.RequestURI())
	if status != http.StatusSeeOther || header.Get("Location") != "/admin?x=1" {
		t.Fatalf("the link: %d to %q", status, header.Get("Location"))
	}
	cookie, _, _ := strings.Cut(header.Get("Set-Cookie"), ";")
	if status, body, _ := fetch(t, nil, at+"/admin?x=1", "Cookie", cookie+"; mine=1"); status != http.StatusOK || body != "app /admin?x=1 cookies=1" {
		t.Fatalf("with the key: %d %s; the app sees its own cookie and not the key", status, body)
	}
	key := strings.Split(strings.TrimPrefix(link.Path, "/.endmin/"), "/")[0]
	if _, _, header := fetch(t, nil, at+"/.endmin/"+key+"//evil.example/x"); strings.HasPrefix(header.Get("Location"), "//") {
		t.Fatalf("the link sends to another site: %s", header.Get("Location"))
	}

	node.fail = errors.New("Funnel not available")
	if _, err := s.Open(t.Context(), "other", devServer(t), nil, true); err == nil || !strings.Contains(err.Error(), "Funnel not available") {
		t.Fatalf("err = %v", err)
	}
	if left := s.List("other"); len(left) != 0 {
		t.Fatalf("a preview that failed is still shown: %+v", left)
	}
}

func TestAFolderIsShownWithoutItsSecrets(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{"dist/index.html": "home", "dist/app.js": "js", "dist/.env": "SECRET", "dist/.git/config": "SECRET", "outside.txt": "SECRET"} {
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(dir, "outside.txt"), filepath.Join(dir, "dist", "link.txt")); err != nil {
		t.Skip(err)
	}
	s, _ := newService(t, nil)
	p, err := s.Open(t.Context(), "r", "dist", []string{dir}, false)
	if err != nil {
		t.Fatal(err)
	}
	base := strings.TrimSuffix(p.Links[0].URL, "/")
	for path, want := range map[string]string{"/": "home", "/app.js": "js", "/users/7": "home"} {
		if status, body, _ := fetch(t, nil, base+path); status != http.StatusOK || body != want {
			t.Errorf("%s = %d %q, want %q", path, status, body, want)
		}
	}
	for _, path := range []string{"/.env", "/.git/config", "/link.txt", "/%2e%2e/outside.txt", "/missing.js"} {
		if status, body, _ := fetch(t, nil, base+path); status == http.StatusOK || strings.Contains(body, "SECRET") {
			t.Errorf("%s = %d %q, want nothing", path, status, body)
		}
	}
	if status, _, _ := fetch(t, nil, base+"/", "Host", "evil.example:80"); status != http.StatusMisdirectedRequest {
		t.Errorf("another site's name got %d", status)
	}
	for _, ask := range []string{"..", "/etc", "dist/.git", filepath.Join("dist", "link.txt", "..", "..", "..")} {
		if _, err := s.Open(t.Context(), "r", ask, []string{dir}, false); err == nil {
			t.Errorf("%s was shown", ask)
		}
	}
}

func TestWhatCannotBeShownSaysWhy(t *testing.T) {
	s, _ := newService(t, nil)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, closed, _ := net.SplitHostPort(ln.Addr().String())
	_ = ln.Close()
	for ask, want := range map[string]string{
		closed:                "start the server first",
		"https://example.com": "not on this machine",
		"70000":               "no port",
	} {
		if _, err := s.Open(t.Context(), "r", ask, nil, false); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", ask, err, want)
		}
	}
	if _, err := s.Open(t.Context(), "r", devServer(t), nil, true); err == nil || !strings.Contains(err.Error(), "/setup") {
		t.Errorf("a public link without a tailnet: %v", err)
	}
}

func TestAPreviewFollowsTheUserAndEndsWithTheRun(t *testing.T) {
	port := devServer(t)
	told := make(chan string, 4)
	node := &plainNode{up: true, at: map[string]string{}}
	viewers := NewViewers()
	s := New(t.Context(), Options{Node: node, Viewers: viewers, Announce: func(runID, _ string, link Link) { told <- runID + " " + link.URL }})
	t.Cleanup(func() { _ = s.Close() })
	viewers.Join("r", Viewer{Kind: Local})()
	if _, err := s.Open(t.Context(), "r", port, nil, false); err != nil {
		t.Fatal(err)
	}
	viewers.Join("r", Viewer{Kind: Local})()
	viewers.Join("other", Viewer{Kind: Tailnet})()
	viewers.Join("r", Viewer{Kind: Tailnet})()
	viewers.Join("r", Viewer{Kind: Tailnet})()
	select {
	case got := <-told:
		if want := "r http://box.tail.ts.net:" + port; got != want {
			t.Fatalf("told %q, want %q", got, want)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the user was not told of the link for where they are now")
	}
	s.RunEnded("r")
	if _, err := net.DialTimeout("tcp", node.at[":"+port], time.Second); err == nil {
		t.Fatal("the preview is still served after its run")
	}
	select {
	case again := <-told:
		t.Fatalf("told again: %s", again)
	default:
	}
}

func TestWhereSSHUsersAre(t *testing.T) {
	for connection, want := range map[string]string{
		"192.168.1.5 50000 192.168.1.9 22":  "192.168.1.5 at 192.168.1.9",
		"100.70.1.2 50000 100.70.1.9 22":    "100.70.1.2 at 100.70.1.9",
		"203.0.113.5 50000 198.51.100.9 22": "203.0.113.5 at 198.51.100.9",
		"203.0.113.5 50000 10.0.0.9 22":     "", // behind a NAT that forwards ssh
		"127.0.0.1 50000 127.0.0.1 22":      "local",
		"":                                  "",
		"nonsense":                          "",
	} {
		got := ""
		if viewer, ok := FromSSH(connection); ok {
			got = "local"
			if viewer.Kind == Direct {
				got = viewer.Client.String() + " at " + viewer.Server.String()
			}
		}
		if got != want {
			t.Errorf("%q: %q, want %q", connection, got, want)
		}
	}
}
