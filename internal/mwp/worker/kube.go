package worker

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	kubeTimeout      = 60 * time.Second
	kubeMaxBuffer    = 256 * 1024
	kubeOutputLimit  = 8192
	kubeDefaultTail  = 100
	kubeMaxTail      = 500
	kubeRequestLimit = "20s"
)

var (
	kubeResourceRe = regexp.MustCompile(`^[a-z][a-z0-9]*(\.[a-z0-9][a-z0-9.-]*)?$`)
	kubeSelectorRe = regexp.MustCompile(`^[A-Za-z0-9._/!=(), -]{1,256}$`)
	kubeCanINameRe = regexp.MustCompile(`^[a-z][a-z-]{0,40}$`)
	kubeVerbs      = map[string]bool{
		"get":           true,
		"describe":      true,
		"logs":          true,
		"top":           true,
		"events":        true,
		"api-resources": true,
		"explain":       true,
		"version":       true,
		"auth-can-i":    true,
	}
	kubeCanIVerbs = map[string]bool{
		"get": true, "list": true, "watch": true, "create": true, "update": true, "patch": true, "delete": true,
		"describe": true, "logs": true, "top": true, "events": true, "api-resources": true, "explain": true, "version": true, "auth-can-i": true,
	}
	kubeOutputs = map[string]bool{"": true, "wide": true, "yaml": true, "json": true, "name": true}
)

type KubeParams struct {
	Target    string `json:"target"`
	Verb      string `json:"verb"`
	Resource  string `json:"resource"`
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Selector  string `json:"selector"`
	Container string `json:"container"`
	Tail      int    `json:"tail"`
	Output    string `json:"output"`
}

type KubeDeps struct {
	Targets  Targets
	LookPath func(string) (string, error)
}

func ScoutKube(ctx context.Context, runner Runner, p KubeParams, deps KubeDeps) (string, error) {
	target, ok := deps.Targets.Kube[p.Target]
	if !ok {
		return "", fmt.Errorf(ErrKubeTargetFmt, p.Target)
	}
	if err := validateKubeParams(p); err != nil {
		return "", err
	}
	namespace, err := kubeNamespace(p, target)
	if err != nil {
		return "", err
	}
	argv, err := kubeArgv(p, target, namespace)
	if err != nil {
		return "", err
	}
	lookPath := deps.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	if _, err := lookPath("kubectl"); err != nil {
		return "", errors.New(ErrKubeMissing)
	}
	result, err := runner.Run(ctx, "kubectl", argv, RunOpts{Timeout: kubeTimeout, MaxBuffer: kubeMaxBuffer}, nil)
	if err != nil {
		return "", err
	}
	if result.Code != 0 {
		detail := strings.TrimSpace(result.Stderr)
		if out := strings.TrimSpace(result.Stdout); out != "" {
			if detail != "" {
				detail += "\n"
			}
			detail += out
		}
		if detail == "" {
			detail = KubeNoOutput
		}
		return "", fmt.Errorf(ErrKubeFailedFmt, result.Code, detail)
	}
	content := strings.TrimRight(result.Stdout, "\n")
	if content == "" {
		return KubeNoOutput, nil
	}
	return TruncateHead(content, kubeOutputLimit).Content, nil
}

