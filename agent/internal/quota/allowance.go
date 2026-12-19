package quota

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/auth/cloudflare"
)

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
