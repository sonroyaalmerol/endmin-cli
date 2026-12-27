package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

const (
	DefaultAccount   = "default"
	AccountKindKey   = "key"
	AccountKindGrant = "grant"
	accountsPrefix   = "accounts/"
	accountSlugMax   = 32
	agyTokenFileName = "antigravity-oauth-token"
)

type Account struct {
	Slug    string    `json:"slug"`
	Name    string    `json:"name,omitempty"`
	Kind    string    `json:"kind"`
	Added   time.Time `json:"added"`
	BaseURL string    `json:"base_url,omitempty"`
}

type Accounts struct {
	Default string    `json:"default"`
	List    []Account `json:"list"`
}

func accountRecordKey(provider string) string {
	return accountsPrefix + provider
}

func readAccountRecord(tx *tier1.Tx, provider string) (Accounts, bool, error) {
	raw, ok, err := tx.Get(nsSecrets, accountRecordKey(provider))
	if err != nil || !ok {
		return Accounts{}, false, err
	}
	var rec Accounts
	if err := json.Unmarshal(raw, &rec); err != nil {
		return Accounts{}, false, fmt.Errorf("settings: the account record of %s is not valid JSON: %w", provider, err)
	}
	return rec, true, nil
}

func writeAccountRecord(tx *tier1.Tx, provider string, rec Accounts) error {
	if rec.List == nil {
		rec.List = []Account{}
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("settings: encode the account record of %s: %w", provider, err)
	}
	return tx.Put(nsSecrets, accountRecordKey(provider), raw)
}

func findAccount(rec Accounts, slug string) int {
	for i, account := range rec.List {
		if account.Slug == slug {
			return i
		}
	}
	return -1
}

func orderedAccounts(rec Accounts) []Account {
	out := make([]Account, 0, len(rec.List))
	defaultIndex := -1
	for i, account := range rec.List {
		if rec.Default != "" && account.Slug == rec.Default {
			if defaultIndex < 0 {
				defaultIndex = i
			}
			continue
		}
		out = append(out, account)
	}
	if defaultIndex >= 0 {
		out = append([]Account{rec.List[defaultIndex]}, out...)
	}
	return out
}

func removeAccountEntry(rec *Accounts, slug string) {
	index := findAccount(*rec, slug)
	if index < 0 {
		return
	}
	rec.List = append(rec.List[:index], rec.List[index+1:]...)
	if rec.Default != slug {
		return
	}
	if len(rec.List) == 0 {
		rec.Default = ""
		return
	}
	if index < len(rec.List) {
		rec.Default = rec.List[index].Slug
		return
	}
	rec.Default = rec.List[0].Slug
}

func CheckAccountSlug(slug string) error {
	if len(slug) == 0 || len(slug) > accountSlugMax || !validSecretSegment(slug) {
		return fmt.Errorf("settings: account name %q must be 1 to %d lowercase letters, digits, _ or -", slug, accountSlugMax)
	}
	return nil
}

func AccountSlug(name string) string {
	var b strings.Builder
	dashed := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-':
			if _, err := b.WriteRune(r); err != nil {
				return ""
			}
			dashed = false
		case !dashed && b.Len() > 0:
			if err := b.WriteByte('-'); err != nil {
				return ""
			}
			dashed = true
		}
	}
	slug := strings.Trim(b.String(), "-")
	if len(slug) > accountSlugMax {
		slug = strings.TrimRight(slug[:accountSlugMax], "-")
	}
	return slug
}

func validSecretSegment(value string) bool {
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case r == '_' || r == '-':
		default:
			return false
		}
	}
	return true
}

func moveAgyAccountDir(agentDir, oldSlug, newSlug string) error {
	if strings.TrimSpace(agentDir) == "" {
		return nil
	}
	src := agent.AgyAccountDir(agentDir, oldSlug)
	dst := agent.AgyAccountDir(agentDir, newSlug)
	if _, err := os.Stat(dst); err == nil {
		return fmt.Errorf("settings: the agy account folder %s already exists", dst)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("settings: stat the agy account folder: %w", err)
	}
	if _, err := os.Stat(src); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("settings: stat the agy account folder: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return fmt.Errorf("settings: prepare the agy account folder: %w", err)
	}
	if err := os.Rename(src, dst); err != nil {
		return fmt.Errorf("settings: move the agy account folder: %w", err)
	}
	return nil
}

func removeAgyAccountDir(agentDir, slug string) error {
	if strings.TrimSpace(agentDir) == "" {
		return nil
	}
	if err := os.RemoveAll(agent.AgyAccountDir(agentDir, slug)); err != nil {
		return fmt.Errorf("settings: remove the agy account folder: %w", err)
	}
	return nil
}

