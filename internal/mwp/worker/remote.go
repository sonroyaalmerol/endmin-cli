package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	remoteOpTargets = "targets"
	remoteOpRead    = "read"
	remoteOpList    = "list"
	remoteOpFind    = "find"
	remoteOpSearch  = "search"
	remoteOpStat    = "stat"
	remoteOpProbe   = "probe"

	sshSudoNull     = "none"
	sshSudoNopasswd = "nopasswd"
	sshSudoPassword = "password"

	sshSudoPrefixNopasswd = "sudo -n -- "
	sshSudoPrefixPassword = "sudo -k -S -p '' -- "

	remoteTimeout        = 60 * time.Second
	remoteMaxBuffer      = 256 * 1024
	remoteOutputLimit    = 8192
	remoteSecretTimeout  = 30 * time.Second
	remoteVersionTimeout = 5 * time.Second
	remoteSecretMin      = 4
	remoteReadLimit      = 60
	remoteJournalLimit   = 100
	remoteControlDir     = "snry-mwp-ssh"
	remoteControlPath    = "%C"
)

var (
	remoteQueryRe  = regexp.MustCompile(`^[^\r\n\x00]{2,160}$`)
	remoteUnitRe   = regexp.MustCompile(`^[A-Za-z0-9@._:-]{1,120}$`)
	sshVersionRe   = regexp.MustCompile(`OpenSSH_(\d+)\.(\d+)`)
	sshFailHostKey = "Host key verification failed"
	remoteOps      = map[string]bool{
		remoteOpRead:   true,
		remoteOpList:   true,
		remoteOpFind:   true,
		remoteOpSearch: true,
		remoteOpStat:   true,
		remoteOpProbe:  true,
	}
	remoteDeniedSegments = map[string]bool{
		".ssh": true, ".gnupg": true, ".kube": true, ".aws": true, ".docker": true, ".password-store": true,
	}
	remoteDeniedNames = map[string]bool{
		"shadow": true, "gshadow": true, "shadow-": true, "gshadow-": true,
	}
	remoteDeniedExts = map[string]bool{
		".key": true, ".pem": true, ".p12": true, ".pfx": true, ".kdbx": true,
	}
	remoteSearchExtraDirs = []string{"credential*", "node_modules", "private[-_]key*", "private?key*", "secret*", "vendor"}
	remoteSearchNames     = []string{"gshadow", "gshadow-", "id_*", "shadow", "shadow-"}
)

type RemoteParams struct {
	Target string `json:"target"`
	Op     string `json:"op"`
	Path   string `json:"path"`
	Query  string `json:"query"`
	Line   int    `json:"line"`
	Limit  int    `json:"limit"`
	Unit   string `json:"unit"`
	Probe  string `json:"probe"`
	Sudo   bool   `json:"sudo"`
}

type RemoteDeps struct {
	Targets    Targets
	Exe        string
	RunSecret  func(ctx context.Context, argv []string) (string, error)
	LookPath   func(string) (string, error)
	SSHVersion func(ctx context.Context) (int, int, error)
}

