package secrets

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"strings"
)

// PasswordRule says what a generated password is made of.
type PasswordRule struct {
	Length int
	// The kinds of characters it uses; with none, it uses all four.
	Lower, Upper, Digits, Symbols bool
	// SymbolSet replaces the default symbols, for systems that allow only
	// some.
	SymbolSet string
	// Unambiguous leaves out characters that look alike, such as 0 and O.
	Unambiguous bool
}

const (
	minPassword     = 12
	maxPassword     = 128
	defaultPassword = 24
	lowerSet        = "abcdefghijklmnopqrstuvwxyz"
	upperSet        = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	digitSet        = "0123456789"
	// defaultSymbols are safe in most shells and configuration files.
	defaultSymbols = "-_.+=@%^~"
	lookAlike      = "0O1lIi|5S2Z8B"

	generatedFmt  = "A password was made for %s: %s\n\n   %s\n\nKeep it where you keep passwords; this is the only time it is shown. The model sees only {{secret:%s}}."
	generatedDone = "I have kept it"
)

// ErrSecretTaken says that a secret of that name is set already.
var ErrSecretTaken = errors.New("a secret of that name is set already; pick another name")

// Generate makes a password by rule, keeps it as the secret name for
// commands, and shows it to the user once. No model sees it.
func (v *Keeper) Generate(ctx context.Context, name, purpose string, rule PasswordRule) error {
	if !secretNamePattern().MatchString(name) {
		return ErrSecretName
	}
	v.mu.RLock()
	taken := v.byName[name] != nil
	v.mu.RUnlock()
	if taken {
		return ErrSecretTaken
	}
	value, err := rule.generate()
	if err != nil {
		return err
	}
	if err := v.store(name, value); err != nil {
		return err
	}
	if v.operator.HasUI() {
		v.operator.Select(ctx, fmt.Sprintf(generatedFmt, name, strings.TrimSpace(purpose), value, name), []string{generatedDone})
	}
	return nil
}

func (rule PasswordRule) generate() (string, error) {
	length := rule.Length
	if length == 0 {
		length = defaultPassword
	}
	if length < minPassword || length > maxPassword {
		return "", fmt.Errorf("a password has %d to %d characters", minPassword, maxPassword)
	}
	if !rule.Lower && !rule.Upper && !rule.Digits && !rule.Symbols {
		rule.Lower, rule.Upper, rule.Digits, rule.Symbols = true, true, true, true
	}
	symbols := defaultSymbols
	if rule.SymbolSet != "" {
		symbols = rule.SymbolSet
	}
	var sets []string
	for _, kind := range []struct {
		on  bool
		set string
	}{{rule.Lower, lowerSet}, {rule.Upper, upperSet}, {rule.Digits, digitSet}, {rule.Symbols, symbols}} {
		if !kind.on {
			continue
		}
		set := kind.set
		if rule.Unambiguous {
			set = strings.Map(func(r rune) rune {
				if strings.ContainsRune(lookAlike, r) {
					return -1
				}
				return r
			}, set)
		}
		if strings.ContainsAny(set, "\r\n \t") || set == "" {
			return "", errors.New("the characters may not be empty or white space")
		}
		sets = append(sets, set)
	}
	if len(sets) > length {
		return "", errors.New("the password is too short for every kind of character")
	}
	all := strings.Join(sets, "")
	out := make([]byte, length)
	// One of each kind first, so that rules which demand each are met.
	for i, set := range sets {
		c, err := pick(set)
		if err != nil {
			return "", err
		}
		out[i] = c
	}
	for i := len(sets); i < length; i++ {
		c, err := pick(all)
		if err != nil {
			return "", err
		}
		out[i] = c
	}
	// The first characters are of a known kind; shuffle them in.
	for i := length - 1; i > 0; i-- {
		j, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return "", err
		}
		out[i], out[j.Int64()] = out[j.Int64()], out[i]
	}
	return string(out), nil
}

func pick(set string) (byte, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(int64(len(set))))
	if err != nil {
		return 0, err
	}
	return set[n.Int64()], nil
}
