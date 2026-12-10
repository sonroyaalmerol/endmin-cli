#!/bin/sh
set -eu

cd "$(dirname "$0")/.."

if git grep -n -e 'context\.TODO(' -e '<-time\.After(' -- '*.go' ':(exclude)**/testdata/**'; then
	echo "forbidden pattern: context.TODO or <-time.After outside testdata" >&2
	exit 1
fi

forbidden_dep='snry-ai'"-"logic
if git grep -n -e "$forbidden_dep"; then
	echo "forbidden dependency: $forbidden_dep" >&2
	exit 1
fi

if git grep -nE 'exec\.Command(Context)?\([^)]*"pi"' -- '*.go'; then
	echo "forbidden pattern: pi execution" >&2
	exit 1
fi

if git grep -n -e '"pi"' -- '*.go'; then
	echo "forbidden pattern: pi binary reference" >&2
	exit 1
fi

deps=$(go list -deps -f '{{if not .Standard}}{{.ImportPath}}{{end}}' ./... |
	grep -v '^github.com/sonroyaalmerol/endmin-cli' | grep -v '^$' || true)
if [ -n "$deps" ]; then
	printf 'forbidden dependencies outside the module:\n%s\n' "$deps" >&2
	exit 1
fi

pipeline=$(go list -deps -f '{{if not .Standard}}{{.ImportPath}}{{end}}' ./internal/endmin/pipeline |
	grep -v '^$' | grep -v '^github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline$' || true)
if [ -n "$pipeline" ]; then
	printf 'forbidden dependencies in internal/endmin/pipeline:\n%s\n' "$pipeline" >&2
	exit 1
fi

go vet ./...
go test -count=1 -tags acpcheck ./...
go test -count=1 -run 'TestRulesAreEnforced|TestCheckerCatchesFixture' ./internal/lint

if command -v staticcheck >/dev/null 2>&1; then
	staticcheck ./...
fi

if command -v errcheck >/dev/null 2>&1; then
	errcheck ./...
fi
