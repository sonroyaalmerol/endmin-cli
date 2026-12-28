package cmdrules

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

type zstdMode int

const (
	ZstdNeedsBoth zstdMode = iota
	ZstdNeedsStdout
	ZstdNeedsNothing
)

type zstdOp int

const (
	zstdNone zstdOp = iota
	zstdDecompress
	zstdList
	zstdTest
)

func ZstdRule(name string, mode zstdMode) Rule {
	return func(args []string) error {
		op := zstdNone
		if mode != ZstdNeedsBoth {
			op = zstdDecompress
		}
		stdout := mode == ZstdNeedsNothing
		version := false
		for i := 0; i < len(args); i++ {
			arg := args[i]
			if arg == "--" {
				break
			}
			if arg == "-" || !strings.HasPrefix(arg, "-") {
				continue
			}
			if strings.HasPrefix(arg, "--") {
				flag, _, assigned := strings.Cut(arg, "=")
				switch flag {
				case "--decompress":
					op = zstdDecompress
				case "--stdout":
					stdout = true
				case listFlag:
					op = zstdList
				case "--test":
					op = zstdTest
				case versionFlag:
					version = true
				case "--force", "--quiet", verboseFlag:
				default:
					return fmt.Errorf("%s is not allowed; %s may only decompress to stdout, list, test or show its version", arg, name)
				}
				if assigned {
					return fmt.Errorf("%s takes no value", arg)
				}
				continue
			}
			for _, flag := range arg[1:] {
				switch flag {
				case 'd':
					op = zstdDecompress
				case 'c':
					stdout = true
				case 'l':
					op = zstdList
				case 't':
					op = zstdTest
				case 'V':
					version = true
				case 'f', 'q', 'v':
				default:
					return fmt.Errorf("-%c is not allowed; %s may only decompress to stdout, list, test or show its version", flag, name)
				}
			}
		}
		if version || op == zstdList || op == zstdTest || op == zstdDecompress && stdout {
			return nil
		}
		return fmt.Errorf("%s may only decompress to stdout with -d -c, list with -l, test with -t or show its version", name)
	}
}

var tarShortFlags = "txOzvfjJ"

type tarMode uint8

const (
	tarList tarMode = 1 << iota
	tarExtract
	tarStdout
	tarVersion
)

type tarStyle uint8

const (
	tarGNU tarStyle = iota
	tarOld
)

func TarRule(args []string) error {
	mode := tarMode(0)
	archive := func(value string) error {
		if value != "-" && strings.HasPrefix(value, "-") {
			return fmt.Errorf("archive %q starts with '-'; give a local archive path or '-'", value)
		}
		if strings.Contains(value, ":") {
			return fmt.Errorf("archive %q names a remote host; only local archives are allowed", value)
		}
		if strings.ContainsAny(value, "$`") {
			return fmt.Errorf("archive %q contains an expansion; give the archive path literally", value)
		}
		return nil
	}
	short := func(style tarStyle, cluster string, i *int) error {
		for j := 0; j < len(cluster); j++ {
			flag := cluster[j]
			if !strings.ContainsRune(tarShortFlags, rune(flag)) {
				return fmt.Errorf("-%c is not allowed; tar may only list, extract to stdout or show its version", flag)
			}
			switch flag {
			case 't':
				mode |= tarList
			case 'x':
				mode |= tarExtract
			case 'O':
				mode |= tarStdout
			case 'f':
				if style == tarGNU && j+1 < len(cluster) {
					return archive(cluster[j+1:])
				}
				*i++
				if *i >= len(args) {
					return errors.New("give tar an archive after -f")
				}
				if err := archive(args[*i]); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case i == 0 && arg != "" && !strings.HasPrefix(arg, "-") && !strings.ContainsAny(arg, "/."):
			if err := short(tarOld, arg, &i); err != nil {
				return err
			}
		case arg == "--":
			i = len(args)
		case strings.HasPrefix(arg, "--"):
			name, value, assigned := strings.Cut(arg, "=")
			switch name {
			case fileFlag:
				if !assigned {
					i++
					if i >= len(args) {
						return errors.New("give tar an archive after --file")
					}
					value = args[i]
				}
				if err := archive(value); err != nil {
					return err
				}
			case listFlag, "--extract", getFlag, "--to-stdout", versionFlag, "--gzip", "--gunzip", "--ungzip", "--bzip2", "--xz", "--zstd", "--lzma", "--lzip", "--lzop", verboseFlag:
				if assigned {
					return fmt.Errorf("%s takes no value", arg)
				}
				switch name {
				case listFlag:
					mode |= tarList
				case "--extract", getFlag:
					mode |= tarExtract
				case "--to-stdout":
					mode |= tarStdout
				case versionFlag:
					mode |= tarVersion
				}
			default:
				return fmt.Errorf("%s is not allowed; tar may only list, extract to stdout or show its version", arg)
			}
		case strings.HasPrefix(arg, "-") && len(arg) > 1:
			if err := short(tarGNU, arg[1:], &i); err != nil {
				return err
			}
		}
	}
	switch {
	case mode&tarVersion != 0:
		return nil
	case mode&tarExtract != 0 && mode&tarStdout == 0:
		return errors.New("extracting writes files; add -O or --to-stdout to print them")
	case mode&(tarExtract|tarList) != 0:
		return nil
	}
	return errors.New("tar may only list with -t, extract to stdout with -x -O or show its version")
}

var dpkgReadFlags = []string{"-l", listFlag, "-L", "--listfiles", "-s", "--status", "-S", "--search", "-p", "--print-avail", "-I", "--info", "-c", "--contents", "--get-selections", versionFlag, helpFlag, "--no-pager"}

func DpkgRule(args []string) error {
	read := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			continue
		}
		if !slices.Contains(dpkgReadFlags, arg) {
			return fmt.Errorf("%s is not a read-only dpkg query; use -l, -L, -s or -S", arg)
		}
		read = true
	}
	if !read {
		return errors.New("dpkg may only run a query such as -l, -L, -s or -S")
	}
	return nil
}

