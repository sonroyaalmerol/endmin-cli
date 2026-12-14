package settings

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Kind int

const (
	KindString Kind = iota
	KindInt
	KindBool
	KindDuration
	KindEnum
	KindList
)

func (k Kind) String() string {
	switch k {
	case KindString:
		return "string"
	case KindInt:
		return "int"
	case KindBool:
		return "bool"
	case KindDuration:
		return "duration"
	case KindEnum:
		return "enum"
	case KindList:
		return "list"
	default:
		return "unknown"
	}
}

type Apply int

const (
	ApplyLive Apply = iota
	ApplyRestart
)

func (a Apply) String() string {
	switch a {
	case ApplyLive:
		return "live"
	case ApplyRestart:
		return "restart"
	default:
		return "unknown"
	}
}

type Def struct {
	Key            string
	Doc            string
	Kind           Kind
	Default        string
	Enum           []string
	Apply          Apply
	RemoteWritable bool
}

var defs = []Def{
	{
		Key:            "agy.path",
		Doc:            "Path to the agy binary.",
		Kind:           KindString,
		Apply:          ApplyRestart,
		RemoteWritable: true,
	},
	{
		Key:            "agy.auto_install",
		Doc:            "Install the official agy CLI on startup when no binary is found.",
		Kind:           KindBool,
		Default:        "true",
		Apply:          ApplyRestart,
		RemoteWritable: false,
	},
	{
		Key:            "agy.auto_update",
		Doc:            "Update agy with the official updater on startup.",
		Kind:           KindBool,
		Default:        "true",
		Apply:          ApplyRestart,
		RemoteWritable: false,
	},
	{
		Key:            "agy.update_interval",
		Doc:            "Minimum time between two agy update attempts, 0s for every start.",
		Kind:           KindDuration,
		Default:        "24h",
		Apply:          ApplyRestart,
		RemoteWritable: false,
	},
	{
		Key:            "agy.retry_interval",
		Doc:            "First backoff delay after a failed agy install or update; it doubles on each consecutive failure up to agy.update_interval. 0s uses 15m.",
		Kind:           KindDuration,
		Default:        "15m",
		Apply:          ApplyRestart,
		RemoteWritable: false,
	},
	{
		Key:            "agy.install_base_url",
		Doc:            "Base URL the agy installer and update probe are fetched from, empty for the official one.",
		Kind:           KindString,
		Default:        "",
		Apply:          ApplyRestart,
		RemoteWritable: false,
	},
	{
		Key:            "default.effort",
		Doc:            "Reasoning effort used by a run unless the run picks one.",
		Kind:           KindString,
		Apply:          ApplyLive,
		RemoteWritable: true,
	},
	{
		Key:            "default.workflow",
		Doc:            "Workflow type a new run uses unless the run picks one.",
		Kind:           KindEnum,
		Default:        "coding",
		Enum:           []string{"coding"},
		Apply:          ApplyLive,
		RemoteWritable: true,
	},
	{
		Key:            "queue.steeringMode",
		Doc:            "How queued steering messages are delivered: one at a time or all at once.",
		Kind:           KindEnum,
		Default:        "one-at-a-time",
		Enum:           []string{"one-at-a-time", "all"},
		Apply:          ApplyLive,
		RemoteWritable: true,
	},
	{
		Key:            "queue.followUpMode",
		Doc:            "How queued follow-up messages are delivered: one at a time or all at once.",
		Kind:           KindEnum,
		Default:        "one-at-a-time",
		Enum:           []string{"one-at-a-time", "all"},
		Apply:          ApplyLive,
		RemoteWritable: true,
	},
	{
		Key:            "permission.timeout",
		Doc:            "How long a permission prompt waits.",
		Kind:           KindDuration,
		Default:        "0s",
		Apply:          ApplyLive,
		RemoteWritable: true,
	},
	{
		Key:            "cancel.grace",
		Doc:            "Grace period before a cancelled run is killed.",
		Kind:           KindDuration,
		Default:        "0s",
		Apply:          ApplyLive,
		RemoteWritable: true,
	},
	{
		Key:            "fs.advertise",
		Doc:            "Advertise filesystem tools to the agent.",
		Kind:           KindBool,
		Default:        "false",
		Apply:          ApplyRestart,
		RemoteWritable: true,
	},
	{
		Key:            "log.level",
		Doc:            "Log level: debug, info, warn or error.",
		Kind:           KindEnum,
		Default:        "info",
		Enum:           []string{"debug", "info", "warn", "error"},
		Apply:          ApplyRestart,
		RemoteWritable: true,
	},
	{
		Key:            "add_dirs",
		Doc:            "Extra directories every run may read.",
		Kind:           KindList,
		Apply:          ApplyLive,
		RemoteWritable: true,
	},
	{
		Key:            "web.addr",
		Doc:            "Listen address of the web UI.",
		Kind:           KindString,
		Default:        "127.0.0.1:7878",
		Apply:          ApplyRestart,
		RemoteWritable: true,
	},
	{
		Key:            "web.max_runs",
		Doc:            "Maximum number of concurrent runs, 0 for the built-in limit.",
		Kind:           KindInt,
		Default:        "0",
		Apply:          ApplyRestart,
		RemoteWritable: true,
	},
	{
		Key:            "web.remote_config_writes",
		Doc:            "Allow config writes from non-loopback clients.",
		Kind:           KindBool,
		Default:        "false",
		Apply:          ApplyLive,
		RemoteWritable: false,
	},
	{
		Key:            "tui.mouse",
		Doc:            "Mouse clicks and wheel scrolling in the terminal UI: on or off.",
		Kind:           KindEnum,
		Default:        "on",
		Enum:           []string{"on", "off"},
		Apply:          ApplyLive,
		RemoteWritable: true,
	},
	{
		Key:            "skills.roots",
		Doc:            "Directories scanned for skills.",
		Kind:           KindList,
		Apply:          ApplyLive,
		RemoteWritable: true,
	},
	{
		Key:            "skills.enabled",
		Doc:            "Skills allowed to run, empty for every discovered skill.",
		Kind:           KindList,
		Apply:          ApplyLive,
		RemoteWritable: true,
	},
}

