package opstools

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// NetCheckName is the network path tool.
const NetCheckName = "net_check"

var hostPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]+$`)

func (k *kit) netCheck() toolkit.Tool {
	return toolkit.Tool{
		Spec: adapter.ToolSpec{
			Name:          NetCheckName,
			ExecutionMode: adapter.ExecutionParallel,
			Label:         "Check a network path",
			Description: "From a target, resolve a host name and test whether a TCP port accepts connections; " +
				"with tls, also show the certificate's subject, issuer and expiry. One line per fact.",
			Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["host","port"],"properties":{` + targetProperty + `,` +
				`"host":{"type":"string"},"port":{"type":"integer","minimum":1,"maximum":65535},` +
				`"tls":{"type":"boolean","description":"Also read the TLS certificate"}}}`),
		},
		Run: func(ctx context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			var args struct {
				Target string `json:"target"`
				Host   string `json:"host"`
				Port   int    `json:"port"`
				TLS    bool   `json:"tls"`
			}
			if err := toolkit.Decode(params, &args); err != nil {
				return toolkit.Fail("%v", err), nil
			}
			if !hostPattern.MatchString(args.Host) || strings.HasPrefix(args.Host, "-") {
				return toolkit.Fail("%q is not a host name or address", args.Host), nil
			}
			if args.Port < 1 || args.Port > 65535 {
				return toolkit.Fail("port must be 1 to 65535"), nil
			}
			target, profile, intro, err := k.target(ctx, args.Target)
			if err != nil {
				return toolkit.Fail("%v", err), nil
			}
			script := netScript(profile.Dialect, args.Host, args.Port, args.TLS)
			result, err := k.deps.Exec.Run(ctx, target, script, 30*time.Second)
			if err != nil {
				return toolkit.Fail("%s%v", intro, err), nil
			}
			text := strings.TrimSpace(result.Stdout)
			if text == "" {
				text = fmt.Sprintf("no result (exit %d): %s", result.Code, strings.TrimSpace(result.Stderr))
			}
			return adapter.ToolResult{Text: intro + text, IsError: !strings.Contains(text, " open")}, nil
		},
	}
}

// netScript is the check in the target's dialect. host and port are
// validated, and quoted anyway.
func netScript(dialect remote.Dialect, host string, port int, tls bool) string {
	if dialect == remote.PowerShell {
		h := dialect.Quote(host)
		script := fmt.Sprintf(`$r = Test-NetConnection -ComputerName %s -Port %d -WarningAction SilentlyContinue
"dns: " + (($r.ResolvedAddresses | ForEach-Object IPAddressToString) -join ' ')
if ($r.TcpTestSucceeded) { "tcp %s:%d open" } else { "tcp %s:%d closed or filtered" }`, h, port, host, port, host, port)
		if tls {
			script += "\n\"tls: not checked on Windows targets\""
		}
		return script
	}
	h, p := remote.Quote(host), fmt.Sprint(port)
	script := `dns=$(getent hosts ` + h + ` 2>/dev/null | awk '{print $1}' | tr '\n' ' ')
echo "dns: ${dns:-no answer}"
if command -v nc >/dev/null 2>&1; then nc -z -w 5 ` + h + ` ` + p + ` >/dev/null 2>&1 && s=open || s="closed or filtered"
elif command -v bash >/dev/null 2>&1; then timeout 5 bash -c 'exec 3<>"/dev/tcp/$1/$2"' _ ` + h + ` ` + p + ` 2>/dev/null && s=open || s="closed or filtered"
else s="not tested: neither nc nor bash is installed"; fi
echo "tcp ` + host + `:` + p + ` $s"`
	if tls {
		script += `
if command -v openssl >/dev/null 2>&1; then
cert=$(echo | timeout 10 openssl s_client -connect ` + h + `:` + p + ` -servername ` + h + ` 2>/dev/null | openssl x509 -noout -subject -issuer -enddate 2>/dev/null)
echo "${cert:-tls: no certificate offered}"
else echo "tls: openssl is not installed"; fi`
	}
	return script
}
