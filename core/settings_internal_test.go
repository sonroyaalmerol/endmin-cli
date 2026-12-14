package core

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/acptest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/workflow"
)

func writeAgyStub(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	name, body := "agy", "#!/bin/sh\nexit 0\n"
	if runtime.GOOS == "windows" {
		name, body = "agy.cmd", "@exit /b 0\r\n"
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
		t.Fatalf("write stub agy: %v", err)
	}
	return dir
}

func TestResolveRunDefaultsPrecedence(t *testing.T) {
	dir := t.TempDir()
	flagDir := filepath.Join(dir, "flag")
	settingDir := filepath.Join(dir, "setting")
	taskDir := filepath.Join(dir, "task")
	tests := []struct {
		name   string
		task   Task
		opt    options
		values settingValues
		want   runDefaults
	}{
		{
			name: "built-in defaults",
			want: runDefaults{
				addDirs:           []string{},
				permissionTimeout: agent.DefaultPermissionTimeout,
				cancelGrace:       agent.DefaultCancelGrace,
				workflowType:      workflow.TypeCoding,
			},
		},
		{
			name: "settings supply the defaults",
			values: settingValues{
				effort:            "high",
				addDirs:           []string{settingDir},
				permissionTimeout: time.Minute,
				cancelGrace:       time.Second,
				steeringMode:      "all",
				followUpMode:      "all",
			},
			want: runDefaults{
				effort:            "high",
				addDirs:           []string{settingDir},
				permissionTimeout: time.Minute,
				cancelGrace:       time.Second,
				steeringMode:      "all",
				followUpMode:      "all",
				workflowType:      workflow.TypeCoding,
			},
		},
		{
			name: "options override settings",
			opt: options{
				model:             "flag/model",
				effort:            "low",
				addDirs:           []string{flagDir},
				permissionTimeout: 2 * time.Minute,
				cancelGrace:       2 * time.Second,
			},
			values: settingValues{
				effort:            "high",
				addDirs:           []string{settingDir},
				permissionTimeout: time.Minute,
				cancelGrace:       time.Second,
				steeringMode:      "all",
				followUpMode:      "all",
			},
			want: runDefaults{
				model:             "flag/model",
				effort:            "low",
				addDirs:           []string{flagDir, settingDir},
				permissionTimeout: 2 * time.Minute,
				cancelGrace:       2 * time.Second,
				steeringMode:      "all",
				followUpMode:      "all",
				workflowType:      workflow.TypeCoding,
			},
		},
		{
			name: "the task overrides everything",
			task: Task{Model: "task/model", Effort: "minimal", AddDirs: []string{taskDir}},
			opt: options{
				model:   "flag/model",
				effort:  "low",
				addDirs: []string{flagDir},
			},
			values: settingValues{
				effort:  "high",
				addDirs: []string{settingDir},
			},
			want: runDefaults{
				model:             "task/model",
				effort:            "minimal",
				addDirs:           []string{flagDir, settingDir, taskDir},
				permissionTimeout: agent.DefaultPermissionTimeout,
				cancelGrace:       agent.DefaultCancelGrace,
				workflowType:      workflow.TypeCoding,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := resolveRunDefaults(tt.task, tt.opt, tt.values)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("defaults = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestResolveWorkflowType(t *testing.T) {
	tests := []struct {
		name    string
		task    Task
		setting string
		want    string
	}{
		{name: "task set", task: Task{WorkflowType: " Coding "}, setting: "ignored", want: "coding"},
		{name: "resume with a type", task: Task{Resume: &Resume{WorkflowType: "coding"}}, setting: "sysadmin", want: "coding"},
		{name: "legacy resume ignores the setting", task: Task{Resume: &Resume{}}, setting: "sysadmin", want: "coding"},
		{name: "no resume takes the setting", task: Task{}, setting: "sysadmin", want: "sysadmin"},
		{name: "everything empty is coding", task: Task{}, setting: "", want: "coding"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := resolveWorkflowType(tt.task, tt.setting); got != tt.want {
				t.Fatalf("resolveWorkflowType = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSettingValuesReadTheStorePerCall(t *testing.T) {
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	c := &Core{opts: options{settings: store, logger: slog.New(slog.DiscardHandler)}}
	empty := c.settingValues()
	if empty.effort != "" || len(empty.addDirs) != 0 || empty.permissionTimeout != 0 || empty.cancelGrace != 0 {
		t.Fatalf("values = %+v, want the empty defaults", empty)
	}
	if empty.steeringMode != "one-at-a-time" || empty.followUpMode != "one-at-a-time" {
		t.Fatalf("values = %+v, want the default delivery modes", empty)
	}
	if empty.workflowType != workflow.TypeCoding {
		t.Fatalf("workflowType = %q, want %q", empty.workflowType, workflow.TypeCoding)
	}
	if err := store.Set("default.effort", "high"); err != nil {
		t.Fatal(err)
	}
	if err := store.Set("permission.timeout", "90s"); err != nil {
		t.Fatal(err)
	}
	if err := store.Set("cancel.grace", "3s"); err != nil {
		t.Fatal(err)
	}
	if err := store.Set("add_dirs", filepath.Join(t.TempDir(), "shared")); err != nil {
		t.Fatal(err)
	}
	if err := store.Set("queue.steeringMode", "all"); err != nil {
		t.Fatal(err)
	}
	if err := store.Set("queue.followUpMode", "all"); err != nil {
		t.Fatal(err)
	}
	got := c.settingValues()
	if got.effort != "high" {
		t.Fatalf("values = %+v, want the stored effort", got)
	}
	if got.permissionTimeout != 90*time.Second || got.cancelGrace != 3*time.Second {
		t.Fatalf("values = %+v, want the stored durations", got)
	}
	if len(got.addDirs) != 1 {
		t.Fatalf("addDirs = %v, want one directory", got.addDirs)
	}
	if got.steeringMode != "all" || got.followUpMode != "all" {
		t.Fatalf("values = %+v, want the stored delivery modes", got)
	}
	if err := store.SetModelConfig([]byte(`{"roles":{"primary":["zai/other"]}}`)); err != nil {
		t.Fatal(err)
	}
	cfg, err := c.modelConfig()
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"zai/other"}; !slices.Equal(cfg.Chain(role.Primary), want) {
		t.Fatalf("primary = %q, want %q", cfg.Chain(role.Primary), want)
	}
}

func TestStartRunDoesNotPinTheSettingsModel(t *testing.T) {
	binDir := writeAgyStub(t)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	if err := store.SetModelConfig([]byte(`{"roles":{"primary":["antigravity/next"]}}`)); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		opts []Option
		want []string
	}{
		{name: "no pin without a flag", want: []string{"antigravity/next"}},
		{
			name: "the flag model",
			// The flag model must not be pinned into the role chain. It names the
			// antigravity provider so the run starts the fake agent it was given.
			opts: []Option{WithModel("antigravity/flag-model")},
			want: []string{"antigravity/next"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			starter := acptest.NewHost()
			starter.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
			opts := append([]Option{
				WithAgentDir(t.TempDir()),
				WithStarter(starter.Starter()),
				WithHome(t.TempDir()),
				WithLogger(slog.New(slog.DiscardHandler)),
				WithCancelGrace(500 * time.Millisecond),
				WithSettings(store),
			}, tt.opts...)
			c, err := New(opts...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				if err := c.Close(ctx); err != nil {
					t.Errorf("close: %v", err)
				}
			})
			run, err := c.StartRun(context.Background(), Task{Text: "Ship the parser rewrite", Cwd: acptest.GitRepo(t)})
			if err != nil {
				t.Fatal(err)
			}
			wantModel := ""
			if len(tt.opts) > 0 {
				wantModel = "antigravity/flag-model"
			}
			if run.model != wantModel {
				t.Fatalf("run model = %q, want %q", run.model, wantModel)
			}
			cfg, err := c.modelConfig()
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(cfg.Chain(role.Primary), tt.want) {
				t.Fatalf("primary = %q, want %q", cfg.Chain(role.Primary), tt.want)
			}
		})
	}
}
