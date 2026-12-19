package agent

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/auth/cloudflare"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
)

// PlanKind is how a provider charges an account.
type PlanKind string

const (
	// PlanSubscription is a plan whose limits refill on a schedule.
	PlanSubscription PlanKind = "subscription"
	// PlanBalance is prepaid credit that use spends until it is topped up.
	PlanBalance PlanKind = "balance"
	// PlanAllowance is pay as you go with a free share that refills.
	PlanAllowance PlanKind = "allowance"
)

// QuotaGroup is one pool of quota: models in it share each bucket.
type QuotaGroup struct {
	Name    string
	Models  []string
	Kind    PlanKind
	Plan    string
	Buckets []QuotaBucket
	Balance *Balance
	// Note is what the provider said that the numbers do not, such as why
	// there are none.
	Note string
}

// QuotaBucket is one limit of a quota group that refills at Reset.
type QuotaBucket struct {
	Window    string    `json:"window"`
	Remaining float64   `json:"remaining_fraction"`
	Reset     time.Time `json:"reset_time"`
	// Scope narrows the limit to part of the group, such as "Opus".
	Scope string `json:"-"`
	// Used and Limit count Unit, when the provider says.
	Used  float64 `json:"-"`
	Limit float64 `json:"-"`
	Unit  string  `json:"-"`
}

// Balance is money held with a provider.
type Balance struct {
	Currency string
	// Amount is what is left to spend.
	Amount float64
	// Granted is the part of Amount that was given rather than bought.
	Granted float64
	// Spent is what was spent so far, when the provider says.
	Spent float64
}

// QuotaSource is a backend that can report account quota.
type QuotaSource interface {
	Quota(ctx context.Context) ([]QuotaGroup, error)
}

var _ QuotaSource = (*apiBackend)(nil)

// quotaResponseLimit caps a quota response.
const quotaResponseLimit = 1 << 20

// quotaCall is what a provider's quota reader needs.
type quotaCall struct {
	doer llm.Doer
	base *url.URL
	key  string
	name string
}

// planQuota is a provider that reports what an account has left over HTTP.
type planQuota struct {
	matches func(base *url.URL) bool
	// wants narrows matches by the key, when the address is shared.
	wants func(key string) bool
	read  func(ctx context.Context, call quotaCall) (QuotaGroup, error)
}

var planQuotas = []planQuota{
	{matches: hostIs("ollama.com"), read: ollamaQuota},
	{
		matches: func(base *url.URL) bool {
			return base.Hostname() == "opencode.ai" && strings.Contains(base.Path+"/", "/go/")
		},
		read: openCodeGoQuota,
	},
	{
		// Claude subscriptions sign in with OAuth; an API key pays per token
		// and has no plan to report.
		matches: hostIs("api.anthropic.com"),
		wants:   func(key string) bool { return strings.HasPrefix(key, "sk-ant-oat") },
		read:    claudeQuota,
	},
	{
		matches: func(base *url.URL) bool {
			host := base.Hostname()
			return (host == "api.z.ai" || host == "open.bigmodel.cn") && strings.Contains(base.Path, "/coding/")
		},
		read: zaiQuota,
	},
	{matches: hostIs("api.deepseek.com"), read: deepSeekQuota},
	{matches: hostIs("openrouter.ai"), read: openRouterQuota},
	{matches: hostIs("api.moonshot.ai", "api.moonshot.cn"), read: moonshotQuota},
	{matches: func(base *url.URL) bool { return cloudflare.AccountOf(base.String()) != "" }, read: cloudflareQuota},
}

func hostIs(hosts ...string) func(*url.URL) bool {
	return func(base *url.URL) bool { return slices.Contains(hosts, base.Hostname()) }
}

// Quota reports what the account has left with providers that say: the
// limits of a subscription, the credit of a balance. Any other provider
// reports none.
func (b *apiBackend) Quota(ctx context.Context) ([]QuotaGroup, error) {
	base, key, err := b.quotaCredential(ctx)
	if err != nil {
		if _, index := planFor(b.baseURL()); index < 0 {
			return nil, nil
		}
		return nil, err
	}
	parsed, index := planFor(base)
	if index < 0 {
		return nil, nil
	}
	plan := planQuotas[index]
	if key, err = b.quotaKey(ctx, key); err != nil {
		return nil, err
	}
	if plan.wants != nil && !plan.wants(key) {
		return nil, nil
	}
	group, err := plan.read(ctx, quotaCall{doer: b.httpClient(nil), base: parsed, key: key, name: b.name})
	if err != nil {
		return nil, fmt.Errorf("backend: %s: quota: %w", b.name, err)
	}
	group.Name = b.name
	return []QuotaGroup{group}, nil
}

func planFor(base string) (*url.URL, int) {
	parsed, err := url.Parse(base)
	if err != nil {
		return nil, -1
	}
	return parsed, slices.IndexFunc(planQuotas, func(plan planQuota) bool { return plan.matches(parsed) })
}

// quotaCredential is the account's address and key; with no account store
// the key is looked up only once a plan is known to need it.
func (b *apiBackend) quotaCredential(ctx context.Context) (string, string, error) {
	source, ok := b.secrets.(llm.AccountSource)
	if !ok {
		return b.baseURL(), "", nil
	}
	cred, err := source.Credential(ctx, b.name, llm.AccountFor(ctx, b.name))
	if err != nil {
		return "", "", err
	}
	return cmp.Or(strings.TrimSpace(cred.BaseURL), b.baseURL()), strings.TrimSpace(cred.Key), nil
}

func (b *apiBackend) quotaKey(ctx context.Context, key string) (string, error) {
	if key != "" {
		return key, nil
	}
	return b.keys(b.cfg, b.agentDir, nil).APIKey(ctx, b.name)
}

