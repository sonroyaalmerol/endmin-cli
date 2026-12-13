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
		Key:            "driver",
		Doc:            "Agent driver: agy, acp or api.",
		Kind:           KindEnum,
		Default:        "agy",
		Enum:           []string{"agy", "acp", "api"},
		Apply:          ApplyRestart,
		RemoteWritable: true,
	},
	{
		Key:            "driver.command",
		Doc:            "Command used by the agy and acp drivers.",
		Kind:           KindString,
		Apply:          ApplyRestart,
		RemoteWritable: true,
	},
	{
		Key:            "agy.path",
		Doc:            "Path to the agy binary.",
		Kind:           KindString,
		Apply:          ApplyRestart,
		RemoteWritable: true,
	},
	{
		Key:            "default.model",
		Doc:            "Model used by a run unless the run picks one.",
		Kind:           KindString,
		Apply:          ApplyLive,
		RemoteWritable: true,
	},
	{
		Key:            "default.effort",
		Doc:            "Reasoning effort used by a run unless the run picks one.",
		Kind:           KindString,
		Apply:          ApplyLive,
		RemoteWritable: true,
	},
	{
		Key:            "models.cycle",
		Doc:            "Models cycled with ctrl+p in the terminal UI.",
		Kind:           KindList,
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
