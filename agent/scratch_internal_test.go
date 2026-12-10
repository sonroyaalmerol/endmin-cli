package agent

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestScratchEnvReplacesTempVariables(t *testing.T) {
	env := scratchEnv([]string{"PATH=/bin", "TMPDIR=/old", "TMP=/old-tmp", "OTHER=1"}, "/scratch")
	want := []string{"PATH=/bin", "OTHER=1", "TMPDIR=/scratch", "TMP=/scratch", "TEMP=/scratch"}
	if !reflect.DeepEqual(env, want) {
		t.Fatalf("env = %v, want %v", env, want)
	}
}

func TestScratchEnvStartsFromProcessEnvironment(t *testing.T) {
	env := scratchEnv(nil, "/scratch")
	counts := map[string]int{}
	for _, entry := range env {
		key := entry
		if index := strings.IndexByte(entry, '='); index >= 0 {
			key = entry[:index]
		}
		counts[key]++
	}
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		if counts[key] != 1 {
			t.Fatalf("%s appears %d times in %v", key, counts[key], env)
		}
	}
	if len(os.Environ()) > 0 && counts["PATH"] == 0 {
		t.Fatal("the process environment was dropped")
	}
}
