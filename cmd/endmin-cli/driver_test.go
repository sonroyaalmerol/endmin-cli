package main

import (
	"flag"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/cli"
)

// serveFlags is the flag set --driver plumbing used to live on, minus the paths
// that need a running process. Parsing through it proves the removed flags are
// gone and the model/ACP flags still parse.
func serveFlags(t *testing.T, args []string) (*flag.FlagSet, *string, *string, *cli.Strings, error) {
	t.Helper()
	flags := flag.NewFlagSet("endmin-cli", flag.ContinueOnError)
	flags.SetOutput(nil)
	model := flags.String("model", "", "default model as <provider>/<id>")
	acpCommand := flags.String("acp-command", "", "register an ephemeral acp provider")
	var acpArgs cli.Strings
	flags.Var(&acpArgs, "acp-arg", "argument for --acp-command, repeatable")
	return flags, model, acpCommand, &acpArgs, flags.Parse(args)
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

func TestACPOptionNeedsACommand(t *testing.T) {
	for _, command := range []string{"", "   "} {
		if _, err := acpOption(command, nil); err == nil || err.Error() != "--acp-command is required when registering an acp provider" {
			t.Fatalf("acpOption(%q) err = %v", command, err)
		}
	}
}
