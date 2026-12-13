#!/usr/bin/env bash
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
session=endmin-smoke
out=${SMOKE_OUT:-$(mktemp -d)}
dir=$(mktemp -d)
scenarios=${1:-all}
lenient=${SMOKE_LENIENT:-}
mkdir -p "$out"

cleanup() {
	tmux kill-session -t "$session" >/dev/null 2>&1 || true
}
trap cleanup EXIT

if ! command -v tmux >/dev/null 2>&1; then
	echo "tui-smoke: blocked on tooling: tmux is not installed" >&2
	exit 2
fi

(cd "$repo" && go build -o /tmp/endmin ./cmd/endmin-cli)

tmux new-session -d -s "$session" -x 120 -y 40 "ENDMIN_DIR=$dir /tmp/endmin --tui --driver api --cwd $repo"

capture() {
	tmux capture-pane -p -t "$session"
}

send() {
	tmux send-keys -t "$session" "$@"
}

snap() {
	tmux capture-pane -p -t "$session" >"$out/$1.txt"
	cat "$out/$1.txt"
}

wait_for() {
	local pattern=$1
	local timeout=${2:-5}
	local deadline=$((SECONDS + timeout))
	while ((SECONDS < deadline)); do
		if capture | grep -Eq "$pattern"; then
			return 0
		fi
		sleep 0.2
	done
	return 1
}

fail() {
	local message=$1
	echo "tui-smoke: $message" >&2
	snap "$scenario-failure" >&2
	if [[ -n "$lenient" ]]; then
		echo "tui-smoke: lenient mode, continuing after failure: $message" >&2
		return 0
	fi
	exit 1
}

expect() {
	local pattern=$1
	if ! wait_for "$pattern"; then
		fail "expected pattern not found: $pattern"
	fi
}

expect_row() {
	local row=$1
	local pattern=$2
	local line
	line=$(capture | sed -n "${row}p")
	if ! grep -Eq "$pattern" <<<"$line"; then
		fail "row $row did not match $pattern: $line"
	fi
}

wait_for_gone() {
	local pattern=$1
	local timeout=${2:-5}
	local deadline=$((SECONDS + timeout))
	while ((SECONDS < deadline)); do
		if ! capture | grep -Eq "$pattern"; then
			return 0
		fi
		sleep 0.2
	done
	return 1
}

wait_session_gone() {
	local timeout=${1:-5}
	local deadline=$((SECONDS + timeout))
	while ((SECONDS < deadline)); do
		if ! tmux has-session -t "$session" >/dev/null 2>&1; then
			return 0
		fi
		sleep 0.2
	done
	return 1
}

scenario_startup() {
	scenario=startup
	expect 'ctrl\+o tools'
	snap startup
	expect_row 1 '^endmin'
	expect_row 3 '^driver api'
	expect_row 39 'endmin-agent'
	expect_row 40 'no model|0%'
}

scenario_many() {
	scenario=many
	expect 'Type a message'
	for _ in $(seq 1 8); do
		send '/hotkeys'
		send Enter
	done
	if ! wait_for_gone '^endmin dev' 10; then
		fail "the header did not scroll away after many printed lines"
	fi
	snap many
	expect_row 39 'endmin-agent'
	expect_row 40 'no model|0%'
}

scenario_completion() {
	scenario=completion
	expect 'Type a message'
	send '/mo'
	if ! wait_for 'choose the model'; then
		fail "the /mo completion popup did not show its description"
	fi
	if ! wait_for_gone 'choose the thinking effort'; then
		fail "the /mo completion popup did not filter the command list"
	fi
	snap completion
	if ! capture | grep -Fq '→ /model'; then
		fail "the /mo popup did not highlight /model"
	fi
	send Escape
	if ! wait_for_gone 'choose the model'; then
		fail "esc did not close the completion popup"
	fi
	send C-c
	if ! wait_for 'Type a message'; then
		fail "ctrl+c did not clear the editor"
	fi
}

scenario_model_enter() {
	scenario=model-enter
	expect 'Type a message'
	send '/model'
	if ! wait_for '→ /model'; then
		fail "typing /model did not open the completion popup"
	fi
	send Enter
	expect '^Model$'
	snap model-enter
	send Escape
	if ! wait_for_gone '^Model$'; then
		fail "esc did not close the model selector"
	fi
}

scenario_completion_esc() {
	scenario=completion-esc
	expect 'Type a message'
	send '/mo'
	if ! wait_for 'choose the model'; then
		fail "the completion popup did not open"
	fi
	if ! wait_for_gone 'choose the thinking effort'; then
		fail "the completion popup did not filter the command list"
	fi
	snap completion-esc-popup
	send Escape
	if ! wait_for_gone '→ /model'; then
		fail "esc did not close the completion popup"
	fi
	snap completion-esc
	if ! capture | grep -Fxq '/mo'; then
		fail "esc lost the typed text"
	fi
	send 'd'
	if ! wait_for '→ /model'; then
		fail "the next keystroke did not reopen the completion popup for /mod"
	fi
	if ! capture | grep -Fxq '/mod'; then
		fail "the reopened popup changed the editor text"
	fi
	if ! capture | grep -Fq 'choose the model'; then
		fail "the reopened popup did not describe /model"
	fi
	snap completion-esc-reopen
	send Escape
	if ! wait_for_gone '→ /model'; then
		fail "esc did not close the reopened completion popup"
	fi
	send C-c
	if ! wait_for 'Type a message'; then
		fail "ctrl+c did not clear the editor after the completion popup"
	fi
}

scenario_quit() {
	scenario=quit
	expect 'Type a message'
	send C-c
	expect 'press ctrl\+c again to exit'
	send C-c
	if ! wait_session_gone; then
		fail "the endmin session did not exit on ctrl+c twice"
	fi
}

run_scenario() {
	case "$1" in
	startup) scenario_startup ;;
	completion) scenario_completion ;;
	model-enter) scenario_model_enter ;;
	completion-esc) scenario_completion_esc ;;
	many) scenario_many ;;
	quit) scenario_quit ;;
	*)
		echo "tui-smoke: unknown scenario: $1 (try all, startup, completion, model-enter, completion-esc, many or quit)" >&2
		exit 2
		;;
	esac
}

if [[ "$scenarios" == "all" ]]; then
	set -- startup completion model-enter completion-esc many quit
else
	set -- $scenarios
fi

for name in "$@"; do
	run_scenario "$name"
done

echo "tui-smoke: captures in $out"
