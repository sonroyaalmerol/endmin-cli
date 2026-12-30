package opstools_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/targets"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/backups"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools/change"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

type rejecter struct{ asked []string }

func (*rejecter) HasUI() bool { return true }

func (r *rejecter) Select(_ context.Context, title string, _ []string) (string, bool) {
	r.asked = append(r.asked, title)
	return "Don't apply it", true
}

type execArgs struct {
	Target       string `json:"target,omitempty"`
	Command      string `json:"command"`
	Why          string `json:"why,omitempty"`
	Check        string `json:"check,omitempty"`
	AfterFailure bool   `json:"after_failure,omitempty"`
}

func changingExec(host *targets.Host) (toolkit.Tool, *rejecter) {
	executor := targets.Executor(host, targets.NewVault(nil))
	ui := &rejecter{}
	kit := opstools.New(opstools.Deps{Exec: executor})
	for _, tool := range kit.Tools(change.New(change.Deps{Exec: executor, Approver: ui})) {
		if tool.Spec.Name == opstools.ExecName {
			return tool, ui
		}
	}
	return toolkit.Tool{}, ui
}

func execute(t *testing.T, tool toolkit.Tool, params execArgs) adapter.ToolResult {
	t.Helper()
	raw, err := json.Marshal(params)
	must.OK(t, err)
	return call(t, tool, string(raw))
}

func TestExecRunsAReadWithoutAsking(t *testing.T) {
	host := &targets.Host{}
	tool, ui := changingExec(host)
	result := execute(t, tool, execArgs{Command: "uptime", Why: "look", Check: "true"})
	if result.IsError || len(ui.asked) != 0 || !host.Ran("uptime") {
		t.Fatalf("result %q, asked %q, want the read run without a question", result.Text, ui.asked)
	}
}

func TestExecAsksBeforeAChange(t *testing.T) {
	host := &targets.Host{}
	tool, ui := changingExec(host)
	result := execute(t, tool, execArgs{Command: "systemctl restart nginx", Why: "reload config", Check: "systemctl is-active nginx"})
	if len(ui.asked) != 1 || host.Ran("restart") || !strings.Contains(result.Text, "did not approve") {
		t.Fatalf("result %q, asked %q, want the change put to the user and not run", result.Text, ui.asked)
	}
}

func TestExecRefusesAChangeWithoutWhy(t *testing.T) {
	host := &targets.Host{}
	tool, ui := changingExec(host)
	result := execute(t, tool, execArgs{Command: "systemctl restart nginx", Check: "systemctl is-active nginx"})
	if !result.IsError || len(ui.asked) != 0 || host.Ran("restart") || !strings.Contains(result.Text, "why and check") {
		t.Fatalf("result %q, asked %q, want a refusal naming why and check", result.Text, ui.asked)
	}
}

func TestExecRefusesAChangeWithoutACheck(t *testing.T) {
	host := &targets.Host{}
	tool, ui := changingExec(host)
	result := execute(t, tool, execArgs{Command: "systemctl restart nginx", Why: "reload config"})
	if !result.IsError || len(ui.asked) != 0 || host.Ran("restart") || !strings.Contains(result.Text, "why and check") {
		t.Fatalf("result %q, asked %q, want a refusal naming why and check", result.Text, ui.asked)
	}
}

func TestExecRefusesASleepingChange(t *testing.T) {
	host := &targets.Host{}
	tool, ui := changingExec(host)
	result := execute(t, tool, execArgs{Command: "systemctl restart nginx && sleep 5", Why: "reload config", Check: "true"})
	if !result.IsError || len(ui.asked) != 0 || host.Ran("restart") {
		t.Fatalf("result %q, asked %q, want the wait refused", result.Text, ui.asked)
	}
}

type accepter struct{ asked int }

func (*accepter) HasUI() bool { return true }

func (a *accepter) Select(_ context.Context, _ string, options []string) (string, bool) {
	a.asked++
	if options[0] == "Roll back" {
		return options[1], true
	}
	return options[0], true
}

func restarting(t *testing.T, failing string, first, second execArgs) (*targets.Host, *accepter, adapter.ToolResult) {
	t.Helper()
	host := &targets.Host{Respond: func(script string) adapter.Result {
		if strings.Contains(script, failing) {
			return adapter.Result{Code: 1}
		}
		return adapter.Result{}
	}}
	ui := &accepter{}
	tool := execWith(host, change.Deps{Approver: ui})
	execute(t, tool, first)
	return host, ui, execute(t, tool, second)
}

