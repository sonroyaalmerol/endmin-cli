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

scenario_model_list() {
	scenario=model-list
	expect 'Type a message'
	send '/model'
	if ! wait_for '→ /model'; then
		fail "typing /model did not open the completion popup"
	fi
	send Enter
	if ! wait_for 'no models — /login a provider or edit /stage-models|loading models…|Model Name:'; then
		fail "the model selector showed no rows, loading or empty message"
	fi
	snap model-list
	if ! capture | grep -Fq 'Ctrl+S to set as default'; then
		fail "the model selector lost its ctrl+s hint"
	fi
	send Escape
	if ! wait_for_gone 'Ctrl\+S to set as default'; then
		fail "esc did not close the model selector"
	fi
}

scenario_settings_cycle() {
	scenario=settings-cycle
	expect 'Type a message'
	send '/settings'
	send Enter
	expect 'type to search'
	send 'log'
	if ! wait_for '^> log$'; then
		fail "the settings search field did not take the query"
	fi
	if ! capture | grep -Eq 'log\.level +info'; then
		fail "log.level did not start at info"
	fi
	snap settings-before
	send Enter
	if ! wait_for 'log\.level +warn'; then
		fail "enter did not cycle log.level to warn"
	fi
	if ! capture | grep -Fq 'type to search'; then
		fail "the settings list closed after cycling a value"
	fi
	snap settings-cycle
	send Escape
	if ! wait_for_gone '^Settings$'; then
		fail "esc did not close the settings list"
	fi
}

scenario_settings_invalid() {
	scenario=settings-invalid
	expect 'Type a message'
	send '/settings'
	send Enter
	expect 'type to search'
	send 'default.model'
	if ! wait_for '^> default\.model$'; then
		fail "the settings search field did not take the query"
	fi
	send Enter
	if ! wait_for 'empty resets'; then
		fail "the default.model ask did not open with its hint"
	fi
	send C-u
	send 'foo'
	send Enter
	if ! wait_for 'must be provider/id'; then
		fail "the invalid default.model did not show a validation error"
	fi
	snap settings-invalid
	if capture | grep -Fq 'Type a message'; then
		fail "the ask kept the editor placeholder"
	fi
	if ! capture | grep -Fxq 'foo'; then
		fail "the ask lost the invalid text"
	fi
	send Escape
	if ! wait_for 'type to search'; then
		fail "esc did not return to the settings list"
	fi
	send Escape
	if ! wait_for_gone '^Settings$'; then
		fail "esc did not close the settings list"
	fi
}

scenario_settings_override() {
	scenario=settings-override
	expect 'Type a message'
	send '/settings'
	send Enter
	expect 'type to search'
	send 'driver'
	if ! wait_for '^> driver$'; then
		fail "the settings search field did not take the driver query"
	fi
	send Enter
	if ! wait_for 'driver is set by --driver for this process'; then
		fail "the override warning was not shown for the --driver flag"
	fi
	snap settings-override
	send Escape
	if ! wait_for_gone '^Settings$'; then
		fail "esc did not close the settings list after the override warning"
	fi
}