var proxmoxOutputFormats = []string{"text", "json", "json-pretty"}

func ProxmoxManagerRule(args []string) error {
	switch {
	case len(args) == 1 && args[0] == versionVerb:
		return nil
	case len(args) >= 2 && args[0] == "task" && args[1] == ListVerb:
		return proxmoxTaskListRule(args[2:])
	}
	return errors.New("proxmox-backup-manager is only read-only as version or task list")
}

func proxmoxTaskListRule(args []string) error {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, _, assigned := strings.Cut(arg, "=")
		switch {
		case arg == "--all":
		case name == "--limit":
			if !assigned {
				i++
				if i >= len(args) {
					return errors.New("give --limit a value")
				}
			}
		default:
			return fmt.Errorf("%s is not allowed; task list is read-only with --all and --limit", arg)
		}
	}
	return nil
}

func ProxmoxDebugRule(args []string) error {
	if len(args) == 0 {
		return errors.New("proxmox-backup-debug is only read-only for inspect, api get, help and version")
	}
	switch args[0] {
	case versionFlag, "-V", helpFlag, "-h", "help":
		return nil
	case inspectVerb:
		return proxmoxDebugInspectRule(args[1:])
	case "api":
		return proxmoxDebugAPIRule(args[1:])
	}
	return errors.New("proxmox-backup-debug is only read-only for inspect, api get, help and version")
}

func proxmoxDebugInspectRule(args []string) error {
	if len(args) == 0 {
		return errors.New("inspect needs file, chunk or device")
	}
	switch args[0] {
	case "file":
		return proxmoxDebugInspectFileRule(args[1:])
	case "chunk", "device":
		return proxmoxDebugInspectObjectRule(args[1:])
	}
	return errors.New("inspect is only read-only for file, chunk and device")
}

func proxmoxDebugInspectFileRule(args []string) error {
	files := 0
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			files += len(args) - i - 1
			break
		}
		if arg == "-" || !strings.HasPrefix(arg, "-") {
			files++
			continue
		}
		name, value, assigned := strings.Cut(arg, "=")
		switch name {
		case decodeFlag:
			if !assigned {
				i++
				if i >= len(args) {
					return errors.New("give --decode a path or - for stdout")
				}
				value = args[i]
			}
			if value != "-" {
				return errors.New("--decode writes a file; only --decode - to stdout is allowed")
			}
		case "--keyfile", outputFormat:
			if !assigned {
				i++
				if i >= len(args) {
					return fmt.Errorf("give %s a value", name)
				}
				value = args[i]
			}
			if strings.HasPrefix(value, "-") {
				return fmt.Errorf("%s needs a value that is not an option", name)
			}
			if name == outputFormat && !slices.Contains(proxmoxOutputFormats, value) {
				return fmt.Errorf("%s is not an output format; use text, json or json-pretty", value)
			}
		default:
			return fmt.Errorf("%s is not allowed with inspect file", arg)
		}
	}
	if files != 1 {
		return errors.New("give inspect file one file")
	}
	return nil
}

func proxmoxDebugInspectObjectRule(args []string) error {
	objects := 0
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			objects += len(args) - i - 1
			break
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			return fmt.Errorf("%s is not allowed; inspect chunk and device only read their object", arg)
		}
		objects++
	}
	if objects != 1 {
		return errors.New("give inspect one chunk or device")
	}
	return nil
}

func proxmoxDebugAPIRule(args []string) error {
	if len(args) == 0 || args[0] != getVerb {
		return errors.New("only proxmox-backup-debug api get is read-only")
	}
	paths := 0
	for i := 1; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			paths += len(args) - i - 1
			break
		}
		if arg == "-" || !strings.HasPrefix(arg, "-") {
			paths++
			continue
		}
		name, value, assigned := strings.Cut(arg, "=")
		if name != outputFormat {
			return fmt.Errorf("%s is not allowed with api get", arg)
		}
		if !assigned {
			i++
			if i >= len(args) {
				return errors.New("give --output-format a value")
			}
			value = args[i]
		}
		if !slices.Contains(proxmoxOutputFormats, value) {
			return fmt.Errorf("%s is not an output format; use text, json or json-pretty", value)
		}
	}
	if paths != 1 {
		return errors.New("give api get one API path")
	}
	return nil
}
