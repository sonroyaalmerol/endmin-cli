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
	top := &entry{children: map[string]*entry{}}
	top.add(components("C:/Users/app"), "C:/Users/app", "")
	if drive := top.children["C"]; drive.at != "C:/" || drive.children["Users"].at != "C:/Users" {
		t.Errorf("the folders above C:/Users/app are read at %q and %q", drive.at, drive.children["Users"].at)
	}
}
