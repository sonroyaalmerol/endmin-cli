package base

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPermitBlocksInternalAddresses(t *testing.T) {
	blocked := []string{
		"127.0.0.1",
		"::1",
		"::ffff:127.0.0.1",
		"0.0.0.0",
		"10.1.2.3",
		"172.16.0.1",
		"192.168.1.1",
		"169.254.169.254",
		"fe80::1",
		"fd00::1",
		"100.64.0.1",
		"64:ff9b::7f00:1",
		"::7f00:1",
		"64:ff9b:1::a00:1",
		"2002:7f00:1::1",
		"2002:a00:1::1",
		"ff02::1",
		"255.255.255.255",
	}
	for _, value := range blocked {
		t.Run(value, func(t *testing.T) {
			if err := (NetPolicy{}).Permit(netip.MustParseAddr(value)); !errors.Is(err, ErrBlocked) {
				t.Fatalf("Permit(%s) = %v, want ErrBlocked", value, err)
			}
		})
	}
}

func TestPermitAllowsPublicAddresses(t *testing.T) {
	for _, value := range []string{"1.1.1.1", "2606:4700::1111", "64:ff9b::101:101", "2002:101:101::1"} {
		t.Run(value, func(t *testing.T) {
			if err := (NetPolicy{}).Permit(netip.MustParseAddr(value)); err != nil {
				t.Fatalf("Permit(%s) = %v", value, err)
			}
		})
	}
}

func TestPermitHonorsAllowList(t *testing.T) {
	policy := NetPolicy{Allow: []netip.Prefix{netip.MustParsePrefix("10.0.0.5/32")}}
	if err := policy.Permit(netip.MustParseAddr("10.0.0.5")); err != nil {
		t.Fatalf("Permit(10.0.0.5) = %v", err)
	}
	if err := policy.Permit(netip.MustParseAddr("10.0.0.6")); !errors.Is(err, ErrBlocked) {
		t.Fatalf("Permit(10.0.0.6) = %v, want ErrBlocked", err)
	}
}

func TestParsePrefix(t *testing.T) {
	p, err := ParsePrefix(" 10.0.0.5 ")
	if err != nil {
		t.Fatal(err)
	}
	if p.Bits() != 32 || p.String() != "10.0.0.5/32" {
		t.Fatalf("prefix = %v", p)
	}
	if _, err := ParsePrefix("nope"); err == nil {
		t.Fatal("ParsePrefix(nope) succeeded")
	}
}

func TestClientBlocksLoopback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	resp, err := (NetPolicy{}).Client().Get(server.URL)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("the client reached loopback")
	}
	if !errors.Is(err, ErrBlocked) && !strings.Contains(err.Error(), ErrBlocked.Error()) {
		t.Fatalf("err = %v, want ErrBlocked", err)
	}
}

func TestClientAllowsLoopbackWhenPermitted(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	policy := NetPolicy{Allow: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	resp, err := policy.Client().Get(server.URL)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestClientRefusesRedirects(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/final" {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Redirect(w, r, "/final", http.StatusFound)
	}))
	defer server.Close()
	policy := NetPolicy{Allow: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	resp, err := policy.Client().Get(server.URL)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("the client followed a redirect")
	}
	if hits.Load() != 0 {
		t.Fatalf("the redirect target was reached %d times", hits.Load())
	}
}

func TestClientHasNoTimeout(t *testing.T) {
	if got := (&NetPolicy{}).Client().Timeout; got != 0 {
		t.Fatalf("Timeout = %v", got)
	}
}

func TestCheckURLBlocksInternalTargets(t *testing.T) {
	for _, raw := range []string{"http://127.0.0.1:11434/v1", "http://localhost/x", "http://[::1]/"} {
		t.Run(raw, func(t *testing.T) {
			if err := (NetPolicy{}).CheckURL(t.Context(), raw, nil); !errors.Is(err, ErrBlocked) {
				t.Fatalf("CheckURL(%s) = %v, want ErrBlocked", raw, err)
			}
		})
	}
}

func TestCheckURLAcceptsPublicTargets(t *testing.T) {
	if err := (NetPolicy{}).CheckURL(t.Context(), "https://api.openai.com/v1", nil); err != nil {
		t.Fatalf("CheckURL = %v", err)
	}
}