func validateKubeParams(p KubeParams) error {
	if !kubeVerbs[p.Verb] {
		return fmt.Errorf(ErrKubeVerbFmt, p.Verb)
	}
	if p.Resource != "" && !kubeResourceRe.MatchString(p.Resource) {
		return errors.New(ErrKubeResourceFmt)
	}
	if p.Namespace != "" && !dns1123Re.MatchString(p.Namespace) {
		return errors.New(ErrKubeNamespaceFmt)
	}
	if p.Container != "" && !dns1123Re.MatchString(p.Container) {
		return errors.New(ErrKubeContainerFmt)
	}
	if p.Selector != "" && !kubeSelectorRe.MatchString(p.Selector) {
		return errors.New(ErrKubeSelectorFmt)
	}
	if p.Tail < 0 || p.Tail > kubeMaxTail {
		return errors.New(ErrKubeTailFmt)
	}
	if !kubeOutputs[p.Output] {
		return errors.New(ErrKubeOutputFmt)
	}
	switch p.Verb {
	case "get", "describe":
		if p.Resource == "" {
			return errors.New(ErrKubeResourceNeed)
		}
		if p.Name != "" && !dns1123Re.MatchString(p.Name) {
			return errors.New(ErrKubeNameFmt)
		}
	case "logs":
		if p.Name == "" {
			return errors.New(ErrKubeNameNeed)
		}
		if !dns1123Re.MatchString(p.Name) {
			return errors.New(ErrKubeNameFmt)
		}
	case "top":
		if p.Resource != "pods" && p.Resource != "nodes" {
			return errors.New(ErrKubeTopFmt)
		}
		if p.Name != "" && !dns1123Re.MatchString(p.Name) {
			return errors.New(ErrKubeNameFmt)
		}
	case "explain":
		if p.Resource == "" {
			return errors.New(ErrKubeResourceNeed)
		}
	case "auth-can-i":
		if p.Resource == "" {
			return errors.New(ErrKubeResourceNeed)
		}
		if p.Name == "" {
			return errors.New(ErrKubeNameNeed)
		}
		if !kubeCanINameRe.MatchString(p.Name) || !kubeCanIVerbs[p.Name] {
			return errors.New(ErrKubeCanIFmt)
		}
	}
	return validateKubeSecrets(p)
}

func validateKubeSecrets(p KubeParams) error {
	first, _, _ := strings.Cut(strings.ToLower(p.Resource), ".")
	if first != "secret" && first != "secrets" {
		return nil
	}
	allowed := p.Verb == "describe" || (p.Verb == "get" && (p.Output == "" || p.Output == "name"))
	if !allowed {
		return fmt.Errorf(ErrKubeSecretFmt, p.Target)
	}
	return nil
}

func kubeNamespace(p KubeParams, target KubeTarget) (string, error) {
	namespace := p.Namespace
	if namespace != "" && len(target.Namespaces) > 0 && !slices.Contains(target.Namespaces, namespace) {
		return "", fmt.Errorf(ErrKubeNamespaceFmt2, namespace, p.Target)
	}
	if namespace == "" && len(target.Namespaces) > 0 && kubeNamespaced(p) {
		namespace = target.Namespaces[0]
	}
	return namespace, nil
}

func kubeNamespaced(p KubeParams) bool {
	switch p.Verb {
	case "get", "describe", "logs", "events":
		return true
	case "top":
		return p.Resource == "pods"
	}
	return false
}

func kubeArgv(p KubeParams, target KubeTarget, namespace string) ([]string, error) {
	args := []string{"--context=" + target.Context}
	if target.Kubeconfig != "" {
		args = append(args, "--kubeconfig="+target.Kubeconfig)
	}
	args = append(args, "--request-timeout="+kubeRequestLimit)
	if namespace != "" {
		args = append(args, "-n", namespace)
	}
	switch p.Verb {
	case "get":
		args = append(args, "get", p.Resource)
		if p.Name != "" {
			args = append(args, p.Name)
		}
		if p.Selector != "" {
			args = append(args, "-l", p.Selector)
		}
		if p.Output != "" {
			args = append(args, "-o", p.Output)
		}
	case "describe":
		args = append(args, "describe", p.Resource)
		if p.Name != "" {
			args = append(args, p.Name)
		}
		if p.Selector != "" {
			args = append(args, "-l", p.Selector)
		}
	case "logs":
		args = append(args, "logs", p.Name)
		if p.Container != "" {
			args = append(args, "-c", p.Container)
		}
		tail := p.Tail
		if tail == 0 {
			tail = kubeDefaultTail
		}
		args = append(args, "--tail="+strconv.Itoa(tail))
	case "top":
		args = append(args, "top", p.Resource)
		if p.Name != "" {
			args = append(args, p.Name)
		}
	case "events":
		args = append(args, "get", "events", "--sort-by=.lastTimestamp")
		if p.Selector != "" {
			args = append(args, "-l", p.Selector)
		}
		if p.Output != "" {
			args = append(args, "-o", p.Output)
		}
	case "api-resources":
		args = append(args, "api-resources")
		if p.Output != "" {
			args = append(args, "-o", p.Output)
		}
	case "explain":
		args = append(args, "explain", p.Resource)
	case "version":
		args = append(args, "version")
	case "auth-can-i":
		args = append(args, "auth", "can-i", p.Name, p.Resource)
	default:
		return nil, fmt.Errorf(ErrKubeVerbFmt, p.Verb)
	}
	return args, nil
}