func ScoutRemote(ctx context.Context, runner Runner, p RemoteParams, deps RemoteDeps) (string, error) {
	if p.Op == remoteOpTargets {
		return remoteTargetList(deps.Targets), nil
	}
	if !remoteOps[p.Op] {
		return "", fmt.Errorf(ErrRemoteOpFmt, p.Op)
	}
	target, ok := deps.Targets.SSH[p.Target]
	if !ok {
		return "", fmt.Errorf(ErrRemoteTargetFmt, p.Target)
	}
	if err := validateRemoteLimits(p); err != nil {
		return "", err
	}
	argv, err := remoteArgv(p)
	if err != nil {
		return "", err
	}
	sudoMode := ""
	if p.Sudo {
		switch target.Sudo {
		case sshSudoNopasswd, sshSudoPassword:
			sudoMode = target.Sudo
		default:
			return "", fmt.Errorf(ErrRemoteSudoFmt, p.Target)
		}
	}
	lookPath := deps.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	if _, err := lookPath("ssh"); err != nil {
		return "", errors.New(ErrRemoteSSHMissing)
	}
	runSecret := deps.RunSecret
	if runSecret == nil {
		runSecret = defaultRunSecret
	}
	var secrets []string
	var env []string
	var stdin io.Reader
	if len(target.PasswordCmd) > 0 {
		major, minor, err := remoteSSHVersion(ctx, deps)
		if err != nil || major < 8 || (major == 8 && minor < 4) {
			return "", errors.New(ErrRemoteSSHVersion)
		}
		secret, err := runSecret(ctx, target.PasswordCmd)
		if err != nil {
			return "", err
		}
		secret = trimSecret(secret)
		if secret == "" {
			return "", errors.New(ErrRemoteSecretNone)
		}
		secrets = append(secrets, secret)
		exe := deps.Exe
		if exe == "" {
			exe, err = os.Executable()
			if err != nil {
				return "", errors.New(ErrRemoteExe)
			}
		}
		sock, stop, err := StartAskpass(secret)
		if err != nil {
			return "", fmt.Errorf(ErrRemoteAskpassFmt, err)
		}
		defer stop()
		env = []string{"SSH_ASKPASS=" + exe, "SSH_ASKPASS_REQUIRE=force", AskpassEnv + "=" + sock}
	}
	if p.Sudo && target.Sudo == sshSudoPassword {
		if len(target.SudoPasswordCmd) == 0 {
			return "", fmt.Errorf(ErrRemoteSudoCmdFmt, p.Target)
		}
		secret, err := runSecret(ctx, target.SudoPasswordCmd)
		if err != nil {
			return "", err
		}
		secret = trimSecret(secret)
		if secret == "" {
			return "", errors.New(ErrRemoteSecretNone)
		}
		secrets = append(secrets, secret)
		stdin = strings.NewReader(secret + "\n")
	}
	persist := target.Persist
	if persist == "0" {
		persist = ""
	}
	var control string
	if persist != "" {
		control, err = sshControlPath()
		if err != nil {
			return "", err
		}
	}
	command := remoteCommandLine(argv, sudoMode)
	sshArgs := sshArgv(target, command, len(target.PasswordCmd) == 0, control, persist)
	result, err := runner.Run(ctx, "ssh", sshArgs, RunOpts{Env: env, Stdin: stdin, Timeout: remoteTimeout, MaxBuffer: remoteMaxBuffer}, nil)
	if err != nil {
		return "", err
	}
	stdout := redactSecrets(result.Stdout, secrets)
	stderr := redactSecrets(result.Stderr, secrets)
	if result.Code != 0 {
		if result.Code == 255 && strings.Contains(stderr, sshFailHostKey) {
			return "", fmt.Errorf(ErrRemoteHostKeyFmt, target.Host, target.Host)
		}
		detail := strings.TrimSpace(stderr)
		if out := strings.TrimSpace(stdout); out != "" {
			if detail != "" {
				detail += "\n"
			}
			detail += out
		}
		if detail == "" {
			detail = RemoteNoOutput
		}
		return "", fmt.Errorf(ErrRemoteFailedFmt, result.Code, detail)
	}
	content := strings.TrimRight(stdout, "\n")
	if p.Op == remoteOpRead {
		content = formatRemoteRead(p.Path, p.Line, stdout)
	}
	if content == "" {
		if p.Op == remoteOpRead {
			return NoLinesInRange, nil
		}
		return RemoteNoOutput, nil
	}
	return TruncateHead(content, remoteOutputLimit).Content, nil
}

func remoteTargetList(targets Targets) string {
	var lines []string
	for _, name := range slices.Sorted(maps.Keys(targets.SSH)) {
		target := targets.SSH[name]
		description := target.Description
		if strings.TrimSpace(description) == "" {
			description = RemoteNoDescription
		}
		sudo := target.Sudo
		if sudo == "" {
			sudo = sshSudoNull
		}
		lines = append(lines, fmt.Sprintf(RemoteSSHLineFmt, name, description, sudo))
	}
	for _, name := range slices.Sorted(maps.Keys(targets.Kube)) {
		target := targets.Kube[name]
		description := target.Description
		if strings.TrimSpace(description) == "" {
			description = RemoteNoDescription
		}
		lines = append(lines, fmt.Sprintf(RemoteKubeLineFmt, name, description, target.Context))
	}
	if len(lines) == 0 {
		return RemoteTargetsEmpty
	}
	return strings.Join(lines, "\n")
}

func validateRemoteLimits(p RemoteParams) error {
	if p.Limit < 0 || p.Limit > 200 {
		return errors.New(ErrRemoteLimitFmt)
	}
	if p.Line < 0 {
		return errors.New(ErrRemoteLineFmt)
	}
	return nil
}

