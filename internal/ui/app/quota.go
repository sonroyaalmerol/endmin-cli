package app

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
)

// quotaMsg carries a quota report; explicit marks a /usage request, which
// says so when there is nothing to show.
type quotaMsg struct {
	key      string
	quota    []core.Quota
	err      error
	explicit bool
}

// quotaModels are the models whose plan quota the footer shows: the primary
// and the model the latest worker ran on.
func (a *App) quotaModels() []string {
	status := a.modelStatus()
	models := make([]string, 0, 2)
	for _, model := range []string{cmp.Or(status.Primary, status.Current), status.Worker} {
		if model != "" && !slices.Contains(models, model) {
			models = append(models, model)
		}
	}
	return models
}

// refreshQuota asks for quota when the models changed, when due (after a
// turn spent some), or when the user asked; fresh bypasses the cache.
func (a *App) refreshQuota(due, explicit bool) Cmd {
	return a.askQuota(due, explicit, explicit)
}

// askQuota is refreshQuota that may ask the providers again even when the user
// did not, as when a limit reset.
func (a *App) askQuota(due, fresh, explicit bool) Cmd {
	models := a.quotaModels()
	key := strings.Join(models, ",")
	seen := make([]string, 0, 2)
	for _, model := range models {
		provider, _, ok := splitModelID(model)
		if !ok || slices.Contains(seen, provider) {
			continue
		}
		seen = append(seen, provider)
		if choice := a.accountFor(provider); choice != "" {
			key += "|" + provider + "=" + choice
		}
	}
	if key == a.quotaKey && !due && !explicit {
		return nil
	}
	a.quotaKey = key
	if len(models) == 0 || a.opts.Backend == nil {
		if explicit {
			a.notice("info", "no model selected yet")
		}
		return nil
	}
	backend, ctx := a.opts.Backend, a.ctx
	return func() Msg {
		quota, err := backend.Quota(ctx, models, fresh)
		return quotaMsg{key: key, quota: quota, err: err, explicit: explicit}
	}
}

func (a *App) applyQuota(msg quotaMsg) {
	if msg.key == a.quotaKey {
		a.quota = msg.quota
		a.warnQuota(time.Now())
	}
	if !msg.explicit {
		return
	}
	switch {
	case msg.err != nil:
		a.notice("warning", "usage: "+msg.err.Error())
	case len(msg.quota) == 0:
		a.notice("info", "usage: these models' providers report no plan quota")
	}
}

// quotaWindowRank orders windows shortest first, unknown ones last.
func quotaWindowRank(window string) int {
	if rank := slices.Index([]string{"5h", "session", "weekly", "monthly"}, window); rank >= 0 {
		return rank
	}
	return 4
}

// quotaWarnLevels are the shares used at which a limit is announced once:
// approaching, close, and reached.
var quotaWarnLevels = []int{75, 90, 100}

// warnQuota posts a notice the first time a limit passes each warn level,
// naming the pool and when it resets. A limit that drops back below a level,
// because its window reset, is armed for that level again.
func (a *App) warnQuota(now time.Time) {
	if a.quotaWarned == nil {
		a.quotaWarned = map[string]int{}
	}
	seen := map[string]bool{}
	for _, quota := range a.quota {
		for _, bucket := range quota.Buckets {
			key := quota.Group + "\x00" + bucket.Window
			if seen[key] {
				continue
			}
			seen[key] = true
			used := quotaUsed(bucket)
			level := 0
			for _, threshold := range quotaWarnLevels {
				if used >= threshold {
					level = threshold
				}
			}
			if level <= a.quotaWarned[key] {
				a.quotaWarned[key] = level
				continue
			}
			a.quotaWarned[key] = level
			a.notice(quotaNoticeLevel(level), quotaWarning(quota, bucket, used, now))
		}
	}
}

func quotaUsed(bucket agent.QuotaBucket) int {
	return int(math.Round((1 - bucket.Remaining) * 100))
}

func quotaNoticeLevel(level int) string {
	if level >= 100 {
		return "error"
	}
	return "warning"
}

// quotaWarning reads like "Approaching the 5h usage limit for antigravity
// Gemini Models (91% used) · resets 5:03am".
func quotaWarning(quota core.Quota, bucket agent.QuotaBucket, used int, now time.Time) string {
	window := bucket.Window
	if short, ok := quotaWindowLabels[window]; ok && short != "wk" && short != "mo" {
		window = short
	}
	pool := quotaPool(quota.Group)
	text := fmt.Sprintf("Approaching the %s usage limit for %s (%d%% used)", window, pool, used)
	if used >= 100 {
		text = fmt.Sprintf("%s usage limit reached for %s", strings.ToUpper(window[:1])+window[1:], pool)
	}
	if !bucket.Reset.IsZero() {
		text += " · resets " + quotaResetTime(bucket.Reset, now)
	}
	return text
}

// quotaPool names a group of quota, provider/pool, for people: Antigravity
// Gemini Models, or Ollama Cloud where the pool is the provider itself.
func quotaPool(group string) string {
	provider, pool, _ := strings.Cut(group, "/")
	label := failover.ProviderLabel(provider)
	if pool == "" || strings.EqualFold(pool, provider) || strings.EqualFold(pool, label) {
		return label
	}
	return label + " " + pool
}

// quotaResetTime names a reset in local time: the clock time today, the
// weekday within a week, the date beyond.
func quotaResetTime(reset, now time.Time) string {
	reset = reset.In(now.Location())
	switch {
	case reset.YearDay() == now.YearDay() && reset.Year() == now.Year():
		return reset.Format("3:04pm")
	case reset.Sub(now) < 7*24*time.Hour:
		return reset.Format("Mon 3:04pm")
	default:
		return reset.Format("Jan 2 3:04pm")
	}
}

// quotaWindowLabels shortens bucket windows for the footer.
var quotaWindowLabels = map[string]string{"session": "5h", "weekly": "wk", "monthly": "mo"}
