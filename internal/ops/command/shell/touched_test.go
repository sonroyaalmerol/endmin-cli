package shell_test

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
)

func TestChangesNameWhatAScriptWouldAlter(t *testing.T) {
	// The long name of a folder, which Windows may hand out short.
	root, err := filepath.EvalSymlinks(t.TempDir())
	must.OK(t, err)
	for command, want := range map[string][]shell.Change{
		"cat /etc/nginx/nginx.conf":                         nil,
		"echo x > /etc/motd":                                {{Path: "/etc/motd"}},
		"sudo sed -i 's/a/b/' /etc/ssh/sshd_config":         {{Path: "/etc/ssh/sshd_config", Elevated: true}},
		"sudo PATH=/usr/bin sed -i s/a/b/ /etc/app.conf":    {{Path: "/etc/app.conf", Elevated: true}},
		"sudo rm -rf /var/www/old && sudo mv /tmp/n /srv/x": {{Path: "/var/www/old", Elevated: true}, {Path: "/tmp/n", Elevated: true}, {Path: "/srv/x", Elevated: true}},
		"find /var/log/app -name '*.gz' -delete":            {{Path: "/var/log/app"}},
		"bash -c 'echo 1 | sudo tee /proc/sys/x'":           {{Path: "/proc/sys/x", Elevated: true}},
		"echo hi > /dev/null; systemctl restart nginx":      nil,
		"cd /etc && sudo cp new.conf app.conf":              {{Path: filepath.ToSlash(filepath.Join(root, "app.conf")), Elevated: true}, {Path: "/etc/app.conf", Elevated: true}},
		"touch notes.txt":                                   {{Path: filepath.ToSlash(filepath.Join(root, "notes.txt")), Own: true}},
		"mkdir -p /srv/a && chmod 0700 /srv/a":              {{Path: "/srv/a", Own: true}},
		"chmod -R go= /srv/b":                               {{Path: "/srv/b"}},
		"mkdir /srv/c && cp x /srv/c":                       {{Path: "/srv/c"}},
	} {
		got, unknown, err := shell.Changes(shell.Sh, command, shell.Where{Root: root})
		if err != nil || len(unknown) > 0 || !slices.Equal(got, want) {
			t.Errorf("%q changes %v (unknown %v, %v), want %v", command, got, unknown, err, want)
		}
	}
	if _, unknown, _ := shell.Changes(shell.Sh, "rm -rf \"$DIR\"", shell.Where{}); len(unknown) != 1 {
		t.Errorf("a path only known while the script runs was not reported: %v", unknown)
	}
	if _, unknown, _ := shell.Changes(shell.Sh, "rm notes.txt", shell.Where{}); len(unknown) != 1 {
		t.Errorf("a relative path on another host was not reported: %v", unknown)
	}
}

func BenchmarkChanges(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := shell.Changes(shell.Sh, "sudo sed -i 's/a/b/' /etc/nginx/nginx.conf && sudo systemctl reload nginx", shell.Where{}); err != nil {
			b.Fatal(err)
		}
	}
}

func TestChangesReadWindowsPaths(t *testing.T) {
	for command, want := range map[string][]shell.Change{
		`Set-Content -Path C:\ProgramData\app\app.conf -Value 1`: {{Path: "C:/ProgramData/app/app.conf"}},
		`Remove-Item -Recurse -Force 'C:\inetpub\old'`:           {{Path: "C:/inetpub/old"}},
		`Get-Content C:\app\app.conf | Out-File C:\app\copy.txt`: {{Path: "C:/app/copy.txt"}},
		`Get-Service W3SVC`: nil,
	} {
		got, unknown, err := shell.Changes(shell.PowerShell, command, shell.Where{})
		if err != nil || len(unknown) > 0 || !slices.Equal(got, want) {
			t.Errorf("%q changes %v (unknown %v, %v), want %v", command, got, unknown, err, want)
		}
	}
}
