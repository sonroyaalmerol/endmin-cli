package settings

import "testing"

func TestDirNameIsPortable(t *testing.T) {
	tests := []struct {
		name string
		cwd  string
		want string
	}{
		{name: "unix absolute", cwd: "/home/user/repo", want: "--home-user-repo--"},
		{name: "unix root", cwd: "/", want: "----"},
		{name: "relative", cwd: "src/pkg", want: "--src-pkg--"},
		{name: "windows drive", cwd: `C:\Users\runner\repo`, want: "--C-Users-runner-repo--"},
		{name: "windows volume slash", cwd: "C:/Users/runner/repo", want: "--C-Users-runner-repo--"},
		{name: "windows unc", cwd: `\\server\share\repo`, want: "--server-share-repo--"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := dirName(tt.cwd); got != tt.want {
				t.Fatalf("dirName(%q) = %q, want %q", tt.cwd, got, tt.want)
			}
		})
	}
}
