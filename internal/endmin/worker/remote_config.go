package worker

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

const (
	TargetsAgentDirEnv = "ENDMIN_AGENT_DIR"
	TargetsFileName    = "workflow-targets.json"
	targetsUserDir     = "endmin"
)

var ErrNoTargets = errors.New(ErrNoTargetsText)

var (
	targetNameRe  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	sshHostRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	sshUserRe     = regexp.MustCompile(`^[a-z_][a-z0-9_.-]*$`)
	persistRe     = regexp.MustCompile(`^(0|[0-9]{1,4}[sm])$`)
	kubeContextRe = regexp.MustCompile(`^[A-Za-z0-9._@:/-]{1,200}$`)
	dns1123Re     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
)

type Targets struct {
	SSH  map[string]SSHTarget  `json:"ssh"`
	Kube map[string]KubeTarget `json:"kube"`
}

type SSHTarget struct {
	Host            string   `json:"host"`
	User            string   `json:"user"`
	Port            int      `json:"port"`
	Description     string   `json:"description"`
	PasswordCmd     []string `json:"password_cmd"`
	Sudo            string   `json:"sudo"`
	SudoPasswordCmd []string `json:"sudo_password_cmd"`
	Persist         string   `json:"persist"`
}

type KubeTarget struct {
	Context     string   `json:"context"`
	Kubeconfig  string   `json:"kubeconfig"`
	Namespaces  []string `json:"namespaces"`
	Description string   `json:"description"`
}

func TargetsPath() string {
	if dir := os.Getenv(TargetsAgentDirEnv); dir != "" {
		path := filepath.Join(dir, TargetsFileName)
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	configDir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(configDir, targetsUserDir, "targets.json")
}

func LoadTargets(path string) (Targets, error) {
	if path == "" {
		return Targets{}, ErrNoTargets
	}
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Targets{}, ErrNoTargets
		}
		return Targets{}, fmt.Errorf(ErrTargetsReadFmt, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return Targets{}, errors.New(ErrTargetsSymlink)
	}
	if !info.Mode().IsRegular() {
		return Targets{}, errors.New(ErrTargetsRegular)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Getuid() {
		return Targets{}, errors.New(ErrTargetsOwner)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return Targets{}, errors.New(ErrTargetsMode)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Targets{}, fmt.Errorf(ErrTargetsReadFmt, err)
	}
	return decodeTargets(data)
}

func decodeTargets(data []byte) (Targets, error) {
	var top struct {
		SSH  map[string]json.RawMessage `json:"ssh"`
		Kube map[string]json.RawMessage `json:"kube"`
	}
	if err := decodeTargetsJSON(data, &top); err != nil {
		return Targets{}, fmt.Errorf(ErrTargetsDecodeFmt, err)
	}
	targets := Targets{SSH: map[string]SSHTarget{}, Kube: map[string]KubeTarget{}}
	for name, raw := range top.SSH {
		if !targetNameRe.MatchString(name) {
			return Targets{}, fmt.Errorf(ErrTargetsNameFmt, name)
		}
		target, err := decodeSSHTarget(raw)
		if err != nil {
			return Targets{}, fmt.Errorf(ErrTargetsEntryFmt, name, err)
		}
		if err := validateSSHTarget(name, &target); err != nil {
			return Targets{}, err
		}
		targets.SSH[name] = target
	}
	for name, raw := range top.Kube {
		if !targetNameRe.MatchString(name) {
			return Targets{}, fmt.Errorf(ErrTargetsNameFmt, name)
		}
		target, err := decodeKubeTarget(raw)
		if err != nil {
			return Targets{}, fmt.Errorf(ErrTargetsEntryFmt, name, err)
		}
		if err := validateKubeTarget(name, &target); err != nil {
			return Targets{}, err
		}
		targets.Kube[name] = target
	}
	return targets, nil
}

func decodeTargetsJSON(data []byte, target any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		return err
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New(ErrTargetsTrailing)
	}
	return nil
}

