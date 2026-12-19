package quota

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
)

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
