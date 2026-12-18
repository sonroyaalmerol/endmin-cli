#!/usr/bin/env bash
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
SMOKE_SIZES=${SMOKE_SIZES:-"120x40 60x30 40x20"}
MOBILE_SCENARIOS=${MOBILE_SCENARIOS:-"startup completion model-list hotkeys quit stream busy tools long-output expand gap click thinking-toggle interrupt banner"}
first_size=${SMOKE_SIZES%% *}
W=${first_size%x*}
H=${first_size#*x}
default_session=endmin-smoke-${W}x${H}
session=$default_session
out=${SMOKE_OUT:-$(mktemp -d)}
dir=$(mktemp -d)
scenarios=${1:-all}
sessions=()
daemons=()
bin=$dir/bin
mkdir -p "$out" "$dir/default" "$dir/bin"

set_size() {
	local size=$1
	W=${size%x*}
	H=${size#*x}
	default_session="endmin-smoke-${W}x${H}"
}

stop_default() {
	tmux kill-session -t "$default_session" >/dev/null 2>&1 || true
}

cleanup() {
	local name
	for name in "${sessions[@]}"; do
		tmux kill-session -t "$name" >/dev/null 2>&1 || true
	done
	tmux kill-session -t "$default_session" >/dev/null 2>&1 || true
	for name in "${daemons[@]}"; do
		"$bin/endmin" daemon stop --agent-dir "$name" >/dev/null 2>&1 || true
	done
	rm -rf "$dir"
}
trap cleanup EXIT

if ! command -v tmux >/dev/null 2>&1; then
	echo "tui-smoke: blocked on tooling: tmux is not installed" >&2
	exit 2
fi

(cd "$repo" && go build -o "$bin/endmin" ./cmd/endmin-cli && go build -o "$bin/fakeacp" ./internal/ui/tui/testdata/fakeacp)
"$bin/fakeacp" --emit-script "$dir/fake-script.jsonl"
"$bin/fakeacp" --emit-script "$dir/fake-expand-script.jsonl" expand
"$bin/fakeacp" --emit-script "$dir/fake-think-script.jsonl" think
"$bin/fakeacp" --emit-script "$dir/fake-idle-script.jsonl" idle
printf '%s\n' '{"roles":{"primary":["antigravity/gemini-4-neon-high"]}}' >"$dir/stage-models.json"

# start_daemon runs a daemon of its own for an agent directory, with the fake
# agent as agy. What follows the directory are variables for the fake agent.
start_daemon() {
	local agent=$1
	shift
	mkdir -p "$agent/home"
	[[ -f $agent/setup.json ]] || echo '{"seen":true}' >"$agent/setup.json"
	"$bin/endmin" daemon stop --agent-dir "$agent" >/dev/null 2>&1 || true
	env HOME="$agent/home" PATH="$bin:/usr/bin:/bin" "$@" "$bin/endmin" daemon --agent-dir "$agent" --agy "$bin/fakeacp" --no-web >"$agent/daemon.out" 2>&1 &
	daemons+=("$agent")
	local deadline=$((SECONDS + 10))
	until "$bin/endmin" daemon status --agent-dir "$agent" >/dev/null 2>&1; do
		if ((SECONDS >= deadline)); then
			echo "tui-smoke: the daemon did not start" >&2
			cat "$agent/daemon.out" >&2
			exit 1
		fi
		sleep 0.1
	done
}

# open_tui opens the terminal UI in the current session on the daemon of an
# agent directory, with further flags.
open_tui() {
	local agent=$1
	shift
	tmux new-session -d -s "$session" -x "$W" -y "$H" "HOME=$agent/home $bin/endmin --tui --agent-dir $agent --cwd $repo $*"
	sessions+=("$session")
}

ensure_default() {
	session=$default_session
	if tmux has-session -t "$session" >/dev/null 2>&1; then
		return
	fi
	start_daemon "$dir/default"
	open_tui "$dir/default"
}

capture() {
	tmux capture-pane -p -t "$session"
}

send() {
	tmux send-keys -t "$session" "$@"
}

snap() {
	tmux capture-pane -p -t "$session" >"$out/$1-${W}x${H}.txt"
	cat "$out/$1-${W}x${H}.txt"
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

expect_scrolled() {
	local pattern=$1
	local pages=${2:-8}
	local page
	for ((page = 0; page < pages; page++)); do
		if capture | grep -Eq "$pattern"; then
			return 0
		fi
		send PPage
		sleep 0.2
	done
	return 1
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

start_fake() {
	local name=$1
	local models=${2:-}
	local fail_first=${3:-}
	local script=${4:-$dir/fake-script.jsonl}
	scenario=$name
	session="endmin-$name-${W}x${H}"
	tmux kill-session -t "$session" >/dev/null 2>&1 || true
	run_dir=$dir/$name-$W
	mkdir -p "$run_dir"
	if [[ -n "$models" ]]; then
		"$bin/endmin" config models import --agent-dir "$run_dir" "$models" >/dev/null
	fi
	start_daemon "$run_dir" FAKEACP_SCRIPT="$script" FAKEACP_TRACE="$run_dir/trace.log" FAKEACP_FAIL_FIRST="$fail_first"
	open_tui "$run_dir" --model gemini-4-neon-medium
}

stop_fake() {
	tmux kill-session -t "$session" >/dev/null 2>&1 || true
	"$bin/endmin" daemon stop --agent-dir "$run_dir" >/dev/null 2>&1 || true
}

ask() {
	send 'demo'
	sleep 0.2
	send Enter
}

check_width() {
	local all
	all=$(capture)
	if ! printf '%s\n' "$all" | LC_ALL=C.UTF-8 awk -v w="$W" 'length($0) > w { exit 1 }'; then
		fail "a captured line is wider than $W columns"
	fi
}

check_height() {
	local cap rows
	cap=$(capture)
	rows=$(printf '%s\n' "$cap" | wc -l)
	if [[ "$rows" -gt "$H" ]]; then
		fail "the frame is $rows rows, want at most $H"
	fi
}

frame_glyph() {
	capture | grep -m1 'Working…' | grep -o '[⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏]' | head -1
}

check_bottom() {
	local cap rows editor_row next_row
	cap=$(capture)
	rows=$(printf '%s\n' "$cap" | wc -l)
	if [[ "$rows" -ne "$H" ]]; then
		fail "the frame is $rows rows, want $H"
	fi
	editor_row=$(printf '%s\n' "$cap" | grep -n 'Say what you want done' | tail -1 | cut -d: -f1)
	if [[ -z "$editor_row" ]]; then
		fail "the editor is not on screen"
	fi
	next_row=$((editor_row + 1))
	if ! printf '%s\n' "$cap" | sed -n "${next_row}p" | grep -Eq '^─+$'; then
		fail "the plain rule is not directly below the editor"
	fi
	if ! printf '%s\n' "$cap" | tail -n 3 | grep -Eq 'Endmin run-|endmin-agent|0%'; then
		fail "the footer is not on the last rows"
	fi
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

expect_footer_cwd() {
	if [[ "$H" -lt 24 ]]; then
		expect_row "$H" 'endmin-agent'
	else
		expect_row $((H - 1)) 'endmin-agent'
	fi
}

scenario_startup() {
	scenario=startup
	expect '/ for commands'
	snap startup
	expect_row 1 '^ ?endmin'
	expect_footer_cwd
	expect_row "$H" 'no model|0%'
	check_width
	check_height
}

scenario_many() {
	scenario=many
	expect 'Say what you want done'
	for _ in $(seq 1 8); do
		send '/hotkeys'
		send Enter
	done
	if ! wait_for_gone ' ?endmin dev' 10; then
		fail "the header did not scroll away after many printed lines"
	fi
	snap many
	expect_footer_cwd
	expect_row "$H" 'no model|0%'
}

scenario_completion() {
	scenario=completion
	expect 'Say what you want done'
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
	if ! wait_for 'Say what you want done'; then
		fail "ctrl+c did not clear the editor"
	fi
}

scenario_model_enter() {
	scenario=model-enter
	expect 'Say what you want done'
	send '/model'
	if ! wait_for '→ /model'; then
		fail "typing /model did not open the completion popup"
	fi
	send Enter
	expect '^ ?Model'
	snap model-enter
	send Escape
	if ! wait_for_gone '^ ?Model'; then
		fail "esc did not close the model selector"
	fi
}

scenario_model_list() {
	scenario=model-list
	expect 'Say what you want done'
	send '/model'
	if ! wait_for '→ /model'; then
		fail "typing /model did not open the completion popup"
	fi
	send Enter
	if ! wait_for '^ ?Model' 10; then
		fail "the model selector did not open"
	fi
	if ! wait_for '→ |no models|loading models|Model Name:' 10; then
		fail "the model selector showed no rows, loading or empty message"
	fi
	snap model-list
	if [[ "$W" -ge 60 ]] && ! capture | grep -Fq 'ctrl+s save as default'; then
		fail "the model selector lost its ctrl+s hint"
	fi
	send Escape
	if ! wait_for_gone '^ ?Model' 10; then
		fail "esc did not close the model selector"
	fi
}

scenario_settings_cycle() {
	scenario=settings-cycle
	expect 'Say what you want done'
	send '/settings'
	send Enter
	expect 'type to search'
	send 'log'
	if ! wait_for '^ ?> log'; then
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
	if ! wait_for_gone '^ ?Settings'; then
		fail "esc did not close the settings list"
	fi
}

scenario_settings_invalid() {
	scenario=settings-invalid
	expect 'Say what you want done'
	send '/settings'
	send Enter
	expect 'type to search'
	send 'default.effort'
	if ! wait_for '^ ?> default\.effort'; then
		fail "the settings search field did not take the query"
	fi
	send Enter
	if ! wait_for 'empty resets'; then
		fail "the default.effort ask did not open with its hint"
	fi
	send C-u
	send 'foo'
	send Enter
	if ! wait_for 'default\.effort must be one of'; then
		fail "the invalid default.effort did not show a validation error"
	fi
	snap settings-invalid
	if capture | grep -Fq 'Say what you want done'; then
		fail "the ask kept the editor placeholder"
	fi
	if ! capture | grep -Eq '^ foo$'; then
		fail "the ask lost the invalid text"
	fi
	send Escape
	if ! wait_for 'type to search'; then
		fail "esc did not return to the settings list"
	fi
	send Escape
	if ! wait_for_gone '^ ?Settings'; then
		fail "esc did not close the settings list"
	fi
}

scenario_scoped_models() {
	scenario=scoped-models
	expect 'Say what you want done'
	send '/scoped-models'
	send Enter
	if ! wait_for '^ ?Scoped models'; then
		fail "the scoped models list did not open"
	fi
	if ! wait_for '→ Primary'; then
		fail "the scoped models list does not start at the primary pool"
	fi
	if ! wait_for 'falls back to the session model|inherits primary|→'; then
		fail "the scoped models list has no effective chains"
	fi
	snap scoped-models
	send Enter
	if ! wait_for '^ ?Primary *$'; then
		fail "the primary role menu did not open"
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
	if ! wait_for '^ ?Primary *$'; then
		fail "the role menu did not reopen after adding a model"
	fi
	send Escape
	if ! wait_for_gone '^ ?Primary *$'; then
		fail "esc did not close the role menu"
	fi
	send '/scoped-models'
	send Enter
	if ! wait_for 'inherits primary: demo/one'; then
		fail "worker roles did not inherit the primary chain"
	fi
	snap scoped-models-inherited
	send Escape
	if ! wait_for_gone '^ ?Scoped models'; then
		fail "esc did not close the reopened scoped models list"
	fi
}

scenario_completion_esc() {
	scenario=completion-esc
	expect 'Say what you want done'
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
	if ! capture | grep -Eq '^ /mo$'; then
		fail "esc lost the typed text"
	fi
	send 'd'
	if ! wait_for '→ /model'; then
		fail "the next keystroke did not reopen the completion popup for /mod"
	fi
	if ! capture | grep -Eq '^ /mod$'; then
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
	if ! wait_for 'Say what you want done'; then
		fail "ctrl+c did not clear the editor after the completion popup"
	fi
}

scenario_login() {
	scenario=login
	expect 'Say what you want done'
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
	if ! wait_for_gone '^ ?Login'; then
		fail "esc did not close the login selector"
	fi
}

scenario_providers() {
	scenario=providers
	expect 'Say what you want done'
	send '/providers'
	send Enter
	if ! wait_for '^ ?Providers$'; then
		fail "the providers block did not print"
	fi
	if ! wait_for 'antigravity'; then
		fail "the providers block lost the antigravity row"
	fi
	if capture | grep -Fq 'companion:'; then
		fail "the providers block kept the companion line"
	fi
	snap providers
	expect_footer_cwd
}

scenario_hotkeys() {
	scenario=hotkeys
	expect 'Say what you want done'
	send '/hotkeys'
	send Enter
	if ! wait_for '/model' 10; then
		fail "the hotkeys block did not print"
	fi
	if ! expect_scrolled '^ ?Keys and commands'; then
		fail "the hotkeys title is not reachable by scrolling"
	fi
	expect 'ctrl\+o'
	snap hotkeys
	expect_footer_cwd
}

scenario_stream() {
	start_fake stream
	expect 'Say what you want done'
	ask
	if ! wait_for 'STREAM-ALPHA|quick brown fox' 25; then
		fail "the assistant text did not start streaming"
	fi
	snap stream-early
	if capture | grep -Fq 'STREAM-OMEGA'; then
		fail "the assistant text was already complete in the early capture"
	fi
	if ! wait_for 'STREAM-OMEGA' 25; then
		fail "the assistant text did not finish streaming"
	fi
	snap stream-late
	stop_fake
}

scenario_thinking() {
	start_fake thinking
	expect 'Say what you want done'
	ask
	if ! wait_for 'THINK-ALPHA' 25; then
		fail "the thought did not start streaming"
	fi
	snap thinking-early
	if capture | grep -Fq 'THINK-OMEGA'; then
		fail "the thought was already complete in the early capture"
	fi
	if ! wait_for 'THINK-OMEGA' 25; then
		fail "the thought did not finish streaming"
	fi
	snap thinking-full
	if capture | grep -Eq '^ ?\. THINK'; then
		fail "the thinking text started a line with a sentence fragment"
	fi
	if capture | grep -Eq 'deta[[:space:]]*$'; then
		fail "the thinking text broke a word across lines"
	fi
	send C-t
	if ! wait_for 'Thinking…' 10; then
		fail "ctrl+t did not collapse the live thought"
	fi
	if capture | grep -Fq 'THINK-OMEGA'; then
		fail "ctrl+t did not hide the live thought"
	fi
	snap thinking-hidden
	stop_fake
}

scenario_busy() {
	start_fake busy
	expect 'Say what you want done'
	ask
	expect 'Working… [0-9]+s'
	if ! wait_for 'Working… [0-9]+s · esc to interrupt' 25; then
		fail "the working rule did not attach to the run"
	fi
	snap busy-1
	first=$(frame_glyph)
	sleep 0.2
	snap busy-2
	second=$(frame_glyph)
	if [[ -z "$first" || -z "$second" || "$first" == "$second" ]]; then
		fail "the working spinner did not animate: $first vs $second"
	fi
	if [[ "$H" -ge 24 ]]; then
		if ! wait_for 'needs operator guidance' 30; then
			fail "the workflow did not halt"
		fi
		if capture | grep -Eq 'Working… [0-9]+s'; then
			fail "the working rule survived the turn"
		fi
	elif ! wait_for_gone 'Working… [0-9]+s' 30; then
		fail "the working rule survived the turn"
	fi
	check_bottom
	if [[ "$H" -lt 24 ]]; then
		expect_row "$H" 'gemini-4-neon-medium|endmin-agent|Endmin run-'
	else
		expect_row "$H" 'Endmin run-'
	fi
	snap busy-idle
	stop_fake
}

scenario_tools() {
	start_fake tools
	expect 'Say what you want done'
	ask
	if ! wait_for '[⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏] workflow_read' 20; then
		fail "the running tool header did not appear"
	fi
	if ! wait_for 'README.md' 10; then
		fail "the tool args line did not appear"
	fi
	snap tools-running
	if ! wait_for 'needs operator guidance' 40; then
		fail "the run did not come to rest"
	fi
	snap tools-done
	if ! expect_scrolled '● workflow_read\(missing.md\)' 12; then
		fail "the failed tool header is not reachable by scrolling"
	fi
	if ! expect_scrolled '● workflow_read\(README.md\)' 12; then
		fail "the completed tool header is not reachable by scrolling"
	fi
	scroll_tail
	if ! expect_scrolled 'i need you to check for bugs' 12; then
		fail "the completed tool body is not reachable by scrolling"
	fi
	all=$(capture)
	body_count=$(printf '%s\n' "$all" | grep -Fc 'i need you to check for bugs')
	if [[ "$body_count" -ne 1 ]]; then
		fail "the completed tool body appeared $body_count times, want 1"
	fi
	scroll_tail
	if ! expect_scrolled 'That file does not exist' 12; then
		fail "the failed tool body is not reachable by scrolling"
	fi
	error_count=$(capture | grep -Fc 'That file does not exist')
	if [[ "$error_count" -ne 1 ]]; then
		fail "the failed tool body appeared $error_count times, want 1"
	fi
	check_width
	stop_fake
}

scenario_long_output() {
	start_fake long-output
	expect 'Say what you want done'
	ask
	expect 'Working… [0-9]+s'
	check_bottom
	snap long-output-running
	if ! wait_for '75 more lines \(click or ctrl\+o\)' 25; then
		fail "the collapsed long output hint did not appear"
	fi
	snap long-output
	check_bottom
	sleep 0.3
	check_bottom
	sleep 0.3
	check_bottom
	stop_fake
}

scenario_banner() {
	start_fake banner
	expect 'Say what you want done'
	ask
	if ! expect_scrolled '── Stage: research' 12; then
		fail "the stage banner is not reachable by scrolling"
	fi
	if capture | grep -Fq '• ── Stage'; then
		fail "the stage banner kept the notice marker"
	fi
	snap banner
	expect 'Working… [0-9]+s'
	check_bottom
	snap banner-busy
	stop_fake
}

scenario_agy_footer() {
	start_fake agy-footer
	expect 'Say what you want done'
	snap agy-footer
	expect '\(antigravity\) gemini-4-neon-medium'
	expect_row "$H" 'gemini-4-neon-medium'
	stop_fake
}

scenario_stage_model() {
	start_fake stage-model "$dir/stage-models.json" 1
	expect 'Say what you want done'
	ask
	if ! expect_scrolled '◆ gemini-4-neon-high' 12; then
		fail "the non-primary model label did not appear"
	fi
	snap stage-model
	all=$(capture)
	if ! printf '%s\n' "$all" | grep -A2 -F '◆ gemini-4-neon-high' | grep -Eq 'THINK|STREAM'; then
		fail "the label is not directly above the thinking or assistant block"
	fi
	if printf '%s\n' "$all" | grep -Fq '• ── Stage'; then
		fail "the stage banner kept the notice marker"
	fi
	check_width
	if ! wait_for 'stage gemini-4-neon-high' 20; then
		fail "the footer did not mark the stage model"
	fi
	stop_fake
}

scenario_expand() {
	start_fake expand "" "" "$dir/fake-expand-script.jsonl"
	expect 'Say what you want done'
	ask
	if ! wait_for 'EXPAND-DEMO' 20; then
		fail "the expand demo message did not appear"
	fi
	if ! wait_for 'more lines \(click or ctrl\+o\)' 10; then
		fail "the collapsed tool preview lost its expand hint"
	fi
	snap expand-collapsed
	send C-o
	if ! wait_for 'long output line 080' 10; then
		fail "ctrl+o did not expand the hidden tool lines"
	fi
	if capture | grep -Fq 'more lines (click or ctrl+o)'; then
		fail "the expand hint survived the expanded tool"
	fi
	snap expand-expanded
	send C-o
	if ! wait_for 'more lines \(click or ctrl\+o\)' 10; then
		fail "ctrl+o did not collapse the tool again"
	fi
	if wait_for 'long output line 080' 1; then
		fail "the expanded tool lines survived the second ctrl+o"
	fi
	snap expand-collapsed-again
	check_width
	stop_fake
}

scenario_gap() {
	start_fake gap "" "" "$dir/fake-expand-script.jsonl"
	expect 'Say what you want done'
	ask
	if ! wait_for 'EXPAND-DEMO' 20; then
		fail "the gap demo message did not appear"
	fi
	if ! wait_for 'big\.log' 10; then
		fail "the gap demo tool did not appear"
	fi
	local tool_row editor_row
	tool_row=$(capture | grep -n 'workflow_read' | head -1 | cut -d: -f1)
	if [[ -z "$tool_row" ]]; then
		fail "the tool header left the viewport"
	fi
	if [[ -n "$(capture | sed -n "$((tool_row - 1))p")" ]]; then
		fail "the tool block is not separated from the previous block by a blank row"
	fi
	editor_row=$(capture | grep -n 'Say what you want done' | tail -1 | cut -d: -f1)
	if [[ -z "$editor_row" ]]; then
		fail "the editor is not on screen"
	fi
	if [[ -n "$(capture | sed -n "$((editor_row - 2))p")" ]]; then
		fail "the chrome is not separated from the transcript by a blank row"
	fi
	snap gap
	check_width
	stop_fake
}

scenario_click() {
	start_fake click "" "" "$dir/fake-expand-script.jsonl"
	expect 'Say what you want done'
	ask
	if ! wait_for 'EXPAND-DEMO' 20; then
		fail "the click demo message did not appear"
	fi
	if ! wait_for 'more lines \(click or ctrl\+o\)' 10; then
		fail "the collapsed tool preview lost its expand hint"
	fi
	local row
	row=$(capture | grep -n 'more lines (click or ctrl+o)' | head -1 | cut -d: -f1)
	if [[ -z "$row" ]]; then
		fail "the collapsed tool hint left the viewport"
	fi
	tmux send-keys -t "$session" -l "$(printf '\033[<0;5;%dM' "$row")"
	tmux send-keys -t "$session" -l "$(printf '\033[<0;5;%dm' "$row")"
	if ! wait_for 'long output line 080' 10; then
		fail "a click on the collapsed block did not expand it"
	fi
	snap click-expanded
	tmux send-keys -t "$session" -l "$(printf '\033[<0;5;%dM' "$row")"
	tmux send-keys -t "$session" -l "$(printf '\033[<0;5;%dm' "$row")"
	if ! wait_for 'more lines \(click or ctrl\+o\)' 10; then
		fail "a second click did not collapse the block"
	fi
	snap click-collapsed
	check_width
	stop_fake
}

scenario_thinking_toggle() {
	start_fake thinking-toggle "" "" "$dir/fake-think-script.jsonl"
	expect 'Say what you want done'
	ask
	if ! wait_for 'THINKTOGGLE-ALPHA' 20; then
		fail "the live thought did not appear"
	fi
	snap thinking-toggle-visible
	send C-t
	if ! wait_for 'Thinking…' 10; then
		fail "ctrl+t did not collapse the live thought"
	fi
	if capture | grep -Fq 'THINKTOGGLE-OMEGA'; then
		fail "ctrl+t did not hide the live thought"
	fi
	snap thinking-toggle-hidden
	send C-t
	if ! wait_for 'THINKTOGGLE-OMEGA' 10; then
		fail "ctrl+t did not restore the live thought"
	fi
	snap thinking-toggle-restored
	check_width
	stop_fake
}

scenario_interrupt() {
	start_fake interrupt "" "" "$dir/fake-idle-script.jsonl"
	expect 'Say what you want done'
	ask
	if ! wait_for 'INTERRUPT-ALPHA' 20; then
		fail "the run did not start its turn"
	fi
	if ! wait_for 'Working… [0-9]+s · esc to interrupt' 25; then
		fail "the run did not attach to the working rule"
	fi
	snap interrupt-working
	send Escape
	if ! wait_for_gone 'Working… [0-9]+s' 5; then
		fail "esc did not return the rule to idle"
	fi
	send 'alive-check'
	if ! wait_for 'alive-check' 5; then
		fail "the session did not accept input after the interrupt"
	fi
	snap interrupt-idle
	check_width
	stop_fake
}

scroll_tail() {
	local page
	for page in $(seq 1 12); do
		send NPage
	done
}

scenario_quit() {
	scenario=quit
	expect 'Say what you want done'
	scroll_tail
	send C-c
	expect 'press ctrl\+c again to exit'
	send C-c
	if ! wait_session_gone; then
		fail "the endmin session did not exit on ctrl+c twice"
	fi
}

# scenario_attach leaves a run going in the daemon, and follows it again from
# a new terminal, also after the daemon itself started again.
scenario_attach() {
	start_fake attach
	expect 'Say what you want done'
	ask
	if ! wait_for 'STREAM-ALPHA|quick brown fox' 25; then
		fail "the assistant text did not start streaming"
	fi
	send C-c
	expect 'press ctrl\+c again to exit'
	send C-c
	if ! wait_session_gone; then
		fail "the terminal did not leave a run that goes on"
	fi
	if ! "$bin/endmin" daemon status --agent-dir "$run_dir" | grep -Fxq 'runs: 1'; then
		fail "the run did not go on without the terminal"
	fi
	open_tui "$run_dir" --continue
	if ! wait_for 'STREAM-OMEGA|Stage complete|needs operator guidance' 40; then
		fail "the new terminal does not follow the run"
	fi
	if ! expect_scrolled 'THINK-ALPHA' 12; then
		fail "the new terminal does not show the run from its start"
	fi
	scroll_tail
	snap attach
	start_daemon "$run_dir" FAKEACP_SCRIPT="$dir/fake-script.jsonl"
	scroll_tail
	send 'after-the-restart'
	send Enter
	if ! wait_for "after-the-restart" 25; then
		fail "the terminal did not follow its run across a daemon restart"
	fi
	if ! wait_for_gone '↳ Follow-up: after-the-restart' 25; then
		fail "what was said right after the restart never reached the run"
	fi
	if ! "$bin/endmin" daemon status --agent-dir "$run_dir" | grep -Fxq 'runs: 1'; then
		fail "the run did not go on in the new daemon"
	fi
	snap attach-restarted
	stop_fake
}

scenario_resize() {
	scenario=resize
	start_fake resize
	expect 'Say what you want done'
	local size_w=$W
	local size_h=$H
	W=40
	H=20
	tmux resize-window -t "$session" -x "$W" -y "$H"
	sleep 0.5
	tmux clear-history -t "$session" >/dev/null 2>&1 || true
	expect 'Say what you want done'
	check_width
	check_height
	snap resize
	W=60
	H=30
	tmux resize-window -t "$session" -x "$W" -y "$H"
	sleep 0.5
	tmux clear-history -t "$session" >/dev/null 2>&1 || true
	expect 'Say what you want done'
	check_width
	check_height
	snap resize-wide
	W=$size_w
	H=$size_h
	stop_fake
}

run_fake_scenario() {
	case "$1" in
	stream) scenario_stream ;;
	thinking) scenario_thinking ;;
	busy) scenario_busy ;;
	tools) scenario_tools ;;
	long-output) scenario_long_output ;;
	banner) scenario_banner ;;
	agy-footer) scenario_agy_footer ;;
	stage-model) scenario_stage_model ;;
	expand) scenario_expand ;;
	gap) scenario_gap ;;
	click) scenario_click ;;
	thinking-toggle) scenario_thinking_toggle ;;
	interrupt) scenario_interrupt ;;
	resize) scenario_resize ;;
	attach) scenario_attach ;;
	esac
}