func remoteArgv(p RemoteParams) ([]string, error) {
	switch p.Op {
	case remoteOpRead:
		if err := validateRemotePath(p.Path); err != nil {
			return nil, err
		}
		line := p.Line
		if line == 0 {
			line = 1
		}
		limit := p.Limit
		if limit == 0 {
			limit = remoteReadLimit
		}
		return []string{"sed", "-n", fmt.Sprintf("%d,%dp", line, line+limit-1), "--", p.Path}, nil
	case remoteOpList:
		if err := validateRemotePath(p.Path); err != nil {
			return nil, err
		}
		return []string{"ls", "-la", "--", p.Path}, nil
	case remoteOpFind:
		if err := validateRemotePath(p.Path); err != nil {
			return nil, err
		}
		if !remoteQueryRe.MatchString(p.Query) {
			return nil, errors.New(ErrRemoteQueryFmt)
		}
		return []string{"find", p.Path, "-xdev", "-maxdepth", "4", "-name", p.Query}, nil
	case remoteOpSearch:
		if err := validateRemotePath(p.Path); err != nil {
			return nil, err
		}
		if !remoteQueryRe.MatchString(p.Query) {
			return nil, errors.New(ErrRemoteQueryFmt)
		}
		args := []string{"grep", "-rnIF", "-m", "200"}
		args = append(args, remoteSearchExcludes()...)
		return append(args, "-e", p.Query, "--", p.Path), nil
	case remoteOpStat:
		if err := validateRemotePath(p.Path); err != nil {
			return nil, err
		}
		return []string{"stat", "--", p.Path}, nil
	case remoteOpProbe:
		return remoteProbeArgv(p)
	}
	return nil, fmt.Errorf(ErrRemoteOpFmt, p.Op)
}

func remoteSearchExcludes() []string {
	args := make([]string, 0, len(remoteDeniedSegments)+len(remoteSearchExtraDirs)+len(remoteSearchNames)+2*len(remoteDeniedExts))
	dirs := slices.Sorted(maps.Keys(remoteDeniedSegments))
	dirs = append(dirs, remoteSearchExtraDirs...)
	slices.Sort(dirs)
	for _, dir := range dirs {
		args = append(args, "--exclude-dir="+dir)
	}
	names := slices.Clone(remoteSearchNames)
	slices.Sort(names)
	for _, name := range names {
		args = append(args, "--exclude="+name)
	}
	exts := slices.Sorted(maps.Keys(remoteDeniedExts))
	for _, ext := range exts {
		args = append(args, "--exclude=*"+ext, "--exclude=*"+strings.ToUpper(ext))
	}
	return args
}

func trimSecret(secret string) string {
	secret = strings.TrimSuffix(secret, "\n")
	return strings.TrimSuffix(secret, "\r")
}

func remoteProbeArgv(p RemoteParams) ([]string, error) {
	switch p.Probe {
	case "uname":
		return []string{"uname", "-a"}, nil
	case "uptime":
		return []string{"uptime"}, nil
	case "os":
		return []string{"cat", "/etc/os-release"}, nil
	case "disk":
		return []string{"df", "-hT"}, nil
	case "memory":
		return []string{"free", "-m"}, nil
	case "processes":
		return []string{"ps", "auxww"}, nil
	case "ports":
		return []string{"ss", "-tulpn"}, nil
	case "services":
		return []string{"systemctl", "list-units", "--type=service", "--no-pager"}, nil
	case "service":
		if p.Unit == "" {
			return nil, errors.New(ErrRemoteUnitNeeded)
		}
		if !remoteUnitRe.MatchString(p.Unit) {
			return nil, errors.New(ErrRemoteUnitFmt)
		}
		return []string{"systemctl", "status", "--no-pager", "--", p.Unit}, nil
	case "journal":
		if p.Unit == "" {
			return nil, errors.New(ErrRemoteUnitNeeded)
		}
		if !remoteUnitRe.MatchString(p.Unit) {
			return nil, errors.New(ErrRemoteUnitFmt)
		}
		limit := p.Limit
		if limit == 0 {
			limit = remoteJournalLimit
		}
		return []string{"journalctl", "--no-pager", "-n", strconv.Itoa(limit), "-u", p.Unit}, nil
	}
	return nil, fmt.Errorf(ErrRemoteProbeFmt, p.Probe)
}

