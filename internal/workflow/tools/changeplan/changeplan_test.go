package changeplan_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/execrun"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/targets"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/backups"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/changeplan"
)

// approver answers each question with the next choice and records it.
type approver struct {
	choices   []string
	questions []string
	options   [][]string
	headless  bool
}

func (a *approver) HasUI() bool { return !a.headless }

func (a *approver) Select(_ context.Context, title string, options []string) (string, bool) {
	a.questions = append(a.questions, title)
	a.options = append(a.options, options)
	if len(a.choices) == 0 {
		return "", false
	}
	choice := a.choices[0]
	a.choices = a.choices[1:]
	return choice, true
}

const (
	stepByStep = "Approve each step as it comes"
	apply      = "Apply every step"
	reject     = "Don't apply it"
	runStep    = "Run this step"
	runRest    = "Run this and the remaining steps"
	stop       = "Stop here"
	rollback   = "Roll back"
)

// failing answers every command with success except those containing one of
// the given texts, which exit 1.
func failing(texts ...string) func(string) adapter.Result {
	return func(script string) adapter.Result {
		for _, text := range texts {
			if strings.Contains(script, text) {
				return adapter.Result{Code: 1, Stderr: "failed: " + text}
			}
		}
		return adapter.Result{Stdout: "ok"}
	}
}

func run(t *testing.T, deps changeplan.Deps, plan changeplan.Plan) adapter.ToolResult {
	t.Helper()
	params, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	result, err := changeplan.Tool(deps).Run(t.Context(), params, nil)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func threeSteps() changeplan.Plan {
	return changeplan.Plan{Title: "Move nginx to the new config", Steps: []changeplan.Step{
		{Why: "install config", Run: "cp new.conf /etc/nginx/nginx.conf", Check: "nginx -t", Rollback: "cp old.conf /etc/nginx/nginx.conf"},
		{Why: "reload", Run: "systemctl reload nginx", Check: "systemctl is-active nginx", Rollback: "systemctl restart nginx"},
		{Why: "warm cache", Run: "curl -fsS localhost/warm", Check: "curl -fsS localhost/health"},
	}}
}

func TestAnApprovedPlanRunsEveryStepAndItsCheckInOrder(t *testing.T) {
	host := &targets.Host{Respond: failing()}
	ui := &approver{choices: []string{apply}}
	result := run(t, changeplan.Deps{Exec: targets.Executor(host, targets.NewVault(nil)), Approver: ui}, threeSteps())
	if result.IsError || !strings.Contains(result.Text, "Applied 3 of 3") {
		t.Fatalf("result = %+v", result)
	}
	var order []string
	for _, c := range host.Commands() {
		for _, command := range []string{"cp new.conf", "nginx -t", "systemctl reload", "is-active", "localhost/warm", "localhost/health"} {
			if strings.Contains(c.Script(), command) {
				order = append(order, command)
			}
		}
	}
	if want := []string{"cp new.conf", "nginx -t", "systemctl reload", "is-active", "localhost/warm", "localhost/health"}; !slices.Equal(order, want) {
		t.Fatalf("ran %v, want %v", order, want)
	}
	if len(ui.questions) != 1 || !strings.Contains(ui.questions[0], "rollback: none") || !strings.Contains(ui.questions[0], "check:    nginx -t") {
		t.Fatalf("the user was shown %q", ui.questions)
	}
}

func TestARejectedPlanChangesNothing(t *testing.T) {
	host := &targets.Host{Respond: failing()}
	result := run(t, changeplan.Deps{Exec: targets.Executor(host, targets.NewVault(nil)), Approver: &approver{choices: []string{reject}}}, threeSteps())
	if len(host.Commands()) != 0 || !strings.Contains(result.Text, "did not approve") {
		t.Fatalf("ran %d commands, result %q", len(host.Commands()), result.Text)
	}
}

func TestAFailedCheckStopsThePlanAndRollsBackNewestFirst(t *testing.T) {
	host := &targets.Host{Respond: failing("is-active")}
	ui := &approver{choices: []string{apply, rollback}}
	result := run(t, changeplan.Deps{Exec: targets.Executor(host, targets.NewVault(nil)), Approver: ui}, threeSteps())
	if !result.IsError || !strings.Contains(result.Text, "2. reload: FAILED at check, rolled back") || !strings.Contains(result.Text, "3. warm cache: not run") {
		t.Fatalf("report:\n%s", result.Text)
	}
	if host.Ran("localhost/warm") {
		t.Fatal("the step after the failure ran")
	}
	var rollbacks []string
	for _, c := range host.Commands() {
		switch {
		case strings.Contains(c.Script(), "systemctl restart nginx"):
			rollbacks = append(rollbacks, "step 2")
		case strings.Contains(c.Script(), "cp old.conf"):
			rollbacks = append(rollbacks, "step 1")
		}
	}
	if !slices.Equal(rollbacks, []string{"step 2", "step 1"}) {
		t.Fatalf("rollbacks ran %v, want step 2 then step 1", rollbacks)
	}
	if len(ui.questions) != 2 || !strings.Contains(ui.questions[1], "Step 2 (reload) failed its check") {
		t.Fatalf("questions = %q", ui.questions)
	}
}

func TestPlansAreRefusedBeforeTheUserSeesThem(t *testing.T) {
	missingCheck := threeSteps()
	missingCheck.Steps[1].Check = ""
	risky := changeplan.Plan{Title: "clean up", Steps: []changeplan.Step{{Why: "free space", Run: "rm -rf /var/lib/docker", Check: "df -h"}}}
	consulted := func(_ remote.Target, _ remote.Dialect, program string) bool { return program != "systemctl" }
	for _, tc := range []struct {
		name string
		deps changeplan.Deps
		plan changeplan.Plan
		want string
	}{
		{"missing check", changeplan.Deps{}, missingCheck, "step 2 needs both run and check"},
		{"unread manual", changeplan.Deps{Consulted: consulted}, threeSteps(), "read the manual of systemctl on local"},
		{"worker gate", changeplan.Deps{Gate: changeplan.WorkerGate}, risky, "too risky for a worker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := &targets.Host{Respond: failing()}
			ui := &approver{choices: []string{apply}}
			tc.deps.Exec, tc.deps.Approver = targets.Executor(host, targets.NewVault(nil)), ui
			result := run(t, tc.deps, tc.plan)
			if !result.IsError || !strings.Contains(result.Text, tc.want) {
				t.Fatalf("result = %q, want it to contain %q", result.Text, tc.want)
			}
			if len(ui.questions) != 0 || len(host.Commands()) != 0 {
				t.Fatalf("asked %d questions and ran %d commands, want none", len(ui.questions), len(host.Commands()))
			}
		})
	}
}

