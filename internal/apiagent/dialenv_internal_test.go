package apiagent

import (
	"os"
	"reflect"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/acp"
)

func TestDialEnvUsesBaseAndAppendsServerEnv(t *testing.T) {
	base := []string{"PATH=/bin", "TMPDIR=/scratch"}
	got := dialEnv(base, []acp.EnvVar{{Name: "TMPDIR", Value: "/server"}, {Name: "EXTRA", Value: "1"}})
	want := []string{"PATH=/bin", "TMPDIR=/scratch", "TMPDIR=/server", "EXTRA=1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("env = %v, want %v", got, want)
	}
	if !reflect.DeepEqual(base, []string{"PATH=/bin", "TMPDIR=/scratch"}) {
		t.Fatalf("base env was mutated: %v", base)
	}
}

func TestDialEnvFallsBackToProcessEnvironment(t *testing.T) {
	got := dialEnv(nil, []acp.EnvVar{{Name: "EXTRA", Value: "1"}})
	want := append(os.Environ(), "EXTRA=1")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("env = %v, want %v", got, want)
	}
}
