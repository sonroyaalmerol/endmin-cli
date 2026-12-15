package webui_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/webui"
)

func TestCreateAndReadSession(t *testing.T) {
	store, clk := openStore(t)
	user := upsert(t, store, identity("https://id.example.test", "one"))
	data := webui.AccountSessionData{
		UserID:       user.ID,
		IDToken:      "id-token",
		RefreshToken: "refresh-token",
		SID:          "sid-1",
		Expires:      clk.Now().Add(time.Hour),
		AccessExpiry: clk.Now().Add(time.Minute),
	}
	token, err := store.CreateSession(data)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if token == "" {
		t.Fatal("CreateSession returned an empty token")
	}
	got, stored, err := store.Session(token)
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if got.ID != user.ID {
		t.Fatalf("user = %q, want %q", got.ID, user.ID)
	}
	if stored.IDToken != data.IDToken || stored.RefreshToken != data.RefreshToken || stored.SID != data.SID {
		t.Fatalf("session data = %+v", stored)
	}
	if _, _, err := store.Session("unknown"); !errors.Is(err, webui.ErrAccountNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestSessionTokenIsNotStoredVerbatim(t *testing.T) {
	store, clk := openStore(t)
	user := upsert(t, store, identity("https://id.example.test", "one"))
	token, err := store.CreateSession(webui.AccountSessionData{UserID: user.ID, Expires: clk.Now().Add(time.Hour)})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sum := sha256.Sum256([]byte(token))
	key := hex.EncodeToString(sum[:])
	if key == token {
		t.Fatal("the session token is stored verbatim")
	}
	store.SetClock(func() time.Time { return clk.Now().Add(2 * time.Hour) })
	if _, _, err := store.Session(token); !errors.Is(err, webui.ErrAccountNotFound) {
		t.Fatalf("expired session err = %v, want ErrNotFound", err)
	}
}

func TestCreateSessionPrunesExpiredSessions(t *testing.T) {
	store, clk := openStore(t)
	user := upsert(t, store, identity("https://id.example.test", "one"))
	first, err := store.CreateSession(webui.AccountSessionData{UserID: user.ID, Expires: clk.Now().Add(time.Minute)})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	clk.Advance(2 * time.Minute)
	if _, err := store.CreateSession(webui.AccountSessionData{UserID: user.ID, Expires: clk.Now().Add(time.Hour)}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, _, err := store.Session(first); !errors.Is(err, webui.ErrAccountNotFound) {
		t.Fatalf("err = %v, want the expired session pruned", err)
	}
}

func TestCreateSessionRejectsInvalidData(t *testing.T) {
	store, clk := openStore(t)
	user := upsert(t, store, identity("https://id.example.test", "one"))
	if _, err := store.CreateSession(webui.AccountSessionData{Expires: clk.Now().Add(time.Hour)}); !errors.Is(err, webui.ErrInvalidSession) {
		t.Fatalf("err = %v, want ErrInvalidSession", err)
	}
	if _, err := store.CreateSession(webui.AccountSessionData{UserID: user.ID}); !errors.Is(err, webui.ErrInvalidSession) {
		t.Fatalf("err = %v, want ErrInvalidSession", err)
	}
	if _, err := store.CreateSession(webui.AccountSessionData{UserID: "missing", Expires: clk.Now().Add(time.Hour)}); !errors.Is(err, webui.ErrAccountNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if _, err := store.CreateSession(webui.AccountSessionData{UserID: user.ID, Expires: clk.Now()}); !errors.Is(err, webui.ErrInvalidSession) {
		t.Fatalf("err = %v, want ErrInvalidSession", err)
	}
}

func TestUpdateAndDeleteSession(t *testing.T) {
	store, clk := openStore(t)
	user := upsert(t, store, identity("https://id.example.test", "one"))
	token, err := store.CreateSession(webui.AccountSessionData{UserID: user.ID, AccessExpiry: clk.Now().Add(time.Minute), Expires: clk.Now().Add(time.Hour)})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	refreshed := webui.AccountSessionData{UserID: user.ID, RefreshToken: "refresh", AccessExpiry: clk.Now().Add(2 * time.Minute), Expires: clk.Now().Add(time.Hour)}
	if err := store.UpdateSession(token, refreshed); err != nil {
		t.Fatalf("UpdateSession: %v", err)
	}
	_, stored, err := store.Session(token)
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if stored.RefreshToken != "refresh" {
		t.Fatalf("session data = %+v", stored)
	}
	if err := store.UpdateSession("unknown", refreshed); !errors.Is(err, webui.ErrAccountNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if err := store.DeleteSession(token); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if _, _, err := store.Session(token); !errors.Is(err, webui.ErrAccountNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if err := store.DeleteSession(""); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
}

func TestRevokeSessions(t *testing.T) {
	store, clk := openStore(t)
	one := upsert(t, store, identity("https://id.example.test", "one"))
	two := upsert(t, store, identity("https://id.example.test", "two"))
	first, err := store.CreateSession(webui.AccountSessionData{UserID: one.ID, Expires: clk.Now().Add(time.Hour)})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	second, err := store.CreateSession(webui.AccountSessionData{UserID: one.ID, Expires: clk.Now().Add(time.Hour)})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	other, err := store.CreateSession(webui.AccountSessionData{UserID: two.ID, Expires: clk.Now().Add(time.Hour)})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := store.RevokeSessions(one.ID); err != nil {
		t.Fatalf("RevokeSessions: %v", err)
	}
	if _, _, err := store.Session(first); !errors.Is(err, webui.ErrAccountNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if _, _, err := store.Session(second); !errors.Is(err, webui.ErrAccountNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if _, _, err := store.Session(other); err != nil {
		t.Fatalf("Session: %v", err)
	}
}

func TestRevokeBySIDRequiresTheIssuer(t *testing.T) {
	store, clk := openStore(t)
	one := upsert(t, store, identity("https://id.example.test", "one"))
	two := upsert(t, store, identity("https://other.example.test", "two"))
	matching, err := store.CreateSession(webui.AccountSessionData{UserID: one.ID, SID: "sid-1", Expires: clk.Now().Add(time.Hour)})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	foreign, err := store.CreateSession(webui.AccountSessionData{UserID: two.ID, SID: "sid-1", Expires: clk.Now().Add(time.Hour)})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	revoked, err := store.RevokeBySID("https://id.example.test", "sid-1")
	if err != nil {
		t.Fatalf("RevokeBySID: %v", err)
	}
	if len(revoked) != 1 || revoked[0] != one.ID {
		t.Fatalf("revoked = %v, want [%s]", revoked, one.ID)
	}
	if _, _, err := store.Session(matching); !errors.Is(err, webui.ErrAccountNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if _, _, err := store.Session(foreign); err != nil {
		t.Fatalf("Session: %v", err)
	}
	if revoked, err := store.RevokeBySID("", "sid-1"); err != nil || revoked != nil {
		t.Fatalf("RevokeBySID = %v, %v", revoked, err)
	}
}

func TestRevokeBySubject(t *testing.T) {
	store, clk := openStore(t)
	one := upsert(t, store, identity("https://id.example.test", "one"))
	two := upsert(t, store, identity("https://id.example.test", "two"))
	matching, err := store.CreateSession(webui.AccountSessionData{UserID: one.ID, Expires: clk.Now().Add(time.Hour)})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	other, err := store.CreateSession(webui.AccountSessionData{UserID: two.ID, Expires: clk.Now().Add(time.Hour)})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := store.RevokeBySubject("https://id.example.test", "one"); err != nil {
		t.Fatalf("RevokeBySubject: %v", err)
	}
	if _, _, err := store.Session(matching); !errors.Is(err, webui.ErrAccountNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if _, _, err := store.Session(other); err != nil {
		t.Fatalf("Session: %v", err)
	}
	if _, err := store.RevokeBySubject("https://other.example.test", "one"); err != nil {
		t.Fatalf("RevokeBySubject: %v", err)
	}
}

func TestHasSessions(t *testing.T) {
	store, clk := openStore(t)
	user := upsert(t, store, identity("https://id.example.test", "sessions"))
	has, err := store.HasSessions(user.ID)
	if err != nil {
		t.Fatalf("HasSessions: %v", err)
	}
	if has {
		t.Fatal("HasSessions reported a session for an unknown user")
	}
	token, err := store.CreateSession(webui.AccountSessionData{UserID: user.ID, Expires: clk.Now().Add(time.Hour)})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	has, err = store.HasSessions(user.ID)
	if err != nil {
		t.Fatalf("HasSessions: %v", err)
	}
	if !has {
		t.Fatal("HasSessions missed the live session")
	}
	store.SetClock(func() time.Time { return clk.Now().Add(2 * time.Hour) })
	has, err = store.HasSessions(user.ID)
	if err != nil {
		t.Fatalf("HasSessions: %v", err)
	}
	if has {
		t.Fatal("HasSessions counted an expired session")
	}
	if err := store.DeleteSession(token); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
}
