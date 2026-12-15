package webui

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/a-h/templ"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const sseHeartbeat = 15 * time.Second
const sseCoalesce = 75 * time.Millisecond

func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.store.get(r.PathValue("id"))
	if !ok {
		s.fail(w, r, http.StatusNotFound, "Run not found")
		return
	}
	controller := http.NewResponseController(w)
	headers := w.Header()
	headers.Set("Content-Type", "text/event-stream")
	headers.Set("Cache-Control", "no-cache")
	headers.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if err := controller.Flush(); err != nil {
		s.log.Warn("stream flush failed", "error", err)
		return
	}

	lastSeq, appended := streamCursor(r)
	lastStatus := ""
	var lastPanesStamp uint64
	lastRestored := rec.restoredMark()
	waiter, unregister := rec.wait()
	defer unregister()
	timer := time.NewTimer(sseHeartbeat)
	defer timer.Stop()

	for {
		items, chrome, ended, now := rec.snapshot(lastSeq)
		live := chrome.Status.Live()
		for _, it := range items {
			component := templ.Component(views.StreamItemView(it, rec.runID, live))
			if it.Index < appended {
				component = views.StreamItemOOB(it, rec.runID, live)
			} else {
				appended = it.Index + 1
			}
			payload, renderErr := renderComponent(r, component)
			if renderErr != nil {
				s.log.Error("render stream item failed", "error", renderErr)
				return
			}
			if err := writeSSE(w, controller, "item", eventID(lastSeq, appended), payload); err != nil {
				return
			}
		}
		lastSeq = now
		restored, restoredSeq := rec.restoredSince(lastRestored)
		restoredChanged := restoredSeq > lastRestored
		panesChanged := chrome.PanesStamp != 0 && chrome.PanesStamp != lastPanesStamp
		fingerprint := fmt.Sprintf("%+v", chrome.Status)
		statusChanged := fingerprint != lastStatus
		if statusChanged || panesChanged || restoredChanged {
			var payload []byte
			statusHTML, renderErr := renderComponent(r, views.RunStatus(chrome.Status, rec.runID))
			if renderErr != nil {
				s.log.Error("render status failed", "error", renderErr)
				return
			}
			payload = append(payload, statusHTML...)
			if statusChanged {
				header, headerErr := renderComponent(r, views.ConversationHeaderOOB(chrome))
				if headerErr != nil {
					s.log.Error("render conversation header failed", "error", headerErr)
					return
				}
				payload = append(payload, header...)
				summary, summaryErr := renderComponent(r, views.RunSummaryBlockOOB(chrome))
				if summaryErr != nil {
					s.log.Error("render run summary failed", "error", summaryErr)
					return
				}
				payload = append(payload, summary...)
			}
			overview, overviewErr := renderComponent(r, views.OverviewOOB(chrome))
			if overviewErr != nil {
				s.log.Error("render overview failed", "error", overviewErr)
				return
			}
			payload = append(payload, overview...)
			if panesChanged {
				lastPanesStamp = chrome.PanesStamp
				oob, oobErr := renderComponent(r, views.PanesOOB(chrome.Panes, rec.runID))
				if oobErr != nil {
					s.log.Error("render panes failed", "error", oobErr)
					return
				}
				payload = append(payload, oob...)
			}
			if restoredChanged {
				lastRestored = restoredSeq
				signal, signalErr := renderComponent(r, views.QueueRestoredOOB(restored, restoredSeq))
				if signalErr != nil {
					s.log.Error("render queue restored failed", "error", signalErr)
					return
				}
				payload = append(payload, signal...)
			}
			if err := writeSSE(w, controller, "status", eventID(lastSeq, appended), string(payload)); err != nil {
				return
			}
			lastStatus = fingerprint
		}
		if ended {
			if err := writeSSE(w, controller, "end", eventID(lastSeq, appended), "ended"); err != nil {
				s.log.Debug("stream end write failed", "error", err)
			}
			return
		}
		select {
		case <-waiter:
		case <-timer.C:
			if err := writeHeartbeat(w, controller); err != nil {
				return
			}
			timer.Reset(sseHeartbeat)
			continue
		case <-r.Context().Done():
			return
		case <-s.done:
			return
		}
		coalesce := time.NewTimer(sseCoalesce)
		select {
		case <-coalesce.C:
		case <-r.Context().Done():
			coalesce.Stop()
			return
		case <-s.done:
			coalesce.Stop()
			return
		}
	}
}

func streamCursor(r *http.Request) (uint64, int) {
	seq, err := strconv.ParseUint(r.URL.Query().Get("seq"), 10, 64)
	if err != nil {
		seq = 0
	}
	n, err := strconv.Atoi(r.URL.Query().Get("n"))
	if err != nil || n < 0 {
		n = 0
	}
	if resumedSeq, resumedN, ok := parseLastEventID(r.Header.Get("Last-Event-ID")); ok {
		return resumedSeq, resumedN
	}
	return seq, n
}

func parseLastEventID(value string) (uint64, int, bool) {
	parts := strings.SplitN(strings.TrimSpace(value), ".", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	seq, err := strconv.ParseUint(strings.TrimSpace(parts[0]), 10, 64)
	if err != nil {
		return 0, 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err != nil || n < 0 {
		return 0, 0, false
	}
	return seq, n, true
}

func eventID(seq uint64, appended int) string {
	return strconv.FormatUint(seq, 10) + "." + strconv.Itoa(appended)
}

func writeSSE(w io.Writer, controller *http.ResponseController, event, id, data string) error {
	var b []byte
	if event != "" {
		b = append(b, "event: "...)
		b = append(b, event...)
		b = append(b, '\n')
	}
	if id != "" {
		b = append(b, "id: "...)
		b = append(b, id...)
		b = append(b, '\n')
	}
	if data != "" {
		normalized := strings.ReplaceAll(data, "\r\n", "\n")
		for line := range strings.SplitSeq(normalized, "\n") {
			b = append(b, "data: "...)
			b = append(b, line...)
			b = append(b, '\n')
		}
	}
	b = append(b, '\n')
	if _, err := w.Write(b); err != nil {
		return err
	}
	return controller.Flush()
}

func writeHeartbeat(w io.Writer, controller *http.ResponseController) error {
	if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
		return err
	}
	return controller.Flush()
}

func renderComponent(r *http.Request, component templ.Component) (string, error) {
	var b bytes.Buffer
	if err := component.Render(r.Context(), &b); err != nil {
		return "", err
	}
	return b.String(), nil
}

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
