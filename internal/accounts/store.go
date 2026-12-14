package accounts

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflowdb"
)

const (
	filePerm = 0o600
	idLen    = 32

	nsUsers      = "users"
	nsIdentities = "identities"
	nsSessions   = "sessions"
)

var (
	ErrNotFound        = errors.New("accounts: not found")
	ErrLastAdmin       = errors.New("accounts: the last administrator cannot be removed")
	ErrInvalidIdentity = errors.New("accounts: the identity is incomplete")
	ErrInvalidSession  = errors.New("accounts: the session is incomplete")
)

type User struct {
	ID        string    `json:"id"`
	Issuer    string    `json:"issuer"`
	Subject   string    `json:"subject"`
	Username  string    `json:"username"`
	Email     string    `json:"email,omitempty"`
	Name      string    `json:"name,omitempty"`
	Admin     bool      `json:"admin"`
	Disabled  bool      `json:"disabled"`
	Created   time.Time `json:"created"`
	LastLogin time.Time `json:"lastLogin"`
}

type Identity struct {
	Issuer   string
	Subject  string
	Username string
	Email    string
	Name     string
	Admin    *bool
}

type SessionData struct {
	UserID       string    `json:"userId"`
	IDToken      string    `json:"idToken,omitempty"`
	RefreshToken string    `json:"refreshToken,omitempty"`
	SID          string    `json:"sid,omitempty"`
	Expires      time.Time `json:"expires"`
	AccessExpiry time.Time `json:"accessExpiry"`
}

type Store struct {
	db  *workflowdb.DB
	now func() time.Time
}

func Open(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("accounts: the database path is required")
	}
	db, err := workflowdb.Open(path)
	if err != nil {
		return nil, fmt.Errorf("accounts: open %s: %w", path, err)
	}
	if err := restrictFilePerm(path, filePerm); err != nil {
		return nil, errors.Join(fmt.Errorf("accounts: restrict %s: %w", path, err), closeDB(db))
	}
	return &Store{db: db, now: time.Now}, nil
}

func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	return closeDB(s.db)
}

func closeDB(db *workflowdb.DB) error {
	if db == nil {
		return nil
	}
	if err := db.Close(); err != nil {
		return fmt.Errorf("accounts: close: %w", err)
	}
	return nil
}

func (s *Store) SetClock(now func() time.Time) {
	if now != nil {
		s.now = now
	}
}

func IdentityID(issuer, subject string) string {
	sum := sha256.Sum256([]byte(issuer + "\x00" + subject))
	return hex.EncodeToString(sum[:])[:idLen]
}

func identityKey(issuer, subject string) string {
	return issuer + "|" + subject
}

