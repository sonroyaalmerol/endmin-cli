package quota

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Ollama Cloud reports what is left of its session and weekly limits, and
// credit bought beyond them.
func ollamaQuota(ctx context.Context, call quotaCall) (QuotaGroup, error) {
	var report struct {
		Included map[string]struct {
			RemainingPercent float64   `json:"remaining_percent"`
			ResetsAt         time.Time `json:"resets_at"`
		} `json:"included"`
		Purchased *struct {
			BalanceUSD float64 `json:"balance_usd"`
		} `json:"purchased"`
	}
	if err := call.getJSON(ctx, http.MethodGet, call.url("/api/balance"), nil, nil, &report); err != nil {
		return QuotaGroup{}, err
	}
	group := QuotaGroup{Kind: PlanSubscription}
	for _, window := range []string{"session", "weekly"} {
		if bucket, ok := report.Included[window]; ok {
			group.Buckets = append(group.Buckets, QuotaBucket{Window: window, Remaining: bucket.RemainingPercent / 100, Reset: bucket.ResetsAt})
		}
	}
	if report.Purchased != nil && report.Purchased.BalanceUSD > 0 {
		group.Balance = &Balance{Currency: "USD", Amount: report.Purchased.BalanceUSD}
	}
	return group, nil
}

// OpenCode Go reports the share used of its rolling five-hour, weekly and
// monthly limits.
func openCodeGoQuota(ctx context.Context, call quotaCall) (QuotaGroup, error) {
	var report struct {
		Usage map[string]*struct {
			Percent  float64   `json:"percent"`
			ResetsAt time.Time `json:"resetsAt"`
		} `json:"usage"`
	}
	if err := call.getJSON(ctx, http.MethodGet, call.url("/zen/go/v1/usage"), nil, nil, &report); err != nil {
		return QuotaGroup{}, err
	}
	group := QuotaGroup{Kind: PlanSubscription}
	for _, window := range [][2]string{{"rolling", "5h"}, {"weekly", "weekly"}, {"monthly", "monthly"}} {
		if bucket := report.Usage[window[0]]; bucket != nil {
			group.Buckets = append(group.Buckets, QuotaBucket{Window: window[1], Remaining: 1 - bucket.Percent/100, Reset: bucket.ResetsAt})
		}
	}
	if len(group.Buckets) == 0 {
		return QuotaGroup{}, errors.New("no usage windows in the response")
	}
	return group, nil
}

// claudeQuota reads a Claude subscription's five-hour and weekly limits, the
// numbers behind Claude's own usage page.
func claudeQuota(ctx context.Context, call quotaCall) (QuotaGroup, error) {
	type window struct {
		Utilization *float64   `json:"utilization"`
		ResetsAt    *time.Time `json:"resets_at"`
	}
	var report struct {
		FiveHour       *window `json:"five_hour"`
		SevenDay       *window `json:"seven_day"`
		SevenDayOpus   *window `json:"seven_day_opus"`
		SevenDaySonnet *window `json:"seven_day_sonnet"`
		ExtraUsage     *struct {
			IsEnabled    bool     `json:"is_enabled"`
			MonthlyLimit *float64 `json:"monthly_limit"`
			UsedCredits  float64  `json:"used_credits"`
			Currency     string   `json:"currency"`
			Decimals     *int     `json:"decimal_places"`
		} `json:"extra_usage"`
	}
	header := http.Header{"Authorization": {"Bearer " + call.key}, "Anthropic-Beta": {"oauth-2025-04-20"}}
	if err := call.getJSON(ctx, http.MethodGet, call.url("/api/oauth/usage"), nil, header, &report); err != nil {
		return QuotaGroup{}, err
	}
	group := QuotaGroup{Kind: PlanSubscription}
	for _, part := range []struct {
		window, scope string
		data          *window
	}{{"5h", "", report.FiveHour}, {"weekly", "", report.SevenDay}, {"weekly", "Opus", report.SevenDayOpus}, {"weekly", "Sonnet", report.SevenDaySonnet}} {
		if part.data == nil || part.data.Utilization == nil {
			continue
		}
		bucket := QuotaBucket{Window: part.window, Scope: part.scope, Remaining: 1 - *part.data.Utilization/100}
		if part.data.ResetsAt != nil {
			bucket.Reset = *part.data.ResetsAt
		}
		group.Buckets = append(group.Buckets, bucket)
	}
	if extra := report.ExtraUsage; extra != nil && extra.IsEnabled && extra.MonthlyLimit != nil {
		// Credits count the smallest unit of the account's currency.
		unit := 100.0
		if extra.Decimals != nil {
			unit = math.Pow10(*extra.Decimals)
		}
		limit, used := *extra.MonthlyLimit/unit, extra.UsedCredits/unit
		group.Balance = &Balance{Currency: extra.Currency, Amount: max(limit-used, 0), Spent: used}
	}
	if len(group.Buckets) == 0 {
		return QuotaGroup{}, errors.New("no usage windows in the response")
	}
	return group, nil
}

// zaiWindows names Z.ai's limit periods by their unit code, as observed:
// the API documents none.
var zaiWindows = map[int]string{3: "h", 4: "daily", 5: "monthly", 6: "weekly"}

// zaiQuota reads a GLM Coding Plan's limits: prompts per five hours and per
// week, and the monthly calls of its web tools.
func zaiQuota(ctx context.Context, call quotaCall) (QuotaGroup, error) {
	var report struct {
		Success bool   `json:"success"`
		Msg     string `json:"msg"`
		Data    struct {
			Level  string `json:"level"`
			Limits []struct {
				Type          string  `json:"type"`
				Unit          int     `json:"unit"`
				Number        int     `json:"number"`
				Usage         float64 `json:"usage"`
				CurrentValue  float64 `json:"currentValue"`
				Percentage    float64 `json:"percentage"`
				NextResetTime int64   `json:"nextResetTime"`
			} `json:"limits"`
		} `json:"data"`
	}
	header := http.Header{"Authorization": {call.key}}
	if err := call.getJSON(ctx, http.MethodGet, call.url("/api/monitor/usage/quota/limit"), nil, header, &report); err != nil {
		return QuotaGroup{}, err
	}
	group := QuotaGroup{Kind: PlanSubscription, Plan: report.Data.Level}
	if !report.Success {
		group.Note = "no active coding plan on this key"
		if !strings.Contains(report.Msg, "coding plan") {
			group.Note = strings.TrimSpace(report.Msg)
		}
		return group, nil
	}
	for _, limit := range report.Data.Limits {
		window := zaiWindows[limit.Unit]
		if window == "h" {
			window = strconv.Itoa(limit.Number) + "h"
		}
		bucket := QuotaBucket{Window: window, Remaining: 1 - limit.Percentage/100, Used: limit.CurrentValue, Limit: limit.Usage}
		if limit.Type == "TIME_LIMIT" {
			bucket.Scope, bucket.Unit = "web tools", "calls"
		}
		if limit.Usage > 0 && limit.Percentage == 0 && limit.CurrentValue > 0 {
			bucket.Remaining = 1 - limit.CurrentValue/limit.Usage
		}
		if limit.NextResetTime > 0 {
			bucket.Reset = time.UnixMilli(limit.NextResetTime)
		}
		group.Buckets = append(group.Buckets, bucket)
	}
	return group, nil
}
