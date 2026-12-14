package main

import (
	"flag"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
)

// serveFlags is the flag set --driver plumbing used to live on, minus the paths
// that need a running process. Parsing through it proves the removed flags are
// gone and the model/ACP flags still parse.
func serveFlags(t *testing.T, args []string) (*flag.FlagSet, *string, *string, *stringList, error) {
	t.Helper()
	flags := flag.NewFlagSet("endmin-cli", flag.ContinueOnError)
	flags.SetOutput(nil)
	model := flags.String("model", "", "default model as <provider>/<id>")
	acpCommand := flags.String("acp-command", "", "register an ephemeral acp provider")
	var acpArgs stringList
	flags.Var(&acpArgs, "acp-arg", "argument for --acp-command, repeatable")
	return flags, model, acpCommand, &acpArgs, flags.Parse(args)
}

func TestModelFlagIsNormalized(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{name: "no model", want: ""},
		{name: "a bare id names an antigravity model", args: []string{"--model", "gemini-3-pro"}, want: "antigravity/gemini-3-pro"},
		{name: "a provider key is preserved", args: []string{"--model", "zai/glm-5.4"}, want: "zai/glm-5.4"},
		{name: "a nested id is preserved", args: []string{"--model", "acp/agent/fast"}, want: "acp/agent/fast"},
		{name: "surrounding space is trimmed", args: []string{"--model", "  gemini-3-pro  "}, want: "antigravity/gemini-3-pro"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, model, _, _, err := serveFlags(t, tc.args)
			if err != nil {
				t.Fatalf("parse %v: %v", tc.args, err)
			}
			if got := modelconfig.NormalizeModelKey(*model); got != tc.want {
				t.Fatalf("NormalizeModelKey(%q) = %q, want %q", *model, got, tc.want)
			}
		})
	}
}

func TestACPFlagsBuildAnEphemeralProvider(t *testing.T) {
	_, model, acpCommand, acpArgs, err := serveFlags(t, []string{"--acp-command", " npx other-agent --stdio ", "--acp-arg", "--verbose", "--acp-arg", "--profile=fast"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if strings.TrimSpace(*model) != "" {
		t.Fatalf("model = %q, want the acp default", *model)
	}
	option, err := acpOption(*acpCommand, *acpArgs)
	if err != nil || option == nil {
		t.Fatalf("acpOption = %v, %v", option, err)
	}
	if defaultModelKey() != "acp/default" {
		t.Fatalf("defaultModelKey() = %q, want acp/default", defaultModelKey())
	}
}

func TestACPProviderSplitsTheCommand(t *testing.T) {
	// The command is split like a shell word list, and the repeatable args are
	// appended after the ones written in the command itself.
	provider, err := acpProvider(" other-agent --stdio ", []string{"--verbose", "--profile=fast"})
	if err != nil {
		t.Fatalf("acpProvider: %v", err)
	}
	if provider.Kind != modelconfig.ProviderKindACP {
		t.Fatalf("kind = %q, want %q", provider.Kind, modelconfig.ProviderKindACP)
	}
	if provider.Command != "other-agent" {
		t.Fatalf("command = %q, want other-agent", provider.Command)
	}
	if want := []string{"--stdio", "--verbose", "--profile=fast"}; !slices.Equal(provider.Args, want) {
		t.Fatalf("args = %v, want %v", provider.Args, want)
	}
	// The caller's slice is never aliased, so a later --acp-arg cannot rewrite
	// an already registered provider.
	args := []string{"--verbose"}
	provider, err = acpProvider("other-agent", args)
	if err != nil {
		t.Fatalf("acpProvider: %v", err)
	}
	args[0] = "--quiet"
	if want := []string{"--verbose"}; !slices.Equal(provider.Args, want) {
		t.Fatalf("acpProvider aliased the caller args: %v", provider.Args)
	}
}

func TestACPOptionNeedsACommand(t *testing.T) {
	for _, command := range []string{"", "   "} {
		if _, err := acpOption(command, nil); err == nil || err.Error() != "--acp-command is required when registering an acp provider" {
			t.Fatalf("acpOption(%q) err = %v", command, err)
		}
	}
}

func TestDriverFlagsAreGone(t *testing.T) {
	for _, removed := range []string{"driver", "driver-command", "driver-arg", "companion"} {
		t.Run(removed, func(t *testing.T) {
			_, _, _, _, err := serveFlags(t, []string{"--" + removed, "agy"})
			if err == nil {
				t.Fatalf("--%s is still accepted", removed)
			}
			if !strings.Contains(err.Error(), "flag provided but not defined") {
				t.Fatalf("--%s err = %v", removed, err)
			}
		})
	}
}
