package availability

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/snry-agy/internal/atomicfile"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/modelconfig"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/ports"
)

const (
	Cooldown           = 2 * time.Minute
	CooldownMillis     = 120_000
	MaxExtraCandidates = 16
)

type Role string

const (
	RolePrimary    Role = "primary"
	RoleResearch   Role = "research"
	RoleReview     Role = "review"
	RoleCompaction Role = "compaction"
)

var Roles = []Role{RolePrimary, RoleResearch, RoleReview, RoleCompaction}

func ValidRole(role Role) bool {
	return slices.Contains(Roles, role)
}

type Candidate struct {
	Key          string
	Availability func(ctx context.Context) (Availability, error)
}

type Replacement struct {
	Original    string `json:"original"`
	Selected    string `json:"selected,omitempty"`
	Blocked     string `json:"blocked,omitempty"`
	BlockedPool string `json:"blockedPool,omitempty"`
	CheckAfter  int64  `json:"checkAfter"`
}

func ReplacementPath(agentDir string, role Role) string {
	return filepath.Join(agentDir, fmt.Sprintf("mwp-%s-replacement.json", role))
}

func LoadReplacement(agentDir string, role Role) (*Replacement, error) {
	data, err := os.ReadFile(ReplacementPath(agentDir, role))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, nil
	}
	orig, okOrig := raw["original"].(string)
	check, okCheck := raw["checkAfter"].(float64)
	if !okOrig || !okCheck || math.IsNaN(check) || math.IsInf(check, 0) {
		return nil, nil
	}
	rep := &Replacement{
		Original:   orig,
		CheckAfter: int64(check),
	}
	if s, ok := raw["selected"].(string); ok {
		rep.Selected = s
	}
	if b, ok := raw["blocked"].(string); ok {
		rep.Blocked = b
	}
	if bp, ok := raw["blockedPool"].(string); ok {
		rep.BlockedPool = bp
	}
	return rep, nil
}

func SaveReplacement(agentDir string, role Role, value Replacement) error {
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return atomicfile.Write(ReplacementPath(agentDir, role), data, 0o600)
}