func decodeSSHTarget(raw json.RawMessage) (SSHTarget, error) {
	if err := rejectLiteralSecrets(raw); err != nil {
		return SSHTarget{}, err
	}
	var target SSHTarget
	if err := decodeTargetsJSON(raw, &target); err != nil {
		return SSHTarget{}, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return SSHTarget{}, err
	}
	if _, ok := fields["password_cmd"]; ok && len(target.PasswordCmd) == 0 {
		return SSHTarget{}, errors.New(ErrTargetsCmdEmpty)
	}
	if _, ok := fields["sudo_password_cmd"]; ok && len(target.SudoPasswordCmd) == 0 {
		return SSHTarget{}, errors.New(ErrTargetsCmdEmpty)
	}
	return target, nil
}

func decodeKubeTarget(raw json.RawMessage) (KubeTarget, error) {
	if err := rejectLiteralSecrets(raw); err != nil {
		return KubeTarget{}, err
	}
	var target KubeTarget
	if err := decodeTargetsJSON(raw, &target); err != nil {
		return KubeTarget{}, err
	}
	return target, nil
}

func rejectLiteralSecrets(raw json.RawMessage) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	for _, key := range []string{"password", "sudo_password", "token"} {
		if _, ok := fields[key]; ok {
			return fmt.Errorf(ErrTargetsSecretFmt, key)
		}
	}
	return nil
}

func validateSSHTarget(name string, target *SSHTarget) error {
	if !sshHostRe.MatchString(target.Host) {
		return fmt.Errorf(ErrTargetsHostFmt, name)
	}
	if target.User != "" && !sshUserRe.MatchString(target.User) {
		return fmt.Errorf(ErrTargetsUserFmt, name)
	}
	if target.Port < 0 || target.Port > 65535 {
		return fmt.Errorf(ErrTargetsPortFmt, name)
	}
	switch target.Sudo {
	case "", "none", "nopasswd", "password":
	default:
		return fmt.Errorf(ErrTargetsSudoFmt, name)
	}
	if target.Sudo == "password" && len(target.SudoPasswordCmd) == 0 {
		return fmt.Errorf(ErrTargetsSudoCmdFmt, name)
	}
	if target.Sudo != "password" && len(target.SudoPasswordCmd) > 0 {
		return fmt.Errorf(ErrTargetsSudoCmdExtraFmt, name)
	}
	if !validTargetCommand(target.PasswordCmd) || !validTargetCommand(target.SudoPasswordCmd) {
		return fmt.Errorf(ErrTargetsCmdFmt, name)
	}
	if target.Persist != "" && !persistRe.MatchString(target.Persist) {
		return fmt.Errorf(ErrTargetsPersistFmt, name)
	}
	return nil
}

func validateKubeTarget(name string, target *KubeTarget) error {
	if !kubeContextRe.MatchString(target.Context) {
		return fmt.Errorf(ErrTargetsContextFmt, name)
	}
	if target.Kubeconfig != "" {
		path, err := expandHome(target.Kubeconfig)
		if err != nil || !filepath.IsAbs(path) {
			return fmt.Errorf(ErrTargetsKubeconfigFmt, name)
		}
		target.Kubeconfig = path
	}
	for _, namespace := range target.Namespaces {
		if !dns1123Re.MatchString(namespace) {
			return fmt.Errorf(ErrTargetsNamespaceFmt, name)
		}
	}
	return nil
}

func validTargetCommand(argv []string) bool {
	if len(argv) == 0 {
		return true
	}
	if strings.TrimSpace(argv[0]) == "" || strings.ContainsRune(argv[0], '\x00') {
		return false
	}
	if filepath.IsAbs(argv[0]) {
		return true
	}
	_, err := exec.LookPath(argv[0])
	return err == nil
}

func expandHome(path string) (string, error) {
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, strings.TrimPrefix(path, "~")), nil
	}
	return path, nil
}
