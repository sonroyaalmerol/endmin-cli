package change_test

import (
	"context"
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
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools/change"
)

// approver answers each question with the next choice and records it.
type approver struct {
	choices   []string
	questions []string
	options   [][]string
	levels    []risk.Level
	headless  bool
}

func (a *approver) HasUI() bool { return !a.headless }

func (a *approver) Select(ctx context.Context, title string, options []string) (string, bool) {
	a.questions = append(a.questions, title)
	a.options = append(a.options, options)
	a.levels = append(a.levels, risk.Of(ctx))
	if len(a.choices) == 0 {
		return "", false
	}
	choice := a.choices[0]
	a.choices = a.choices[1:]
	return choice, true
}

const (
	apply    = "Apply it"
	reject   = "Don't apply it"
	rollback = "Roll back"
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

func run(t *testing.T, deps change.Deps, c change.Change) adapter.ToolResult {
	t.Helper()
	result, err := change.New(deps).Apply(t.Context(), c, nil)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func reload() change.Change {
	return change.Change{Why: "reload", Command: "systemctl reload nginx", Check: "systemctl is-active nginx", Rollback: "systemctl restart nginx"}
}

func over(host *targets.Host, ui change.Approver) change.Deps {
	return change.Deps{Exec: targets.Executor(host, targets.NewVault(nil)), Approver: ui}
}

func TestAnApprovedChangeRunsItsCommandThenItsCheck(t *testing.T) {
	host := &targets.Host{Respond: failing()}
	ui := &approver{choices: []string{apply}}
	result := run(t, over(host, ui), reload())
	if result.IsError || !strings.Contains(result.Text, "was applied and passed its check") {
		t.Fatalf("result = %+v, want the change applied", result)
	}
	var order []string
	for _, c := range host.Commands() {
		for _, command := range []string{"systemctl reload", "is-active", "systemctl restart"} {
			if strings.Contains(c.Script(), command) {
				order = append(order, command)
			}
		}
	}
	if want := []string{"systemctl reload", "is-active"}; !slices.Equal(order, want) {
		t.Fatalf("ran %v, want %v", order, want)
	}
	if len(ui.questions) != 1 || !strings.Contains(ui.questions[0], "rollback: systemctl restart nginx") || !strings.Contains(ui.questions[0], "check:    systemctl is-active nginx") {
		t.Fatalf("the user was shown %q, want one question with the check and rollback", ui.questions)
	}
}

func TestARejectedChangeRunsNothing(t *testing.T) {
	host := &targets.Host{Respond: failing()}
	result := run(t, over(host, &approver{choices: []string{reject}}), reload())
	if len(host.Commands()) != 0 || !strings.Contains(result.Text, "did not approve") {
		t.Fatalf("ran %d commands, result %q, want nothing run", len(host.Commands()), result.Text)
	}
}

func TestAFailedCheckRollsTheChangeBackWhenTheUserAgrees(t *testing.T) {
	host := &targets.Host{Respond: failing("is-active")}
	ui := &approver{choices: []string{apply, rollback}}
	result := run(t, over(host, ui), reload())
	if !result.IsError || !strings.Contains(result.Text, "FAILED at check, rolled back") || !host.Ran("systemctl restart nginx") {
		t.Fatalf("report %q, want the rollback run after the failed check", result.Text)
	}
	if len(ui.questions) != 2 || !strings.Contains(ui.questions[1], "\"reload\" failed its check") {
		t.Fatalf("questions = %q, want a rollback question", ui.questions)
	}
}

func TestAFailedChangeStaysWhenTheUserDeclinesTheRollback(t *testing.T) {
	host := &targets.Host{Respond: failing("is-active")}
	result := run(t, over(host, &approver{choices: []string{apply, "Leave things as they are"}}), reload())
	if host.Ran("systemctl restart nginx") || !strings.Contains(result.Text, "chose not to roll back") {
		t.Fatalf("report %q, want no rollback", result.Text)
	}
}

func TestChangesAreRefusedBeforeTheUserSeesThem(t *testing.T) {
	noWhy, noCheck := reload(), reload()
	noWhy.Why, noCheck.Check = "", ""
	risky := change.Change{Why: "free space", Command: "rm -rf /var/lib/docker", Check: "df -h"}
	consulted := func(_ remote.Target, _ remote.Dialect, program string) bool { return program != "systemctl" }
	for _, tc := range []struct {
		name   string
		deps   change.Deps
		change change.Change
		want   string
	}{
		{"missing why", change.Deps{}, noWhy, "a change needs why, command and check"},
		{"missing check", change.Deps{}, noCheck, "a change needs why, command and check"},
		{"unread manual", change.Deps{Consulted: consulted}, reload(), "read the manual of systemctl on local"},
		{"worker gate", change.Deps{Gate: change.WorkerGate}, risky, "too risky for a worker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := &targets.Host{Respond: failing()}
			ui := &approver{choices: []string{apply}}
			tc.deps.Exec, tc.deps.Approver = targets.Executor(host, targets.NewVault(nil)), ui
			result := run(t, tc.deps, tc.change)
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
		if len(change.Risks(change.Change{Command: command})) == 0 {
			t.Errorf("Risks(%q) found nothing", command)
		}
	}
	for _, command := range []string{"systemctl restart nginx", "kubectl rollout restart deploy/api", "apt-get install -y jq", "rm /tmp/old.log", "kubectl delete pod api-0"} {
		if risks := change.Risks(change.Change{Command: command}); len(risks) > 0 {
			t.Errorf("Risks(%q) = %v, want it routine", command, risks)
		}
	}
}

func TestRisksAndLevelIncludeCheckCommands(t *testing.T) {
	c := change.Change{Command: "echo ok", Check: "rm -rf /srv/data"}
	if risks := change.Risks(c); len(risks) == 0 {
		t.Fatal("a destructive check command was not reported as a risk")
	}
	if level := change.Level(c); level != risk.Extreme {
		t.Fatalf("level = %v, want extreme because the check is destructive", level)
	}
}

func TestTheAuditLogKeepsPlaceholdersNotSecrets(t *testing.T) {
	dir := t.TempDir()
	host := &targets.Host{Respond: func(script string) adapter.Result { return adapter.Result{Stdout: "token was hunter2-xyz"} }}
	vault := targets.NewVault(map[string]string{"api": "hunter2-xyz"})
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	run(t, change.Deps{Exec: targets.Executor(host, vault), Approver: &approver{choices: []string{apply}}, AuditDir: dir, Now: func() time.Time { return now }},
		change.Change{Why: "set token", Command: "set-token {{secret:api}}", Check: "check-token"})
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
	deps := over(host, &approver{choices: []string{apply}})
	deps.AuditDir, deps.Now = dir, func() time.Time { return now }
	run(t, deps, change.Change{Why: "restart api", Command: "systemctl restart api", Check: "kubectl rollout status deploy/api"})
	interrupted := `{"time":"2026-12-23T09:00:00Z","plan":"upgrade kernel","phase":"approved"}` + "\n" +
		`{"time":"2026-12-23T09:00:01Z","plan":"upgrade kernel","step":1,"phase":"run","target":"local","command":"apt-get install -y linux-image","code":0}` + "\n" +
		`{"time":"2026-12-23T09:05:00Z","plan":"rejected idea","phase":"rejected"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "2026-12-23.jsonl"), []byte(interrupted), 0o600); err != nil {
		t.Fatal(err)
	}
	history := change.AuditHistory(dir, 10)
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
	history := change.AuditHistory(dir, 2)
	if strings.Contains(history, `"first"`) || !strings.Contains(history, `"second"`) || !strings.Contains(history, `"third"`) {
		t.Fatalf("history with max 2 = %q", history)
	}
	if strings.Index(history, `"third"`) > strings.Index(history, `"second"`) {
		t.Fatalf("history is not newest first: %q", history)
	}
	all := change.AuditHistory(dir, 10)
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
	history := change.AuditHistory(dir, 10)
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
	history := change.AuditHistory(dir, 10)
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
	history := change.AuditHistory(dir, 10)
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
	history := change.AuditHistory(dir, 10)
	if !strings.Contains(history, "1. local: interrupted before it finished; check the live state before going on") || strings.Contains(history, "run not recorded") {
		t.Fatalf("a started-only step was not reported as interrupted:\n%s", history)
	}
}

func TestChangesNeedSomeoneToApprove(t *testing.T) {
	host := &targets.Host{Respond: failing()}
	for _, ui := range []change.Approver{nil, &approver{choices: []string{apply}, headless: true}} {
		result := run(t, over(host, ui), reload())
		if !result.IsError || len(host.Commands()) != 0 {
			t.Fatalf("result %q after %d commands, want a refusal", result.Text, len(host.Commands()))
		}
	}
}

func TestASaferWayRunsNothingAndKeepsTheModelLooking(t *testing.T) {
	host := &targets.Host{Respond: failing()}
	result := run(t, over(host, &approver{choices: []string{risk.Safer}}), reload())
	if len(host.Commands()) != 0 || !strings.Contains(result.Text, risk.SaferWay) {
		t.Fatalf("ran %v and said %q, want nothing run", host.Commands(), result.Text)
	}
}

func TestAFailedChangeGetsItsFilesBackFromTheBackup(t *testing.T) {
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
	ui := &approver{choices: []string{apply, rollback}}
	keeper := backups.NewKeeper(backups.Deps{Exec: exec, Vault: vault, Approver: ui, Default: filepath.Join(t.TempDir(), "backups")})
	c := change.Change{Why: "set the port", Command: "sed -i s/80/81/ '" + filepath.ToSlash(conf) + "'", Check: "grep -q 81 '" + filepath.ToSlash(conf) + "'"}
	result := run(t, change.Deps{Exec: exec, Approver: ui, Keeper: keeper}, c)
	if !result.IsError || !strings.Contains(result.Text, "files put back from the backup") || !strings.Contains(result.Text, "keeps "+filepath.ToSlash(conf)) {
		t.Fatalf("result = %s", result.Text)
	}
	if !strings.Contains(ui.questions[1], "put back the files as they were") {
		t.Fatalf("the rollback question = %s", ui.questions[1])
	}
	if got, err := os.ReadFile(conf); err != nil || string(got) != "port=80\n" {
		t.Fatalf("app.conf = %q, %v; want it as it was before the change", got, err)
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
			deps := change.Deps{Exec: executor, Approver: ui, Consulted: func(remote.Target, remote.Dialect, string) bool { return false }}
			result := run(t, deps, change.Change{Why: "check program", Target: tc.target, Command: tc.cmd, Check: "true"})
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
	ui := &approver{choices: []string{apply}}
	executor := &remote.Executor{Runner: execrun.Runner{}, LocalDir: dir, Vault: targets.NewVault(nil)}
	deps := change.Deps{Exec: executor, Approver: ui, Consulted: func(remote.Target, remote.Dialect, string) bool { return false }}
	result := run(t, deps, change.Change{Why: "run local program", Command: "./retryctl", Check: "test -s result"})
	data, err := os.ReadFile(filepath.Join(dir, "result"))
	if result.IsError || len(ui.questions) != 1 || err != nil || string(data) != "ok" {
		t.Fatalf("result %+v, file %q, error %v", result, data, err)
	}
}

func TestCancellationDuringBackupRunsNothingAndAsksNothingMore(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	host := &targets.Host{Respond: failing()}
	vault := targets.NewVault(nil)
	exec := targets.Executor(host, vault)
	ui := &approver{choices: []string{apply}}
	keeper := backups.NewKeeper(backups.Deps{Exec: exec, Vault: vault, Approver: ui, Default: t.TempDir()})
	var report string
	applier := change.New(change.Deps{Exec: exec, Approver: ui, Keeper: keeper, Applied: func(text string) { report = text }})
	c := change.Change{Why: "make the folder", Command: "mkdir -p '" + filepath.ToSlash(t.TempDir()) + "'", Check: "true"}
	_, err := applier.Apply(ctx, c, func(text string) {
		if strings.Contains(text, "Preparing backup") {
			cancel()
		}
	})
	if err != nil || !strings.Contains(report, "Cancelled before the command ran") || len(ui.questions) != 1 || host.Ran("mkdir") {
		t.Fatalf("questions %q, report %q, error %v", ui.questions, report, err)
	}
}

func TestCancellationDuringARunReportsItInterrupted(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	host := &targets.Host{Respond: func(script string) adapter.Result {
		if strings.Contains(script, "systemctl reload") {
			cancel()
			return adapter.Result{Code: 1, Stderr: "killed"}
		}
		return adapter.Result{Stdout: "ok"}
	}}
	result, err := change.New(over(host, &approver{choices: []string{apply}})).Apply(ctx, reload(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || !strings.Contains(result.Text, "interrupted before it finished; check the live state before going on") || strings.Contains(result.Text, "exited 1") {
		t.Fatalf("result = %s", result.Text)
	}
}

func TestFailedRollbackDoesNotReportSuccess(t *testing.T) {
	host := &targets.Host{Respond: failing("is-active", "systemctl restart")}
	result := run(t, over(host, &approver{choices: []string{apply, rollback}}), reload())
	if !strings.Contains(result.Text, "Rollback incomplete") || strings.Contains(result.Text, "Rolled back at") {
		t.Fatal(result.Text)
	}
}

func TestApprovalShowsBackupScopeAndPreservesCommandLines(t *testing.T) {
	host := &targets.Host{Respond: failing()}
	ui := &approver{choices: []string{reject}}
	deps := over(host, ui)
	deps.Keeper = &backups.Keeper{}
	run(t, deps, change.Change{Why: "restrict access", Command: "set -eu\n# restrict access\nchmod 700 /srv/state\nchmod -R 700 /srv/cache", Check: "true"})
	for _, want := range []string{"# restrict access\n", "/srv/state (folders: mode and owner only)", "/srv/cache (includes folder contents)"} {
		if len(ui.questions) != 1 || !strings.Contains(ui.questions[0], want) {
			t.Fatalf("missing %q in %q", want, ui.questions)
		}
	}
}

func TestApprovalOfAnOrdinaryChangeIsAskedAtHighRisk(t *testing.T) {
	ui := &approver{choices: []string{reject}}
	run(t, over(&targets.Host{}, ui), reload())
	if want := []risk.Level{risk.High}; !slices.Equal(ui.levels, want) {
		t.Fatalf("asked at %v, want %v for a service reload", ui.levels, want)
	}
}

func TestApprovalOfADestructiveChangeIsAskedAtExtremeRisk(t *testing.T) {
	ui := &approver{choices: []string{reject}}
	run(t, over(&targets.Host{}, ui), change.Change{Why: "restart the host", Command: "reboot", Check: "uptime"})
	if want := []risk.Level{risk.Extreme}; !slices.Equal(ui.levels, want) {
		t.Fatalf("asked at %v, want %v for a reboot", ui.levels, want)
	}
}

func TestAGatedApplierHoldsBackAfterAChangeThatFailedOnTheUngatedOne(t *testing.T) {
	host := &targets.Host{Respond: failing("is-active")}
	applier := change.New(over(host, &approver{choices: []string{apply, "Leave things as they are", apply}}))
	if _, err := applier.Apply(t.Context(), reload(), nil); err != nil {
		t.Fatal(err)
	}
	result, err := applier.Gated(change.WorkerGate).Apply(t.Context(), reload(), nil)
	if err != nil || !strings.Contains(result.Text, "after_failure") {
		t.Fatalf("result = %+v, %v, want the gated applier to share the failure", result, err)
	}
}
