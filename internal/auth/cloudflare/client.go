// Package cloudflare talks to the Cloudflare API: signing in, finding the
// account, and requests that are checked against Cloudflare's own description
// of its API before they are sent.
package cloudflare

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// Site is the Cloudflare API.
const Site = "https://api.cloudflare.com/client/v4"

const maxReply = 8 << 20

var (
	// ErrRefused says the token is wrong, expired or revoked.
	ErrRefused = errors.New("cloudflare: the token was refused")
	// ErrNotAllowed says the token lacks a permission.
	ErrNotAllowed = errors.New("cloudflare: the token may not do this")
	// ErrAPI says the API turned a request down for another reason.
	ErrAPI = errors.New("cloudflare")
)

// Doer sends HTTP requests.
type Doer interface {
	Do(req *http.Request) (*http.Response, error)
}

// Client sends requests as the one who signed in.
type Client struct {
	Doer Doer
	// Site is the address of the API; empty is Cloudflare's.
	Site string
	// Token gives the token at the time it is needed, as it may be renewed.
	Token func(ctx context.Context) (string, error)
}

// Reply is what the API answered.
type Reply struct {
	Status int
	// Result is the result of the call, or the whole body where the API does
	// not wrap it.
	Result json.RawMessage
	// Pages says where a list stands, if it has several pages.
	Pages struct {
		Page       int `json:"page"`
		TotalPages int `json:"total_pages"`
		TotalCount int `json:"total_count"`
		Cursor     string
	}
}

// Do sends a request; path begins with a slash and may have a query. A call
// the API turned down is an error that says why.
func (c *Client) Do(ctx context.Context, method, path string, body []byte) (reply Reply, err error) {
	token, err := c.Token(ctx)
	if err != nil {
		return Reply{}, err
	}
	site := c.Site
	if site == "" {
		site = Site
	}
	req, err := http.NewRequestWithContext(ctx, method, site+path, bytes.NewReader(body))
	if err != nil {
		return Reply{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.Doer.Do(req)
	if err != nil {
		return Reply{}, fmt.Errorf("cloudflare: %w", err)
	}
	defer base.JoinErr(&err, resp.Body.Close)
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if err != nil {
		return Reply{}, fmt.Errorf("cloudflare: read the answer: %w", err)
	}
	if len(raw) > maxReply {
		return Reply{}, fmt.Errorf("cloudflare: the answer is larger than %d MiB; ask for less, such as a page or a filter", maxReply>>20)
	}
	reply.Status = resp.StatusCode
	var envelope struct {
		Success *bool           `json:"success"`
		Result  json.RawMessage `json:"result"`
		Errors  []struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
		Info json.RawMessage `json:"result_info"`
	}
	wrapped := json.Unmarshal(raw, &envelope) == nil && envelope.Success != nil
	if resp.StatusCode < 200 || resp.StatusCode > 299 || wrapped && !*envelope.Success {
		why := http.StatusText(resp.StatusCode)
		for _, e := range envelope.Errors {
			why += fmt.Sprintf("; %s (code %d)", e.Message, e.Code)
		}
		why = fmt.Sprintf("HTTP %d %s", resp.StatusCode, why)
		switch resp.StatusCode {
		case http.StatusUnauthorized:
			return reply, fmt.Errorf("%w: %s", ErrRefused, why)
		case http.StatusForbidden:
			return reply, fmt.Errorf("%w: %s", ErrNotAllowed, why)
		}
		return reply, fmt.Errorf("%w: %s", ErrAPI, why)
	}
	reply.Result = raw
	if wrapped {
		reply.Result = envelope.Result
		if len(envelope.Info) > 0 {
			var paging struct {
				Page       int    `json:"page"`
				TotalPages int    `json:"total_pages"`
				TotalCount int    `json:"total_count"`
				Cursor     string `json:"cursor"`
			}
			if json.Unmarshal(envelope.Info, &paging) == nil {
				reply.Pages.Page, reply.Pages.TotalPages, reply.Pages.TotalCount, reply.Pages.Cursor = paging.Page, paging.TotalPages, paging.TotalCount, paging.Cursor
			}
		}
	}
	return reply, nil
}

// Account is an account the token reaches.
type Account struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Accounts are the accounts the token reaches.
func (c *Client) Accounts(ctx context.Context) ([]Account, error) {
	reply, err := c.Do(ctx, http.MethodGet, "/accounts?per_page=50", nil)
	if err != nil {
		return nil, err
	}
	var accounts []Account
	if err := json.Unmarshal(reply.Result, &accounts); err != nil {
		return nil, fmt.Errorf("cloudflare: the accounts could not be read: %w", err)
	}
	return accounts, nil
}

// MayUseModels says whether the token can use Workers AI in an account.
func (c *Client) MayUseModels(ctx context.Context, account string) error {
	_, err := c.Do(ctx, http.MethodGet, "/accounts/"+url.PathEscape(account)+"/ai/models/search?per_page=1", nil)
	return err
}

// ModelsURL is where an account's models are used, the way OpenAI's are.
func ModelsURL(account string) string { return Site + "/accounts/" + account + "/ai/v1" }

// AccountOf is the account of a ModelsURL; empty when it is none.
func AccountOf(modelsURL string) string {
	rest, ok := strings.CutPrefix(strings.TrimSpace(modelsURL), Site+"/accounts/")
	if !ok {
		return ""
	}
	account, _, _ := strings.Cut(rest, "/")
	return account
}

// ListURL is where the models of a ModelsURL are listed, as OpenAI's way does
// not have it there; ok is false for an address that is not Cloudflare's.
func ListURL(modelsURL string) (string, bool) {
	account := AccountOf(modelsURL)
	if account == "" {
		return "", false
	}
	return Site + "/accounts/" + account + "/ai/models/search?per_page=1000&hide_experimental=false", true
}

// TextModels reads the names of the models that write text from such a list.
func TextModels(list []byte) []string {
	var reply struct {
		Result []struct {
			Name string `json:"name"`
			Task struct {
				Name string `json:"name"`
			} `json:"task"`
		} `json:"result"`
	}
	if json.Unmarshal(list, &reply) != nil {
		return nil
	}
	var names []string
	for _, m := range reply.Result {
		if m.Name != "" && strings.EqualFold(m.Task.Name, "Text Generation") {
			names = append(names, m.Name)
		}
	}
	return names
}
