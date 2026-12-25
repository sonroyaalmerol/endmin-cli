// Package inspect reads service state and logs from a target for ops sessions.
package inspect

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools/target"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

const Name = "ops_inspect"

const (
	kindService  = "service"
	kindServices = "services"
	kindLogs     = "logs"
	stateAll     = "all"
	stateFailed  = "failed"
	stateRunning = "running"
	levelError   = "error"
	levelWarning = "warning"
	levelInfo    = "info"
	defaultLines = 50
	maxLines     = toolkit.MaxLinesCeiling
	osDarwin     = "darwin"
	osWindows    = "windows"
	logName      = "System"
	systemd      = "systemctl"
	journald     = "journalctl"
	decimalBase  = 10
	noPager      = " --no-pager"
	eventError   = 2
	eventWarning = 3
	eventInfo    = 4

	defaultDarwinLast    = "1h"
	windowsServiceFormat = "Sort-Object Name | Format-Table Name,Status,StartType"
	minStderrLines       = 20
	stderrLineDivisor    = 4
)

var (
	bsdSystems   = []string{"freebsd", "openbsd", "netbsd", "dragonfly"}
	namePattern  = regexp.MustCompile(`^[A-Za-z0-9_.@:$][A-Za-z0-9_.@:$-]*$`)
	logPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_. /:-]*$`)
	journalLevel = map[string]string{levelError: "err", levelWarning: "warning", levelInfo: "info"}
	eventLevels  = map[string]int{levelError: eventError, levelWarning: eventWarning, levelInfo: eventInfo}
)

type request struct {
	Target string `json:"target"`
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	State  string `json:"state"`
	Lines  int    `json:"lines"`
	Since  string `json:"since"`
	Level  string `json:"level"`
	Log    string `json:"log"`
}

type spec struct {
	kind  string
	name  string
	state string
	lines int
	since sinceFilter
	level string
	log   string
}

type sinceFilter struct {
	duration  time.Duration
	timestamp time.Time
	isTime    bool
}

func (s sinceFilter) active() bool {
	return s.duration > 0 || s.isTime
}

var description = prompt.New("tools/opstools/inspect/description", "Inspect services or logs on a target: one service, the list of services filtered by state, or recent logs filtered by service, level and start time. "+
	"Uses each system's own tools: systemctl and journalctl with service or /var/log fallback on Linux, service and /var/log/messages on BSD, "+
	"launchctl and log show on macOS, and Get-Service and Get-WinEvent on Windows. On plain log files without journalctl, since is rejected. Every command is read-only.")

var inspectSpec = adapter.Register(adapter.ToolSpec{
	Name:          Name,
	ExecutionMode: adapter.ExecutionParallel,
	Label:         "Inspect services and logs",
	Description:   description.Text(),
	Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["target","kind"],"properties":{` +
		target.Schema + `,` +
		`"kind":{"type":"string","enum":["service","services","logs"],"description":"What to inspect"},` +
		`"name":{"type":"string","description":"Service, unit or process name; required for kind service"},` +
		`"state":{"type":"string","enum":["all","failed","running"],"description":"Service state filter, default all; on Windows failed means automatic services that are not running"},` +
		`"lines":{"type":"integer","minimum":1,"maximum":` + strconv.Itoa(maxLines) + `,"description":"Log lines to fetch, default ` + strconv.Itoa(defaultLines) + `"},` +
		`"since":{"type":"string","description":"Start time as a duration such as 10m or an RFC3339 time; rejected on plain log files without journalctl"},` +
		`"level":{"type":"string","enum":["error","warning","info"],"description":"Log level filter"},` +
		`"log":{"type":"string","description":"Windows Event Log name, default ` + logName + `"}}}`),
})

func Tool(runner target.Runner) toolkit.Tool {
	return toolkit.Tool{
		Spec: inspectSpec,
		Run: func(ctx context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			var req request
			if err := toolkit.Decode(params, &req); err != nil {
				return toolkit.Fail("%v", err), nil
			}
			value, err := validate(req)
			if err != nil {
				return toolkit.Fail("%v", err), nil
			}
			resolved, profile, intro, err := runner.Resolve(ctx, req.Target)
			if err != nil {
				if ctx.Err() != nil {
					return adapter.ToolResult{}, ctx.Err()
				}
				return toolkit.Fail("%v", err), nil
			}
			command, err := build(profile, value)
			if err != nil {
				return toolkit.Fail("%s%v", intro, err), nil
			}
			result, err := runner.ReadCommand(ctx, resolved, profile, command, remote.DefaultTimeout)
			if err != nil {
				if ctx.Err() != nil {
					return adapter.ToolResult{}, ctx.Err()
				}
				return toolkit.Fail("%sNot run: %v", intro, err), nil
			}
			if result.TimedOut || (result.Code != 0 && strings.TrimSpace(result.Stdout) == "") {
				return toolkit.Fail("%s%v", intro, target.CommandError(command, result)), nil
			}
			body := formatResult(result, value.lines)
			if body == "" {
				body = "no output"
			}
			return adapter.ToolResult{Text: intro + body}, nil
		},
	}
}

