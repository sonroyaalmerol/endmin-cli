package inventory

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/snry-agy/internal/mwp/availability"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/modelconfig"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/ports"
)

const listingLimit = 40

const (
	PiName      = "Pi"
	AgyName     = "The agy CLI"
	NeitherName = "Neither harness"
)

const (
	PiHint      = "sign in to a provider in Pi (/login) or add one to its models.json"
	AgyHint     = "sign in to the agy CLI"
	NeitherHint = "sign in to the agy CLI or to a provider in Pi (/login), or add one to its models.json"
)

var (
	ErrNotListed = errors.New("is not an available model")
	ErrAmbiguous = errors.New("matches several available models; name it as provider/id")
)

type Set struct {
	Pi     []ports.Model
	PiErr  error
	Agy    []ports.Model
	AgyErr error
}

func NewSet(pi []ports.Model, piErr error, agy []ports.Model, agyErr error) Set {
	if piErr != nil {
		pi = nil
	}
	if agyErr != nil {
		agy = nil
	}
	s := Set{PiErr: piErr, AgyErr: agyErr}
	for _, m := range pi {
		if m.Provider != "" && m.ID != "" {
			s.Pi = append(s.Pi, m)
		}
	}
	s.Pi = availability.QuotaFirst(s.Pi)
	for _, m := range agy {
		if m.ID == "" {
			continue
		}
		m.Provider = modelconfig.AntigravityProvider
		s.Agy = append(s.Agy, m)
	}
	return s
}

func (s Set) PiKeys() []string {
	return ports.Keys(s.Pi)
}

func (s Set) AgyKeys() []string {
	return ports.Keys(s.Agy)
}

func (s Set) AgyIDs() []string {
	out := make([]string, 0, len(s.Agy))
	for _, m := range s.Agy {
		out = append(out, m.ID)
	}
	return out
}

func (s Set) PiListed(key string) bool {
	return slices.Contains(s.PiKeys(), key)
}

func (s Set) AgyListed(model string) bool {
	return slices.Contains(s.AgyKeys(), model) || slices.Contains(s.AgyIDs(), model)
}

