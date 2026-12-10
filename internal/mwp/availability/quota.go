package availability

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"
)

const (
	MinimumHeadroom    = 5
	ScoutHTTPTimeout   = 4 * time.Second
	GeminiQuotaTimeout = 6 * time.Second
	defaultHTTPTimeout = 60 * time.Second
	maxQuotaBodyBytes  = 1 << 20
)

type Route string

const (
	RouteGLM  Route = "glm"
	RouteMimo Route = "mimo"
	RouteGo   Route = "go"
)

var ScoutRoutes = []Route{RouteGLM, RouteMimo, RouteGo}

type Status string

const (
	StatusReady       Status = "ready"
	StatusDepleted    Status = "depleted"
	StatusUnavailable Status = "unavailable"
	StatusUnknown     Status = "unknown"
)

type Availability struct {
	Status Status `json:"status"`
	Detail string `json:"detail"`
}

type Reading struct {
	Availability
	Util    float64
	HasUtil bool
}

func clamp01(v float64) float64 {
	return math.Max(0, math.Min(1, v))
}

func unread(status Status, detail string) Reading {
	return Reading{Status: status, Detail: detail}
}

type Doer interface {
	Do(req *http.Request) (*http.Response, error)
}

type KeySource interface {
	APIKey(ctx context.Context, provider string) (string, error)
}

type CommandOutput struct {
	Stdout string
	Stderr string
	Code   int
}

type CommandRunner interface {
	RunCommand(ctx context.Context, name string, args []string) (CommandOutput, error)
}

type CommandFunc func(ctx context.Context, name string, args []string) (CommandOutput, error)

func (f CommandFunc) RunCommand(ctx context.Context, name string, args []string) (CommandOutput, error) {
	return f(ctx, name, args)
}

type Endpoints struct {
	GLM  string
	Mimo string
	Go   string
}

func DefaultEndpoints() Endpoints {
	return Endpoints{
		GLM:  DefaultGLMURL,
		Mimo: DefaultMimoURL,
		Go:   DefaultGoURL,
	}
}

func (e Endpoints) Resolve(route Route) (url, provider string, ok bool) {
	switch route {
	case RouteGLM:
		u := e.GLM
		if u == "" {
			u = DefaultGLMURL
		}
		return u, ProviderZAI, true
	case RouteMimo:
		u := e.Mimo
		if u == "" {
			u = DefaultMimoURL
		}
		return u, ProviderOllama, true
	case RouteGo:
		u := e.Go
		if u == "" {
			u = DefaultGoURL
		}
		return u, ProviderOpenCodeGo, true
	default:
		return "", "", false
	}
}

func RouteForProvider(provider string) (Route, bool) {
	switch provider {
	case ProviderZAI:
		return RouteGLM, true
	case ProviderOllama:
		return RouteMimo, true
	case ProviderOpenCodeGo:
		return RouteGo, true
	default:
		return "", false
	}
}

var errRedirectBlocked = errors.New("redirects disallowed")

func DefaultDoer() Doer {
	return &http.Client{
		Timeout: defaultHTTPTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errRedirectBlocked
		},
	}
}

func usedHeadroom(val any) (float64, bool) {
	n, ok := val.(float64)
	if !ok || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n > 100 {
		return 0, false
	}
	return 100 - n, true
}

