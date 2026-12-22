package opstools_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/targets"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

func TestWaitRepeatsACheckUntilItPasses(t *testing.T) {
	var runs atomic.Int64
	host := &targets.Host{Respond: func(script string) adapter.Result {
		if strings.Contains(script, "is-active") && runs.Add(1) < 2 {
			return adapter.Result{Code: 3}
		}
		return adapter.Result{}
	}}
	_, tools := kitOver(host)
	wait := tools[opstools.WaitName]
	if out := call(t, wait, `{"command":"systemctl is-active --quiet nginx","every_seconds":2}`); out.IsError || !strings.Contains(out.Text, "2 runs") {
		t.Fatalf("%+v", out)
	}
	runs.Store(-100)
	if out := call(t, wait, `{"command":"systemctl is-active --quiet nginx","every_seconds":10,"timeout_seconds":5}`); !out.IsError || !strings.Contains(out.Text, "exit 3") {
		t.Fatalf("out of time: %+v", out)
	}
	if out := call(t, wait, `{"seconds":1}`); out.IsError || out.Text != "Waited 1s." {
		t.Fatalf("a pause: %+v", out)
	}
	for _, params := range []string{`{}`, `{"command":"systemctl restart nginx"}`, `{"kind":"pod","name":"x"}`} {
		if out := call(t, wait, params); !out.IsError {
			t.Errorf("%s was accepted: %+v", params, out)
		}
	}
}

func TestExecRefusesToSleep(t *testing.T) {
	_, tools := kitOver(&targets.Host{})
	for command, refused := range map[string]bool{
		"sleep 150; uptime":                         true,
		"uptime && sleep 2m":                        true,
		"uptime; /bin/sleep 60":                     true,
		"for i in 1 2; do sleep 5; done":            true,
		"sudo sleep 30":                             true,
		"time sleep 5; uptime":                      true,
		"command sleep 5; uptime":                   true,
		"uptime; watch -n 5 date":                   true,
		"grep 'sleep 100' /etc/fstab":               false,
		"grep -E '(sleep [0-9]|watch )' /etc/fstab": false,
		"ps aux | grep sleep":                       false,
		"echo 'Start-Sleep 5'":                      false,
	} {
		out := call(t, tools[opstools.ExecName], `{"command":"`+command+`"}`)
		if refused {
			if !out.IsError || !strings.Contains(out.Text, "ops_wait") {
				t.Errorf("%q: want a refusal naming ops_wait, got %+v", command, out)
			}
			continue
		}
		if out.IsError {
			t.Errorf("%q: want the command accepted, got %+v", command, out)
		}
	}
}

func TestWaitForURLPollsUntilTheStatusAndBodyMatch(t *testing.T) {
	var probes atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if probes.Add(1) < 2 {
			_, _ = w.Write([]byte("starting"))
			return
		}
		_, _ = w.Write([]byte("ready"))
	}))
	t.Cleanup(server.Close)
	_, tools := kitOver(&targets.Host{})
	out := call(t, tools[opstools.WaitName], `{"url":"`+server.URL+`","contains":"ready","every_seconds":1,"timeout_seconds":5}`)
	if out.IsError || !strings.Contains(out.Text, "is ready") || !strings.Contains(out.Text, "HTTP 200") || probes.Load() < 2 {
		t.Fatalf("url wait: %+v after %d probes", out, probes.Load())
	}
}

func TestWaitForURLReportsTheStatusItWantedAtTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)
	_, tools := kitOver(&targets.Host{})
	out := call(t, tools[opstools.WaitName], `{"url":"`+server.URL+`","status":201,"every_seconds":1,"timeout_seconds":1}`)
	if !out.IsError || !strings.Contains(out.Text, "is not ready") || !strings.Contains(out.Text, "HTTP 500") || !strings.Contains(out.Text, "want 201") {
		t.Fatalf("url status mismatch: %+v", out)
	}
}

func TestWaitForURLRefusesAMalformedURL(t *testing.T) {
	_, tools := kitOver(&targets.Host{})
	out := call(t, tools[opstools.WaitName], `{"url":"://bad","timeout_seconds":5}`)
	if !out.IsError || !strings.Contains(out.Text, "url must start with http:// or https://") {
		t.Fatalf("malformed url: %+v", out)
	}
}

