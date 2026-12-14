package inventory

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

const listingLimit = 40

const (
	WorkerName  = "The workflow worker"
	AgyName     = "The agy CLI"
	NeitherName = "Neither inventory"
)

const (
	WorkerHint  = "add a provider to workflow-models.json and set <PROVIDER>_API_KEY or write agentDir/keys/<provider>"
	AgyHint     = "sign in to the agy CLI"
	NeitherHint = "configure a worker provider in workflow-models.json (<PROVIDER>_API_KEY or agentDir/keys/<provider>) or sign in to the agy CLI"
)

var (
	ErrNotListed = errors.New("is not an available model")
	ErrAmbiguous = errors.New("matches several available models; name it as provider/id")
)

type Set struct {
	Worker    []ports.Model
	WorkerErr error
	Agy       []ports.Model
	AgyErr    error
}

func NewSet(worker []ports.Model, workerErr error, agy []ports.Model, agyErr error) Set {
	if workerErr != nil {
		worker = nil
	}
	if agyErr != nil {
		agy = nil
	}
	s := Set{WorkerErr: workerErr, AgyErr: agyErr}
	for _, m := range worker {
		if m.Provider != "" && m.ID != "" {
			s.Worker = append(s.Worker, m)
		}
	}
	for _, m := range agy {
		if m.ID == "" {
			continue
		}
		m.Provider = modelconfig.DriverProvider
		s.Agy = append(s.Agy, m)
	}
	return s
}

// Keys is every model the set can see, worker models first and then Antigravity
// models, in inventory order.
func (s Set) Keys() []ports.Model {
	out := make([]ports.Model, 0, len(s.Worker)+len(s.Agy))
	if s.WorkerErr == nil {
		out = append(out, s.Worker...)
	}
	if s.AgyErr == nil {
		out = append(out, s.Agy...)
	}
	return out
}

func (s Set) WorkerKeys() []string {
	return ports.Keys(s.Worker)
}

func (s Set) AgyKeys() []string {
	return ports.Keys(s.Agy)
}

// KeysForProvider lists the canonical keys of every model one provider serves,
// in inventory order and without duplicates. Any provider works: api,
// antigravity and acp providers are grouped the same way, and a bare id is
// normalized to antigravity/<id> before it is compared.
func (s Set) KeysForProvider(provider string) []string {
	name := strings.TrimSpace(provider)
	if name == "" {
		return nil
	}
	var out []string
	seen := make(map[string]bool)
	for _, model := range s.Keys() {
		key := modelconfig.NormalizeModelKey(model.Key())
		keyProvider, id, ok := strings.Cut(key, "/")
		if !ok || keyProvider != name || strings.TrimSpace(id) == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, key)
	}
	return out
}

// AllKeys lists every canonical model key in the set, in inventory order and
// without duplicates, so callers that only need the flat model list never need
// to know which inventory a model came from.
func (s Set) AllKeys() []string {
	var out []string
	seen := make(map[string]bool)
	for _, model := range s.Keys() {
		key := modelconfig.NormalizeModelKey(model.Key())
		if strings.TrimSpace(key) == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, key)
	}
	return out
}

func (s Set) AgyIDs() []string {
	out := make([]string, 0, len(s.Agy))
	for _, m := range s.Agy {
		out = append(out, m.ID)
	}
	return out
}

func (s Set) WorkerListed(key string) bool {
	return slices.Contains(s.WorkerKeys(), key)
}

func (s Set) AgyListed(model string) bool {
	return slices.Contains(s.AgyKeys(), model) || slices.Contains(s.AgyIDs(), model)
}

func (s Set) Resolve(requested string) (ports.Model, error) {
	requested = strings.TrimSpace(requested)
	provider, id, keyed := strings.Cut(requested, "/")
	var matches []ports.Model
	for _, group := range [][]ports.Model{s.Worker, s.Agy} {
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
		s.group("Worker models", s.WorkerKeys(), s.WorkerErr, WorkerHint),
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
	Role      role.Role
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
		return msg + "; update workflow-models.json or make them available"
	case m.Err != nil:
		return fmt.Sprintf("%s could not list the %s: %v", m.Inventory, subject, m.Err)
	}
	return fmt.Sprintf("%s lists no %s; %s", m.Inventory, subject, m.Hint)
}