func QuotaHeadroom(kind Route, body []byte) (float64, bool) {
	var root map[string]any
	if err := json.Unmarshal(body, &root); err != nil || root == nil {
		return 0, false
	}

	switch kind {
	case RouteGLM:
		success, ok := root["success"].(bool)
		if !ok || !success {
			return 0, false
		}
		data, ok := root["data"].(map[string]any)
		if !ok {
			return 0, false
		}
		limits, ok := data["limits"].([]any)
		if !ok || len(limits) == 0 {
			return 0, false
		}
		minVal := math.Inf(1)
		for _, item := range limits {
			win, ok := item.(map[string]any)
			if !ok {
				return 0, false
			}
			rem, ok := usedHeadroom(win["percentage"])
			if !ok {
				return 0, false
			}
			if rem < minVal {
				minVal = rem
			}
		}
		return minVal, true

	case RouteMimo:
		var remaining []float64
		if inc, ok := root["included"].(map[string]any); ok {
			for _, name := range []string{"session", "weekly", "monthly"} {
				rawWin, exists := inc[name]
				if !exists {
					continue
				}
				win, ok := rawWin.(map[string]any)
				if !ok {
					return 0, false
				}
				pct, ok := win["remaining_percent"].(float64)
				if !ok {
					return 0, false
				}
				rem, ok := usedHeadroom(100 - pct)
				if !ok {
					return 0, false
				}
				remaining = append(remaining, rem)
			}
			balance, bOK := inc["balance_usd"].(float64)
			allowance, aOK := inc["allowance_usd"].(float64)
			if bOK && !math.IsNaN(balance) && !math.IsInf(balance, 0) &&
				aOK && !math.IsNaN(allowance) && !math.IsInf(allowance, 0) && allowance > 0 {
				ratio := 100 * balance / allowance
				clamped := math.Max(0, math.Min(100, ratio))
				remaining = append(remaining, clamped)
			}
		}
		if len(remaining) == 0 {
			return 0, false
		}
		minVal := remaining[0]
		for _, v := range remaining[1:] {
			if v < minVal {
				minVal = v
			}
		}
		return minVal, true

	case RouteGo:
		usage, _ := root["usage"].(map[string]any)
		names := []string{"rolling", "weekly", "monthly"}
		for _, name := range names {
			if usage == nil {
				break
			}
			if win, ok := usage[name].(map[string]any); ok {
				if status, _ := win["status"].(string); status == "rate-limited" {
					return 0, true
				}
			}
		}
		if usage == nil {
			return 0, false
		}
		minVal := math.Inf(1)
		for _, name := range names {
			win, ok := usage[name].(map[string]any)
			if !ok {
				return 0, false
			}
			status, _ := win["status"].(string)
			if status != "ok" {
				return 0, false
			}
			rem, ok := usedHeadroom(win["percent"])
			if !ok {
				return 0, false
			}
			if rem < minVal {
				minVal = rem
			}
		}
		return minVal, true

	default:
		return 0, false
	}
}

func ScoutReading(ctx context.Context, keys KeySource, doer Doer, endpoints Endpoints, route Route) (Reading, error) {
	if err := ctx.Err(); err != nil {
		return Reading{}, err
	}
	url, provider, ok := endpoints.Resolve(route)
	if !ok {
		return unread(StatusUnknown, DetailQuotaUnknown), nil
	}
	if keys == nil {
		return unread(StatusUnavailable, DetailNoCredential), nil
	}
	key, err := keys.APIKey(ctx, provider)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Reading{}, ctxErr
		}
		return unread(StatusUnknown, ProviderCheckUnavailableText(provider)), nil
	}
	if key == "" {
		return unread(StatusUnavailable, DetailNoCredential), nil
	}

	reqCtx, cancel := context.WithTimeout(ctx, ScoutHTTPTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Reading{}, ctxErr
		}
		return unread(StatusUnknown, ProviderCheckUnavailableText(provider)), nil
	}
	req.Header.Set("Authorization", "Bearer "+key)

	if doer == nil {
		doer = DefaultDoer()
	}
	resp, err := doer.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Reading{}, ctxErr
		}
		return unread(StatusUnknown, ProviderCheckUnavailableText(provider)), nil
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			return
		}
	}()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		status := StatusUnknown
		switch resp.StatusCode {
		case http.StatusTooManyRequests:
			status = StatusDepleted
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
			status = StatusUnavailable
		}
		return unread(status, QuotaHTTPText(resp.StatusCode)), nil
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxQuotaBodyBytes))
	if err != nil || !json.Valid(body) {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Reading{}, ctxErr
		}
		return unread(StatusUnknown, ProviderCheckUnavailableText(provider)), nil
	}

	headroom, ok := QuotaHeadroom(route, body)
	if !ok {
		return unread(StatusUnknown, DetailQuotaUnknown), nil
	}
	status := StatusDepleted
	if headroom >= MinimumHeadroom {
		status = StatusReady
	}
	return Reading{
		Status: status, Detail: IncludedHeadroomText(int(math.Floor(headroom))),
		Util:    clamp01(1 - headroom/100),
		HasUtil: true,
	}, nil
}