func restart(service string) execArgs {
	return execArgs{Command: "systemctl restart " + service, Why: "restart " + service, Check: "systemctl is-active " + service}
}

func TestExecRunsTheChangesOfOneTurnInCallOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := &targets.Host{}
		tool := execWith(host, change.Deps{Approver: &accepter{}})
		calls := []execArgs{restart("db"), restart("web")}
		parallel := func(int) bool { return tool.Spec.ExecutionMode == adapter.ExecutionParallel }
		toolloop.RunCalls(len(calls), parallel, func(i int) bool {
			if i == 0 {
				synctest.Wait()
			}
			execute(t, tool, calls[i])
			return true
		})
		var restarted []string
		for _, ran := range host.Commands() {
			for _, args := range calls {
				if strings.Contains(ran.Script(), args.Command) {
					restarted = append(restarted, args.Command)
				}
			}
		}
		if want := []string{calls[0].Command, calls[1].Command}; !slices.Equal(restarted, want) {
			t.Fatalf("host ran %q, want %q: changes of one turn keep their call order", restarted, want)
		}
	})
}

func inTurn(t *testing.T, deps change.Deps, first, second execArgs) (*targets.Host, adapter.ToolResult, adapter.ToolResult) {
	t.Helper()
	host := &targets.Host{}
	tool := execWith(host, deps)
	refused := execute(t, tool, first)
	return host, refused, execute(t, tool, second)
}

func assertHeldBack(t *testing.T, host *targets.Host, result adapter.ToolResult) {
	t.Helper()
	if !result.IsError || host.Ran("restart web") || !strings.Contains(result.Text, "\"restart db\" was not applied") {
		t.Fatalf("result %q, want the second change held back, naming the unapplied one", result.Text)
	}
}

func TestExecHoldsBackTheChangeAfterARefusedOne(t *testing.T) {
	gate := func(c change.Change) error {
		if c.Why == "restart db" {
			return errors.New("refused")
		}
		return nil
	}
	host, _, result := inTurn(t, change.Deps{Approver: &accepter{}, Gate: gate}, restart("db"), restart("web"))
	assertHeldBack(t, host, result)
}

func TestExecHoldsBackTheChangeAfterARejectedOne(t *testing.T) {
	ui := &answers{"Don't apply it", "Apply it"}
	host, _, result := inTurn(t, change.Deps{Approver: ui}, restart("db"), restart("web"))
	assertHeldBack(t, host, result)
}

func TestExecHoldsBackTheChangeAfterASaferWayWasAskedFor(t *testing.T) {
	ui := &answers{risk.Safer, "Apply it"}
	host, _, result := inTurn(t, change.Deps{Approver: ui}, restart("db"), restart("web"))
	assertHeldBack(t, host, result)
}

func TestExecHoldsBackTheChangeAfterOneWithoutACheck(t *testing.T) {
	unchecked := restart("db")
	unchecked.Check = ""
	host, _, result := inTurn(t, change.Deps{Approver: &accepter{}}, unchecked, restart("web"))
	assertHeldBack(t, host, result)
}

func TestExecRunsAnUnappliedChangeSentAgain(t *testing.T) {
	ui := &answers{"Don't apply it", "Apply it"}
	host, _, result := inTurn(t, change.Deps{Approver: ui}, restart("db"), restart("db"))
	if result.IsError || !host.Ran("restart db") {
		t.Fatalf("result %q, want the same change run without after_failure", result.Text)
	}
}

func TestExecHoldsBackTheSameCommandOnAnotherTarget(t *testing.T) {
	first, second := restart("web"), restart("web")
	first.Target, second.Target = "web1", "web2"
	ui := &answers{"Don't apply it", "Apply it"}
	host, _, result := inTurn(t, change.Deps{Approver: ui}, first, second)
	if !result.IsError || host.Ran("restart web") || !strings.Contains(result.Text, "\"restart web\" was not applied") {
		t.Fatalf("result %q, want the command held back on web2: it was rejected on web1", result.Text)
	}
}