func Defs() []Def {
	out := make([]Def, len(defs))
	for i, def := range defs {
		def.Enum = slices.Clone(def.Enum)
		out[i] = def
	}
	return out
}

func Lookup(key string) (Def, bool) {
	for _, def := range defs {
		if def.Key == key {
			def.Enum = slices.Clone(def.Enum)
			return def, true
		}
	}
	return Def{}, false
}

func parse(def Def, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	switch def.Kind {
	case KindString:
		return trimmed, nil
	case KindInt:
		value, err := strconv.Atoi(trimmed)
		if err != nil {
			return "", fmt.Errorf("%s: %w", def.Key, err)
		}
		if value < 0 {
			return "", fmt.Errorf("%s: %d must not be negative", def.Key, value)
		}
		return strconv.Itoa(value), nil
	case KindBool:
		value, err := strconv.ParseBool(trimmed)
		if err != nil {
			return "", fmt.Errorf("%s: %w", def.Key, err)
		}
		return strconv.FormatBool(value), nil
	case KindDuration:
		value, err := time.ParseDuration(trimmed)
		if err != nil {
			return "", fmt.Errorf("%s: %w", def.Key, err)
		}
		if value < 0 {
			return "", fmt.Errorf("%s: %s must not be negative", def.Key, value)
		}
		return value.String(), nil
	case KindEnum:
		if !slices.Contains(def.Enum, trimmed) {
			return "", fmt.Errorf("%s: %q must be one of %s", def.Key, trimmed, strings.Join(def.Enum, ", "))
		}
		return trimmed, nil
	case KindList:
		items := []string{}
		if strings.HasPrefix(trimmed, "[") {
			if err := json.Unmarshal([]byte(trimmed), &items); err != nil {
				return "", fmt.Errorf("%s: %w", def.Key, err)
			}
			if items == nil {
				items = []string{}
			}
		} else {
			items = splitList(trimmed)
		}
		encoded, err := json.Marshal(items)
		if err != nil {
			return "", fmt.Errorf("%s: %w", def.Key, err)
		}
		return string(encoded), nil
	default:
		return "", fmt.Errorf("%s: unsupported kind", def.Key)
	}
}

func splitList(raw string) []string {
	items := []string{}
	for _, item := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' }) {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		items = append(items, item)
	}
	return items
}

func normalizeDefault(def Def) (string, error) {
	if def.Default == "" {
		if def.Kind == KindList {
			return "[]", nil
		}
		return "", nil
	}
	return parse(def, def.Default)
}
