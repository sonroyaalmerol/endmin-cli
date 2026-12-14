package accounts_test

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/accounts"
)

type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

func (c *clock) Advance(d time.Duration) { c.now = c.now.Add(d) }

func openStore(t *testing.T) (*accounts.Store, *clock) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "accounts.db")
	store, err := accounts.Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
		t.Fatalf("permissions = %o, want 600", perm)
	}
	c := &clock{now: time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)}
	store.SetClock(c.Now)
	return store, c
}

func identity(issuer, subject string) accounts.Identity {
	return accounts.Identity{Issuer: issuer, Subject: subject, Username: "user-" + subject, Email: subject + "@example.test"}
}

func upsert(t *testing.T, store *accounts.Store, id accounts.Identity) accounts.User {
	t.Helper()
	user, err := store.UpsertIdentity(id)
	if err != nil {
		t.Fatalf("UpsertIdentity: %v", err)
	}
	return user
}

func TestIdentityIDIsStableAndPathSafe(t *testing.T) {
	first := accounts.IdentityID("https://id.example.test", "subject-1")
	second := accounts.IdentityID("https://id.example.test", "subject-1")
	other := accounts.IdentityID("https://id.example.test", "subject-2")
	if first != second {
		t.Fatalf("IdentityID is not stable: %q != %q", first, second)
	}
	if first == other {
		t.Fatal("IdentityID collides across subjects")
	}
	if len(first) != 32 {
		t.Fatalf("IdentityID length = %d, want 32", len(first))
	}
	for _, r := range first {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			t.Fatalf("IdentityID %q is not lowercase hex", first)
		}
	}
	separated := accounts.IdentityID("https://id.example.test", "x")
	if separated == accounts.IdentityID("https://id.example.testx", "") {
		t.Fatal("IdentityID does not separate issuer and subject")
	}
}

func TestFirstUserBecomesAdmin(t *testing.T) {
	store, _ := openStore(t)
	first := upsert(t, store, identity("https://id.example.test", "first"))
	if !first.Admin {
		t.Fatal("the first user is not an admin")
	}
	second := upsert(t, store, identity("https://id.example.test", "second"))
	if second.Admin {
		t.Fatal("the second user became an admin")
	}
	count, err := store.Count()
	if err != nil {
		t.Fatalf("Count: %v", err)
	}
	if count != 2 {
		t.Fatalf("Count = %d, want 2", count)
	}
}

func TestUpsertUpdatesProfileAndKeepsAdmin(t *testing.T) {
	store, clk := openStore(t)
	first := upsert(t, store, identity("https://id.example.test", "one"))
	clk.Advance(time.Minute)
	updated := upsert(t, store, accounts.Identity{
		Issuer:   "https://id.example.test",
		Subject:  "one",
		Username: "renamed",
		Email:    "renamed@example.test",
		Name:     "Renamed Person",
	})
	if updated.ID != first.ID {
		t.Fatalf("ID = %q, want %q", updated.ID, first.ID)
	}
	if updated.Username != "renamed" || updated.Email != "renamed@example.test" || updated.Name != "Renamed Person" {
		t.Fatalf("profile = %+v", updated)
	}
	if !updated.Admin {
		t.Fatal("a claim-less update dropped the stored admin flag")
	}
	if !updated.LastLogin.After(first.LastLogin) {
		t.Fatalf("LastLogin = %v, want after %v", updated.LastLogin, first.LastLogin)
	}
	if !updated.Created.Equal(first.Created) {
		t.Fatalf("Created = %v, want %v", updated.Created, first.Created)
	}
}

func TestUpsertOverwritesAdminFromClaims(t *testing.T) {
	store, _ := openStore(t)
	admin := true
	upsert(t, store, accounts.Identity{Issuer: "https://id.example.test", Subject: "one", Admin: &admin})
	claim := upsert(t, store, accounts.Identity{Issuer: "https://id.example.test", Subject: "two", Admin: &admin})
	if !claim.Admin {
		t.Fatal("a claim-driven admin was not applied")
	}
	notAdmin := false
	demoted := upsert(t, store, accounts.Identity{Issuer: "https://id.example.test", Subject: "two", Admin: &notAdmin})
	if demoted.Admin {
		t.Fatal("a claim-driven demotion did not apply")
	}
}