func changeAccount(tx *tier1.Tx, provider string, rec *Accounts, slug string, change func(Account) Account) error {
	index := findAccount(*rec, slug)
	if index < 0 {
		rec.List = append(rec.List, change(Account{Slug: slug, Added: time.Now().UTC()}))
	} else {
		rec.List[index] = change(rec.List[index])
	}
	if rec.Default == "" {
		rec.Default = slug
	}
	return writeAccountRecord(tx, provider, *rec)
}

func upsertAccount(tx *tier1.Tx, provider, slug, name, kind string) error {
	rec, _, err := readAccountRecord(tx, provider)
	if err != nil {
		return err
	}
	return changeAccount(tx, provider, &rec, slug, func(account Account) Account {
		account.Kind = kind
		if name != "" {
			account.Name = name
		}
		return account
	})
}

func (s *Store) Accounts(provider string) ([]string, error) {
	list, err := s.AccountList(provider)
	if err != nil {
		return nil, err
	}
	slugs := make([]string, 0, len(list))
	for _, account := range list {
		slugs = append(slugs, account.Slug)
	}
	return slugs, nil
}

func (s *Store) AccountProviders() ([]string, error) {
	providers := []string{}
	err := s.view(func(tx *tier1.Tx) error {
		return tx.Scan(nsSecrets, accountsPrefix, func(key string, _ []byte) error {
			provider, ok := strings.CutPrefix(key, accountsPrefix)
			if !ok || provider == "" {
				return nil
			}
			providers = append(providers, provider)
			return nil
		})
	})
	if err != nil {
		return nil, fmt.Errorf("settings: list the providers with accounts: %w", err)
	}
	slices.Sort(providers)
	return providers, nil
}

