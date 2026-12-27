package toolloop

import (
	"encoding/json"
	"slices"
	"strings"
)

const (
	pytestProgram   = "pytest"
	ruffAddNoqaFlag = "--add-noqa"
)

func CommandSucceeded(text string) bool {
	if NoTestRan(text) {
		return false
	}
	last := ""
	for line := range strings.SplitSeq(text, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			last = trimmed
		}
	}
	return last == exitCodePrefix+"0"
}

var (
	nativeCheckPrograms    = []string{pytestProgram, "vitest", "jest", "tsc", "eslint", "mypy"}
	nativeCheckSubcommands = map[string][]string{
		"go":            {"test", "build", "vet"},
		"golangci-lint": {"run"},
		"cargo":         {"test", "build", "check", "clippy"},
		"make":          {"test", "build", "lint", "check"},
		"task":          {"test", "build", "lint", "check"},
		"dotnet":        {"test", "build"},
		"mvn":           {"test", "build", "check", "verify"},
		"gradle":        {"test", "build", "check", "verify"},
		"./gradlew":     {"test", "build", "check", "verify"},
		"mix":           {"test", "compile"},
		"zig":           {"build", "test"},
	}
	nativeCheckScriptRunners = []string{"npm", "pnpm", "yarn", "bun"}
	nativeCheckScriptNames   = []string{"build", "test", "lint", "typecheck", "check"}
	nativeCheckRewriteFlags  = []string{"--fix", "-fix", "--fix-only", "--update", "-update", "-u", "--updateSnapshot", "--snapshot-update"}
	nativeCheckInfoFlags     = []string{"-h", "--help", "-help", "-V", "--version", "-version", "--collect-only", "--co", "--list", "--listTests", "--showConfig", "--print-config", "--dry-run", "--just-print", "--fixtures", "--markers", "--setup-plan", "-list"}
)

func informationalArgs(args []string) bool {
	for _, arg := range args {
		if slices.Contains(nativeCheckInfoFlags, arg) || strings.HasPrefix(arg, "-list=") || strings.HasPrefix(arg, "--list=") {
			return true
		}
	}
	return false
}

func rewritesSources(args []string) bool {
	return slices.ContainsFunc(args, func(arg string) bool {
		flag, value, _ := strings.Cut(arg, "=")
		return flag == ruffAddNoqaFlag || value != "false" && slices.Contains(nativeCheckRewriteFlags, flag)
	})
}

func NativeCheck(argsJSON string) bool {
	var input struct{ Argv []string }
	if json.Unmarshal([]byte(argsJSON), &input) != nil {
		return false
	}
	argv := input.Argv
	if len(argv) == 0 {
		return false
	}
	name, args := argv[0], argv[1:]
	if informationalArgs(args) || rewritesSources(args) {
		return false
	}
	if slices.Contains(nativeCheckPrograms, name) {
		return true
	}
	switch name {
	case "python", "python3":
		return len(args) >= 2 && args[0] == "-m" && args[1] == pytestProgram
	case "ruff":
		return ruffCheck(args)
	case "uv":
		if len(args) < 2 || args[0] != "run" {
			return false
		}
		if args[1] == "ruff" {
			return ruffCheck(args[2:])
		}
		return slices.Contains([]string{pytestProgram, "mypy"}, args[1])
	}
	if slices.Contains(nativeCheckScriptRunners, name) {
		return isScriptCheck(args)
	}
	return len(args) > 0 && slices.Contains(nativeCheckSubcommands[name], args[0])
}

func ruffCheck(args []string) bool {
	return len(args) > 0 && args[0] == "check"
}

func isScriptCheck(args []string) bool {
	if len(args) == 0 {
		return false
	}
	if args[0] == "test" {
		return true
	}
	return args[0] == "run" && len(args) >= 2 && slices.Contains(nativeCheckScriptNames, args[1])
}
