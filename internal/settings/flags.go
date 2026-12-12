package settings

import "flag"

func StartupMapping() map[string]string {
	return map[string]string{
		"addr":               "web.addr",
		"add-dir":            "add_dirs",
		"agy":                "agy.path",
		"cancel-grace":       "cancel.grace",
		"driver":             "driver",
		"driver-command":     "driver.command",
		"effort":             "default.effort",
		"fs":                 "fs.advertise",
		"log-level":          "log.level",
		"model":              "default.model",
		"permission-timeout": "permission.timeout",
	}
}

func Overlay(fs *flag.FlagSet, mapping map[string]string) map[string]string {
	out := make(map[string]string, len(mapping))
	if fs == nil {
		return out
	}
	fs.Visit(func(f *flag.Flag) {
		key, ok := mapping[f.Name]
		if !ok {
			return
		}
		out[key] = f.Value.String()
	})
	return out
}
