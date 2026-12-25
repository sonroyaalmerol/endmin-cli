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
		"PATH=/usr/bin:/bin ls",
		"PATH=/sbin:/usr/sbin:/usr/local/bin:/bin; ls",
		"export PATH='/usr/bin:/bin'; uptime",
		"sudo PATH=/usr/bin tar -tf a.tar",
		"env PATH=/usr/bin:/bin df -h",
		"sudo LC_ALL=C tar -tf a.tar",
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
		"launchctl list",
		"launchctl print gui/501/com.example.app",
		"log show --style compact --last '10m' | tail -n 50",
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
		"launchctl bootstrap gui/501 /Library/LaunchAgents/x.plist",
		"launchctl bootout gui/501/com.example.app",
		"log erase",
		"log stream --predicate 'process == \"nginx\"'",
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
		"TAR_OPTIONS='--checkpoint=1 --checkpoint-action=exec=sh' tar -tf a.tar",
		"export TAR_OPTIONS='--checkpoint-action=exec=sh'",
		"env TAR_OPTIONS='--checkpoint-action=exec=sh' tar -tf a.tar",
		"TAPE=host:archive.tar tar -t",
		"export TAPE=host:archive.tar",
		"env TAPE=host:archive.tar tar -t",
		"sudo TAR_OPTIONS='--checkpoint=1 --checkpoint-action=exec=sh' tar -tf a.tar",
		"sudo TAPE=host:archive.tar tar -t",
		"sudo PATH=/tmp:/usr/bin tar -tf a.tar",
		"PATH=:/usr/bin ls",
		"PATH=/usr/bin: ls",
		"PATH=/usr/bin::/bin ls",
		"PATH=/usr/bin/../local/tmp ls",
		"PATH=$PATH:/usr/bin ls",
		"PATH+=/usr/bin ls",
		"PATH=/usr/bin:/tmp; PATH=/bin; ls",
		"env PATH=/bin:. ls",
		"export PATH=/tmp:/usr/bin; ls",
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

func TestForLoopOverLiteralItemsIsReadOnly(t *testing.T) {
	for _, command := range []string{
		"for f in a.tar b.tar; do tar -tf $f; done",
		"for f in a.tar b.tar; do tar -tf \"$f\"; done",
		"for ns in default web; do kubectl get pods -n $ns; done",
		"for f in /etc/hosts; do tail -n 5 $f; done",
		"for f in a.tar; do tar -tf $f; done; for f in b.tar; do tar -tf $f; done",
		"for f in a.tar; do tar -tf $f 2>/dev/null; done",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err != nil {
			t.Errorf("%q = %v, want read-only", command, err)
		}
	}
}

