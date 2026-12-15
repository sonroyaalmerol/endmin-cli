package webui

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

const sessionTokenBytes = 32

func sessionKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (s *AccountStore) CreateSession(data AccountSessionData) (string, error) {
	if data.UserID == "" || data.Expires.IsZero() {
		return "", ErrInvalidSession
	}
	user, err := s.User(data.UserID)
	if err != nil {
		return "", err
	}
	if user.Disabled {
		return "", ErrAccountNotFound
	}
	raw := make([]byte, sessionTokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("accounts: random session token: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	now := s.now()
	if !now.Before(data.Expires) {
		return "", ErrInvalidSession
	}
	err = s.db.Update(func(tx *base.Tx) error {
		if err := pruneSessions(tx, now); err != nil {
			return err
		}
		return putJSON(tx, nsSessions, sessionKey(token), data)
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

func (s *AccountStore) Session(token string) (User, AccountSessionData, error) {
	if token == "" {
		return User{}, AccountSessionData{}, ErrAccountNotFound
	}
	var data AccountSessionData
	found := false
	err := s.db.View(func(tx *base.Tx) error {
		raw, ok := tx.Get(nsSessions, sessionKey(token))
		if !ok {
			return nil
		}
		if err := json.Unmarshal(raw, &data); err != nil {
			return fmt.Errorf("accounts: decode session: %w", err)
		}
		found = true
		return nil
	})
	if err != nil {
		return User{}, AccountSessionData{}, err
	}
	if !found || !s.now().Before(data.Expires) {
		return User{}, AccountSessionData{}, ErrAccountNotFound
	}
	user, err := s.User(data.UserID)
	if err != nil {
		if errors.Is(err, ErrAccountNotFound) {
			return User{}, AccountSessionData{}, ErrAccountNotFound
		}
		return User{}, AccountSessionData{}, err
	}
	if user.Disabled {
		return User{}, AccountSessionData{}, ErrAccountNotFound
	}
	return user, data, nil
}

func (s *AccountStore) UpdateSession(token string, data AccountSessionData) error {
	if token == "" {
		return ErrAccountNotFound
	}
	return s.db.Update(func(tx *base.Tx) error {
		if _, ok := tx.Get(nsSessions, sessionKey(token)); !ok {
			return ErrAccountNotFound
		}
		return putJSON(tx, nsSessions, sessionKey(token), data)
	})
}

func (s *AccountStore) DeleteSession(token string) error {
	if token == "" {
		return nil
	}
	return s.db.Update(func(tx *base.Tx) error {
		return tx.Delete(nsSessions, sessionKey(token))
	})
}

func (s *AccountStore) RevokeSessions(userID string) error {
	if userID == "" {
		return nil
	}
	return s.db.Update(func(tx *base.Tx) error {
		return deleteSessions(tx, userID)
	})
}

func (s *AccountStore) HasSessions(userID string) (bool, error) {
	if userID == "" {
		return false, nil
	}
	now := s.now()
	found := false
	err := s.db.View(func(tx *base.Tx) error {
		return tx.Scan(nsSessions, "", func(_ string, raw []byte) error {
			var data AccountSessionData
			if err := json.Unmarshal(raw, &data); err != nil {
				return nil
			}
			if data.UserID == userID && now.Before(data.Expires) {
				found = true
			}
			return nil
		})
	})
	if err != nil {
		return false, err
	}
	return found, nil
}

func (s *AccountStore) RevokeBySID(issuer, sid string) ([]string, error) {
	if sid == "" || issuer == "" {
		return nil, nil
	}
	var users []string
	err := s.db.Update(func(tx *base.Tx) error {
		var keys []string
		err := tx.Scan(nsSessions, "", func(key string, raw []byte) error {
			var data AccountSessionData
			if err := json.Unmarshal(raw, &data); err != nil {
				return fmt.Errorf("accounts: decode session: %w", err)
			}
			if data.SID != sid {
				return nil
			}
			record, err := loadUser(tx, data.UserID)
			if err != nil {
				if errors.Is(err, ErrAccountNotFound) {
					keys = append(keys, key)
					return nil
				}
				return err
			}
			if record.Issuer == issuer {
				keys = append(keys, key)
				if !slices.Contains(users, data.UserID) {
					users = append(users, data.UserID)
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		for _, key := range keys {
			if err := tx.Delete(nsSessions, key); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return users, nil
}

func (s *AccountStore) RevokeBySubject(issuer, subject string) ([]string, error) {
	if issuer == "" || subject == "" {
		return nil, nil
	}
	id := IdentityID(issuer, subject)
	err := s.db.Update(func(tx *base.Tx) error {
		return deleteSessions(tx, id)
	})
	if err != nil {
		return nil, err
	}
	return []string{id}, nil
}

func pruneSessions(tx *base.Tx, now time.Time) error {
	var expired []string
	err := tx.Scan(nsSessions, "", func(key string, raw []byte) error {
		var data AccountSessionData
		if err := json.Unmarshal(raw, &data); err != nil {
			expired = append(expired, key)
			return nil
		}
		if !now.Before(data.Expires) {
			expired = append(expired, key)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, key := range expired {
		if err := tx.Delete(nsSessions, key); err != nil {
			return err
		}
	}
	return nil
}

func deleteSessions(tx *base.Tx, userID string) error {
	var keys []string
	err := tx.Scan(nsSessions, "", func(key string, raw []byte) error {
		var data AccountSessionData
		if err := json.Unmarshal(raw, &data); err != nil {
			return fmt.Errorf("accounts: decode session: %w", err)
		}
		if data.UserID == userID {
			keys = append(keys, key)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, key := range keys {
		if err := tx.Delete(nsSessions, key); err != nil {
			return err
		}
	}
	return nil
}