func TestWaitForURLRefusesAnUnsupportedScheme(t *testing.T) {
	_, tools := kitOver(&targets.Host{})
	out := call(t, tools[opstools.WaitName], `{"url":"localhost:8080/health","timeout_seconds":1}`)
	if !out.IsError || !strings.Contains(out.Text, "url must start with http:// or https://") {
		t.Fatalf("unsupported scheme: %+v", out)
	}
}

func TestWaitForTCPRefusesAnAddressWithoutAPort(t *testing.T) {
	_, tools := kitOver(&targets.Host{})
	out := call(t, tools[opstools.WaitName], `{"tcp":"localhost","timeout_seconds":1}`)
	if !out.IsError || !strings.Contains(out.Text, "is not a host:port pair") {
		t.Fatalf("address without a port: %+v", out)
	}
}

func TestWaitForTCPWaitsUntilThePortAcceptsConnections(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	_, tools := kitOver(&targets.Host{})
	out := call(t, tools[opstools.WaitName], `{"tcp":"`+listener.Addr().String()+`","every_seconds":1,"timeout_seconds":5}`)
	if out.IsError || !strings.Contains(out.Text, "is ready") || !strings.Contains(out.Text, "is open") {
		t.Fatalf("open tcp wait: %+v", out)
	}
}

func TestWaitForTCPReportsAClosedPortAtTimeout(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	_, tools := kitOver(&targets.Host{})
	out := call(t, tools[opstools.WaitName], `{"tcp":"`+addr+`","every_seconds":1,"timeout_seconds":1}`)
	if !out.IsError || !strings.Contains(out.Text, "is not ready") {
		t.Fatalf("closed tcp wait: %+v", out)
	}
}

func TestWaitRefusesTwoModes(t *testing.T) {
	_, tools := kitOver(&targets.Host{})
	object := `"context":"c","kind":"pod","name":"x",`
	for _, params := range []string{
		`{` + object + `"url":"http://127.0.0.1:1","every_seconds":1,"timeout_seconds":1}`,
		`{` + object + `"tcp":"127.0.0.1:1","every_seconds":1,"timeout_seconds":1}`,
		`{` + object + `"command":"uptime","every_seconds":1,"timeout_seconds":1}`,
		`{` + object + `"seconds":1,"every_seconds":1,"timeout_seconds":1}`,
		`{"url":"http://127.0.0.1:1","tcp":"127.0.0.1:1","every_seconds":1,"timeout_seconds":1}`,
		`{"url":"http://127.0.0.1:1","command":"uptime","every_seconds":1,"timeout_seconds":1}`,
		`{"url":"http://127.0.0.1:1","seconds":1,"every_seconds":1,"timeout_seconds":1}`,
		`{"tcp":"127.0.0.1:1","command":"uptime","every_seconds":1,"timeout_seconds":1}`,
		`{"tcp":"127.0.0.1:1","seconds":1,"every_seconds":1,"timeout_seconds":1}`,
		`{"command":"uptime","seconds":1,"every_seconds":1,"timeout_seconds":1}`,
	} {
		if out := call(t, tools[opstools.WaitName], params); !out.IsError || !strings.Contains(out.Text, "give one thing to wait for only") {
			t.Errorf("%s was not refused as two modes: %+v", params, out)
		}
	}
}

func TestWaitRefusesURLFieldsWithoutAURL(t *testing.T) {
	_, tools := kitOver(&targets.Host{})
	for _, params := range []string{`{"status":200}`, `{"contains":"ready"}`} {
		if out := call(t, tools[opstools.WaitName], params); !out.IsError || !strings.Contains(out.Text, "apply only to a url") {
			t.Errorf("%s was not refused without a url: %+v", params, out)
		}
	}
}

