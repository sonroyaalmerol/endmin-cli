package main

import "testing"

func TestResolveDriver(t *testing.T) {
	env := func(values map[string]string) func(string) string {
		return func(key string) string {
			return values[key]
		}
	}
	cases := []struct {
		name   string
		flag   string
		lookup func(string) string
		config string
		want   string
	}{
		{name: "flag wins", flag: "acp", lookup: env(map[string]string{driverEnv: "api"}), config: "agy", want: "acp"},
		{name: "environment", lookup: env(map[string]string{driverEnv: "api"}), config: "agy", want: "api"},
		{name: "config", config: "acp", want: "acp"},
		{name: "default", want: driverAgy},
		{name: "trimmed flag", flag: "  api  ", want: "api"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveDriver(tc.flag, tc.lookup, tc.config); got != tc.want {
				t.Fatalf("resolveDriver() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestResolveDriverCommand(t *testing.T) {
	lookup := func(key string) string {
		if key == driverCommandEnv {
			return "  node server.js  "
		}
		return ""
	}
	if got := resolveDriverCommand("go run ./driver", lookup); got != "go run ./driver" {
		t.Fatalf("flag command = %q", got)
	}
	if got := resolveDriverCommand("", lookup); got != "node server.js" {
		t.Fatalf("env command = %q", got)
	}
	if got := resolveDriverCommand("", nil); got != "" {
		t.Fatalf("nil lookup = %q", got)
	}
}

func TestDriverOption(t *testing.T) {
	cases := []struct {
		name    string
		driver  string
		command string
		wantErr bool
	}{
		{name: "agy", driver: driverAgy},
		{name: "acp", driver: driverACP, command: "node server.js"},
		{name: "api", driver: driverAPI},
		{name: "acp missing command", driver: driverACP, wantErr: true},
		{name: "unknown", driver: "bogus", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			option, err := driverOption(tc.driver, tc.command, "/usr/local/bin/agy")
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if option == nil {
				t.Fatal("expected option")
			}
		})
	}
}

func TestRunBridgeRequiresSocket(t *testing.T) {
	err := run([]string{"mcp-bridge"})
	if err == nil || err.Error() != "mcp-bridge: --socket is required" {
		t.Fatalf("run(mcp-bridge) error = %v", err)
	}
}
