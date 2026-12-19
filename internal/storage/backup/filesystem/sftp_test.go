package filesystem

import "testing"

func TestServerPaths(t *testing.T) {
	server := &SFTP{OnWindows: true}
	if got := server.at("C:/Users/app"); got != "/C:/Users/app" {
		t.Errorf("a Windows SFTP server is asked for %q, want /C:/Users/app", got)
	}
	if got := (&SFTP{}).at("/etc"); got != "/etc" {
		t.Errorf("a Unix SFTP server is asked for %q", got)
	}
}