func ClearReplacement(agentDir string, role Role) error {
	err := os.Remove(ReplacementPath(agentDir, role))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

var (
	availabilityFailureRe = regexp.MustCompile(`(?i)\b(?:401|402|403|404|408|429|50[0234]|quota|rate[- ]limit(?:ed)?|resource[_ -]exhausted|insufficient balance|no resource package|model (?:not found|unavailable)|authentication|unauthori[sz]ed|service unavailable|timed? ?out|connection (?:closed|refused|reset))\b`)
	quotaFailureRe        = regexp.MustCompile(`(?i)\b(?:402|429|quota|rate[- ]limit(?:ed)?|resource[_ -]exhausted|insufficient balance|no resource package)\b`)
	statusCodeRe          = regexp.MustCompile(`\b(?:401|402|403|404|408|429|50[0234])\b`)
	timeoutFailureRe      = regexp.MustCompile(`(?i)print[_ ]timeout|DEADLINE_EXCEEDED|\btimed out\b`)
)

func AvailabilityFailure(text string) bool {
	return availabilityFailureRe.MatchString(text)
}

func QuotaFailure(text string) bool {
	return quotaFailureRe.MatchString(text)
}

func FailureLabel(text string) string {
	if code := statusCodeRe.FindString(text); code != "" {
		return code
	}
	if QuotaFailure(text) {
		return LabelQuotaExhausted
	}
	return LabelProviderUnavailable
}

func TimeoutFailure(text string) bool {
	return timeoutFailureRe.MatchString(text)
}

func ProviderOf(key string) string {
	provider, _, _ := strings.Cut(key, "/")
	return provider
}

type inflightReading struct {
	done    chan struct{}
	reading Reading
	err     error
}

type Meter struct {
	mu        sync.Mutex
	entries   map[string]*inflightReading
	models    ports.Models
	doer      Doer
	endpoints Endpoints
	gemini    func(context.Context) (Reading, error)
}

func NewMeter(models ports.Models, doer Doer, endpoints Endpoints, gemini func(context.Context) (Reading, error)) *Meter {
	return &Meter{models: models, doer: doer, endpoints: endpoints, gemini: gemini}
}

func (m *Meter) Probe(ctx context.Context, provider string) (Reading, error) {
	m.mu.Lock()
	if m.entries == nil {
		m.entries = make(map[string]*inflightReading)
	}
	if existing, ok := m.entries[provider]; ok {
		m.mu.Unlock()
		select {
		case <-existing.done:
			return existing.reading, existing.err
		case <-ctx.Done():
			return Reading{}, ctx.Err()
		}
	}
	entry := &inflightReading{done: make(chan struct{})}
	m.entries[provider] = entry
	m.mu.Unlock()

	reading, err := m.read(ctx, provider)
	entry.reading = reading
	entry.err = err
	close(entry.done)
	return reading, err
}

func (m *Meter) read(ctx context.Context, provider string) (Reading, error) {
	if provider == modelconfig.AntigravityProvider {
		if m.gemini == nil {
			return Reading{Status: StatusUnavailable, Detail: DetailQuotaCheckUnavailable}, nil
		}
		return m.gemini(ctx)
	}
	route, ok := RouteForProvider(provider)
	if !ok {
		return Reading{Status: StatusReady, Detail: DetailQuotaUnmetered}, nil
	}
	return ScoutReading(ctx, m.models, m.doer, m.endpoints, route)
}

func (m *Meter) Utilization(ctx context.Context, key string) (float64, bool) {
	r, err := m.Probe(ctx, ProviderOf(key))
	if err != nil || !r.HasUtil {
		return 0, false
	}
	return r.Util, true
}

func (m *Meter) Antigravity() func(context.Context) (Availability, error) {
	return func(ctx context.Context) (Availability, error) {
		r, err := m.Probe(ctx, modelconfig.AntigravityProvider)
		return r.Availability, err
	}
}

func (m *Meter) Candidates(keys []string) []Candidate {
	seen := make(map[string]bool, len(keys))
	var out []Candidate
	for _, key := range keys {
		if seen[key] {
			continue
		}
		seen[key] = true
		k := key
		out = append(out, Candidate{
			Key: k,
			Availability: func(ctx context.Context) (Availability, error) {
				if err := ctx.Err(); err != nil {
					return Availability{}, err
				}
				if m.models == nil {
					return Availability{Status: StatusUnavailable, Detail: DetailModelOrCredentialUnavailable}, nil
				}
				provider, id, _ := strings.Cut(k, "/")
				if _, ok := m.models.Find(provider, id); !ok {
					return Availability{Status: StatusUnavailable, Detail: DetailModelOrCredentialUnavailable}, nil
				}
				apiKey, err := m.models.APIKey(ctx, provider)
				if err != nil {
					if ctxErr := ctx.Err(); ctxErr != nil {
						return Availability{}, ctxErr
					}
					return Availability{Status: StatusUnavailable, Detail: DetailModelOrCredentialUnavailable}, nil
				}
				if apiKey == "" {
					return Availability{Status: StatusUnavailable, Detail: DetailModelOrCredentialUnavailable}, nil
				}
				if _, ok := RouteForProvider(provider); !ok {
					return Availability{Status: StatusReady, Detail: DetailQuotaUnmetered}, nil
				}
				r, err := m.Probe(ctx, provider)
				return r.Availability, err
			},
		})
	}
	return out
}

func ModelCandidates(models ports.Models, doer Doer, endpoints Endpoints, keys []string) []Candidate {
	return NewMeter(models, doer, endpoints, nil).Candidates(keys)
}

func Shared(check func(ctx context.Context) (Availability, error)) func(ctx context.Context) (Availability, error) {
	var (
		once  sync.Once
		avail Availability
		err   error
	)
	return func(ctx context.Context) (Availability, error) {
		once.Do(func() { avail, err = check(ctx) })
		return avail, err
	}
}

func PrimaryCandidateKeys(available []string, original, current string, preferences []string) []string {
	var uniqueAvail []string
	hasKey := make(map[string]bool, len(available))
	for _, k := range available {
		if !hasKey[k] {
			hasKey[k] = true
			uniqueAvail = append(uniqueAvail, k)
		}
	}
	keys := []string{original, current}
	for _, pref := range preferences {
		if hasKey[pref] {
			keys = append(keys, pref)
		}
	}
	extraCount := 0
	for _, k := range uniqueAvail {
		if slices.Contains(preferences, k) {
			continue
		}
		keys = append(keys, k)
		extraCount++
		if extraCount >= MaxExtraCandidates {
			break
		}
	}
	return keys
}

func PrimaryCandidates(ctx context.Context, models ports.Models, doer Doer, endpoints Endpoints, original, current string, preferences []string, excluded func(provider string) bool) ([]Candidate, error) {
	var avail []string
	if models != nil {
		listed, err := models.Available(ctx)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", DetailModelsUnavailable, err)
		}
		avail = ports.Keys(listed)
	}
	keys := PrimaryCandidateKeys(avail, original, current, preferences)
	if excluded != nil {
		keys = slices.DeleteFunc(keys, func(key string) bool {
			return excluded(ProviderOf(key))
		})
	}
	return ModelCandidates(models, doer, endpoints, keys), nil
}