run_scenario() {
	case "$1" in
	stream|thinking|busy|tools|long-output|banner|agy-footer|stage-model|expand|gap|click|thinking-toggle|interrupt|resize|attach)
		run_fake_scenario "$1"
		return
		;;
	esac
	ensure_default
	case "$1" in
	startup) scenario_startup ;;
	completion) scenario_completion ;;
	model-enter) scenario_model_enter ;;
	model-list) scenario_model_list ;;
	settings-cycle) scenario_settings_cycle ;;
	settings-invalid) scenario_settings_invalid ;;
	scoped-models) scenario_scoped_models ;;
	login) scenario_login ;;
	providers) scenario_providers ;;
	hotkeys) scenario_hotkeys ;;
	completion-esc) scenario_completion_esc ;;
	many) scenario_many ;;
	quit) scenario_quit ;;
	*)
		echo "tui-smoke: unknown scenario: $1 (try all, startup, completion, model-enter, model-list, settings-cycle, settings-invalid, scoped-models, login, providers, hotkeys, completion-esc, many, quit, stream, thinking, busy, tools, long-output, banner, agy-footer, stage-model, expand, gap, click, thinking-toggle, interrupt, resize or attach)" >&2
		exit 2
		;;
	esac
}

if [[ "$scenarios" == "all" ]]; then
	set -- startup completion model-enter model-list settings-cycle settings-invalid scoped-models login providers hotkeys completion-esc many quit stream thinking busy tools long-output banner agy-footer stage-model expand gap click thinking-toggle interrupt resize attach
	for size in $SMOKE_SIZES; do
		set_size "$size"
		if [[ "$size" == "$first_size" ]]; then
			names=$*
		else
			names=$MOBILE_SCENARIOS
		fi
		for name in $names; do
			run_scenario "$name"
			if tmux has-session -t "$session" >/dev/null 2>&1; then
				check_width
				check_height
			fi
		done
		stop_default
	done
else
	set_size "$first_size"
	for name in $scenarios; do
		run_scenario "$name"
	done
fi

echo "tui-smoke: captures in $out"