func TestRisksCatchTheOperationsAWorkerMustHandUp(t *testing.T) {
	for _, command := range []string{
		"rm -rf /srv/data", "mkfs.ext4 /dev/sdb1", "dd if=img of=/dev/sda", "sudo reboot", "systemctl poweroff",
		"psql -c 'DROP DATABASE app'", "kubectl delete namespace web", "kubectl drain node-1", "helm uninstall api", "helm -n web uninstall api", "argocd app delete web", "argocd app sync web --prune", "flux uninstall", "kubectl -n argocd delete application web",
		"terraform destroy", "iptables -F", "ufw enable", "sed -i s/yes/no/ /etc/ssh/sshd_config", "userdel bob",
		"docker volume rm data", "zfs destroy tank/x", "aws ec2 terminate-instances --instance-ids i-1",
		"Remove-Item C:\\data -Recurse -Force", "Restart-Computer",
	} {
		plan := changeplan.Plan{Steps: []changeplan.Step{{Run: command}}}
		if len(changeplan.Risks(plan)) == 0 {
			t.Errorf("Risks(%q) found nothing", command)
		}
	}
	for _, command := range []string{"systemctl restart nginx", "kubectl rollout restart deploy/api", "apt-get install -y jq", "rm /tmp/old.log", "kubectl delete pod api-0"} {
		if risks := changeplan.Risks(changeplan.Plan{Steps: []changeplan.Step{{Run: command}}}); len(risks) > 0 {
			t.Errorf("Risks(%q) = %v, want it routine", command, risks)
		}
	}
}

