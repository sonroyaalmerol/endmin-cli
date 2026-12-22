package opstools

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// HTTPCheckName is the HTTP probe tool.
const HTTPCheckName = "http_check"

// httpMarker starts the line curl writes after the response.
const httpMarker = "@@endmin-http"

const (
	urlSchemeHTTP  = "http://"
	urlSchemeHTTPS = "https://"
	urlSchemeError = "url must start with " + urlSchemeHTTP + " or " + urlSchemeHTTPS
)

func httpURL(url string) bool {
	return strings.HasPrefix(url, urlSchemeHTTP) || strings.HasPrefix(url, urlSchemeHTTPS)
}

var headerName = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

func (k *kit) httpCheck() toolkit.Tool {
	return toolkit.Tool{
		Spec: adapter.ToolSpec{
			Name:          HTTPCheckName,
			ExecutionMode: adapter.ExecutionParallel,
			Label:         "Check an HTTP endpoint",
			Description: "Request a URL from a target with curl and report the status, time, address and TLS result in one line, " +
				"and optionally the start of the body. Only GET and HEAD. Header values may hold {{secret:NAME}}.",
			Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["url"],"properties":{` + targetProperty + `,` +
				`"url":{"type":"string","description":"http:// or https:// URL"},` +
				`"method":{"type":"string","enum":["GET","HEAD"]},` +
				`"headers":{"type":"object","additionalProperties":{"type":"string"}},` +
				`"expect_status":{"type":"integer","description":"Say whether the status matches"},` +
				`"body_lines":{"type":"integer","minimum":0,"maximum":200,"description":"Body lines to show, default 0"},` +
				`"insecure":{"type":"boolean","description":"Do not verify the certificate"},` +
				`"timeout_seconds":{"type":"integer","minimum":1,"maximum":120,"description":"Default 15"}}}`),
		},
		Run: func(ctx context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			var args struct {
				Target         string            `json:"target"`
				URL            string            `json:"url"`
				Method         string            `json:"method"`
				Headers        map[string]string `json:"headers"`
				ExpectStatus   int               `json:"expect_status"`
				BodyLines      int               `json:"body_lines"`
				Insecure       bool              `json:"insecure"`
				TimeoutSeconds int               `json:"timeout_seconds"`
			}
			if err := toolkit.Decode(params, &args); err != nil {
				return toolkit.Fail("%v", err), nil
			}
			if !httpURL(args.URL) {
				return toolkit.Fail(urlSchemeError), nil
			}
			target, profile, intro, err := k.target(ctx, args.Target)
			if err != nil {
				return toolkit.Fail("%v", err), nil
			}
			curl := "curl"
			if profile.Dialect == remote.PowerShell {
				curl = "curl.exe"
			}
			if !slices.Contains(profile.Tools, curl) {
				return toolkit.Fail("%s%s is not installed on %s", intro, curl, target), nil
			}
			timeout := seconds(args.TimeoutSeconds, 15*time.Second)
			argv := []string{curl, "-sS", "--max-time", fmt.Sprint(int(timeout.Seconds())),
				"-w", "\n" + httpMarker + " %{http_code} %{time_total} %{remote_ip} %{ssl_verify_result} %{redirect_url}\n"}
			if args.Method == "HEAD" {
				argv = append(argv, "--head")
			}
			if args.BodyLines == 0 && args.Method != "HEAD" {
				argv = append(argv, "--output", nullDevice(profile.Dialect))
			}
			if args.Insecure {
				argv = append(argv, "--insecure")
			}
			names := make([]string, 0, len(args.Headers))
			for name := range args.Headers {
				if !headerName.MatchString(name) {
					return toolkit.Fail("%q is not a header name", name), nil
				}
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				argv = append(argv, "--header", name+": "+args.Headers[name])
			}
			argv = append(argv, "--", args.URL)
			result, err := k.deps.Exec.Run(ctx, target, profile.Dialect.Command(argv...), timeout+10*time.Second)
			if err != nil {
				return toolkit.Fail("%s%v", intro, err), nil
			}
			text, ok := describeHTTP(result, args.URL, args.ExpectStatus, args.BodyLines)
			return adapter.ToolResult{Text: intro + text, IsError: !ok}, nil
		},
	}
}

func nullDevice(dialect remote.Dialect) string {
	if dialect == remote.PowerShell {
		return "NUL"
	}
	return "/dev/null"
}

// describeHTTP turns curl's output into one status line and the body lines
// asked for; ok is false when the request failed or the status was not the
// expected one.
func describeHTTP(result remote.Result, url string, expect, bodyLines int) (string, bool) {
	marker := strings.LastIndex(result.Stdout, httpMarker)
	if marker < 0 {
		return fmt.Sprintf("%s: request failed (curl exit %d): %s", url, result.Code, strings.TrimSpace(result.Stderr)), false
	}
	body, stats := result.Stdout[:marker], result.Stdout[marker+len(httpMarker):]
	fields := strings.Fields(stats)
	for len(fields) < 5 {
		fields = append(fields, "")
	}
	status, seconds, address, verify, redirect := fields[0], fields[1], fields[2], fields[3], fields[4]
	var b base.TextBuffer
	ok := result.Code == 0
	if status == "000" {
		b.Addf("%s: no response (curl exit %d): %s", url, result.Code, strings.TrimSpace(result.Stderr))
		ok = false
	} else {
		b.Addf("%s: HTTP %s in %ss from %s", url, status, seconds, address)
	}
	if strings.HasPrefix(url, "https://") && verify != "" {
		if verify == "0" {
			b.Add(", certificate verified")
		} else {
			b.Add(", certificate NOT verified (code " + verify + ")")
		}
	}
	if redirect != "" {
		b.Add(", redirects to " + redirect)
	}
	if expect != 0 {
		if status == fmt.Sprint(expect) {
			b.Addf("; status %d as expected", expect)
		} else {
			b.Addf("; EXPECTED %d", expect)
			ok = false
		}
	}
	if bodyLines > 0 {
		if body = strings.TrimSpace(body); body != "" {
			b.Add("\n" + toolkit.Compact(body, bodyLines))
		}
	}
	return b.String(), ok
}