func (s *Store) AccountList(provider string) ([]Account, error) {
	out := []Account{}
	err := s.view(func(tx *tier1.Tx) error {
		rec, ok, err := readAccountRecord(tx, provider)
		if err != nil || !ok {
			return err
		}
		out = orderedAccounts(rec)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("settings: list the accounts of %s: %w", provider, err)
	}
	return out, nil
}

func (s *Store) resolveAccount(provider, account string) (string, error) {
	if account != "" {
		return account, nil
	}
	var slug string
	err := s.view(func(tx *tier1.Tx) error {
		rec, ok, err := readAccountRecord(tx, provider)
		if err != nil || !ok {
			return err
		}
		slug = rec.Default
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("settings: read the default account of %s: %w", provider, err)
	}
	if slug == "" {
		return DefaultAccount, nil
	}
	return slug, nil
}

func (s *Store) Account(provider, slug string) (Account, bool, error) {
	var out Account
	found := false
	err := s.view(func(tx *tier1.Tx) error {
		rec, ok, err := readAccountRecord(tx, provider)
		if err != nil || !ok {
			return err
		}
		if slug == "" {
			slug = rec.Default
		}
		if slug == "" {
			return nil
		}
		if index := findAccount(rec, slug); index >= 0 {
			out = rec.List[index]
			found = true
		}
		return nil
	})
	if err != nil {
		return Account{}, false, fmt.Errorf("settings: read the account %s of %s: %w", slug, provider, err)
	}
	return out, found, nil
}

func (s *Store) SetDefaultAccount(provider, slug string) error {
	if slug != "" {
		if err := CheckAccountSlug(slug); err != nil {
			return err
		}
	}
	err := s.write(func(tx *tier1.Tx) error {
		rec, ok, err := readAccountRecord(tx, provider)
		if err != nil {
			return err
		}
		if !ok {
			if slug == "" {
				return nil
			}
			return fmt.Errorf("settings: %s has no account %q", provider, slug)
		}
		if slug != "" && findAccount(rec, slug) < 0 {
			return fmt.Errorf("settings: %s has no account %q", provider, slug)
		}
		rec.Default = slug
		return writeAccountRecord(tx, provider, rec)
	})
	if err != nil {
		return fmt.Errorf("settings: set the default account of %s: %w", provider, err)
	}
	return nil
}

func (s *Store) UpdateAccount(provider, slug, name, kind, baseURL string) error {
	switch kind {
	case "", AccountKindKey, AccountKindGrant:
	default:
		return fmt.Errorf("settings: account kind %q must be %q or %q", kind, AccountKindKey, AccountKindGrant)
	}
	if slug != "" {
		if err := CheckAccountSlug(slug); err != nil {
			return err
		}
	}
	err := s.write(func(tx *tier1.Tx) error {
		rec, _, err := readAccountRecord(tx, provider)
		if err != nil {
			return err
		}
		target := slug
		if target == "" {
			target = rec.Default
		}
		if target == "" {
			target = DefaultAccount
		}
		return changeAccount(tx, provider, &rec, target, func(account Account) Account {
			if name != "" {
				account.Name = name
			}
			if kind != "" {
				account.Kind = kind
			}
			account.BaseURL = baseURL
			return account
		})
	})
	if err != nil {
		return fmt.Errorf("settings: update the account %s of %s: %w", slug, provider, err)
	}
	return nil
}

func (s *Store) RenameAccount(provider, oldSlug, newSlug string) error {
	if err := CheckAccountSlug(oldSlug); err != nil {
		return err
	}
	if err := CheckAccountSlug(newSlug); err != nil {
		return err
	}
	if err := checkSecretName(AccountSecretName(provider, oldSlug)); err != nil {
		return err
	}
	err := s.write(func(tx *tier1.Tx) error {
		rec, ok, err := readAccountRecord(tx, provider)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("settings: %s has no account %q", provider, oldSlug)
		}
		oldIndex := findAccount(rec, oldSlug)
		if oldIndex < 0 {
			return fmt.Errorf("settings: %s has no account %q", provider, oldSlug)
		}
		if newSlug == oldSlug || findAccount(rec, newSlug) >= 0 {
			return fmt.Errorf("settings: %s already has an account %q", provider, newSlug)
		}
		oldSecret := AccountSecretName(provider, oldSlug)
		newSecret := AccountSecretName(provider, newSlug)
		if _, exists, err := tx.Get(nsSecrets, newSecret); err != nil {
			return err
		} else if exists {
			return fmt.Errorf("settings: %s already has a secret for account %q", provider, newSlug)
		}
		oldGrant := grantName(oldSecret)
		newGrant := grantName(newSecret)
		if _, exists, err := tx.Get(nsSecrets, newGrant); err != nil {
			return err
		} else if exists {
			return fmt.Errorf("settings: %s already has a sign-in for account %q", provider, newSlug)
		}
		oldRaw, hadOld, err := tx.Get(nsSecrets, oldSecret)
		if err != nil {
			return err
		}
		if hadOld {
			if err := tx.Put(nsSecrets, newSecret, oldRaw); err != nil {
				return err
			}
			if err := tx.Delete(nsSecrets, oldSecret); err != nil {
				return err
			}
		}
		oldGrantRaw, hadGrant, err := tx.Get(nsSecrets, oldGrant)
		if err != nil {
			return err
		}
		if hadGrant {
			if err := tx.Put(nsSecrets, newGrant, oldGrantRaw); err != nil {
				return err
			}
			if err := tx.Delete(nsSecrets, oldGrant); err != nil {
				return err
			}
		}
		rec.List[oldIndex].Slug = newSlug
		if rec.Default == oldSlug {
			rec.Default = newSlug
		}
		if err := writeAccountRecord(tx, provider, rec); err != nil {
			return err
		}
		return moveAgyAccountDir(s.agentDir, oldSlug, newSlug)
	})
	if err != nil {
		return fmt.Errorf("settings: rename the account %s of %s: %w", oldSlug, provider, err)
	}
	return nil
}

func (s *Store) ForgetAccount(provider, slug string) error {
	if err := CheckAccountSlug(slug); err != nil {
		return err
	}
	if err := checkSecretName(AccountSecretName(provider, slug)); err != nil {
		return err
	}
	err := s.write(func(tx *tier1.Tx) error {
		rec, ok, err := readAccountRecord(tx, provider)
		if err != nil {
			return err
		}
		if !ok || findAccount(rec, slug) < 0 {
			return fmt.Errorf("settings: %s has no account %q", provider, slug)
		}
		secret := AccountSecretName(provider, slug)
		if err := tx.Delete(nsSecrets, secret); err != nil {
			return err
		}
		if err := tx.Delete(nsSecrets, grantName(secret)); err != nil {
			return err
		}
		removeAccountEntry(&rec, slug)
		if err := writeAccountRecord(tx, provider, rec); err != nil {
			return err
		}
		return removeAgyAccountDir(s.agentDir, slug)
	})
	if err != nil {
		return fmt.Errorf("settings: forget the account %s of %s: %w", slug, provider, err)
	}
	return nil
}

func (s *Store) Credential(ctx context.Context, provider, account string) (llm.Credential, error) {
	slug, err := s.resolveAccount(provider, account)
	if err != nil {
		return llm.Credential{}, err
	}
	if err := s.RenewAccount(ctx, provider, slug); err != nil {
		return llm.Credential{}, err
	}
	value, ok, err := s.Secret(AccountSecretName(provider, slug))
	if err != nil {
		return llm.Credential{}, err
	}
	if !ok || strings.TrimSpace(value) == "" {
		return llm.Credential{}, fmt.Errorf("%w: %s", llm.ErrNoKey, provider)
	}
	rec, _, err := s.Account(provider, slug)
	if err != nil {
		return llm.Credential{}, err
	}
	return llm.Credential{Key: value, Account: slug, BaseURL: rec.BaseURL}, nil
}

func (s *Store) APIKey(ctx context.Context, provider string) (string, error) {
	cred, err := s.Credential(ctx, provider, llm.AccountFor(ctx, provider))
	if err != nil {
		return "", err
	}
	return cred.Key, nil
}

var _ llm.AccountSource = (*Store)(nil)
