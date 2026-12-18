package shell_test

import (
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
)

func TestReadOnlyCommandsPass(t *testing.T) {
	for _, command := range []string{
		"uptime",
		"df -h && free -m",
		"journalctl -u nginx --since '1 hour ago' -n 200 --no-pager",
		"systemctl status nginx --no-pager",
		"sudo systemctl status postgresql",
		"sudo -u www-data ls /var/www || true",
		"ps aux | grep -v grep | grep java | head -20",
		"tail -n 100 /var/log/syslog 2>/dev/null",
		"cat /etc/nginx/nginx.conf",
		"sed -n '10,40p' /etc/hosts",
		"sed -n '/error/p' app.log",
		"awk '{print $1}' access.log | sort | uniq -c | sort -rn | head",
		"kubectl get pods -n web -o wide",
		"kubectl --context prod logs deploy/api --tail=200",
		"kubectl describe secret db-creds -n web",
		"kubectl rollout status deploy/api -n web",
		"docker ps --format '{{.Names}}'",
		"docker stats --no-stream",
		"curl -sS -o /dev/null -w '%{http_code}' https://example.com/health",
		"curl -sS -X HEAD https://example.com",
		"ip addr show",
		"ss -tlnp",
		"iptables -L -n -v",
		"git log --oneline -5",
		"git branch -a",
		"aws ec2 describe-instances --region us-east-1",
		"openssl x509 -in cert.pem -noout -enddate",
		"timeout 5 ping -c 3 10.0.0.1",
		"LC_ALL=C df -h",
		"find /var/log -name '*.gz' -mtime +30",
		"helm list -n web",
		"helm get values api -n web --revision 3",
		"argocd app get web --output json",
		"argocd app diff web",
		"flux get kustomizations -A",
		"terraform plan -no-color",
		"echo done # a comment",
		"ifconfig vtnet0 && pfctl -s rules && pfctl -sn",
		"configctl unbound status; service sshd onestatus; pkg info | head",
		"sysrc sshd_enable",
		// What substitutions, subshells and groups run is read like the rest.
		"ls $(whoami)",
		"ls `whoami`",
		"cat <(ls)",
		"(cd /tmp && ls)",
		"{ ls; }",
		"for f in a b; do wc -l $f; done",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err != nil {
			t.Errorf("%q = %v, want read-only", command, err)
		}
	}
}

func TestCommandsThatChangeOrEscapeAreRefused(t *testing.T) {
	for _, command := range []string{
		"",
		"rm -rf /tmp/x",
		"sudo -u postgres psql -c 'drop table users'",
		"systemctl restart nginx",
		"sudo -i",
		"sudo -s cat /etc/shadow",
		"echo hi > /etc/motd",
		"echo hi >> notes.txt",
		"cat a | tee b",
		"sleep 100 &",
		"tail -f /var/log/syslog",
		"tail -fn 50 app.log",
		"sed -i 's/a/b/' file",
		"sed 's/a/b/w out' file",
		"awk 'BEGIN{system(\"reboot\")}'",
		"find / -name x -delete",
		`find . -exec rm {} \;`,
		"kubectl delete pod api-0",
		"helm get manifest api",
		"helm get -n web all api",
		"helm upgrade api ./chart",
		"argocd app sync web",
		"argocd app get web --hard-refresh",
		"argocd app delete web",
		"flux reconcile kustomization web",
		"flux suspend helmrelease web",
		"kubectl logs -f deploy/api",
		"kubectl exec -it api-0 -- sh",
		"kubectl get secret db-creds -o yaml",
		"kubectl get secrets -o jsonpath='{.items[*].data}'",
		"docker rm -f web",
		"docker logs -f web",
		"docker stats",
		"curl -X POST https://example.com/api",
		"curl -d a=b https://example.com",
		"curl -o page.html https://example.com",
		"ip route add default via 10.0.0.1",
		"iptables -A INPUT -j DROP",
		"sysctl -w net.ipv4.ip_forward=1",
		"git branch feature",
		"git tag v1.0",
		"git remote add origin x",
		"git push",
		"ifconfig vtnet0 down",
		"pfctl -d",
		"pfctl -F all",
		"pfctl -s rules -f /etc/pf.conf",
		"configctl filter reload",
		"service sshd restart",
		"pkg upgrade",
		"sysrc sshd_enable=NO",
		"hostname newname",
		"date 010100002030",
		"nc -l 8080",
		"aws secretsmanager get-secret-value --secret-id db",
		"aws ec2 terminate-instances --instance-ids i-1",
		"terraform apply",
		"terraform plan -out plan.bin",
		"xargs rm < files.txt",
		"env",
		"top",
		"ping 10.0.0.1",
		"ls $(rm -rf x)",
		"cat <(curl -X POST https://x)",
		"(cd /tmp && rm a)",
		"bash -c 'ls; rm x'",
		"echo 'rm x' | sh",
		"while true; do ls; done",
		"f() { ls; }; f",
		"$CMD --version",
		"X=rm; $X a",
		"PATH=. ls",
		"ls -la > out.txt",
		"curl -sSXPOST https://x",
		"git -c core.pager=x log",
		"find . -exec rm {} +",
		"xargs rm",
		"cat list | xargs rm",
		"ls \u202e",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err == nil {
			t.Errorf("%q = nil, want it refused", command)
		}
	}
}