scenario_scoped_models() {
	scenario=scoped-models
	expect 'Type a message'
	send '/scoped-models'
	send Enter
	if ! wait_for 'Model Configuration'; then
		fail "the scoped models selector did not open"
	fi
	if ! wait_for 'Session-only\. Ctrl\+S to save to settings\.'; then
		fail "the scoped models subtitle is missing"
	fi
	if ! wait_for 'all enabled|of [0-9]+ enabled'; then
		fail "the scoped models status is missing"
	fi
	if ! capture | grep -Eq 'no models — /login a provider or edit /stage-models|\[.*\]'; then
		fail "the scoped models list showed neither rows nor the empty message"
	fi
	snap scoped-models
	send Escape
	if ! wait_for_gone 'Model Configuration'; then
		fail "esc did not close the scoped models selector"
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

scenario_login() {
	scenario=login
	expect 'Type a message'
	send '/login'
	send Enter
	if wait_for 'Use an API key'; then
		send Down
		send Enter
	fi
	if ! wait_for 'type to search'; then
		fail "the login provider list has no search field"
	fi
	if ! wait_for 'not configured|✓ stored|✓ env|✓ file|paste a token'; then
		fail "the login provider list has no status column"
	fi
	if ! capture | grep -Eq '\[[a-z]+\]'; then
		fail "the login provider list has no provider tags"
	fi
	snap login
	send Escape
	if ! wait_for_gone '^Login$'; then
		fail "esc did not close the login selector"
	fi
}

scenario_providers() {
	scenario=providers
	expect 'Type a message'
	send '/providers'
	send Enter
	if ! wait_for '^Providers$'; then
		fail "the providers block did not print"
	fi
	if ! wait_for 'antigravity'; then
		fail "the providers block lost the antigravity row"
	fi
	if ! wait_for '^  driver'; then
		fail "the providers block lost the driver row"
	fi
	if capture | grep -Fq 'companion:'; then
		fail "the providers block kept the companion line"
	fi
	snap providers
	expect_row 39 'endmin-agent'
}

scenario_stage_models() {
	scenario=stage-models
	expect 'Type a message'
	send '/stage-models'
	send Enter
	if ! wait_for '\[stage\]'; then
		fail "the stage list has no kind tags"
	fi
	if ! wait_for 'inherits primary|uses session model|→'; then
		fail "the stage list has no effective chains"
	fi
	snap stage-models
	send Escape
	if ! wait_for_gone '^Stage models$'; then
		fail "esc did not close the stage list"
	fi
	send '/stage-models'
	send Enter
	expect '^Stage models$'
	send Down
	send Down
	send Down
	send Down
	send Enter
	if ! wait_for '^role primary$'; then
		fail "the primary slot menu did not open"
	fi
	send Enter
	if ! wait_for 'custom…'; then
		fail "the add picker has no custom row"
	fi
	send 'custom'
	send Enter
	if ! wait_for 'model provider/id'; then
		fail "the custom model prompt did not open"
	fi
	send 'demo/one'
	send Enter
	if ! wait_for '^role primary$'; then
		fail "the slot menu did not reopen after adding a model"
	fi
	send Escape
	if ! wait_for_gone '^role primary$'; then
		fail "esc did not close the slot menu"
	fi
	send '/stage-models'
	send Enter
	if ! wait_for 'inherits primary: demo/one'; then
		fail "stages did not inherit the primary chain"
	fi
	snap stage-models-inherited
	send Escape
	if ! wait_for_gone '^Stage models$'; then
		fail "esc did not close the reopened stage list"
	fi
}

scenario_hotkeys() {
	scenario=hotkeys
	expect 'Type a message'
	send '/hotkeys'
	send Enter
	if ! wait_for '^Hotkeys$'; then
		fail "the hotkeys table did not print"
	fi
	if ! wait_for 'ctrl\+o'; then
		fail "the hotkeys table lost ctrl+o"
	fi
	if ! wait_for '/model'; then
		fail "the hotkeys table lost the command rows"
	fi
	snap hotkeys
	expect_row 39 'endmin-agent'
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
	model-list) scenario_model_list ;;
	settings-cycle) scenario_settings_cycle ;;
	settings-invalid) scenario_settings_invalid ;;
	settings-override) scenario_settings_override ;;
	scoped-models) scenario_scoped_models ;;
	login) scenario_login ;;
	providers) scenario_providers ;;
	stage-models) scenario_stage_models ;;
	hotkeys) scenario_hotkeys ;;
	completion-esc) scenario_completion_esc ;;
	many) scenario_many ;;
	quit) scenario_quit ;;
	*)
		echo "tui-smoke: unknown scenario: $1 (try all, startup, completion, model-enter, model-list, settings-cycle, settings-invalid, settings-override, scoped-models, login, providers, stage-models, hotkeys, completion-esc, many or quit)" >&2
		exit 2
		;;
	esac
}

if [[ "$scenarios" == "all" ]]; then
	set -- startup completion model-enter model-list settings-cycle settings-invalid settings-override scoped-models login providers stage-models hotkeys completion-esc many quit
else
	set -- $scenarios
fi

for name in "$@"; do
	run_scenario "$name"
done

echo "tui-smoke: captures in $out"
