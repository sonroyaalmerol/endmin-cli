package pages

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/clock"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

const (
	LevelWarning  = "warning"
	fullPercent   = 100
	errorUsedAt   = 90
	warningUsedAt = 70
	week          = 7 * 24 * time.Hour
)

var windowOrder = []string{"5h", "session", "weekly", "monthly"}

func Text(tone view.Tone, words string) view.Node {
	return view.Node{Kind: view.Text, Text: words, Tone: tone}
}

func SplitModelID(id string) (string, string, bool) {
	provider, rest, ok := strings.Cut(id, "/")
	if !ok || provider == "" || rest == "" {
		return "", "", false
	}
	return provider, rest, true
}

func ProviderLabel(status settings.ProviderStatus) string {
	if status.Label != "" && status.Label != status.Name {
		return status.Label
	}
	return status.Name
}

func BoolOrder(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

func windowRank(window string) int {
	if rank := slices.Index(windowOrder, window); rank >= 0 {
		return rank
	}
	return len(windowOrder)
}

func Used(bucket agent.QuotaBucket) int {
	return int(math.Round((1 - bucket.Remaining) * fullPercent))
}

func ResetTime(reset, now time.Time) string {
	reset = reset.In(now.Location())
	switch {
	case reset.YearDay() == now.YearDay() && reset.Year() == now.Year():
		return reset.Format("3:04pm")
	case reset.Sub(now) < week:
		return reset.Format("Mon 3:04pm")
	default:
		return reset.Format("Jan 2 3:04pm")
	}
}

func Refilled(bucket agent.QuotaBucket, c *clock.Frame) agent.QuotaBucket {
	if bucket.Reset.IsZero() || !c.Passed(bucket.Reset) {
		return bucket
	}
	bucket.Remaining, bucket.Used, bucket.Reset = 1, 0, time.Time{}
	return bucket
}

func UsedTone(used int) view.Tone {
	switch {
	case used >= errorUsedAt:
		return view.Error
	case used >= warningUsedAt:
		return view.Warning
	}
	return view.Accent
}

func WindowName(window string) string {
	switch window {
	case "5h":
		return "5-hour limit"
	case "session":
		return "Session limit"
	case "daily":
		return "Daily limit"
	case "weekly":
		return "Weekly limit"
	case "monthly":
		return "Monthly limit"
	}
	if hours, ok := strings.CutSuffix(window, "h"); ok {
		return hours + "-hour limit"
	}
	return strings.ToUpper(window[:min(len(window), 1)]) + window[min(len(window), 1):] + " limit"
}

var currencySigns = map[string]string{"USD": "$", "EUR": "€", "GBP": "£", "CNY": "¥", "JPY": "¥", "CAD": "CA$", "AUD": "A$"}

func Money(amount float64, currency string) string {
	value := fmt.Sprintf("%.2f", amount)
	if sign, ok := currencySigns[strings.ToUpper(currency)]; ok {
		return sign + value
	}
	return strings.TrimSpace(value + " " + currency)
}
