package auth

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

func freeAddress(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must.OK(t, err)
	defer func() { _ = ln.Close() }()
	return ln.Addr().String()
}

func TestTheBrowserComesBackWithItsCode(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	redirect := "http://" + freeAddress(t) + "/callback"
	link := "https://idp.example/auth?" + url.Values{"redirect_uri": {redirect}, "state": {"s1"}}.Encode()
	back, err := ListenFor(ctx, link, "Example")
	must.OK(t, err)
	came := make(chan string, 1)
	go func() {
		at, err := back.Wait(ctx)
		if err != nil {
			t.Error(err)
		}
		came <- at
	}()
	for _, step := range []struct {
		state  string
		status int
	}{{"other", http.StatusNotFound}, {"s1", http.StatusOK}} {
		resp, err := http.Get(redirect + "?code=abc&state=" + step.state)
		must.OK(t, err)
		_ = resp.Body.Close()
		if resp.StatusCode != step.status {
			t.Fatalf("state %s: status = %d, want %d", step.state, resp.StatusCode, step.status)
		}
	}
	must.Contain(t, <-came, "code=abc")
}

func TestAnAbandonedSignInGivesUpItsAddress(t *testing.T) {
	redirect := "http://" + freeAddress(t) + "/callback"
	ctx, cancel := context.WithCancel(context.Background())
	back, err := Listen(ctx, redirect, "s1", "Example")
	must.OK(t, err)
	cancel()
	if _, err := back.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want canceled", err)
	}
	if _, err := Listen(context.Background(), redirect, "s2", "Example"); err != nil {
		t.Fatalf("the next sign-in cannot listen: %v", err)
	}
}

func TestOnlyThisMachineIsListenedOn(t *testing.T) {
	for _, redirect := range []string{"https://localhost:8976/cb", "http://example.com:80/cb", "http://0.0.0.0:8976/cb", "http://localhost/cb", ""} {
		if _, err := Listen(context.Background(), redirect, "s", "Example"); err == nil {
			t.Errorf("%q was listened on", redirect)
		}
	}
}