func displayUsername(username, email, subject string) string {
	for _, value := range []string{username, email, subject} {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func (s *Store) UpsertIdentity(identity Identity) (User, error) {
	issuer := strings.TrimSpace(identity.Issuer)
	subject := strings.TrimSpace(identity.Subject)
	if issuer == "" || subject == "" {
		return User{}, ErrInvalidIdentity
	}
	id := IdentityID(issuer, subject)
	now := s.now().UTC()
	username := displayUsername(identity.Username, identity.Email, subject)
	var user User
	err := s.db.Update(func(tx *workflowdb.Tx) error {
		raw, ok := tx.Get(nsUsers, id)
		if !ok {
			record := userRecord{
				ID:        id,
				Issuer:    issuer,
				Subject:   subject,
				Username:  username,
				Email:     strings.TrimSpace(identity.Email),
				Name:      strings.TrimSpace(identity.Name),
				Created:   now,
				LastLogin: now,
			}
			if identity.Admin == nil {
				count := 0
				err := tx.Scan(nsUsers, "", func(string, []byte) error {
					count++
					return nil
				})
				if err != nil {
					return err
				}
				record.Admin = count == 0
			} else {
				record.Admin = *identity.Admin
			}
			if err := putJSON(tx, nsUsers, id, record); err != nil {
				return err
			}
			if err := tx.Put(nsIdentities, identityKey(issuer, subject), []byte(id)); err != nil {
				return err
			}
			user = record.user()
			return nil
		}
		var record userRecord
		if err := json.Unmarshal(raw, &record); err != nil {
			return fmt.Errorf("accounts: decode user %s: %w", id, err)
		}
		record.Username = username
		record.Email = strings.TrimSpace(identity.Email)
		record.Name = strings.TrimSpace(identity.Name)
		record.LastLogin = now
		if identity.Admin != nil {
			record.Admin = *identity.Admin
		}
		if err := putJSON(tx, nsUsers, id, record); err != nil {
			return err
		}
		user = record.user()
		return nil
	})
	if err != nil {
		return User{}, err
	}
	return user, nil
}

func (s *Store) User(id string) (User, error) {
	if strings.TrimSpace(id) == "" {
		return User{}, ErrNotFound
	}
	var record userRecord
	found := false
	err := s.db.View(func(tx *workflowdb.Tx) error {
		raw, ok := tx.Get(nsUsers, id)
		if !ok {
			return nil
		}
		if err := json.Unmarshal(raw, &record); err != nil {
			return fmt.Errorf("accounts: decode user %s: %w", id, err)
		}
		found = true
		return nil
	})
	if err != nil {
		return User{}, err
	}
	if !found {
		return User{}, ErrNotFound
	}
	return record.user(), nil
}

func (s *Store) Users() ([]User, error) {
	records := []userRecord{}
	err := s.db.View(func(tx *workflowdb.Tx) error {
		return tx.Scan(nsUsers, "", func(key string, raw []byte) error {
			var record userRecord
			if err := json.Unmarshal(raw, &record); err != nil {
				return fmt.Errorf("accounts: decode user %s: %w", key, err)
			}
			records = append(records, record)
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(records, func(a, b userRecord) int {
		return strings.Compare(strings.ToLower(a.Username), strings.ToLower(b.Username))
	})
	out := make([]User, 0, len(records))
	for _, record := range records {
		out = append(out, record.user())
	}
	return out, nil
}

func (s *Store) Count() (int, error) {
	count := 0
	err := s.db.View(func(tx *workflowdb.Tx) error {
		return tx.Scan(nsUsers, "", func(string, []byte) error {
			count++
			return nil
		})
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}

func (s *Store) SetDisabled(id string, disabled bool) error {
	return s.db.Update(func(tx *workflowdb.Tx) error {
		record, err := loadUser(tx, id)
		if err != nil {
			return err
		}
		if record.Disabled == disabled {
			return nil
		}
		if disabled {
			if err := ensureOtherAdmin(tx, id, record.Admin); err != nil {
				return err
			}
		}
		record.Disabled = disabled
		if err := putJSON(tx, nsUsers, id, record); err != nil {
			return err
		}
		if disabled {
			return deleteSessions(tx, id)
		}
		return nil
	})
}

func (s *Store) SetAdmin(id string, admin bool) error {
	return s.db.Update(func(tx *workflowdb.Tx) error {
		record, err := loadUser(tx, id)
		if err != nil {
			return err
		}
		if record.Admin == admin {
			return nil
		}
		if !admin {
			if err := ensureOtherAdmin(tx, id, record.Admin); err != nil {
				return err
			}
		}
		record.Admin = admin
		return putJSON(tx, nsUsers, id, record)
	})
}

func ensureOtherAdmin(tx *workflowdb.Tx, id string, admin bool) error {
	if !admin {
		return nil
	}
	found := false
	err := tx.Scan(nsUsers, "", func(key string, raw []byte) error {
		if found || key == id {
			return nil
		}
		var record userRecord
		if err := json.Unmarshal(raw, &record); err != nil {
			return fmt.Errorf("accounts: decode user %s: %w", key, err)
		}
		if record.Admin && !record.Disabled {
			found = true
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !found {
		return ErrLastAdmin
	}
	return nil
}

func loadUser(tx *workflowdb.Tx, id string) (userRecord, error) {
	raw, ok := tx.Get(nsUsers, id)
	if !ok {
		return userRecord{}, ErrNotFound
	}
	var record userRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		return userRecord{}, fmt.Errorf("accounts: decode user %s: %w", id, err)
	}
	return record, nil
}

func putJSON(tx *workflowdb.Tx, bucket, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("accounts: encode %s: %w", key, err)
	}
	return tx.Put(bucket, key, raw)
}

type userRecord struct {
	ID        string    `json:"id"`
	Issuer    string    `json:"issuer"`
	Subject   string    `json:"subject"`
	Username  string    `json:"username"`
	Email     string    `json:"email,omitempty"`
	Name      string    `json:"name,omitempty"`
	Admin     bool      `json:"admin"`
	Disabled  bool      `json:"disabled"`
	Created   time.Time `json:"created"`
	LastLogin time.Time `json:"lastLogin"`
}

func (r userRecord) user() User {
	return User{
		ID:        r.ID,
		Issuer:    r.Issuer,
		Subject:   r.Subject,
		Username:  r.Username,
		Email:     r.Email,
		Name:      r.Name,
		Admin:     r.Admin,
		Disabled:  r.Disabled,
		Created:   r.Created,
		LastLogin: r.LastLogin,
	}
}