func TestReadOnlyPowerShellPasses(t *testing.T) {
	for _, command := range []string{
		"Get-Service -Name W3SVC",
		"Get-Process | Sort-Object CPU -Descending | Select-Object -First 10",
		"Get-Service | Where-Object Status -eq Running | Format-Table Name,Status",
		"Get-WinEvent -LogName System -MaxEvents 50",
		"Get-Content C:\\inetpub\\logs\\u_ex.log -Tail 100",
		"Test-NetConnection db01 -Port 1433",
		"gsv w3svc; ipconfig /all",
		"kubectl get pods -n web",
		"Invoke-WebRequest https://example.com/health -UseBasicParsing -Method Get",
		"sc.exe query w3svc",
		"netsh advfirewall show allprofiles",
		"Get-ChildItem C:\\temp 2>$null",
		"$env:COMPUTERNAME",
		"ping -n 3 10.0.0.1",
		"$x = Get-Date; $x.ToString('o')",
		"Get-Service | Where-Object { $_.Status -eq 'Running' }",
	} {
		if err := shell.ReadOnly(shell.PowerShell, command); err != nil {
			t.Errorf("PowerShell %q = %v, want read-only", command, err)
		}
	}
}

func TestPowerShellThatChangesOrEscapesIsRefused(t *testing.T) {
	for _, command := range []string{
		"",
		"Stop-Service W3SVC",
		"Restart-Computer",
		"Remove-Item C:\\temp -Recurse",
		"Set-ItemProperty HKLM:\\x -Name y -Value 1",
		"Get-Process | Stop-Process",
		"Get-Service | ForEach-Object { $_.Stop() }",
		"Get-Service | Where-Object { Remove-Item x }",
		"Get-Content $(Remove-Item x)",
		"& 'C:\\bad.exe'",
		"Invoke-Expression 'rm x'",
		"iex 'rm x'",
		". .\\profile.ps1",
		"Get-Process > out.txt",
		"Get-Content app.log -Wait",
		"Get-Credential",
		"$x.Delete()",
		"[IO.File]::Delete('a')",
		"Get-Date \"$(Stop-Computer)\"",
		"rm x",
		"Get-Process; }",
		"Invoke-WebRequest https://x -Method Post -Body a",
		"Invoke-WebRequest https://x -OutFile C:\\a",
		"sc.exe stop w3svc",
		"net user bob /add",
		"netsh advfirewall set allprofiles state off",
		"ipconfig /release",
		"reg add HKLM\\x",
		"schtasks /run /tn x",
		"Start-Process notepad",
		"kubectl delete pod x",
		"ping 10.0.0.1",
	} {
		if err := shell.ReadOnly(shell.PowerShell, command); err == nil {
			t.Errorf("PowerShell %q = nil, want it refused", command)
		}
	}
}

func TestProgramsListsWhatACommandRuns(t *testing.T) {
	for _, tc := range []struct {
		command string
		dialect shell.Dialect
		want    []string
	}{
		{"sudo systemctl restart nginx && curl -fsS localhost | jq .status", shell.Sh, []string{"systemctl", "curl", "jq"}},
		{"LC_ALL=C timeout 5 /usr/sbin/ss -tlnp; echo done", shell.Sh, []string{"ss"}},
		{"cat <<EOF > /etc/x\nfoo\nEOF\nnginx -t", shell.Sh, []string{"cat", "nginx"}},
		{"Restart-Service W3SVC; sc.exe query w3svc | findstr STATE", shell.PowerShell, []string{"restart-service", "sc", "findstr"}},
	} {
		if got := shell.Programs(tc.dialect, tc.command); !slices.Equal(got, tc.want) {
			t.Errorf("Programs(%q) = %v, want %v", tc.command, got, tc.want)
		}
	}
}