func formatResult(result remote.Result, lines int) string {
	limit := max(lines, toolkit.DefaultMaxLines)
	stdout := toolkit.Compact(result.Stdout, limit)
	stderr := toolkit.Compact(result.Stderr, max(limit/stderrLineDivisor, minStderrLines))
	var b base.TextBuffer
	if result.Code != 0 {
		b.Addf("exit %d", result.Code)
		if stdout != "" {
			b.Add("\n" + stdout)
		}
	} else {
		b.Add(stdout)
	}
	if stderr != "" {
		if result.Code != 0 || stdout != "" {
			b.Add("\n")
		}
		b.Add("stderr:\n" + stderr)
	}
	return b.String()
}

func validate(req request) (spec, error) {
	if strings.TrimSpace(req.Target) == "" {
		return spec{}, fmt.Errorf("target is required")
	}
	switch req.Kind {
	case kindService, kindServices, kindLogs:
	default:
		return spec{}, fmt.Errorf("kind must be service, services or logs")
	}
	state := req.State
	if state == "" {
		state = stateAll
	}
	switch state {
	case stateAll, stateFailed, stateRunning:
	default:
		return spec{}, fmt.Errorf("state must be all, failed or running")
	}
	if req.Level != "" {
		switch req.Level {
		case levelError, levelWarning, levelInfo:
		default:
			return spec{}, fmt.Errorf("level must be error, warning or info")
		}
	}
	name := strings.TrimSpace(req.Name)
	if req.Kind == kindService && name == "" {
		return spec{}, fmt.Errorf("name is required when kind is service")
	}
	if name != "" && !namePattern.MatchString(name) {
		return spec{}, fmt.Errorf("%q is not a valid service or process name", req.Name)
	}
	lines := req.Lines
	if lines == 0 {
		lines = defaultLines
	}
	if lines < 1 || lines > maxLines {
		return spec{}, fmt.Errorf("lines must be between 1 and %d", maxLines)
	}
	since, err := parseSince(req.Since)
	if err != nil {
		return spec{}, err
	}
	log := strings.TrimSpace(req.Log)
	if log == "" {
		log = logName
	}
	if !logPattern.MatchString(log) {
		return spec{}, fmt.Errorf("%q is not a valid Windows Event Log name", req.Log)
	}
	return spec{kind: req.Kind, name: name, state: state, lines: lines, since: since, level: req.Level, log: log}, nil
}

func parseSince(text string) (sinceFilter, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return sinceFilter{}, nil
	}
	if duration, err := time.ParseDuration(text); err == nil {
		if duration <= 0 {
			return sinceFilter{}, fmt.Errorf("since duration must be positive")
		}
		return sinceFilter{duration: duration}, nil
	}
	if timestamp, err := time.Parse(time.RFC3339, text); err == nil {
		return sinceFilter{timestamp: timestamp, isTime: true}, nil
	}
	return sinceFilter{}, fmt.Errorf("since %q must be a duration such as 10m or an RFC3339 time", text)
}

func build(profile remote.Profile, value spec) (string, error) {
	quote := profile.Dialect.Quote
	switch {
	case profile.Dialect == remote.PowerShell || profile.OS == osWindows:
		return windowsCommand(quote, value), nil
	case profile.OS == osDarwin:
		return darwinCommand(quote, value), nil
	case slices.Contains(bsdSystems, profile.OS):
		return bsdCommand(quote, value)
	default:
		return linuxCommand(profile, quote, value)
	}
}

func linuxCommand(profile remote.Profile, quote func(string) string, value spec) (string, error) {
	switch value.kind {
	case kindService:
		if hasTool(profile, systemd) {
			return fmt.Sprintf("systemctl status %s -n %d%s", quote(value.name), value.lines, noPager), nil
		}
		return "service " + quote(value.name) + " status", nil
	case kindServices:
		if !hasTool(profile, systemd) {
			return "service --status-all", nil
		}
		if value.state == stateAll {
			return "systemctl list-units --type=service --all" + noPager, nil
		}
		return "systemctl list-units --type=service --state=" + value.state + noPager, nil
	}
	if hasTool(profile, journald) {
		return journalCommand(quote, value), nil
	}
	return tailCommand(quote, "/var/log/syslog", value)
}

func journalCommand(quote func(string) string, value spec) string {
	var b base.TextBuffer
	b.Addf("journalctl -n %d%s", value.lines, noPager)
	if value.name != "" {
		b.Add(" -u ", quote(value.name))
	}
	if value.since.active() {
		b.Add(" --since ", quote(journalSince(value.since)))
	}
	if value.level != "" {
		b.Add(" -p ", journalLevel[value.level])
	}
	return b.String()
}

func journalSince(since sinceFilter) string {
	if since.isTime {
		return since.timestamp.Format(time.RFC3339)
	}
	seconds := max(1, int64(since.duration/time.Second))
	return "-" + strconv.FormatInt(seconds, decimalBase) + "s"
}