func Neither(r role.Role, agy, worker *Missing) *Missing {
	m := &Missing{Role: r, Inventory: NeitherName, Hint: NeitherHint}
	var unreadable, problems []string
	for _, inv := range []struct {
		name    string
		missing *Missing
	}{{AgyName, agy}, {WorkerName, worker}} {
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

func (s Set) WorkerCandidates(r role.Role, prefs []string) (keys []string, missing *Missing) {
	if s.WorkerErr != nil {
		return nil, &Missing{Role: r, Inventory: WorkerName, Err: s.WorkerErr}
	}
	keys, stale := modelconfig.Apply(prefs, s.WorkerKeys())
	if len(keys) == 0 {
		return nil, &Missing{Role: r, Inventory: WorkerName, Stale: stale, Hint: WorkerHint}
	}
	return keys, nil
}

func (s Set) AgyCandidates(r role.Role, prefs []string) (keys []string, missing *Missing) {
	if s.AgyErr != nil {
		return nil, &Missing{Role: r, Inventory: AgyName, Err: s.AgyErr}
	}
	ids, stale := modelconfig.Apply(prefs, s.AgyIDs())
	if len(ids) == 0 {
		return nil, &Missing{Role: r, Inventory: AgyName, Stale: stale, Hint: AgyHint}
	}
	for _, id := range ids {
		keys = append(keys, modelconfig.AntigravityKey(id))
	}
	return keys, nil
}

func (s Set) Candidates(r role.Role, prefs []string) (keys []string, missing *Missing) {
	if !r.Spec().Antigravity {
		return s.WorkerCandidates(r, prefs)
	}
	if len(prefs) == 0 {
		agy, agyMissing := s.AgyCandidates(r, nil)
		worker, workerMissing := s.WorkerCandidates(r, nil)
		if len(agy) == 0 && len(worker) == 0 {
			return nil, Neither(r, agyMissing, workerMissing)
		}
		return append(agy, worker...), nil
	}
	var listed []string
	if s.WorkerErr == nil {
		listed = append(listed, s.WorkerKeys()...)
	}
	if s.AgyErr == nil {
		listed = append(listed, s.AgyKeys()...)
	}
	keys, stale := modelconfig.Apply(prefs, listed)
	if len(keys) == 0 {
		var agyMissing, workerMissing *Missing
		if s.AgyErr != nil {
			agyMissing = &Missing{Err: s.AgyErr}
		}
		if s.WorkerErr != nil {
			workerMissing = &Missing{Err: s.WorkerErr}
		}
		missing = Neither(r, agyMissing, workerMissing)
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
		if s.WorkerErr == nil {
			listed = append(listed, s.WorkerKeys()...)
		}
		if s.AgyErr == nil {
			listed = append(listed, s.AgyKeys()...)
		}
	}
	_, stale := modelconfig.Apply(prefs, listed)
	return stale
}

func (s Set) ProviderGap(provider string, chain []string) bool {
	name := strings.TrimSpace(provider)
	if name == "" || len(s.KeysForProvider(name)) == 0 {
		return false
	}
	return !slices.ContainsFunc(chain, func(key string) bool {
		keyProvider, _, ok := strings.Cut(modelconfig.NormalizeModelKey(key), "/")
		return ok && keyProvider == name
	})
}

func (s Set) ChainNotes(r role.Role, prefs, chain, providers []string) []string {
	if len(prefs) == 0 {
		return nil
	}
	var stale []string
	for _, pref := range prefs {
		listed := s.WorkerKeys()
		if modelconfig.IsAntigravity(pref) {
			listed = s.AgyKeys()
		}
		if !slices.ContainsFunc(listed, func(key string) bool {
			return modelconfig.MatchKey(pref, key)
		}) {
			stale = append(stale, pref)
		}
	}
	var notes []string
	if len(stale) > 0 {
		list := strings.Join(stale[:min(3, len(stale))], ", ")
		if len(stale) > 3 {
			list += fmt.Sprintf(" (+%d more)", len(stale)-3)
		}
		notes = append(notes, "config: not in inventory (ignored): "+list)
	}
	for _, provider := range providers {
		if s.ProviderGap(provider, chain) {
			notes = append(notes, fmt.Sprintf("config: no %s models in %s chain", provider, r))
		}
	}
	return notes
}

func (s Set) Unavailable() []string {
	var notes []string
	if s.WorkerErr != nil {
		notes = append(notes, WorkerName+" could not list its models: "+s.WorkerErr.Error())
	}
	if s.AgyErr != nil {
		notes = append(notes, AgyName+" could not list its models: "+s.AgyErr.Error())
	}
	return notes
}
