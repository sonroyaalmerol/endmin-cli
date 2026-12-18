package backup

import "testing"

func TestWindowsPathsGoBackToTheirDrive(t *testing.T) {
	inPlace := restorer{opts: RestoreOptions{InPlace: true}, drives: true}
	into := restorer{opts: RestoreOptions{Target: "D:/restore"}, drives: true}
	unix := restorer{opts: RestoreOptions{InPlace: true}}
	for _, c := range []struct {
		rs     restorer
		inside string
		want   string
	}{
		{inPlace, "/C", "C:"},
		{inPlace, "/C/Users/app/config.json", "C:/Users/app/config.json"},
		{into, "/C/Users/app/config.json", "D:/restore/C/Users/app/config.json"},
		{unix, "/etc/nginx/nginx.conf", "/etc/nginx/nginx.conf"},
	} {
		if got := c.rs.place(c.inside); got != c.want {
			t.Errorf("place(%q) = %q, want %q", c.inside, got, c.want)
		}
	}
	server := &SFTP{OnWindows: true}
	if got := server.at("C:/Users/app"); got != "/C:/Users/app" {
		t.Errorf("a Windows SFTP server is asked for %q, want /C:/Users/app", got)
	}
	if got := (&SFTP{}).at("/etc"); got != "/etc" {
		t.Errorf("a Unix SFTP server is asked for %q", got)
	}
	top := &entry{children: map[string]*entry{}}
	top.add(components("C:/Users/app"), "C:/Users/app", "")
	if drive := top.children["C"]; drive.at != "C:/" || drive.children["Users"].at != "C:/Users" {
		t.Errorf("the folders above C:/Users/app are read at %q and %q", drive.at, drive.children["Users"].at)
	}
}