func TestRisksAndLevelIncludeCheckCommands(t *testing.T) {
	plan := changeplan.Plan{Steps: []changeplan.Step{{Run: "echo ok", Check: "rm -rf /srv/data"}}}
	if risks := changeplan.Risks(plan); len(risks) == 0 {
		t.Fatal("a destructive check command was not reported as a risk")
	}
	if level := changeplan.Level(plan); level != risk.Extreme {
		t.Fatalf("level = %v, want extreme because the check is destructive", level)
	}
}

func TestTheAuditLogKeepsPlaceholdersNotSecrets(t *testing.T) {
	dir := t.TempDir()
	host := &targets.Host{Respond: func(script string) adapter.Result { return adapter.Result{Stdout: "token was hunter2-xyz"} }}
	vault := targets.NewVault(map[string]string{"api": "hunter2-xyz"})
	plan := changeplan.Plan{Title: "rotate", Steps: []changeplan.Step{{Why: "set token", Run: "set-token {{secret:api}}", Check: "check-token"}}}
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	run(t, changeplan.Deps{Exec: targets.Executor(host, vault), Approver: &approver{choices: []string{"Apply it"}}, AuditDir: dir, Now: func() time.Time { return now }}, plan)
	log, err := os.ReadFile(filepath.Join(dir, "2026-12-15.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(log), "hunter2") || !strings.Contains(string(log), "{{secret:api}}") || strings.Count(string(log), "\n") != 5 {
		t.Fatalf("audit log:\n%s", log)
	}
}

func TestAuditHistoryRecoversAnInterruptedPlanNewestFirst(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	host := &targets.Host{Respond: failing("kubectl rollout status")}
	plan := changeplan.Plan{Title: "restart api", Steps: []changeplan.Step{{Why: "restart", Run: "systemctl restart api", Check: "kubectl rollout status deploy/api"}}}
	run(t, changeplan.Deps{Exec: targets.Executor(host, targets.NewVault(nil)), Approver: &approver{choices: []string{"Apply it"}}, AuditDir: dir, Now: func() time.Time { return now }}, plan)
	interrupted := `{"time":"2026-12-23T09:00:00Z","plan":"upgrade kernel","phase":"approved"}` + "\n" +
		`{"time":"2026-12-23T09:00:01Z","plan":"upgrade kernel","step":1,"phase":"run","target":"local","command":"apt-get install -y linux-image","code":0}` + "\n" +
		`{"time":"2026-12-23T09:05:00Z","plan":"rejected idea","phase":"rejected"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "2026-12-23.jsonl"), []byte(interrupted), 0o600); err != nil {
		t.Fatal(err)
	}
	history := changeplan.AuditHistory(dir, 10)
	newest := strings.Index(history, `"upgrade kernel"`)
	older := strings.Index(history, `"restart api"`)
	if newest < 0 || older < 0 || newest > older {
		t.Fatalf("history = %q", history)
	}
	if !strings.Contains(history, "1. local: run ok, check not recorded") {
		t.Fatalf("interrupted step missing from history:\n%s", history)
	}
	if !strings.Contains(history, "check exit 1") || !strings.Contains(history, "failed: kubectl rollout status") {
		t.Fatalf("failed check missing from history:\n%s", history)
	}
	if strings.Contains(history, "rejected idea") {
		t.Fatalf("a rejected plan appeared in history:\n%s", history)
	}
}

func TestAuditHistoryKeepsOnlyTheMostRecentPlans(t *testing.T) {
	dir := t.TempDir()
	for i, title := range []string{"first", "second", "third"} {
		line := fmt.Sprintf(`{"time":"2026-12-2%dT1%d:00:00Z","plan":%q,"phase":"approved"}`+"\n", i+1, i, title)
		path := filepath.Join(dir, fmt.Sprintf("2026-12-2%d.jsonl", i+1))
		if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	history := changeplan.AuditHistory(dir, 2)
	if strings.Contains(history, `"first"`) || !strings.Contains(history, `"second"`) || !strings.Contains(history, `"third"`) {
		t.Fatalf("history with max 2 = %q", history)
	}
	if strings.Index(history, `"third"`) > strings.Index(history, `"second"`) {
		t.Fatalf("history is not newest first: %q", history)
	}
	all := changeplan.AuditHistory(dir, 10)
	if !strings.Contains(all, `"first"`) || !strings.Contains(all, `"second"`) || !strings.Contains(all, `"third"`) {
		t.Fatalf("history with max 10 = %q", all)
	}
}

func TestAuditHistoryAttachesInterleavedRecordsToTheirPlan(t *testing.T) {
	dir := t.TempDir()
	log := `{"time":"2026-12-22T10:00:00Z","plan":"plan a","phase":"approved"}` + "\n" +
		`{"time":"2026-12-22T10:00:01Z","plan":"plan b","phase":"approved"}` + "\n" +
		`{"time":"2026-12-22T10:00:02Z","plan":"plan a","step":1,"phase":"run","target":"local","command":"systemctl restart a","code":0}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "2026-12-22.jsonl"), []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	history := changeplan.AuditHistory(dir, 10)
	sections := strings.Split(history, "\n\n")
	if len(sections) != 2 || !strings.Contains(sections[0], `"plan b"`) || !strings.Contains(sections[1], `"plan a"`) {
		t.Fatalf("history is not newest first per plan:\n%s", history)
	}
	if !strings.Contains(sections[1], "1. local: run ok, check not recorded") {
		t.Fatalf("plan a lost its run record:\n%s", sections[1])
	}
	if !strings.Contains(sections[0], "No steps were recorded.") {
		t.Fatalf("plan b took plan a's step:\n%s", sections[0])
	}
}

