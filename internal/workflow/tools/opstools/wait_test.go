package opstools_test

import (
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote/remotetest"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools"
)

func TestWaitRepeatsACheckUntilItPasses(t *testing.T) {
	var runs atomic.Int64
	host := &remotetest.Host{Respond: func(script string) adapter.Result {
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
	for _, params := range []string{`{}`, `{"command":"systemctl restart nginx"}`, `{"kind":"pod","name":"x"}`, `{"command":"uptime","kind":"pod","name":"x","context":"c"}`} {
		if out := call(t, wait, params); !out.IsError {
			t.Errorf("%s was accepted: %+v", params, out)
		}
	}
}

func TestExecRefusesToSleep(t *testing.T) {
	_, tools := kitOver(&remotetest.Host{})
	for command, refused := range map[string]bool{
		"sleep 150; uptime":              true,
		"uptime && sleep 2m":             true,
		"uptime; /bin/sleep 60":          true,
		"for i in 1 2; do sleep 5; done": true,
		"grep 'sleep 100' /etc/fstab":    false,
		"ps aux | grep sleep":            false,
	} {
		out := call(t, tools[opstools.ExecName], `{"command":"`+command+`"}`)
		if strings.Contains(out.Text, "ops_wait") != refused {
			t.Errorf("%q: %s", command, out.Text)
		}
	}
}