func TestForLoopWithUnknownOrUnsafeItemsIsRefused(t *testing.T) {
	for _, command := range []string{
		"for f in $(ls); do tar -tf $f; done",
		"for f in $LIST; do tar -tf $f; done",
		"for f in; do tar -tf $f; done",
		"for f in *.tar; do tar -tf $f; done",
		"for f in {a,b}; do tar -tf $f; done",
		"for f in \"a b\"; do tar -tf $f; done",
		"for f in --version; do tar -tf $f; done",
		"for f in a.tar -f; do tar -tf $f; done",
		"for f in a.tar host:x; do tar -tf $f; done",
		"for k in text json; do kubectl get secret db -o $k; done",
		"for f in a.tar; do tar -tf $f; done; tar -tf $f",
		"for t in echo; do t=rm; $t -rf /x; done",
		"for t in echo; do printf -v t rm; $t -rf /x; done",
		"for t in echo; do printf -v 't' rm; $t -rf /x; done",
		"for t in echo; do printf -vt rm; $t -rf /x; done",
		"for t in echo; do \"printf\" -v t rm; $t -rf /x; done",
		"for t in echo; do printf -v \"$v\" rm; $t -rf /x; done",
		"for t in echo; do export \"t=rm\"; $t -rf /x; done",
		"for t in +%s; do ((t=123100002030)); date $t; done",
		"for t in +%s; do let t=123100002030; date $t; done",
		"for t in +%s; do let \"t=123100002030\"; date $t; done",
		"for t in +%s; do echo $((t=123100002030)); date $t; done",
		"for t in echo; do ((t++)); $t -rf /x; done",
		"for t in echo; do ((--t)); $t -rf /x; done",
		"for t in date; do for t in $(cat x); do $t; done; done",
		"x=printf; for t in echo; do $x -v t rm; $t -rf /x; done",
		"for t in echo; do {printf,-v,t,rm}; $t -rf /x; done",
		`for t in echo; do printf -v \t rm; $t -rf /x; done`,
		`for t in echo; do printf -v $'\x74' rm; $t -rf /x; done`,
		`for t in echo; do print\f -v t rm; $t -rf /x; done`,
		`for t in echo; do p\rintf -v t rm; $t -rf /x; done`,
		"for _ in echo; do true rm; $_ -rf /x; done",
		"x='t=123100002030'; for t in +%s; do ((x)); date $t; done",
		"for tool in date uptime; do $tool; done",
		"for f in a.tar b.tar; do printf '%s\\n' \"$f\"; tar -tf \"$f\"; done",
		"for t in printf; do $t -v t rm; $t -rf /x; done",
		"for t in echo; do printf {-v,t,rm}; $t -rf /x; done",
		"for t in +%s; do printf '1%n' t; date ${t}0101000; done",
		"for t in +%s; do echo {t}>/dev/null; date ${t}101000; done",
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

func TestCredentialPathDetection(t *testing.T) {
	for path, want := range map[string]bool{
		"/home/u/.ssh/id_rsa":              true,
		"/home/u/.ssh/id_ed25519.pub":      false,
		"~/.aws/credentials":               true,
		`C:\Users\u\.kube\config`:          true,
		"/etc/shadow":                      true,
		"/etc/ssh/sshd_config":             false,
		"/etc/nginx/nginx.conf":            false,
		"~/.docker/config.json":            true,
		"~/.git-credentials":               true,
		"~/.ssh/somekey":                   true,
		"~/.gnupg/private-keys-v1.d/X.key": true,
		"~/.gnupg/secring.gpg":             true,
		"/home/u/.gnupg/trustdb.gpg":       true,
		"~/.config/gcloud/credentials":     false,
	} {
		if got := shell.IsCredentialPath(path); got != want {
			t.Errorf("IsCredentialPath(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestCredentialPathsAreRefusedUnlessMetadataOnly(t *testing.T) {
	for _, command := range []string{
		"cat ~/.ssh/id_ed25519",
		"cat /root/.aws/credentials",
		"grep token ~/.kube/config",
		"cat < ~/.netrc",
		"sudo cat ~/.pgpass",
		"cat ~/.docker/config.json",
		"cat ~/.gnupg/private-keys-v1.d/X.key",
		"cat ~/.gnupg/secring.gpg",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err == nil {
			t.Errorf("%q = nil, want it refused", command)
		}
	}
	for _, command := range []string{
		"ls -l ~/.ssh/id_ed25519",
		"stat ~/.aws/credentials",
		"test -f ~/.kube/config",
		"realpath ~/.ssh/id_ed25519",
		"readlink -f ~/.ssh/id_ed25519",
		"basename ~/.ssh/id_ed25519",
		"dirname ~/.ssh/id_ed25519",
		"getfacl ~/.ssh/id_ed25519",
		"lsattr ~/.ssh/id_ed25519",
		"cat ~/.ssh/id_ed25519.pub",
		"kubectl --kubeconfig ~/.kube/config get pods",
		"kubectl get pods --kubeconfig=/root/.kube/config",
		"helm --kubeconfig ~/.kube/config list",
		"helm --kubeconfig=/root/.kube/config list",
		"argocd --config ~/.kube/config app list",
		"docker --config ~/.docker/config.json ps",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err != nil {
			t.Errorf("%q = %v, want read-only", command, err)
		}
	}
}

func TestCurlLongOptionsWithEqualsAreChecked(t *testing.T) {
	for _, command := range []string{
		"curl --request=POST https://example.com/api",
		"curl --data=x https://example.com",
		"curl --data-binary=@file https://example.com",
		"curl --json={} https://example.com",
		"curl --output=/tmp/page.html https://example.com",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err == nil {
			t.Errorf("%q = nil, want it refused", command)
		}
	}
	for _, command := range []string{
		"curl --request=GET https://example.com",
		"curl --request=HEAD https://example.com",
		"curl --output=/dev/null https://example.com",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err != nil {
			t.Errorf("%q = %v, want read-only", command, err)
		}
	}
}

func TestDockerFollowAllowsComposeFiles(t *testing.T) {
	for _, command := range []string{
		"docker compose -f compose.yaml ps",
		"docker compose --file compose.yaml logs api",
		"docker compose -f compose.yaml --file other.yaml config",
		"docker compose --file=compose.yaml ps",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err != nil {
			t.Errorf("%q = %v, want read-only", command, err)
		}
	}
	for _, command := range []string{
		"docker logs -f web",
		"docker compose logs -f",
		"docker compose -f compose.yaml logs -f api",
		"docker compose --follow",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err == nil {
			t.Errorf("%q = nil, want it refused", command)
		}
	}
}

func TestKubectlFollowFlagsAreRefusedOnlyForLogs(t *testing.T) {
	for _, command := range []string{
		"kubectl get -f deployment.yaml",
		"kubectl get --filename=deployment.yaml -n web",
		"kubectl describe -f service.yaml",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err != nil {
			t.Errorf("%q = %v, want read-only", command, err)
		}
	}
	for _, command := range []string{
		"kubectl logs -f deploy/api",
		"kubectl logs --follow deploy/api",
		"kubectl logs --follow=true deploy/api",
		"kubectl get pods -w",
		"kubectl get pods -i",
		"kubectl get pods -t",
		"kubectl get pods --watch-only",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err == nil {
			t.Errorf("%q = nil, want it refused", command)
		}
	}
}

func TestKubectlSecretDetectionIgnoresFlagValues(t *testing.T) {
	for _, command := range []string{
		"kubectl get pods -n secret -o json",
		"kubectl get -n secret pods -o yaml",
		"kubectl get pods -l secret=yes -o json",
		"kubectl get secrets -n web",
		"kubectl describe secret db-creds -n web",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err != nil {
			t.Errorf("%q = %v, want read-only", command, err)
		}
	}
	for _, command := range []string{
		"kubectl get secret -n web -o yaml",
		"kubectl get secrets -o json",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err == nil {
			t.Errorf("%q = nil, want it refused", command)
		}
	}
}

func TestOpenArgumentsAfterDoubleDashAreNotOptions(t *testing.T) {
	for _, command := range []string{
		`git log -- "$REF"`,
		`git log -- $REF`,
		`git log "prefix$REF"`,
	} {
		if err := shell.ReadOnly(shell.Sh, command); err != nil {
			t.Errorf("%q = %v, want read-only", command, err)
		}
	}
	for _, command := range []string{
		`git log "-$REF"`,
		`git log -"$REF"`,
		`git log "$REF"`,
		`git log $REF`,
	} {
		if err := shell.ReadOnly(shell.Sh, command); err == nil {
			t.Errorf("%q = nil, want it refused", command)
		}
	}
}

func TestSedPrintScriptsPass(t *testing.T) {
	for _, command := range []string{
		"sed -n -e '10,20p' -e '40p' /etc/hosts",
		"sed -n --expression '/error/p' --expression '$p' app.log",
		"sed -n '1p;$p' app.log",
		"sed -n '/start/,/end/p' app.log",
		"sed -n -e 's/a/b/' app.log",
		"sed 's/^/  /' file",
		"sed 's/a/b/g' file",
		"sed -n 's/foo/bar/p' file",
		"sed -E 's|http://[^ ]+|URL|gi' file",
		"sed '1,10s/a;b/c;d/2' file",
		"sed 's/a\\/b/c\\/d/g;1,5p' file",
		"sed '/start/,/end/s/old/new/I' file",
		"sed 's/a/b/2g' file",
		"sed --version",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err != nil {
			t.Errorf("%q = %v, want read-only", command, err)
		}
	}
	for _, command := range []string{
		"sed -i.bak 's/a/b/' file",
		"sed --in-place 's/a/b/' file",
		"sed -s 'p' file",
		"sed -f script.sed file",
		"sed -n '1p;w out' app.log",
		"sed --version 's/a/b/w out' file",
		"sed 's/a/b/gw out' file",
		"sed 's/a/b/e' file",
		"sed 's/a/b/ge' file",
		"sed 's/a/b/W out' file",
		"sed '1p;w out' file",
		"sed '1p;W out' file",
		"sed '1p;r /etc/passwd' file",
		"sed '1p;R /etc/passwd' file",
		"sed '1p;e id' file",
		"sed 's/a/b/\ne id' file",
		"sed 's/a/b' file",
		"sed 's/a/b/x' file",
		"sed 's/[a/b/' file",
		"sed 's/a/b/0' file",
		"sed 's/[\\]/]/w out/g' file",
		"sed '/x/w out' file",
		"sed 's/[[...]]/A/;s|.]]/B/w out|x|' file",
		"sed 's/[[.a.[]/x/' file",
		"sed 's/[a/b]/x/g' file",
		"sed 's/[[:alpha:]/]/x/g' file",
		"sed '/\\c[*/e id #]/p' file",
		"sed 's/\\c[*/e id #]/x/' file",
		"sed '/\\cA/p' file",
		"sed 's/\\cA/x/' file",
		"sed 's/[\\c*]/x/' file",
		"sed '/[a/b]/p' file",
		"sed 's/[[:al/pha:]]/x/' file",
		"sed 's:[[:alpha:]]:x:' file",
		"sed 's/[[:al\\cpha:]]/x/' file",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err == nil {
			t.Errorf("%q = nil, want it refused", command)
		}
	}
}

func TestAwkValuesAndOperatorsPass(t *testing.T) {
	for _, command := range []string{
		"awk -F: '{print $1}' /etc/passwd",
		"awk -v n=3 'NR>1 {print $0}' app.log",
		"awk --field-separator=, '{print $2}' app.log",
		"awk --assign n=3 'NR>1' app.log",
		"awk '/error|warn/ {print}' app.log",
		"awk '{print $1 ~ /a|b/}' f",
		"awk '{ if ($1 > 10) print $2 }' app.log",
		"awk '{print /a|b/}' f",
		"awk '1\n/x/' f",
		"awk 'NR>=29 && NR<=174' app.log",
		"awk 'NR>=29 && NR<=174 {print $1}' app.log",
		"awk 'NR >= 29 && NR <= 174 {print}' app.log",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err != nil {
			t.Errorf("%q = %v, want read-only", command, err)
		}
	}
	for _, command := range []string{
		"awk -f prog.awk app.log",
		"awk --file prog.awk app.log",
		"awk -i inplace '{print}' app.log",
		"awk --include lib.awk '{print}' app.log",
		"awk -l lib '{print}' app.log",
		"awk --load lib '{print}' app.log",
		"awk -E prog.awk app.log",
		"awk --exec prog.awk app.log",
		"awk -o out.awk '{print}' app.log",
		"awk --pretty-print '{print}' app.log",
		"awk -d '{print}' app.log",
		"awk --dump-variables '{print}' app.log",
		"awk -p '{print}' app.log",
		"awk --profile '{print}' app.log",
		"awk 'BEGIN{system(\"reboot\")}'",
		"awk '{getline; print}' app.log",
		"awk '{close(\"x\"); print}' app.log",
		"awk '@include \"lib\"'",
		"awk '@load \"lib\"'",
		"awk '{print $1 > \"/tmp/out\"}' app.log",
		"awk '{print $1 >> \"/tmp/out\"}' app.log",
		"awk '{print $1 | \"sh\"}' app.log",
		"awk '{print $0 ~ /\"/ > \"out\"}' f",
		"awk '{printf \"%s\", $1 |& \"sh\"}' app.log",
		"awk '{print 8 /2 > \"out\"; x = 1/1}' app.log",
		"awk $'{print 8 \r/2 > \"out\"; x = 1/1}' f",
		"awk '{print 8 \\\n/2 > \"out\"; x = 1/1}' f",
		"awk '1\n/\"/{print > \"out\"}' f",
		"awk '{print /\"/ > \"out\"}' f",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err == nil {
			t.Errorf("%q = nil, want it refused", command)
		}
	}
}

func TestAwkAllowsWordsContainingSystem(t *testing.T) {
	for _, command := range []string{
		"awk '/systemd/ {print $1}' app.log",
		"awk '$1 == \"filesystem\" {print $2}' app.log",
		"awk '/ecosystem/ {print}' app.log",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err != nil {
			t.Errorf("%q = %v, want read-only", command, err)
		}
	}
}

func TestAwkRefusesSystemCall(t *testing.T) {
	for _, command := range []string{
		"awk 'BEGIN { system(\"id\") }'",
		"awk 'BEGIN { system (\"id\") }'",
		"awk '{system(\"whoami\")}'",
		"awk 'BEGIN { system\n(\"id\") }'",
		"awk 'BEGIN{system\\\n(\"id\")}'",
		"awk 'BEGIN{system/*x*/(\"id\")}'",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err == nil {
			t.Errorf("%q = nil, want it refused", command)
		}
	}
}

func TestCloudAndGitReadOnlySubcommandsPass(t *testing.T) {
	for _, command := range []string{
		"aws s3 ls s3://bucket",
		"az network vnet list",
		"gcloud compute networks subnets list",
		"gcloud logging read 'severity>=ERROR' --limit 10",
		"git stash list",
		"git stash show -p",
		"git worktree list",
		"git config --list",
		"git config -l --show-origin",
		"git config --get user.name",
		"git config --get-all core.editor",
		"git config --get-regexp '^user\\.'",
		"git config --get-urlmatch http https://example.com",
		"git config --show-scope --list",
		"git config --show-origin user.name",
		"git config --global user.name",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err != nil {
			t.Errorf("%q = %v, want read-only", command, err)
		}
	}
	for _, command := range []string{
		"aws s3 rb s3://bucket --force",
		"aws s3 cp a s3://bucket",
		"gcloud logging write mylog hello",
		"git stash push -m x",
		"git stash drop",
		"git worktree add ../other",
		"git config user.name x",
		"git config --global user.name x",
		"git config --unset user.name",
		"git config --unset-all core.editor",
		"git config --add multi.value x",
		"git config --replace-all user.name x",
		"git config --edit",
		"git config -e",
		"git config --rename-section a.b c.d",
		"git config --remove-section a.b",
		"git config --fixed-value --get user.name x",
		"git config edit",
		"git config set user.name x",
		"git config unset user.name",
		"git config --show-origin user.name x",
		"git config --show-scope user.name x",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err == nil {
			t.Errorf("%q = nil, want it refused", command)
		}
	}
}

func TestSudoOptionsWithValuesPass(t *testing.T) {
	for _, command := range []string{
		"sudo -c class ls /tmp",
		"sudo --login-class class ls /tmp",
		"sudo --close-from 3 true",
		"sudo --command-timeout 10 ls /tmp",
		"sudo --role admin ls /tmp",
		"sudo --type user ls /tmp",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err != nil {
			t.Errorf("%q = %v, want read-only", command, err)
		}
	}
	for _, command := range []string{
		"sudo --role admin rm -rf /tmp/x",
		"sudo -c class tee f",
		"sudo --login-class class sh -c 'rm x'",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err == nil {
			t.Errorf("%q = nil, want it refused", command)
		}
	}
}

func TestPowerShellSecretCmdletsAndQuotes(t *testing.T) {
	for _, command := range []string{
		"Get-SecretInfo -Vault MyVault",
		"Get-Clipboard",
	} {
		if err := shell.ReadOnly(shell.PowerShell, command); err == nil {
			t.Errorf("PowerShell %q = nil, want it refused", command)
		}
	}
	script, err := shell.Parse(shell.PowerShell, `Get-Content 'C:\temp\a'''`)
	if err != nil {
		t.Fatalf("Parse(%q) = %v, want nil", `Get-Content 'C:\temp\a'''`, err)
	}
	if len(script.Calls) != 1 || len(script.Calls[0].Args) != 1 {
		t.Fatalf("Parse(%q) = %+v, want one call with one argument", `Get-Content 'C:\temp\a'''`, script.Calls)
	}
	if got := script.Calls[0].Args[0].Text; got != `C:\temp\a'` {
		t.Errorf("argument = %q, want %q", got, `C:\temp\a'`)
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

func TestCommandReadsOnlyProgramLocations(t *testing.T) {
	for _, command := range []string{
		"command -v zstd python3",
		"command -V ls",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err != nil {
			t.Errorf("%q = %v, want read-only", command, err)
		}
	}
	for _, command := range []string{
		"command",
		"command rm -rf /tmp/x",
		"command -p rm -rf /tmp/x",
		"command --version",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err == nil {
			t.Errorf("%q = nil, want it refused", command)
		}
	}
}

func TestZstdReadsOnlyDecompressedStdoutListsTestsOrVersion(t *testing.T) {
	for _, command := range []string{
		"zstd -dc archive.zst",
		"zstd -d -c archive.zst",
		"zstd -dcf archive.zst",
		"zstd --decompress --stdout archive.zst",
		"tail -c +13 archive.zst | zstd -dc",
		"zstd -l archive.zst",
		"zstd --list archive.zst",
		"zstd -t archive.zst",
		"zstd --test archive.zst",
		"zstd --version",
		"zstdcat archive.zst",
		"zstdcat -f archive.zst",
		"unzstd -c archive.zst",
		"unzstd --stdout archive.zst",
		"unzstd -t archive.zst",
		"unzstd --version",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err != nil {
			t.Errorf("%q = %v, want read-only", command, err)
		}
	}
	for _, command := range []string{
		"zstd archive.zst",
		"zstd -c archive.zst",
		"zstd -d archive.zst",
		"zstd -df archive.zst",
		"zstd -d -o out archive.zst",
		"zstd --output-dir=out archive.zst",
		"zstd --rm archive.zst",
		"zstd -dc --output out archive.zst",
		"zstd -19 archive.zst",
		"zstd --decompress=archive.zst",
		"zstdcat -o out archive.zst",
		"unzstd archive.zst",
		"unzstd -d archive.zst",
		"unzstd -o out archive.zst",
		"zstd -t -d archive.zst",
		"zstd -td archive.zst",
		"unzstd -l -d archive.zst",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err == nil {
			t.Errorf("%q = nil, want it refused", command)
		}
	}
}

func TestTarOnlyListsExtractsToStdoutOrShowsVersion(t *testing.T) {
	for _, command := range []string{
		"tar -tz",
		"tar tz",
		"tar -tzf archive.tar",
		"tar tzf archive.tar",
		"tar -xzO member",
		"tar xzO member",
		"tar xfO archive.tar",
		"tar -xOf archive.tar member",
		"tar -tf -",
		"tar --list --file archive.tar",
		"tar --list --file=archive.tar",
		"tar --extract --to-stdout --file=archive.tar member",
		"tar --version",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err != nil {
			t.Errorf("%q = %v, want read-only", command, err)
		}
	}
	for _, command := range []string{
		"tar -xf archive.tar",
		"tar xzf archive.tar",
		"tar -xzf archive.tar",
		"tar -cf archive.tar file",
		"tar -czf archive.tar file",
		"tar -x -f archive.tar member",
		"tar --extract --file=archive.tar member",
		"tar --to-stdout --file=archive.tar member",
		"tar -f archive.tar",
		"tar -xO --to-command=sh -f archive.tar",
		"tar -xO --to-command sh -f archive.tar",
		"tar -xO --to-c=sh -f archive.tar",
		"tar -xO --use-compress-program=sh -f archive.tar",
		"tar -xO --use-compress-prog=sh -f archive.tar",
		"tar -xO -I sh -f archive.tar",
		"tar -xO -F sh -f archive.tar",
		"tar -xO --checkpoint-action=exec=sh -f archive.tar",
		"tar -xO --checkpoint-a=exec=sh -f archive.tar",
		"tar --checkpoint-action=exec=sh -tf archive.tar",
		"tar -xO --info-script=sh -f archive.tar",
		"tar -xO --index-file=/tmp/out -f archive.tar",
		"tar -xO --new-volume-script=sh -f archive.tar",
		"tar -xO --rsh-command=sh -f archive.tar",
		"tar -xO --remove-files -f archive.tar",
		"tar -xO --unknown -f archive.tar",
		"tar tfI archive.tar sh",
		"tar tfF archive.tar sh",
		"tar -tf host:archive.tar",
		"tar tf host:archive.tar",
		"tar --list --file=host:archive.tar",
		"tar --list --file host:archive.tar",
		"tar -tfhost:archive.tar",
		`for x in :a.tar; do tar -tf "host$x"; done`,
		"X=$(echo --index-file=/tmp/out); tar -tf -- $X",
		"X=$(echo --index-file=/tmp/out); tar tf -- $X",
		"X=$(echo --index-file=/tmp/out); tar -t --file -- $X",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err == nil {
			t.Errorf("%q = nil, want it refused", command)
		}
	}
}

func TestDpkgOnlyRunsQueries(t *testing.T) {
	for _, command := range []string{
		"dpkg -l",
		"dpkg -l nginx",
		"dpkg --list",
		"dpkg -L nginx",
		"dpkg -s nginx",
		"dpkg -S /bin/ls",
		"dpkg -p nginx",
		"dpkg -I pkg.deb",
		"dpkg -c pkg.deb",
		"dpkg --get-selections",
		"dpkg --version",
		"dpkg --no-pager -l",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err != nil {
			t.Errorf("%q = %v, want read-only", command, err)
		}
	}
	for _, command := range []string{
		"dpkg",
		"dpkg nginx",
		"dpkg -i pkg.deb",
		"dpkg -r nginx",
		"dpkg -P nginx",
		"dpkg --purge nginx",
		"dpkg --unpack pkg.deb",
		"dpkg --configure -a",
		"dpkg --set-selections",
		"dpkg --remove nginx",
		"dpkg --install pkg.deb",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err == nil {
			t.Errorf("%q = nil, want it refused", command)
		}
	}
}

func TestDateAcceptsInputValuesAndRefusesClockChanges(t *testing.T) {
	for _, command := range []string{
		"date",
		"date -u",
		"date -uR",
		"date -u +%Y-%m-%d",
		"date -u -d @1797361592",
		"date -ud @0",
		"date -d '1 hour ago' +%s",
		"date --date=@1797361592",
		"date --date @1797361592 +%s",
		"date -r /etc/hosts +%s",
		"date -r 1797361592",
		"date --reference=/etc/hosts +%s",
		"date -v+1d +%s",
		"date -Iseconds",
		"date --iso-8601=seconds",
		"date --version",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err != nil {
			t.Errorf("%q = %v, want read-only", command, err)
		}
	}
	for _, command := range []string{
		"date 010100002030",
		"date -s @0",
		"date -s@0",
		"date -us @0",
		"date --set @0",
		"date --set=@0",
		"date --se @0",
		"date -u 010100002030",
		"date -- 010100002030",
		"date --bogus",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err == nil {
			t.Errorf("%q = nil, want it refused", command)
		}
	}
}

func TestProxmoxBackupManagerReadsVersionAndTaskList(t *testing.T) {
	for _, command := range []string{
		"proxmox-backup-manager version",
		"proxmox-backup-manager task list",
		"proxmox-backup-manager task list --all",
		"proxmox-backup-manager task list --all --limit 500",
		"proxmox-backup-manager task list --limit 30",
		"proxmox-backup-manager task list --limit=30",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err != nil {
			t.Errorf("%q = %v, want read-only", command, err)
		}
	}
	for _, command := range []string{
		"proxmox-backup-manager",
		"proxmox-backup-manager versions",
		"proxmox-backup-manager version --all",
		"proxmox-backup-manager task stop x",
		"proxmox-backup-manager task status x",
		"proxmox-backup-manager datastore destroy phoenix",
		"proxmox-backup-manager datastore show phoenix",
		"proxmox-backup-manager task list --limit",
		"proxmox-backup-manager task list --unknown",
		"proxmox-backup-manager task list extra",
		"proxmox-backup-manager task list --all=1",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err == nil {
			t.Errorf("%q = nil, want it refused", command)
		}
	}
}

func TestProxmoxBackupDebugReadsInspectAndAPIGet(t *testing.T) {
	for _, command := range []string{
		"proxmox-backup-debug --version",
		"proxmox-backup-debug -V",
		"proxmox-backup-debug --help",
		"proxmox-backup-debug help",
		"proxmox-backup-debug inspect file /phoenix/ns/x/index.json.blob",
		"proxmox-backup-debug inspect file /phoenix/ns/x/index.json.blob --output-format json",
		"proxmox-backup-debug inspect file /phoenix/ns/x/index.json.blob --output-format json-pretty",
		"proxmox-backup-debug inspect file --output-format=json /phoenix/ns/x/index.json.blob",
		"proxmox-backup-debug inspect file --keyfile /etc/pbs/keyfile /phoenix/ns/x/index.json.blob",
		"proxmox-backup-debug inspect file --decode - /phoenix/ns/x/index.json.blob",
		"proxmox-backup-debug inspect file --decode=- /phoenix/ns/x/index.json.blob",
		"proxmox-backup-debug inspect chunk /phoenix/ns/x/chunk",
		"proxmox-backup-debug inspect device /dev/sda",
		"proxmox-backup-debug api get /nodes/localhost/status",
		"proxmox-backup-debug api get --output-format json /nodes/localhost/status",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err != nil {
			t.Errorf("%q = %v, want read-only", command, err)
		}
	}
	for _, command := range []string{
		"proxmox-backup-debug",
		"proxmox-backup-debug run /x",
		"proxmox-backup-debug inspect",
		"proxmox-backup-debug inspect list /path",
		"proxmox-backup-debug inspect file",
		"proxmox-backup-debug inspect file /phoenix/ns/a /phoenix/ns/b",
		"proxmox-backup-debug inspect file --decode /tmp/out /phoenix/ns/x/index.json.blob",
		"proxmox-backup-debug inspect file --decode=/tmp/out /phoenix/ns/x/index.json.blob",
		"proxmox-backup-debug inspect file --decode",
		"proxmox-backup-debug inspect file --output-format xml /phoenix/ns/x/index.json.blob",
		"proxmox-backup-debug inspect file --unknown /phoenix/ns/x/index.json.blob",
		"proxmox-backup-debug inspect file --keyfile --decode /path",
		"proxmox-backup-debug inspect chunk --decode /tmp/out /path",
		"proxmox-backup-debug inspect chunk /a /b",
		"proxmox-backup-debug inspect device --output-format json /dev/sda",
		"proxmox-backup-debug api create /nodes/x",
		"proxmox-backup-debug api delete /nodes/x",
		"proxmox-backup-debug api post /x",
		"proxmox-backup-debug api get /x /y",
		"proxmox-backup-debug api get --data x /x",
		"proxmox-backup-debug api get /x --output-format xml",
		"proxmox-backup-debug api get",
	} {
		if err := shell.ReadOnly(shell.Sh, command); err == nil {
			t.Errorf("%q = nil, want it refused", command)
		}
	}
}
