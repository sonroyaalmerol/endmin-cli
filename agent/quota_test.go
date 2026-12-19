package agent

import (
	"context"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func TestQuotaReadsSubscriptionsAndBalances(t *testing.T) {
	cases := []struct {
		name, baseURL, key, wantURL, wantAuth, body string
		kind                                        PlanKind
		buckets                                     []QuotaBucket
		balance                                     *Balance
		note                                        string
	}{
		{
			name: "claude-oauth", baseURL: "https://api.anthropic.com/v1", key: "sk-ant-oat01-x",
			wantURL: "https://api.anthropic.com/api/oauth/usage", wantAuth: "Bearer sk-ant-oat01-x",
			body:    `{"five_hour":{"utilization":0.0,"resets_at":null},"seven_day":{"utilization":54.0,"resets_at":"2026-12-25T05:00:00+00:00"},"seven_day_opus":{"utilization":12.0,"resets_at":"2026-12-25T05:00:00+00:00"},"seven_day_sonnet":null,"extra_usage":{"is_enabled":true,"monthly_limit":5000,"used_credits":1250,"currency":"CAD","decimal_places":2}}`,
			kind:    PlanSubscription,
			buckets: []QuotaBucket{{Window: "5h", Remaining: 1}, {Window: "weekly", Remaining: 0.46}, {Window: "weekly", Scope: "Opus", Remaining: 0.88}},
			balance: &Balance{Currency: "CAD", Amount: 37.5, Spent: 12.5},
		},
		{
			name: "zai-coding", baseURL: "https://api.z.ai/api/coding/paas/v4", key: "zk",
			wantURL: "https://api.z.ai/api/monitor/usage/quota/limit", wantAuth: "zk",
			body:    `{"code":200,"success":true,"data":{"level":"pro","limits":[{"type":"TOKENS_LIMIT","unit":3,"number":5,"percentage":12,"nextResetTime":1768507567547},{"type":"TOKENS_LIMIT","unit":6,"number":1,"percentage":40,"nextResetTime":1768907567547},{"type":"TIME_LIMIT","unit":5,"number":1,"usage":1000,"currentValue":250,"percentage":25}]}}`,
			kind:    PlanSubscription,
			buckets: []QuotaBucket{{Window: "5h", Remaining: 0.88}, {Window: "weekly", Remaining: 0.6}, {Window: "monthly", Scope: "web tools", Remaining: 0.75, Used: 250, Limit: 1000, Unit: "calls"}},
		},
		{
			name: "zai-coding", baseURL: "https://api.z.ai/api/coding/paas/v4", key: "zk",
			wantURL: "https://api.z.ai/api/monitor/usage/quota/limit", wantAuth: "zk",
			body: `{"code":500,"msg":"当前用户不存在coding plan","success":false}`,
			kind: PlanSubscription, note: "no active coding plan on this key",
		},
		{
			name: "deepseek", baseURL: "https://api.deepseek.com/v1", key: "dk",
			wantURL: "https://api.deepseek.com/user/balance", wantAuth: "Bearer dk",
			body: `{"is_available":true,"balance_infos":[{"currency":"USD","total_balance":"3.36","granted_balance":"1.00","topped_up_balance":"2.36"}]}`,
			kind: PlanBalance, balance: &Balance{Currency: "USD", Amount: 3.36, Granted: 1},
		},
		{
			name: "openrouter", baseURL: "https://openrouter.ai/api/v1", key: "ok",
			wantURL: "https://openrouter.ai/api/v1/credits", wantAuth: "Bearer ok",
			body: `{"data":{"total_credits":20,"total_usage":7.5}}`,
			kind: PlanBalance, balance: &Balance{Currency: "USD", Amount: 12.5, Spent: 7.5},
		},
		{
			name: "cloudflare", baseURL: "https://api.cloudflare.com/client/v4/accounts/abc/ai/v1", key: "ck",
			wantURL: "https://api.cloudflare.com/client/v4/graphql", wantAuth: "Bearer ck",
			body: `{"data":{"viewer":{"accounts":[{"aiInferenceAdaptiveGroups":[{"sum":{"totalNeurons":2500}}]}]}}}`,
			kind: PlanAllowance, buckets: []QuotaBucket{{Window: "daily", Scope: "free", Remaining: 0.75, Used: 2500, Limit: 10000, Unit: "neurons"}},
		},
		{
			name: "cloudflare", baseURL: "https://api.cloudflare.com/client/v4/accounts/abc/ai/v1", key: "ck",
			wantURL: "https://api.cloudflare.com/client/v4/graphql", wantAuth: "Bearer ck",
			body: `{"data":null,"errors":[{"message":"not authorized for that account"}]}`,
			kind: PlanAllowance, note: "the token may not read analytics: give it Account Analytics: Read to see the neurons used today",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doer := quotaDoer(func(req *http.Request) (*http.Response, error) {
				if req.URL.String() != tc.wantURL || req.Header.Get("Authorization") != tc.wantAuth {
					t.Errorf("request = %s %q", req.URL, req.Header.Get("Authorization"))
				}
				return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			backend := newAPIBackend(tc.name, spec.Provider{BaseURL: tc.baseURL}, spec.ModelConfig{}, BackendPolicy{}, t.TempDir(), quotaSecrets{"provider/" + tc.name: tc.key}, doer, nil)
			groups, err := backend.Quota(context.Background())
			if err != nil || len(groups) != 1 {
				t.Fatalf("groups = %+v, err = %v", groups, err)
			}
			got := groups[0]
			if got.Kind != tc.kind || got.Note != tc.note || len(got.Buckets) != len(tc.buckets) {
				t.Fatalf("group = %+v", got)
			}
			for i, want := range tc.buckets {
				bucket := got.Buckets[i]
				if bucket.Window != want.Window || bucket.Scope != want.Scope || math.Abs(bucket.Remaining-want.Remaining) > 1e-9 ||
					bucket.Used != want.Used || bucket.Limit != want.Limit || bucket.Unit != want.Unit {
					t.Errorf("bucket %d = %+v, want %+v", i, bucket, want)
				}
			}
			if (got.Balance == nil) != (tc.balance == nil) || got.Balance != nil && *got.Balance != *tc.balance {
				t.Errorf("balance = %+v, want %+v", got.Balance, tc.balance)
			}
		})
	}
}

func TestAnthropicAPIKeyHasNoPlanToReport(t *testing.T) {
	backend := newAPIBackend("anthropic", spec.Provider{BaseURL: "https://api.anthropic.com/v1"}, spec.ModelConfig{}, BackendPolicy{}, t.TempDir(), quotaSecrets{"provider/anthropic": "sk-ant-api03-x"}, quotaDoer(func(*http.Request) (*http.Response, error) {
		t.Fatal("an API key pays per token and must not be asked for a plan")
		return nil, nil
	}), nil)
	if groups, err := backend.Quota(context.Background()); err != nil || groups != nil {
		t.Fatalf("groups = %+v, %v", groups, err)
	}
}