func TestAuditHistoryKeepsAPlanThatCrossesMidnightTogether(t *testing.T) {
	dir := t.TempDir()
	older := `{"time":"2026-12-21T23:59:00Z","plan":"overnight upgrade","phase":"approved"}` + "\n"
	newer := `{"time":"2026-12-22T00:01:00Z","plan":"overnight upgrade","step":1,"phase":"run","target":"local","command":"apt-get install -y linux-image","code":0}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "2026-12-21.jsonl"), []byte(older), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "2026-12-22.jsonl"), []byte(newer), 0o600); err != nil {
		t.Fatal(err)
	}
	history := changeplan.AuditHistory(dir, 10)
	if !strings.Contains(history, "1. local: run ok, check not recorded") {
		t.Fatalf("the run after midnight was lost:\n%s", history)
	}
}

func TestAuditHistoryReportsAStepWithOnlyABeforeRecordAsRunNotRecorded(t *testing.T) {
	dir := t.TempDir()
	log := `{"time":"2026-12-22T10:00:00Z","plan":"change dns","phase":"approved"}` + "\n" +
		`{"time":"2026-12-22T10:00:01Z","plan":"change dns","step":1,"phase":"before","target":"local","command":"set dns"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "2026-12-22.jsonl"), []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	history := changeplan.AuditHistory(dir, 10)
	if !strings.Contains(history, "1. local: run not recorded") || strings.Contains(history, "1. local: not run") {
		t.Fatalf("a before-only step was reported as not run:\n%s", history)
	}
}

