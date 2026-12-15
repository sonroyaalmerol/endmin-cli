package changeplan

import (
	"fmt"
	"regexp"
	"strings"
)

// riskRule is a kind of step too dangerous for a worker model to propose
// on its own: it destroys data, cuts off access or takes a whole system
// down, where a wrong guess has no rollback.
type riskRule struct {
	pattern *regexp.Regexp
	reason  string
}

var riskRules = []riskRule{
	{regexp.MustCompile(`(?i)\brm\s+(-[a-z]*r[a-z]*f|-[a-z]*f[a-z]*r|--recursive\s+--force|--force\s+--recursive)\b`), "deletes files recursively"},
	{regexp.MustCompile(`(?i)\b(mkfs(\.\w+)?|wipefs|fdisk|sfdisk|parted|sgdisk|blkdiscard)\b`), "rewrites disks or partitions"},
	{regexp.MustCompile(`(?i)\bdd\b[^|;&]*\bof=/dev/`), "writes raw data to a device"},
	{regexp.MustCompile(`(?i)\b(shutdown|reboot|poweroff|halt)\b|\binit\s+[06]\b|\bsystemctl\s+(reboot|poweroff|halt|kexec)\b|Restart-Computer|Stop-Computer`), "reboots or powers off a machine"},
	{regexp.MustCompile(`(?i)\b(drop|truncate)\s+(database|schema|table)\b|\bdropdb\b|\bFLUSHALL\b|\bFLUSHDB\b`), "deletes database data"},
	{regexp.MustCompile(`(?i)\bkubectl\b.*\bdelete\b.*\b(namespaces?|ns|nodes?|pv|persistentvolumes?|pvc|persistentvolumeclaims?|crd|customresourcedefinitions?)\b|\bkubectl\b.*\bdelete\b.*--all\b|\bkubectl\b.*\b(drain|cordon)\b`), "removes cluster-wide or storage resources, or drains a node"},
	{regexp.MustCompile(`(?i)\bhelm\b[^|;&]*\s(uninstall|delete)\b`), "uninstalls a release"},
	{regexp.MustCompile(`(?i)\bargocd\b.*\b(app|appset|proj|cluster)\s+(delete|rm)\b|\bflux\s+(uninstall|delete)\b|\bkubectl\b.*\bdelete\b.*\b(applications?|applicationsets?|appprojects?|kustomizations?|helmreleases?|helmcharts?)\b`), "deletes a GitOps object, which can delete everything it manages"},
	{regexp.MustCompile(`(?i)\bargocd\b.*\bsync\b.*--(prune|force|replace)\b`), "syncs in a way that deletes or recreates objects"},
	{regexp.MustCompile(`(?i)\bterraform\s+(destroy|apply\b.*-destroy|state\s+(rm|mv|push))\b`), "destroys infrastructure or rewrites Terraform state"},
	{regexp.MustCompile(`(?i)\b(iptables|ip6tables)\s+(-F|--flush|-X|-P\s+\w+\s+DROP)|\bnft\s+flush\b|\bufw\s+(enable|reset|default\s+deny)|\bfirewall-cmd\b.*--(panic-on|set-default-zone)|Set-NetFirewallProfile|netsh\s+advfirewall\s+(reset|set)`), "can cut off network access"},
	{regexp.MustCompile(`(?i)\bknown_hosts\b|StrictHostKeyChecking|\bssh-keygen\s+-R\b|\bssh-keyscan\b`), "bypasses the host key check, which the harness asks the user about itself"},
	{regexp.MustCompile(`(?i)\b(sshd_config|authorized_keys)\b|\bsystemctl\s+(stop|disable|mask)\s+(ssh|sshd)\b|\bpasswd\b|\b(userdel|deluser|usermod\s+-L)\b|Remove-LocalUser|Disable-LocalUser`), "changes how people log in"},
	{regexp.MustCompile(`(?i)\bchmod\s+(-R\s+)?[0-7]*\s+/(\s|$)|\bchown\s+-R\s+\S+\s+/(\s|$)|\bchmod\s+-R\b.*\s/(etc|usr|var|bin|lib)\b`), "changes permissions across the system"},
	{regexp.MustCompile(`(?i)\b(docker|podman)\s+(system\s+prune|volume\s+(rm|prune))\b|\bzfs\s+destroy\b|\bzpool\s+(destroy|labelclear)\b|\blvremove\b|\bvgremove\b|\bpvremove\b`), "deletes volumes or pools"},
	{regexp.MustCompile(`(?i)\baws\b.*\b(terminate-instances|delete-db-instance|delete-bucket|s3\s+rb|delete-stack)\b|\bgcloud\b.*\bdelete\b|\baz\b.*\bdelete\b`), "deletes cloud resources"},
	{regexp.MustCompile(`(?i)Format-Volume|Clear-Disk|Remove-Partition|Initialize-Disk|Remove-Item\b.*-Recurse\b.*-Force|Remove-Item\b.*-Force\b.*-Recurse`), "deletes disks or files recursively"},
}

// Risks lists why plan is extremely risky, one entry per step and reason;
// none means a worker may propose it.
func Risks(plan Plan) []string {
	var risks []string
	for i, step := range plan.Steps {
		command := step.Run + "\n" + step.Rollback
		for _, rule := range riskRules {
			if rule.pattern.MatchString(command) {
				risks = append(risks, fmt.Sprintf("step %d %s", i+1, rule.reason))
			}
		}
	}
	return risks
}

// WorkerGate refuses extremely risky plans, so a worker hands them to the
// primary model instead of putting them to the user.
func WorkerGate(plan Plan) error {
	risks := Risks(plan)
	if len(risks) == 0 {
		return nil
	}
	return fmt.Errorf("this plan is too risky for a worker to propose (%s). Do not apply it; put the plan, its evidence and these risks in your report under Next, and finish with outcome blocked so the primary model decides", strings.Join(risks, "; "))
}