func tailCommand(quote func(string) string, path string, value spec) (string, error) {
	if value.since.active() {
		return "", fmt.Errorf("since is not supported for plain log files without journalctl")
	}
	if value.level == "" && value.name == "" {
		return fmt.Sprintf("tail -n %d %s", value.lines, quote(path)), nil
	}
	var b base.TextBuffer
	switch value.level {
	case levelError:
		b.Addf("grep -iE %s %s", quote("error|fatal|critical|panic|fail"), quote(path))
	case levelWarning:
		b.Addf("grep -iE %s %s", quote("warning|warn"), quote(path))
	case levelInfo:
		b.Addf("grep -i %s %s", quote("info"), quote(path))
	}
	if value.name != "" {
		if value.level != "" {
			b.Add(" | grep -i ", quote(value.name))
		} else {
			b.Addf("grep -i %s %s", quote(value.name), quote(path))
		}
	}
	b.Addf(" | tail -n %d", value.lines)
	return b.String(), nil
}

func bsdCommand(quote func(string) string, value spec) (string, error) {
	switch value.kind {
	case kindService:
		return "service " + quote(value.name) + " status", nil
	case kindServices:
		return "service -l", nil
	}
	return tailCommand(quote, "/var/log/messages", value)
}

func darwinCommand(quote func(string) string, value spec) string {
	switch value.kind {
	case kindService:
		return "launchctl list " + quote(value.name)
	case kindServices:
		switch value.state {
		case stateRunning:
			return `launchctl list | awk 'NR > 1 && $1 != "-"'`
		case stateFailed:
			return `launchctl list | awk 'NR > 1 && $2 != "0"'`
		default:
			return "launchctl list"
		}
	}
	return darwinLogCommand(quote, value)
}

func darwinLogCommand(quote func(string) string, value spec) string {
	var b base.TextBuffer
	b.Add("log show --style compact")
	var predicates []string
	if value.name != "" {
		predicates = append(predicates, fmt.Sprintf(`process == %q`, value.name))
	}
	switch value.level {
	case levelError:
		predicates = append(predicates, "(messageType == error OR messageType == fault)")
	case levelInfo:
		b.Add(" --info")
	}
	if value.since.isTime {
		b.Add(" --start ", quote(value.since.timestamp.Format(time.RFC3339)))
	} else if value.since.duration > 0 {
		b.Add(" --last ", quote(formatLast(value.since.duration)))
	} else {
		b.Add(" --last ", quote(defaultDarwinLast))
	}
	if len(predicates) > 0 {
		b.Add(" --predicate ", quote(strings.Join(predicates, " AND ")))
	}
	if value.level == levelWarning {
		b.Add(" | grep -i warn")
	}
	b.Addf(" | tail -n %d", value.lines)
	return b.String()
}

func formatLast(duration time.Duration) string {
	switch {
	case duration%time.Hour == 0:
		return strconv.FormatInt(int64(duration/time.Hour), decimalBase) + "h"
	case duration%time.Minute == 0:
		return strconv.FormatInt(int64(duration/time.Minute), decimalBase) + "m"
	default:
		return strconv.FormatInt(max(1, int64(duration/time.Second)), decimalBase) + "s"
	}
}

func windowsCommand(quote func(string) string, value spec) string {
	switch value.kind {
	case kindService:
		return fmt.Sprintf("Get-Service -Name %s | Format-List Name,DisplayName,Status,StartType", quote(value.name))
	case kindServices:
		query := "Get-Service"
		switch value.state {
		case stateRunning:
			query += " | Where-Object Status -eq 'Running'"
		case stateFailed:
			query += " | Where-Object StartType -eq 'Automatic' | Where-Object Status -ne 'Running'"
		}
		return query + " | " + windowsServiceFormat
	}
	return windowsLogCommand(quote, value)
}

func windowsLogCommand(quote func(string) string, value spec) string {
	var filters []string
	filters = append(filters, "LogName="+quote(value.log))
	if value.name != "" {
		filters = append(filters, "ProviderName="+quote(value.name))
	}
	if value.level != "" {
		filters = append(filters, fmt.Sprintf("Level=%d", eventLevels[value.level]))
	}
	if value.since.isTime {
		filters = append(filters, "StartTime=(Get-Date "+quote(value.since.timestamp.Format(time.RFC3339))+")")
	} else if value.since.duration > 0 {
		seconds := max(1, int64(value.since.duration/time.Second))
		filters = append(filters, fmt.Sprintf("StartTime=(Get-Date).AddSeconds(-%d)", seconds))
	}
	if len(filters) == 1 {
		return fmt.Sprintf("Get-WinEvent -LogName %s -MaxEvents %d", quote(value.log), value.lines)
	}
	return fmt.Sprintf("Get-WinEvent -FilterHashtable @{%s} -MaxEvents %d", strings.Join(filters, "; "), value.lines)
}

func hasTool(profile remote.Profile, name string) bool {
	return slices.Contains(profile.Tools, name)
}
