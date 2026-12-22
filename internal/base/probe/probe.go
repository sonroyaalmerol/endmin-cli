// Package probe checks HTTP and TCP readiness and polls until a condition holds.
package probe

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	defaultStatusLow   = http.StatusOK
	defaultStatusLimit = http.StatusBadRequest
	maxBody            = 1 << 20
	readChunk          = 32 << 10
	urlSchemeHTTP      = "http://"
	urlSchemeHTTPS     = "https://"
)

var (
	ErrTimeout = errors.New("probe timed out")
	ErrURL     = errors.New("url must start with http:// or https://")
	ErrURLHost = errors.New("url must have a host")
	ErrTCPAddr = errors.New("is not a host:port pair")
)

func ValidateURL(raw string) error {
	if !strings.HasPrefix(raw, urlSchemeHTTP) && !strings.HasPrefix(raw, urlSchemeHTTPS) {
		return ErrURL
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if parsed.Hostname() == "" {
		return ErrURLHost
	}
	return nil
}

func ValidateTCP(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return fmt.Errorf("%q %w", addr, ErrTCPAddr)
	}
	number, err := net.LookupPort("tcp", port)
	if err != nil || number == 0 {
		return fmt.Errorf("%q %w", addr, ErrTCPAddr)
	}
	return nil
}

var client = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

type HTTPCheck struct {
	URL      string
	Status   int
	Contains string
	Timeout  time.Duration
}

func HTTP(ctx context.Context, check HTTPCheck) (string, bool, error) {
	reqCtx := ctx
	if check.Timeout > 0 {
		var cancel context.CancelFunc
		reqCtx, cancel = context.WithTimeout(ctx, check.Timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, check.URL, nil)
	if err != nil {
		return "", false, err
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		return fmt.Sprintf("%s: %v", check.URL, err), false, nil
	}
	detail, ok, inspectErr := inspectHTTP(ctx, resp, check)
	closeErr := resp.Body.Close()
	if inspectErr != nil {
		return "", false, inspectErr
	}
	if ctx.Err() != nil {
		return "", false, ctx.Err()
	}
	if closeErr != nil {
		return fmt.Sprintf("%s: %v", check.URL, closeErr), false, nil
	}
	return detail, ok, nil
}

func inspectHTTP(ctx context.Context, resp *http.Response, check HTTPCheck) (string, bool, error) {
	if ctx.Err() != nil {
		return "", false, ctx.Err()
	}
	if check.Status == 0 {
		if resp.StatusCode < defaultStatusLow || resp.StatusCode >= defaultStatusLimit {
			return fmt.Sprintf("HTTP %d from %s, want %d to %d", resp.StatusCode, check.URL, defaultStatusLow, defaultStatusLimit-1), false, nil
		}
	} else if resp.StatusCode != check.Status {
		return fmt.Sprintf("HTTP %d from %s, want %d", resp.StatusCode, check.URL, check.Status), false, nil
	}
	if check.Contains != "" {
		matched, truncated, err := containsInBody(ctx, resp.Body, check.Contains)
		if err != nil {
			if ctx.Err() != nil {
				return "", false, ctx.Err()
			}
			return fmt.Sprintf("%s: %v", check.URL, err), false, nil
		}
		if !matched {
			if truncated {
				return fmt.Sprintf("HTTP %d from %s, body does not contain %q in the first %d bytes", resp.StatusCode, check.URL, check.Contains, maxBody), false, nil
			}
			return fmt.Sprintf("HTTP %d from %s, body does not contain %q", resp.StatusCode, check.URL, check.Contains), false, nil
		}
	}
	return fmt.Sprintf("HTTP %d from %s", resp.StatusCode, check.URL), true, nil
}

func containsInBody(ctx context.Context, stream io.Reader, contains string) (bool, bool, error) {
	needle := []byte(contains)
	chunk := make([]byte, readChunk)
	body := make([]byte, 0, readChunk)
	for {
		if ctx.Err() != nil {
			return false, false, ctx.Err()
		}
		n, readErr := stream.Read(chunk)
		if n > 0 {
			body = append(body, chunk[:n]...)
			truncated := len(body) > maxBody
			if truncated {
				body = body[:maxBody]
			}
			if bytes.Contains(body, needle) {
				return true, truncated, nil
			}
			if truncated {
				return false, true, nil
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return false, false, nil
			}
			return false, false, readErr
		}
	}
}

func TCP(ctx context.Context, addr string, timeout time.Duration) (string, bool, error) {
	dialer := net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		return fmt.Sprintf("%s: %v", addr, err), false, nil
	}
	if err := conn.Close(); err != nil {
		return fmt.Sprintf("%s: %v", addr, err), false, nil
	}
	return fmt.Sprintf("%s is open", addr), true, nil
}

type PollConfig struct {
	Interval time.Duration
	Timeout  time.Duration
	OnTick   func(attempt int, detail string)
}

type PollResult struct {
	Attempts int
	Detail   string
	OK       bool
	Stopped  bool
}

func Poll(ctx context.Context, cfg PollConfig, check func(context.Context) (string, bool, bool, error)) (PollResult, error) {
	pollCtx := ctx
	hasTimeout := cfg.Timeout > 0
	if hasTimeout {
		var cancel context.CancelFunc
		pollCtx, cancel = context.WithTimeout(ctx, cfg.Timeout)
		defer cancel()
	}
	var result PollResult
	for {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		detail, ok, stop, err := check(pollCtx)
		result.Attempts++
		if detail != "" || err == nil {
			result.Detail = detail
		}
		if cfg.OnTick != nil {
			cfg.OnTick(result.Attempts, result.Detail)
		}
		if err != nil {
			if ctx.Err() != nil {
				return result, ctx.Err()
			}
			if hasTimeout && pollCtx.Err() != nil && errors.Is(err, context.DeadlineExceeded) {
				return result, ErrTimeout
			}
			return result, err
		}
		if ok {
			result.OK = true
			return result, nil
		}
		if stop {
			result.Stopped = true
			return result, nil
		}
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		if hasTimeout {
			if pollCtx.Err() != nil {
				if ctx.Err() != nil {
					return result, ctx.Err()
				}
				return result, ErrTimeout
			}
			if deadline, ok := pollCtx.Deadline(); ok && time.Until(deadline) <= cfg.Interval {
				return result, ErrTimeout
			}
		}
		timer := time.NewTimer(cfg.Interval)
		var timeoutCh <-chan struct{}
		if hasTimeout {
			timeoutCh = pollCtx.Done()
		}
		select {
		case <-ctx.Done():
			timer.Stop()
			return result, ctx.Err()
		case <-timeoutCh:
			timer.Stop()
			if ctx.Err() != nil {
				return result, ctx.Err()
			}
			return result, ErrTimeout
		case <-timer.C:
		}
	}
}