func (c quotaCall) url(path string) string {
	return (&url.URL{Scheme: c.base.Scheme, Host: c.base.Host, Path: path}).String()
}

// getJSON sends a request and decodes the answer into out.
func (c quotaCall) getJSON(ctx context.Context, method, endpoint string, body []byte, header http.Header, out any) error {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return err
	}
	req.Header = header
	if req.Header == nil {
		req.Header = http.Header{"Authorization": {"Bearer " + c.key}}
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.doer.Do(req)
	if err != nil {
		return err
	}
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, quotaResponseLimit))
	if err := errors.Join(readErr, resp.Body.Close()); err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return errors.New(resp.Status)
	}
	return json.Unmarshal(data, out)
}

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

// deepSeekQuota reads a DeepSeek balance.
func deepSeekQuota(ctx context.Context, call quotaCall) (QuotaGroup, error) {
	var report struct {
		IsAvailable  bool `json:"is_available"`
		BalanceInfos []struct {
			Currency       string `json:"currency"`
			TotalBalance   string `json:"total_balance"`
			GrantedBalance string `json:"granted_balance"`
		} `json:"balance_infos"`
	}
	if err := call.getJSON(ctx, http.MethodGet, call.url("/user/balance"), nil, nil, &report); err != nil {
		return QuotaGroup{}, err
	}
	group := QuotaGroup{Kind: PlanBalance}
	if len(report.BalanceInfos) == 0 {
		return group, errors.New("no balance in the response")
	}
	balance := report.BalanceInfos[0]
	total, err := strconv.ParseFloat(balance.TotalBalance, 64)
	if err != nil {
		return group, err
	}
	granted, err := strconv.ParseFloat(cmp.Or(balance.GrantedBalance, "0"), 64)
	if err != nil {
		return group, err
	}
	group.Balance = &Balance{Currency: balance.Currency, Amount: total, Granted: granted}
	if !report.IsAvailable {
		group.Note = "the balance is too low to call models"
	}
	return group, nil
}

// openRouterQuota reads what is left of the credit bought on OpenRouter.
func openRouterQuota(ctx context.Context, call quotaCall) (QuotaGroup, error) {
	var report struct {
		Data struct {
			TotalCredits float64 `json:"total_credits"`
			TotalUsage   float64 `json:"total_usage"`
		} `json:"data"`
	}
	if err := call.getJSON(ctx, http.MethodGet, call.url("/api/v1/credits"), nil, nil, &report); err != nil {
		return QuotaGroup{}, err
	}
	return QuotaGroup{Kind: PlanBalance, Balance: &Balance{
		Currency: "USD",
		Amount:   max(report.Data.TotalCredits-report.Data.TotalUsage, 0),
		Spent:    report.Data.TotalUsage,
	}}, nil
}

// moonshotQuota reads a Moonshot balance, in dollars on the global site and
// yuan on the Chinese one.
func moonshotQuota(ctx context.Context, call quotaCall) (QuotaGroup, error) {
	var report struct {
		Data struct {
			AvailableBalance float64 `json:"available_balance"`
			VoucherBalance   float64 `json:"voucher_balance"`
		} `json:"data"`
	}
	if err := call.getJSON(ctx, http.MethodGet, call.url("/v1/users/me/balance"), nil, nil, &report); err != nil {
		return QuotaGroup{}, err
	}
	currency := "USD"
	if strings.HasSuffix(call.base.Hostname(), ".cn") {
		currency = "CNY"
	}
	return QuotaGroup{Kind: PlanBalance, Balance: &Balance{
		Currency: currency,
		Amount:   report.Data.AvailableBalance,
		Granted:  report.Data.VoucherBalance,
	}}, nil
}

// cloudflareFreeNeurons is the share of Workers AI every account gets free
// each day, which refills at midnight UTC.
const cloudflareFreeNeurons = 10000

// cloudflareQuota reads how many neurons Workers AI used today against the
// free daily share; beyond it, a paid account pays per neuron.
func cloudflareQuota(ctx context.Context, call quotaCall) (QuotaGroup, error) {
	now := time.Now().UTC()
	day := now.Truncate(24 * time.Hour)
	group := QuotaGroup{Kind: PlanAllowance}
	query, err := json.Marshal(map[string]string{"query": fmt.Sprintf(
		`query { viewer { accounts(filter: {accountTag: %q}) { aiInferenceAdaptiveGroups(limit: 1, filter: {date_geq: %q}) { sum { totalNeurons } } } } }`,
		cloudflare.AccountOf(call.base.String()), day.Format(time.DateOnly))})
	if err != nil {
		return group, err
	}
	var report struct {
		Data *struct {
			Viewer struct {
				Accounts []struct {
					Groups []struct {
						Sum struct {
							TotalNeurons float64 `json:"totalNeurons"`
						} `json:"sum"`
					} `json:"aiInferenceAdaptiveGroups"`
				} `json:"accounts"`
			} `json:"viewer"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := call.getJSON(ctx, http.MethodPost, cloudflare.Site+"/graphql", query, nil, &report); err != nil {
		return group, err
	}
	if report.Data == nil {
		group.Note = "the token may not read analytics: give it Account Analytics: Read to see the neurons used today"
		return group, nil
	}
	var used float64
	for _, account := range report.Data.Viewer.Accounts {
		for _, g := range account.Groups {
			used += g.Sum.TotalNeurons
		}
	}
	group.Buckets = []QuotaBucket{{
		Window:    "daily",
		Scope:     "free",
		Remaining: max(1-used/cloudflareFreeNeurons, 0),
		Reset:     day.Add(24 * time.Hour),
		Used:      used,
		Limit:     cloudflareFreeNeurons,
		Unit:      "neurons",
	}}
	return group, nil
}
