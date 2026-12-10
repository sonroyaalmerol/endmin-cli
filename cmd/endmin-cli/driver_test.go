package main

import "testing"

func envOf(values map[string]string) func(string) string {
	return func(key string) string {
		return values[key]
	}
}

func TestResolveDriver(t *testing.T) {
	cases := []struct {
		name   string
		flag   string
		env    map[string]string
		config string
		want   string
	}{
		{"flag wins", "acp", map[string]string{driverEnv: "api"}, "agy", "acp"},
		{"env wins over the config", "", map[string]string{driverEnv: "api"}, "acp", "api"},
		{"config wins over the default", "", nil, "acp", "acp"},
		{"the default is agy", "", nil, "", "agy"},
		{"blank values fall through", "  ", map[string]string{driverEnv: " "}, "  ", "agy"},
		{"values are trimmed", " acp ", nil, "", "acp"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveDriver(tc.flag, envOf(tc.env), tc.config); got != tc.want {
				t.Fatalf("resolveDriver(%q, %v, %q) = %q, want %q", tc.flag, tc.env, tc.config, got, tc.want)
			}
		})
	}
	if got := resolveDriver("", nil, ""); got != driverAgy {
		t.Fatalf("resolveDriver without a lookup = %q, want agy", got)
	}
}

func TestResolveDriverCommand(t *testing.T) {
	if got := resolveDriverCommand("other-agent --stdio", envOf(map[string]string{driverCommandEnv: "env-agent"})); got != "other-agent --stdio" {
		t.Fatalf("flag command = %q", got)
	}
	if got := resolveDriverCommand("", envOf(map[string]string{driverCommandEnv: "env-agent --fast"})); got != "env-agent --fast" {
		t.Fatalf("env command = %q", got)
	}
	if got := resolveDriverCommand(" ", envOf(nil)); got != "" {
		t.Fatalf("empty command = %q", got)
	}
	if got := resolveDriverCommand("", nil); got != "" {
		t.Fatalf("command without a lookup = %q", got)
	}
}

func TestDriverOption(t *testing.T) {
	option, err := driverOption(driverAgy, "", "/usr/local/bin/agy")
	if err != nil || option == nil {
		t.Fatalf("agy option = %v, %v", option, err)
	}
	option, err = driverOption(driverACP, "  other-agent --stdio --profile fast ", "")
	if err != nil || option == nil {
		t.Fatalf("acp option = %v, %v", option, err)
	}
	option, err = driverOption(driverACP, "other-agent", "/usr/local/bin/agy")
	if err != nil || option == nil {
		t.Fatalf("acp option without args = %v, %v", option, err)
	}
	option, err = driverOption(driverAPI, "", "")
	if err != nil || option == nil {
		t.Fatalf("api option = %v, %v", option, err)
	}
	cases := []struct {
		name    string
		driver  string
		command string
		want    string
	}{
		{"acp needs a command", driverACP, "   ", "driver acp: --driver-command is required"},
		{"unknown drivers are rejected", "bogus", "", `driver "bogus": unknown; use agy, acp or api`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := driverOption(tc.driver, tc.command, ""); err == nil || err.Error() != tc.want {
				t.Fatalf("driverOption(%q) err = %v, want %q", tc.driver, err, tc.want)
			}
		})
	}
}