func ChooseReplacement(
	ctx context.Context,
	host ports.Host,
	role Role,
	original string,
	failed string,
	candidates []Candidate,
	failure string,
	sent bool,
) (string, error) {
	if host == nil || !host.UI().HasUI() {
		return "", nil
	}
	agentDir := host.Env().AgentDir()
	now := host.Env().Now().UnixMilli()

	saved, err := LoadReplacement(agentDir, role)
	if err != nil {
		return "", err
	}
	var prior *Replacement
	if saved != nil && saved.Original == original {
		prior = saved
	}

	var blockedPool string
	if sent && QuotaFailure(failure) {
		blockedPool = ProviderOf(failed)
	} else if prior != nil && prior.CheckAfter != 0 && now < prior.CheckAfter {
		blockedPool = prior.BlockedPool
	}

	var offered []Candidate
	for _, c := range candidates {
		if c.Key == failed {
			continue
		}
		if blockedPool != "" && ProviderOf(c.Key) == blockedPool {
			continue
		}
		offered = append(offered, c)
	}

	type checked struct {
		key   string
		avail Availability
		err   error
	}
	results := make([]checked, len(offered))
	var wg sync.WaitGroup
	for i, c := range offered {
		wg.Add(1)
		go func(idx int, cand Candidate) {
			defer wg.Done()
			avail, cErr := cand.Availability(ctx)
			results[idx] = checked{key: cand.Key, avail: avail, err: cErr}
		}(i, c)
	}
	wg.Wait()

	var options []string
	labelToKey := make(map[string]string, len(results))
	for _, r := range results {
		if r.err != nil {
			return "", r.err
		}
		if r.avail.Status != StatusReady && !(role == RolePrimary && r.avail.Status == StatusUnknown) {
			continue
		}
		label := OptionLabelText(r.key, r.avail.Detail)
		if _, exists := labelToKey[label]; !exists {
			options = append(options, label)
		}
		labelToKey[label] = r.key
	}
	options = append(options, WaitOption)

	chosenLabel, ok := host.UI().Select(ctx, SelectReplacementTitle(role, failed, failure), options)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", ctxErr
	}
	var selected string
	if ok && chosenLabel != "" {
		selected = labelToKey[chosenLabel]
	}

	blocked := ""
	checkAfter := now
	if sent {
		blocked = failed
		checkAfter = now + CooldownMillis
	} else if prior != nil {
		blocked = prior.Blocked
		checkAfter = prior.CheckAfter
	}

	if err := SaveReplacement(agentDir, role, Replacement{
		Original:    original,
		Selected:    selected,
		Blocked:     blocked,
		BlockedPool: blockedPool,
		CheckAfter:  checkAfter,
	}); err != nil {
		return "", err
	}
	return selected, nil
}

func ResolveModel(
	ctx context.Context,
	host ports.Host,
	role Role,
	original string,
	candidates []Candidate,
	allowUnknownOriginal bool,
) (string, error) {
	var preferred *Candidate
	for i := range candidates {
		if candidates[i].Key == original {
			preferred = &candidates[i]
			break
		}
	}
	if preferred == nil {
		return "", nil
	}

	agentDir := host.Env().AgentDir()
	saved, err := LoadReplacement(agentDir, role)
	if err != nil {
		return "", err
	}
	var override *Replacement
	if saved != nil && saved.Original == original {
		override = saved
	}

	now := host.Env().Now().UnixMilli()
	canRestore := override == nil || override.Blocked == "" || now >= override.CheckAfter

	var primary Availability
	if canRestore {
		primary, err = preferred.Availability(ctx)
		if err != nil {
			return "", err
		}
	} else {
		primary = Availability{Status: StatusDepleted, Detail: DetailWaitingQuotaRecheck}
	}

	if primary.Status == StatusReady || (allowUnknownOriginal && override == nil && primary.Status == StatusUnknown) {
		if override != nil {
			if err := ClearReplacement(agentDir, role); err != nil {
				return "", err
			}
			if host.UI().HasUI() && override.Selected != "" {
				host.UI().Notify(ports.LevelInfo, RestoredText(role, original))
			}
		}
		return original, nil
	}

	if override != nil && override.Selected != "" {
		var current *Candidate
		for i := range candidates {
			if candidates[i].Key == override.Selected && candidates[i].Key != override.Blocked {
				current = &candidates[i]
				break
			}
		}
		if current != nil {
			avail, err := current.Availability(ctx)
			if err != nil {
				return "", err
			}
			if avail.Status == StatusReady || (role == RolePrimary && avail.Status == StatusUnknown) {
				return current.Key, nil
			}
			var withoutOriginal []Candidate
			for _, c := range candidates {
				if c.Key != original {
					withoutOriginal = append(withoutOriginal, c)
				}
			}
			return ChooseReplacement(ctx, host, role, original, current.Key, withoutOriginal, avail.Detail, false)
		}
	}

	return ChooseReplacement(ctx, host, role, original, original, candidates, primary.Detail, false)
}
