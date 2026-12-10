#!/bin/sh
set -eu

cd "$(dirname "$0")/.."

if git grep -n -e 'context\.TODO(' -e '<-time\.After(' -- '*.go' ':(exclude)**/testdata/**'; then
	echo "forbidden pattern: context.TODO or <-time.After outside testdata" >&2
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