func validateRemotePath(path string) error {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New(ErrRemotePath)
	}
	if strings.ContainsAny(path, "\x00\r\n") {
		return errors.New(ErrRemotePath)
	}
	for segment := range strings.SplitSeq(path, "/") {
		if remoteDeniedSegments[segment] || secretPartRe.MatchString(segment) {
			return errors.New(ErrRemotePathSecret)
		}
	}
	base := filepath.Base(path)
	if remoteDeniedNames[base] || strings.HasPrefix(base, "id_") {
		return errors.New(ErrRemotePathSecret)
	}
	if remoteDeniedExts[strings.ToLower(filepath.Ext(base))] {
		return errors.New(ErrRemotePathSecret)
	}
	return nil
}

func remoteCommandLine(argv []string, sudoMode string) string {
	quoted := make([]string, len(argv))
	for i, arg := range argv {
		quoted[i] = shellQuote(arg)
	}
	command := strings.Join(quoted, " ")
	switch sudoMode {
	case sshSudoNopasswd:
		return sshSudoPrefixNopasswd + command
	case sshSudoPassword:
		return sshSudoPrefixPassword + command
	}
	return command
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func sshArgv(target SSHTarget, command string, batchMode bool, control, persist string) []string {
	args := []string{"-T"}
	batch := "no"
	if batchMode {
		batch = "yes"
	}
	options := []string{
		"BatchMode=" + batch,
		"StrictHostKeyChecking=yes",
		"UpdateHostKeys=no",
		"ForwardAgent=no",
		"ForwardX11=no",
		"ClearAllForwardings=yes",
		"PermitLocalCommand=no",
		"RemoteCommand=none",
		"RequestTTY=no",
		"NumberOfPasswordPrompts=1",
		"ConnectTimeout=10",
		"LogLevel=ERROR",
	}
	if persist != "" {
		options = append(options, "ControlMaster=auto", "ControlPath="+control, "ControlPersist="+persist)
	}
	for _, option := range options {
		args = append(args, "-o", option)
	}
	if target.User != "" {
		args = append(args, "-l", target.User)
	}
	if target.Port != 0 {
		args = append(args, "-p", strconv.Itoa(target.Port))
	}
	args = append(args, "--", target.Host, command)
	return args
}

func sshControlPath() (string, error) {
	dir := filepath.Join(askpassRuntimeDir(), remoteControlDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf(ErrRemoteControlFmt, err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", fmt.Errorf(ErrRemoteControlFmt, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf(ErrRemoteControlFmt, errors.New(ErrRemoteControlOwn))
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Getuid() {
		return "", errors.New(ErrRemoteControlOwn)
	}
	if info.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return "", fmt.Errorf(ErrRemoteControlFmt, err)
		}
	}
	return filepath.Join(dir, remoteControlPath), nil
}

func remoteSSHVersion(ctx context.Context, deps RemoteDeps) (int, int, error) {
	if deps.SSHVersion != nil {
		return deps.SSHVersion(ctx)
	}
	runCtx, cancel := context.WithTimeout(ctx, remoteVersionTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "ssh", "-V")
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Run(); err != nil {
		return 0, 0, err
	}
	groups := sshVersionRe.FindStringSubmatch(output.String())
	if groups == nil {
		return 0, 0, errors.New(ErrRemoteSSHVersion)
	}
	major, err := strconv.Atoi(groups[1])
	if err != nil {
		return 0, 0, err
	}
	minor, err := strconv.Atoi(groups[2])
	if err != nil {
		return 0, 0, err
	}
	return major, minor, nil
}

func defaultRunSecret(ctx context.Context, argv []string) (string, error) {
	if len(argv) == 0 {
		return "", errors.New(ErrRemoteSecretNone)
	}
	runCtx, cancel := context.WithTimeout(ctx, remoteSecretTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, argv[0], argv[1:]...)
	cmd.Stderr = io.Discard
	output, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf(ErrRemoteSecretFmt, err)
	}
	return string(output), nil
}

func redactSecrets(text string, secrets []string) string {
	ordered := slices.Clone(secrets)
	slices.SortFunc(ordered, func(a, b string) int {
		return len(b) - len(a)
	})
	for _, secret := range ordered {
		if len(secret) < remoteSecretMin {
			continue
		}
		text = strings.ReplaceAll(text, secret, RedactedText)
	}
	return text
}

func formatRemoteRead(path string, line int, content string) string {
	if content == "" {
		return ""
	}
	if line == 0 {
		line = 1
	}
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	excerpt := make([]string, 0, len(lines))
	for i, text := range lines {
		excerpt = append(excerpt, fmt.Sprintf("%s:%d: %s", path, line+i, text))
	}
	return strings.Join(excerpt, "\n")
}
