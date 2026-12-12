package core

import (
	"context"
	"log/slog"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/acptest"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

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
			},
		},
		{
			name: "settings supply the defaults",
			values: settingValues{
				model:             "setting/model",
				effort:            "high",
				addDirs:           []string{settingDir},
				permissionTimeout: time.Minute,
				cancelGrace:       time.Second,
			},
			want: runDefaults{
				model:             "setting/model",
				effort:            "high",
				addDirs:           []string{settingDir},
				permissionTimeout: time.Minute,
				cancelGrace:       time.Second,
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
				model:             "setting/model",
				effort:            "high",
				addDirs:           []string{settingDir},
				permissionTimeout: time.Minute,
				cancelGrace:       time.Second,
			},
			want: runDefaults{
				model:             "flag/model",
				effort:            "low",
				addDirs:           []string{flagDir, settingDir},
				permissionTimeout: 2 * time.Minute,
				cancelGrace:       2 * time.Second,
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
				model:   "setting/model",
				effort:  "high",
				addDirs: []string{settingDir},
			},
			want: runDefaults{
				model:             "task/model",
				effort:            "minimal",
				addDirs:           []string{flagDir, settingDir, taskDir},
				permissionTimeout: agent.DefaultPermissionTimeout,
				cancelGrace:       agent.DefaultCancelGrace,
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
	if empty.model != "" || empty.effort != "" || len(empty.addDirs) != 0 || empty.permissionTimeout != 0 || empty.cancelGrace != 0 {
		t.Fatalf("values = %+v, want the empty defaults", empty)
	}
	if err := store.Set("default.model", "zai/glm-5.4"); err != nil {
		t.Fatal(err)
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
	got := c.settingValues()
	if got.model != "zai/glm-5.4" || got.effort != "high" {
		t.Fatalf("values = %+v, want the stored model and effort", got)
	}
	if got.permissionTimeout != 90*time.Second || got.cancelGrace != 3*time.Second {
		t.Fatalf("values = %+v, want the stored durations", got)
	}
	if len(got.addDirs) != 1 {
		t.Fatalf("addDirs = %v, want one directory", got.addDirs)
	}
	if err := store.Set("default.model", "zai/other"); err != nil {
		t.Fatal(err)
	}
	if got := c.settingValues().model; got != "zai/other" {
		t.Fatalf("model = %q, want the updated value", got)
	}
}

func TestStartRunUsesTheSettingsModel(t *testing.T) {
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	if err := store.Set("default.model", "zai/glm-5.4"); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		opts   []Option
		want   []string
		update string
	}{
		{name: "the settings model", want: []string{"zai/glm-5.4", "zai/next"}, update: "zai/next"},
		{name: "the flag model", opts: []Option{WithModel("flag/model")}, want: []string{"flag/model", "flag/model"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			starter := acptest.NewHost()
			starter.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
			opts := append([]Option{
				WithAgentDir(t.TempDir()),
				WithStarter(starter.Starter()),
				withHome(t.TempDir()),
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
			if run.model != tt.want[0] {
				t.Fatalf("run model = %q, want %q", run.model, tt.want[0])
			}
			if tt.update == "" {
				return
			}
			if err := store.Set("default.model", tt.update); err != nil {
				t.Fatal(err)
			}
			next, err := c.StartRun(context.Background(), Task{Text: "Ship the parser rewrite", Cwd: acptest.GitRepo(t)})
			if err != nil {
				t.Fatal(err)
			}
			if next.model != tt.want[1] {
				t.Fatalf("run model = %q, want %q", next.model, tt.want[1])
			}
		})
	}
}