func TestAuditHistoryReportsAStartedOnlyStepAsInterrupted(t *testing.T) {
	dir := t.TempDir()
	log := `{"time":"2026-12-22T10:00:00Z","plan":"restart api","phase":"approved"}` + "\n" +
		`{"time":"2026-12-22T10:00:01Z","plan":"restart api","step":1,"phase":"started","target":"local"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "2026-12-22.jsonl"), []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	history := changeplan.AuditHistory(dir, 10)
	if !strings.Contains(history, "1. local: interrupted before it finished; check the live state before going on") || strings.Contains(history, "run not recorded") {
		t.Fatalf("a started-only step was not reported as interrupted:\n%s", history)
	}
}

func TestPlansNeedSomeoneToApprove(t *testing.T) {
	host := &targets.Host{Respond: failing()}
	for _, ui := range []changeplan.Approver{nil, &approver{choices: []string{apply}, headless: true}} {
		result := run(t, changeplan.Deps{Exec: targets.Executor(host, targets.NewVault(nil)), Approver: ui}, threeSteps())
		if !result.IsError || len(host.Commands()) != 0 {
			t.Fatalf("result %q after %d commands", result.Text, len(host.Commands()))
		}
	}
}

func TestByDefaultTheUserApprovesEveryStepBeforeItRuns(t *testing.T) {
	host := &targets.Host{Respond: failing()}
	ui := &approver{choices: []string{stepByStep, runStep, runRest}}
	result := run(t, changeplan.Deps{Exec: targets.Executor(host, targets.NewVault(nil)), Approver: ui}, threeSteps())
	if result.IsError || !strings.Contains(result.Text, "Applied 3 of 3") {
		t.Fatalf("result:\n%s", result.Text)
	}
	if !slices.Equal(ui.options[0], []string{stepByStep, apply, reject, risk.Safer}) {
		t.Fatalf("the plan offered %v", ui.options[0])
	}
	// The plan, step 1, and step 2, whose answer approved the rest.
	if len(ui.questions) != 3 || !strings.Contains(ui.questions[1], "Run step 1 of 3") || !strings.Contains(ui.questions[2], "run:      systemctl reload nginx") {
		t.Fatalf("questions = %q", ui.questions)
	}
}

func TestTheUserCanStopAPlanBetweenSteps(t *testing.T) {
	host := &targets.Host{Respond: failing()}
	ui := &approver{choices: []string{stepByStep, runStep, stop}}
	result := run(t, changeplan.Deps{Exec: targets.Executor(host, targets.NewVault(nil)), Approver: ui}, threeSteps())
	if !strings.Contains(result.Text, "Applied 1 of 3") || !strings.Contains(result.Text, "stopped the plan before step 2") {
		t.Fatalf("result:\n%s", result.Text)
	}
	if host.Ran("systemctl reload") || !host.Ran("cp new.conf") {
		t.Fatalf("ran %v", host.Commands())
	}
	stopFirst := &approver{choices: []string{stepByStep, stop}}
	host = &targets.Host{Respond: failing()}
	result = run(t, changeplan.Deps{Exec: targets.Executor(host, targets.NewVault(nil)), Approver: stopFirst}, threeSteps())
	if len(host.Commands()) != 0 || !strings.Contains(result.Text, "Applied 0 of 3") {
		t.Fatalf("stopping before step 1 ran %d commands: %s", len(host.Commands()), result.Text)
	}
}

func TestASaferWayStopsThePlanAndKeepsTheModelLooking(t *testing.T) {
	for _, choices := range [][]string{{risk.Safer}, {stepByStep, risk.Safer}} {
		host := &targets.Host{Respond: failing()}
		result := run(t, changeplan.Deps{Exec: targets.Executor(host, targets.NewVault(nil)), Approver: &approver{choices: choices}}, threeSteps())
		if len(host.Commands()) != 0 || !strings.Contains(result.Text, risk.SaferWay) {
			t.Errorf("%q ran %v and said:\n%s", choices, host.Commands(), result.Text)
		}
	}
}

func TestWholePlanApprovalAsksOnce(t *testing.T) {
	host := &targets.Host{Respond: failing()}
	ui := &approver{choices: []string{apply}}
	run(t, changeplan.Deps{Exec: targets.Executor(host, targets.NewVault(nil)), Approver: ui, Approval: changeplan.ApprovePlan}, threeSteps())
	if len(ui.questions) != 1 || !slices.Equal(ui.options[0], []string{apply, reject, risk.Safer}) {
		t.Fatalf("asked %d times with %v", len(ui.questions), ui.options)
	}
}

func TestAOneStepPlanAsksOnce(t *testing.T) {
	host := &targets.Host{Respond: failing()}
	ui := &approver{choices: []string{"Apply it"}}
	plan := threeSteps()
	plan.Steps = plan.Steps[:1]
	result := run(t, changeplan.Deps{Exec: targets.Executor(host, targets.NewVault(nil)), Approver: ui}, plan)
	if len(ui.questions) != 1 || !strings.Contains(result.Text, "Applied 1 of 1") {
		t.Fatalf("asked %d times; result:\n%s", len(ui.questions), result.Text)
	}
}

func TestAFailedStepGetsItsFilesBackFromTheBackup(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "app.conf")
	if err := os.WriteFile(conf, []byte("port=80\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	host := &targets.Host{Respond: func(script string) adapter.Result {
		switch {
		case strings.Contains(script, "sed -i"):
			// The step does what it says; its check then fails.
			if err := os.WriteFile(conf, []byte("port=oops\n"), 0o600); err != nil {
				t.Error(err)
			}
		case strings.Contains(script, "grep -q"):
			return adapter.Result{Code: 1, Stderr: "the port is wrong"}
		}
		return adapter.Result{Stdout: "ok"}
	}}
	vault := targets.NewVault(nil)
	exec := targets.Executor(host, vault)
	ui := &approver{choices: []string{"Apply it", rollback}}
	keeper := backups.NewKeeper(backups.Deps{Exec: exec, Vault: vault, Approver: ui, Default: filepath.Join(t.TempDir(), "backups")})
	plan := changeplan.Plan{Title: "Move the app to port 81", Steps: []changeplan.Step{
		{Why: "set the port", Run: "sed -i s/80/81/ '" + filepath.ToSlash(conf) + "'", Check: "grep -q 81 '" + filepath.ToSlash(conf) + "'"},
	}}
	result := run(t, changeplan.Deps{Exec: exec, Approver: ui, Keeper: keeper}, plan)
	if !result.IsError || !strings.Contains(result.Text, "files put back from the backup") || !strings.Contains(result.Text, "keeps "+filepath.ToSlash(conf)) {
		t.Fatalf("result = %s", result.Text)
	}
	if !strings.Contains(ui.questions[1], "put back the files as they were") {
		t.Fatalf("the rollback question = %s", ui.questions[1])
	}
	if got, err := os.ReadFile(conf); err != nil || string(got) != "port=80\n" {
		t.Fatalf("app.conf = %q, %v; want it as it was before the step", got, err)
	}
}

func TestManualExceptionIsLocalAndSpecificToEachExecutable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake target speaks sh, which needs exec bits Windows files lack")
	}
	root := t.TempDir()
	file := filepath.Join(root, "retryctl")
	outside := filepath.Join(t.TempDir(), "retryctl")
	for _, p := range []string{file, outside} {
		if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		target, cmd string
		allowed     bool
	}{
		{"", "./retryctl --help", true}, {"local", file, true},
		{"", "retryctl", false}, {"", "./retryctl && retryctl", false},
		{"", "./escape", false}, {"", outside, false}, {"", "./missing", false},
		{"", "cd /tmp && ./retryctl", false}, {"", "sudo ./retryctl", false},
		{"web1", file, false},
	} {
		t.Run(tc.target+tc.cmd, func(t *testing.T) {
			host := &targets.Host{Respond: failing()}
			executor := targets.Executor(host, targets.NewVault(nil))
			executor.LocalDir = root
			ui := &approver{choices: []string{reject}}
			deps := changeplan.Deps{Exec: executor, Approver: ui, Consulted: func(remote.Target, remote.Dialect, string) bool { return false }}
			result := run(t, deps, changeplan.Plan{Title: "Check program", Steps: []changeplan.Step{{Target: tc.target, Run: tc.cmd, Check: "true"}}})
			if (len(ui.questions) > 0) != tc.allowed || !tc.allowed && !strings.Contains(result.Text, "manual") {
				t.Fatalf("questions %v, result %+v", ui.questions, result)
			}
		})
	}
}

func TestApprovedWorkspaceExecutableRunsWithoutInstallation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a sh executable")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "retryctl"), []byte("#!/bin/sh\nprintf ok > result\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ui := &approver{choices: []string{"Apply it"}}
	executor := &remote.Executor{Runner: execrun.Runner{}, LocalDir: dir, Vault: targets.NewVault(nil)}
	deps := changeplan.Deps{Exec: executor, Approver: ui, Consulted: func(remote.Target, remote.Dialect, string) bool { return false }}
	result := run(t, deps, changeplan.Plan{Title: "Run local program", Steps: []changeplan.Step{{Run: "./retryctl", Check: "test -s result"}}})
	data, err := os.ReadFile(filepath.Join(dir, "result"))
	if result.IsError || len(ui.questions) != 1 || err != nil || string(data) != "ok" {
		t.Fatalf("plan %+v, file %q, error %v", result, data, err)
	}
}

func TestCancellationDuringBackupLeavesAReportWithoutAnotherQuestion(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	host := &targets.Host{Respond: failing()}
	vault := targets.NewVault(nil)
	exec := targets.Executor(host, vault)
	ui := &approver{choices: []string{apply}}
	keeper := backups.NewKeeper(backups.Deps{Exec: exec, Vault: vault, Approver: ui, Default: t.TempDir()})
	var report string
	tool := changeplan.Tool(changeplan.Deps{Exec: exec, Approver: ui, Keeper: keeper, Applied: func(text string) { report = text }})
	plan := threeSteps()
	plan.Steps[0].Run = "mkdir -p '" + filepath.ToSlash(t.TempDir()) + "'"
	params, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	var updates []string
	_, err = tool.Run(ctx, params, func(text string) {
		updates = append(updates, text)
		if strings.Contains(text, "Step 2 of 3 · local · Preparing backup") {
			cancel()
		}
	})
	if err != nil || !strings.Contains(report, "Cancelled before step 2") || !strings.Contains(report, "Applied 1 of 3") || len(ui.questions) != 1 || host.Ran("systemctl reload") {
		t.Fatalf("updates %q, questions %q, report %q, error %v", updates, ui.questions, report, err)
	}
	for _, phase := range []string{"Running", "Checking"} {
		if !strings.Contains(strings.Join(updates, "\n"), "Step 1 of 3 · local · "+phase) {
			t.Fatalf("updates %q", updates)
		}
	}
}

func TestCancellationDuringARunReportsAnInterruptedStep(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	host := &targets.Host{Respond: func(script string) adapter.Result {
		if strings.Contains(script, "systemctl restart api") {
			cancel()
			return adapter.Result{Code: 1, Stderr: "killed"}
		}
		return adapter.Result{Stdout: "ok"}
	}}
	ui := &approver{choices: []string{"Apply it"}}
	plan := changeplan.Plan{Title: "restart api", Steps: []changeplan.Step{{Why: "restart", Run: "systemctl restart api", Check: "systemctl is-active api"}}}
	params, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	result, err := changeplan.Tool(changeplan.Deps{Exec: targets.Executor(host, targets.NewVault(nil)), Approver: ui}).Run(ctx, params, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || !strings.Contains(result.Text, "interrupted before it finished; check the live state before going on") || strings.Contains(result.Text, "exited 1") {
		t.Fatalf("result = %s", result.Text)
	}
}

func TestFailedRollbackDoesNotReportSuccess(t *testing.T) {
	host := &targets.Host{Respond: failing("nginx -t", "cp old.conf")}
	ui := &approver{choices: []string{apply, rollback}}
	result := run(t, changeplan.Deps{Exec: targets.Executor(host, targets.NewVault(nil)), Approver: ui}, threeSteps())
	if !strings.Contains(result.Text, "Rollback incomplete") || strings.Contains(result.Text, "Rolled back at") {
		t.Fatal(result.Text)
	}
}

func TestApprovalShowsBackupScopeAndPreservesCommandLines(t *testing.T) {
	host := &targets.Host{Respond: failing()}
	ui := &approver{choices: []string{reject}}
	plan := threeSteps()
	plan.Steps[0].Run = "set -eu\n# restrict access\nchmod 700 /srv/state\nchmod -R 700 /srv/cache"
	run(t, changeplan.Deps{Exec: targets.Executor(host, targets.NewVault(nil)), Approver: ui, Keeper: &backups.Keeper{}}, plan)
	for _, want := range []string{"# restrict access\n", "/srv/state (folders: mode and owner only)", "/srv/cache (includes folder contents)"} {
		if len(ui.questions) != 1 || !strings.Contains(ui.questions[0], want) {
			t.Fatalf("missing %q in %q", want, ui.questions)
		}
	}
}