func ScoutAvailability(ctx context.Context, keys KeySource, doer Doer, endpoints Endpoints, route Route) (Availability, error) {
	r, err := ScoutReading(ctx, keys, doer, endpoints, route)
	return r.Availability, err
}

func SelectScout(ctx context.Context, keys KeySource, doer Doer, endpoints Endpoints, forced Route) (Route, error) {
	routes := ScoutRoutes
	if forced != "" {
		routes = []Route{forced}
	}
	var notes []string
	for _, route := range routes {
		avail, err := ScoutAvailability(ctx, keys, doer, endpoints, route)
		if err != nil {
			return "", err
		}
		if avail.Status == StatusReady {
			return route, nil
		}
		_, provider, _ := endpoints.Resolve(route)
		notes = append(notes, fmt.Sprintf("%s: %s", provider, avail.Detail))
	}
	return "", errors.New(NoScoutQuotaText(strings.Join(notes, "; ")))
}

type agyUsagePayload struct {
	Command *struct {
		Data *struct {
			Groups []struct {
				Name    string `json:"name"`
				Buckets []struct {
					Disabled          bool     `json:"disabled"`
					RemainingFraction *float64 `json:"remaining_fraction"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

func GeminiReading(ctx context.Context, runner CommandRunner) (Reading, error) {
	if err := ctx.Err(); err != nil {
		return Reading{}, err
	}
	if runner == nil {
		return unread(StatusUnknown, DetailQuotaCheckUnavailable), nil
	}
	runCtx, cancel := context.WithTimeout(ctx, GeminiQuotaTimeout)
	defer cancel()

	out, err := runner.RunCommand(runCtx, "agy", []string{"usage", "--json"})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Reading{}, ctxErr
		}
		return unread(StatusUnknown, DetailQuotaCheckUnavailable), nil
	}
	if out.Code != 0 {
		return unread(StatusUnknown, DetailQuotaUnverified), nil
	}

	var parsed agyUsagePayload
	if err := json.Unmarshal([]byte(out.Stdout), &parsed); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Reading{}, ctxErr
		}
		return unread(StatusUnknown, DetailQuotaCheckUnavailable), nil
	}

	if parsed.Command != nil && parsed.Command.Data != nil {
		for _, group := range parsed.Command.Data.Groups {
			if group.Name != GeminiModelsGroup {
				continue
			}
			var fractions []float64
			valid := true
			for _, b := range group.Buckets {
				if b.Disabled {
					continue
				}
				if b.RemainingFraction == nil || math.IsNaN(*b.RemainingFraction) || math.IsInf(*b.RemainingFraction, 0) {
					valid = false
					break
				}
				fractions = append(fractions, *b.RemainingFraction)
			}
			if valid && len(fractions) > 0 {
				headroom := fractions[0]
				for _, f := range fractions[1:] {
					if f < headroom {
						headroom = f
					}
				}
				status := StatusDepleted
				if headroom > 0 {
					status = StatusReady
				}
				return Reading{
					Status:  status,
					Detail:  GeminiRemainingText(int(math.Floor(headroom * 100))),
					Util:    clamp01(1 - headroom),
					HasUtil: true,
				}, nil
			}
			break
		}
	}

	return unread(StatusUnknown, DetailQuotaUnverified), nil
}

func GeminiQuota(ctx context.Context, runner CommandRunner) (Availability, error) {
	r, err := GeminiReading(ctx, runner)
	return r.Availability, err
}
