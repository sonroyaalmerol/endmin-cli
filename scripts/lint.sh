#!/bin/sh
set -eu

cd "$(dirname "$0")/.."

go vet ./...
go test -count=1 -run 'TestRulesAreEnforced|TestCheckerCatchesFixture' ./internal/lint

if command -v staticcheck >/dev/null 2>&1; then
	staticcheck ./...
fi

if command -v errcheck >/dev/null 2>&1; then
	errcheck ./...
fi