func TestExecStillNamesTheFailedChangeAfterAnUncheckedOne(t *testing.T) {
	host := &targets.Host{Respond: func(script string) adapter.Result {
		if strings.Contains(script, "is-active db") {
			return adapter.Result{Code: 1}
		}
		return adapter.Result{}
	}}
	tool := execWith(host, change.Deps{Approver: &accepter{}})
	unchecked := restart("web")
	unchecked.Check = ""
	execute(t, tool, restart("db"))
	execute(t, tool, unchecked)
	result := execute(t, tool, restart("web"))
	if !result.IsError || host.Ran("restart web") || !strings.Contains(result.Text, "\"restart db\" failed") {
		t.Fatalf("result %q, want the resent change held back, naming the failed one", result.Text)
	}
}

func TestExecHoldsNothingBackAfterARefusedRead(t *testing.T) {
	host, _, result := inTurn(t, change.Deps{Approver: &accepter{}}, execArgs{Command: "sleep 5"}, restart("web"))
	if result.IsError || !host.Ran("restart web") {
		t.Fatalf("result %q, want the change run: no change was refused before it", result.Text)
	}
}

func TestExecHoldsBackTheChangeAfterOneStoppedForWantOfABackup(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "app.conf")
	must.OK(t, os.WriteFile(conf, []byte("80"), 0o600))
	host := &targets.Host{}
	vault := targets.NewVault(nil)
	ui := &answers{"Apply it", "Stop here", "Apply it"}
	keeper := backups.NewKeeper(backups.Deps{Exec: targets.Executor(host, vault), Vault: vault, Approver: ui, Default: conf})
	tool := execWith(host, change.Deps{Approver: ui, Keeper: keeper})
	first := execute(t, tool, execArgs{Command: "sed -i s/80/81/ '" + filepath.ToSlash(conf) + "'", Why: "restart db", Check: "true"})
	if !strings.Contains(first.Text, "stopped the change before it ran") {
		t.Fatalf("first result %q, want the change stopped after its backup failed", first.Text)
	}
	assertHeldBack(t, host, execute(t, tool, restart("web")))
}

type answers []string

func (*answers) HasUI() bool { return true }

func (a *answers) Select(context.Context, string, []string) (string, bool) {
	choice := (*a)[0]
	*a = (*a)[1:]
	return choice, true
}

func execWith(host *targets.Host, deps change.Deps) toolkit.Tool {
	deps.Exec = targets.Executor(host, targets.NewVault(nil))
	tools := opstools.New(opstools.Deps{Exec: deps.Exec}).Tools(change.New(deps))
	return tools[slices.IndexFunc(tools, func(tool toolkit.Tool) bool { return tool.Spec.Name == opstools.ExecName })]
}

func TestExecRefusesTheChangeAfterAFailedOne(t *testing.T) {
	host, ui, result := restarting(t, "is-active db", restart("db"), restart("web"))
	if !result.IsError || ui.asked != 1 || host.Ran("restart web") || !strings.Contains(result.Text, "\"restart db\" failed") {
		t.Fatalf("result %q after %d questions, want the second change refused unasked, naming the failed one", result.Text, ui.asked)
	}
}

func TestExecRunsAChangeSentAgainAfterTheFailureWasRead(t *testing.T) {
	again := restart("web")
	again.AfterFailure = true
	host, _, result := restarting(t, "is-active db", restart("db"), again)
	if result.IsError || !host.Ran("restart web") {
		t.Fatalf("result %q, want the change run once after_failure is set", result.Text)
	}
}

func TestExecRunsTheChangeAfterASuccessfulOne(t *testing.T) {
	host, _, result := restarting(t, "is-active cache", restart("db"), restart("web"))
	if result.IsError || !host.Ran("restart web") {
		t.Fatalf("result %q, want the second change run", result.Text)
	}
}

func TestExecRefusesChangesAndWaitsInChecks(t *testing.T) {
	for _, check := range []string{"systemctl stop nginx", "sleep 2 && systemctl is-active nginx"} {
		host := &targets.Host{}
		tool, ui := changingExec(host)
		result := execute(t, tool, execArgs{Command: "systemctl restart nginx", Why: "reload config", Check: check})
		if !result.IsError || len(ui.asked) != 0 || host.Ran("restart") || !strings.Contains(result.Text, "read-only check") {
			t.Errorf("check %q: result %q, asked %q, want refusal before approval", check, result.Text, ui.asked)
		}
	}
}
