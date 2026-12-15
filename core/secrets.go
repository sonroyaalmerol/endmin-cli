package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/remote"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	// secretMinRunes keeps redaction meaningful: a two-letter value would
	// blank out every occurrence of two common letters.
	secretMinRunes = 4
	// secretEnvPrefix lets a headless run provide a secret up front:
	// ENDMIN_SECRET_DB_PASSWORD answers {{secret:db_password}}.
	secretEnvPrefix = "ENDMIN_SECRET_"
	secretTitleFmt  = "Secret %s: %s"
)

var (
	ErrSecretName     = errors.New("secret: a name is a letter followed by up to 63 letters, digits or underscores")
	ErrSecretNoUI     = errors.New("secret: no interactive client can ask for it; set " + secretEnvPrefix + "<NAME> before starting endmin-cli")
	ErrSecretNotGiven = errors.New("secret: the user did not enter it")
	ErrSecretShort    = fmt.Errorf("secret: values shorter than %d characters cannot be kept out of tool output", secretMinRunes)
	ErrSecretNewline  = errors.New("secret: values with line breaks are not supported")

	secretNamePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)
)

// SecretPlaceholder is how a model and every tool result refer to a secret.
func SecretPlaceholder(name string) string {
	return remote.Placeholder(name)
}

// secretVault is the session's adapter.Vault. Values never leave host memory
// except into the processes tools start; nothing writes them to disk.
type secretVault struct {
	host *Host

	mu     sync.RWMutex
	values map[string]string
}

func newSecretVault(host *Host) *secretVault {
	return &secretVault{host: host, values: map[string]string{}}
}

func (v *secretVault) Ask(ctx context.Context, name, purpose string) error {
	if !secretNamePattern.MatchString(name) {
		return ErrSecretName
	}
	if _, ok := v.Value(name); ok {
		return nil
	}
	if value, ok := os.LookupEnv(secretEnvPrefix + strings.ToUpper(name)); ok {
		return v.store(name, value)
	}
	if !v.host.HasUI() {
		return ErrSecretNoUI
	}
	title := fmt.Sprintf(secretTitleFmt, name, strings.TrimSpace(purpose))
	answer, ok := v.host.requestUI(ctx, "secret", func(id string) uiRequest {
		return uiRequest{RequestID: id, Kind: "secret", Title: title}
	})
	if !ok || !answer.ok || answer.value == "" {
		return ErrSecretNotGiven
	}
	return v.store(name, answer.value)
}

func (v *secretVault) store(name, value string) error {
	if strings.ContainsAny(value, "\r\n") {
		return ErrSecretNewline
	}
	if utf8.RuneCountInString(value) < secretMinRunes {
		return ErrSecretShort
	}
	v.mu.Lock()
	v.values[name] = value
	v.mu.Unlock()
	return nil
}

func (v *secretVault) Value(name string) (string, bool) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	value, ok := v.values[name]
	return value, ok
}

func (v *secretVault) Forget(name string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.values, name)
}

// Redact replaces the longest values first, so a secret that contains
// another one is not left half visible.
func (v *secretVault) Redact(text string) string {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if len(v.values) == 0 || text == "" {
		return text
	}
	names := make([]string, 0, len(v.values))
	for name := range v.values {
		names = append(names, name)
	}
	slices.SortFunc(names, func(a, b string) int {
		return cmp.Or(cmp.Compare(len(v.values[b]), len(v.values[a])), strings.Compare(a, b))
	})
	for _, name := range names {
		text = strings.ReplaceAll(text, v.values[name], SecretPlaceholder(name))
	}
	return text
}