func TestUsernameFallsBackToEmailThenSubject(t *testing.T) {
	store, _ := openStore(t)
	byEmail := upsert(t, store, accounts.Identity{Issuer: "https://id.example.test", Subject: "subject-a", Email: "a@example.test"})
	if byEmail.Username != "a@example.test" {
		t.Fatalf("Username = %q, want the email", byEmail.Username)
	}
	bySubject := upsert(t, store, accounts.Identity{Issuer: "https://id.example.test", Subject: "subject-b"})
	if bySubject.Username != "subject-b" {
		t.Fatalf("Username = %q, want the subject", bySubject.Username)
	}
}

func TestUpsertRejectsIncompleteIdentity(t *testing.T) {
	store, _ := openStore(t)
	if _, err := store.UpsertIdentity(accounts.Identity{Subject: "one"}); !errors.Is(err, accounts.ErrInvalidIdentity) {
		t.Fatalf("err = %v, want ErrInvalidIdentity", err)
	}
	if _, err := store.UpsertIdentity(accounts.Identity{Issuer: "https://id.example.test"}); !errors.Is(err, accounts.ErrInvalidIdentity) {
		t.Fatalf("err = %v, want ErrInvalidIdentity", err)
	}
}

func TestSetAdminKeepsTheLastAdmin(t *testing.T) {
	store, _ := openStore(t)
	admin := upsert(t, store, identity("https://id.example.test", "admin"))
	user := upsert(t, store, identity("https://id.example.test", "plain"))
	if err := store.SetAdmin(admin.ID, false); !errors.Is(err, accounts.ErrLastAdmin) {
		t.Fatalf("err = %v, want ErrLastAdmin", err)
	}
	if err := store.SetAdmin(user.ID, true); err != nil {
		t.Fatalf("SetAdmin: %v", err)
	}
	if err := store.SetAdmin(admin.ID, false); err != nil {
		t.Fatalf("SetAdmin: %v", err)
	}
	stored, err := store.User(user.ID)
	if err != nil {
		t.Fatalf("User: %v", err)
	}
	if !stored.Admin {
		t.Fatal("the promoted user is not an admin")
	}
}

func TestSetDisabledKeepsTheLastAdminAndDropsSessions(t *testing.T) {
	store, clk := openStore(t)
	admin := upsert(t, store, identity("https://id.example.test", "admin"))
	user := upsert(t, store, identity("https://id.example.test", "plain"))
	if err := store.SetDisabled(admin.ID, true); !errors.Is(err, accounts.ErrLastAdmin) {
		t.Fatalf("err = %v, want ErrLastAdmin", err)
	}
	token, err := store.CreateSession(accounts.SessionData{UserID: user.ID, Expires: clk.Now().Add(time.Hour)})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := store.SetDisabled(user.ID, true); err != nil {
		t.Fatalf("SetDisabled: %v", err)
	}
	if _, _, err := store.Session(token); !errors.Is(err, accounts.ErrNotFound) {
		t.Fatalf("Session err = %v, want ErrNotFound", err)
	}
	if _, err := store.CreateSession(accounts.SessionData{UserID: user.ID, Expires: clk.Now().Add(time.Hour)}); !errors.Is(err, accounts.ErrNotFound) {
		t.Fatalf("CreateSession err = %v, want ErrNotFound", err)
	}
	if err := store.SetDisabled(user.ID, false); err != nil {
		t.Fatalf("SetDisabled: %v", err)
	}
	if err := store.SetDisabled(admin.ID, true); !errors.Is(err, accounts.ErrLastAdmin) {
		t.Fatalf("err = %v, want ErrLastAdmin", err)
	}
}

func TestUsersIsSortedByUsername(t *testing.T) {
	store, _ := openStore(t)
	upsert(t, store, accounts.Identity{Issuer: "https://id.example.test", Subject: "c", Username: "zeta"})
	upsert(t, store, accounts.Identity{Issuer: "https://id.example.test", Subject: "a", Username: "alpha"})
	users, err := store.Users()
	if err != nil {
		t.Fatalf("Users: %v", err)
	}
	if len(users) != 2 || users[0].Username != "alpha" || users[1].Username != "zeta" {
		t.Fatalf("Users = %+v", users)
	}
}