func (s Set) Resolve(requested string) (ports.Model, error) {
	requested = strings.TrimSpace(requested)
	provider, id, keyed := strings.Cut(requested, "/")
	var matches []ports.Model
	for _, group := range [][]ports.Model{s.Pi, s.Agy} {
		for _, m := range group {
			if keyed && m.Provider == provider && m.ID == id || !keyed && m.ID == requested {
				matches = append(matches, m)
			}
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return ports.Model{}, fmt.Errorf("model %q %w. %s", requested, ErrNotListed, s.Listing())
	default:
		return ports.Model{}, fmt.Errorf("model %q %w: %s", requested, ErrAmbiguous, modelconfig.JoinOr(ports.Keys(matches)))
	}
}

func (s Set) Listing() string {
	parts := []string{
		s.group("Pi models", s.PiKeys(), s.PiErr, PiHint),
		s.group("Antigravity models", s.AgyIDs(), s.AgyErr, AgyHint),
	}
	return "Available: " + strings.Join(parts, "; ") + "."
}

func (s Set) group(label string, keys []string, err error, hint string) string {
	switch {
	case err != nil:
		return fmt.Sprintf("%s: unavailable (%v)", label, err)
	case len(keys) == 0:
		return fmt.Sprintf("%s: none (%s)", label, hint)
	}
	if len(keys) > listingLimit {
		return fmt.Sprintf("%s %s and %d more", label, modelconfig.JoinOr(keys[:listingLimit]), len(keys)-listingLimit)
	}
	return label + " " + modelconfig.JoinOr(keys)
}

type Missing struct {
	Role      string
	Inventory string
	Stale     []string
	Err       error
	Hint      string
}

func (m Missing) Error() string {
	subject := m.Role + " models"
	switch {
	case len(m.Stale) > 0:
		msg := fmt.Sprintf("%s lists none of the configured %s (%s)", m.Inventory, subject, modelconfig.JoinOr(m.Stale))
		if m.Err != nil {
			msg += "; " + m.Err.Error()
		}
		return msg + "; update mwp-models.json or make them available"
	case m.Err != nil:
		return fmt.Sprintf("%s could not list the %s: %v", m.Inventory, subject, m.Err)
	}
	return fmt.Sprintf("%s lists no %s; %s", m.Inventory, subject, m.Hint)
}

func Neither(role string, agy, pi *Missing) *Missing {
	m := &Missing{Role: role, Inventory: NeitherName, Hint: NeitherHint}
	var unreadable, problems []string
	for _, inv := range []struct {
		name    string
		missing *Missing
	}{{AgyName, agy}, {PiName, pi}} {
		if inv.missing != nil {
			m.Stale = append(m.Stale, inv.missing.Stale...)
		}
		switch {
		case inv.missing == nil:
			continue
		case inv.missing.Err != nil:
			unreadable = append(unreadable, inv.name)
			problems = append(problems, fmt.Sprintf("%s: %v", inv.name, inv.missing.Err))
		default:
			problems = append(problems, inv.name+" lists none")
		}
	}
	if len(unreadable) > 0 {
		m.Err = errors.New(strings.Join(problems, "; "))
	}
	return m
}

func (s Set) PiCandidates(role string, prefs []string) (keys []string, missing *Missing) {
	if s.PiErr != nil {
		return nil, &Missing{Role: role, Inventory: PiName, Err: s.PiErr}
	}
	keys, stale := modelconfig.Apply(prefs, s.PiKeys())
	if len(keys) == 0 {
		return nil, &Missing{Role: role, Inventory: PiName, Stale: stale, Hint: PiHint}
	}
	return keys, nil
}

func (s Set) AgyCandidates(role string, prefs []string) (keys []string, missing *Missing) {
	if s.AgyErr != nil {
		return nil, &Missing{Role: role, Inventory: AgyName, Err: s.AgyErr}
	}
	ids, stale := modelconfig.Apply(prefs, s.AgyIDs())
	if len(ids) == 0 {
		return nil, &Missing{Role: role, Inventory: AgyName, Stale: stale, Hint: AgyHint}
	}
	for _, id := range ids {
		keys = append(keys, modelconfig.AntigravityKey(id))
	}
	return keys, nil
}

func (s Set) ImplementerCandidates(prefs []string) (keys []string, missing *Missing) {
	if len(prefs) == 0 {
		agy, agyMissing := s.AgyCandidates("implementer", nil)
		pi, piMissing := s.PiCandidates("implementer", nil)
		if len(agy) == 0 && len(pi) == 0 {
			return nil, Neither("implementer", agyMissing, piMissing)
		}
		return append(agy, pi...), nil
	}
	var listed []string
	if s.PiErr == nil {
		listed = append(listed, s.PiKeys()...)
	}
	if s.AgyErr == nil {
		listed = append(listed, s.AgyKeys()...)
	}
	keys, stale := modelconfig.Apply(prefs, listed)
	if len(keys) == 0 {
		var agyMissing, piMissing *Missing
		if s.AgyErr != nil {
			agyMissing = &Missing{Err: s.AgyErr}
		}
		if s.PiErr != nil {
			piMissing = &Missing{Err: s.PiErr}
		}
		missing = Neither("implementer", agyMissing, piMissing)
		missing.Stale = stale
		return nil, missing
	}
	return keys, nil
}

func (s Set) Stale(prefs []string, bare bool) []string {
	var listed []string
	if bare {
		if s.AgyErr == nil {
			listed = s.AgyIDs()
		}
	} else {
		if s.PiErr == nil {
			listed = append(listed, s.PiKeys()...)
		}
		if s.AgyErr == nil {
			listed = append(listed, s.AgyKeys()...)
		}
	}
	_, stale := modelconfig.Apply(prefs, listed)
	return stale
}

func (s Set) ProviderGap(provider string, chain []string) bool {
	hasProvider := func(keys []string) bool {
		return slices.ContainsFunc(keys, func(key string) bool {
			return strings.HasPrefix(key, provider+"/")
		})
	}
	return (s.PiErr == nil && hasProvider(s.PiKeys()) || s.AgyErr == nil && hasProvider(s.AgyKeys())) && !hasProvider(chain)
}

func (s Set) ChainNotes(role string, prefs, chain, providers []string, bare bool) []string {
	if len(prefs) == 0 {
		return nil
	}
	var notes []string
	if stale := s.Stale(prefs, bare); len(stale) > 0 {
		list := strings.Join(stale[:min(3, len(stale))], ", ")
		if len(stale) > 3 {
			list += fmt.Sprintf(" (+%d more)", len(stale)-3)
		}
		notes = append(notes, "config: not in inventory (ignored): "+list)
	}
	for _, provider := range providers {
		if s.ProviderGap(provider, chain) {
			notes = append(notes, fmt.Sprintf("config: no %s models in %s chain", provider, role))
		}
	}
	return notes
}

func (s Set) Unavailable() []string {
	var notes []string
	if s.PiErr != nil {
		notes = append(notes, PiName+" could not list its models: "+s.PiErr.Error())
	}
	if s.AgyErr != nil {
		notes = append(notes, AgyName+" could not list its models: "+s.AgyErr.Error())
	}
	return notes
}