func TestWaitStopsWhenTheCommandCannotWork(t *testing.T) {
	var runs atomic.Int64
	host := &targets.Host{Respond: func(string) adapter.Result {
		runs.Add(1)
		return adapter.Result{Code: 127, Stderr: "uptime: not found"}
	}}
	_, tools := kitOver(host)
	out := call(t, tools[opstools.WaitName], `{"command":"uptime","every_seconds":2,"timeout_seconds":5}`)
	if !out.IsError || !strings.Contains(out.Text, "cannot work") || runs.Load() != 1 {
		t.Fatalf("missing command: %+v after %d runs", out, runs.Load())
	}
}

func TestWaitStopsWhenTheCommandRejectsAFlag(t *testing.T) {
	var runs atomic.Int64
	host := &targets.Host{Respond: func(string) adapter.Result {
		runs.Add(1)
		return adapter.Result{Code: 2, Stderr: "uptime: unrecognized option '--quiet'"}
	}}
	_, tools := kitOver(host)
	out := call(t, tools[opstools.WaitName], `{"command":"uptime","every_seconds":2,"timeout_seconds":5}`)
	if !out.IsError || !strings.Contains(out.Text, "cannot work") || runs.Load() != 1 {
		t.Fatalf("bad usage: %+v after %d runs", out, runs.Load())
	}
}

type slowCommandHost struct {
	*targets.Host
	delay time.Duration
}

func (h *slowCommandHost) Run(ctx context.Context, name string, args []string, opts command.RunOpts, onLine func(string)) (command.Result, error) {
	before := len(h.Host.Commands())
	result, err := h.Host.Run(ctx, name, args, opts, onLine)
	if len(h.Host.Commands()) == before {
		return result, err
	}
	timer := time.NewTimer(h.delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return command.Result{}, ctx.Err()
	case <-timer.C:
		return result, nil
	}
}

func TestWaitForCommandLetsARunInFlightFinishPastTheLimit(t *testing.T) {
	host := &targets.Host{}
	exec := targets.Executor(host, targets.NewVault(nil))
	exec.Runner = &slowCommandHost{Host: host, delay: 1200 * time.Millisecond}
	var wait toolkit.Tool
	for _, tool := range opstools.New(opstools.Deps{Exec: exec}).Tools() {
		if tool.Spec.Name == opstools.WaitName {
			wait = tool
		}
	}
	out := call(t, wait, `{"command":"systemctl is-active --quiet nginx","every_seconds":1,"timeout_seconds":1}`)
	if out.IsError || !strings.Contains(out.Text, "It is so") {
		t.Fatalf("a command still running at the limit: %+v", out)
	}
}

func TestWaitForURLGivesEachAttemptItsOwnTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(1500 * time.Millisecond)
		_, _ = w.Write([]byte("ready"))
	}))
	t.Cleanup(server.Close)
	_, tools := kitOver(&targets.Host{})
	out := call(t, tools[opstools.WaitName], `{"url":"`+server.URL+`","contains":"ready","every_seconds":1,"timeout_seconds":5}`)
	if out.IsError || !strings.Contains(out.Text, "is ready") {
		t.Fatalf("slow first answer: %+v", out)
	}
}

func TestWaitForURLExplainsATimeoutThatEndsAProbe(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	_, tools := kitOver(&targets.Host{})
	out := call(t, tools[opstools.WaitName], `{"url":"`+server.URL+`","every_seconds":1,"timeout_seconds":1}`)
	if !out.IsError || !strings.Contains(out.Text, "is not ready after 1s: no response before the time ran out") {
		t.Fatalf("timeout during a probe: %+v", out)
	}
}

func TestExecRefusesAWindowsStartSleep(t *testing.T) {
	exec := targets.Executor(&targets.Host{Facts: "os=windows\narch=amd64\nuser=admin\nrelease=Windows Server 2022\nsudo=\ntools=\n"}, targets.NewVault(nil))
	exec.LocalOS = "windows"
	var execTool toolkit.Tool
	for _, tool := range opstools.New(opstools.Deps{Exec: exec}).Tools() {
		if tool.Spec.Name == opstools.ExecName {
			execTool = tool
		}
	}
	out := call(t, execTool, `{"command":"Start-Sleep -Seconds 5"}`)
	if !strings.Contains(out.Text, "ops_wait") {
		t.Fatalf("Start-Sleep on a Windows target: %+v", out)
	}
}
