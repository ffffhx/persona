package proto

import "testing"

func TestExpandHome(t *testing.T) {
	for _, c := range []struct{ in, home, want string }{
		{"~", "/home/user", "/home/user"},
		{"~/", "/home/user", "/home/user"},
		{"~/src/app", "/home/user", "/home/user/src/app"},
		{"~/src/../app", "/home/user", "/home/user/app"},
		{"/srv/app", "/home/user", "/srv/app"},
		{"", "/home/user", ""},
		{"~other/app", "/home/user", "~other/app"},
		{"src/~", "/home/user", "src/~"},
		// An unknown home leaves the path for whoever knows it (the node itself).
		{"~", "", "~"},
		{"~/src", "", "~/src"},
	} {
		if got := ExpandHome(c.in, c.home); got != c.want {
			t.Errorf("ExpandHome(%q, %q) = %q, want %q", c.in, c.home, got, c.want)
		}
	}
}
func TestExpandHomeWindowsNodePaths(t *testing.T) {
	for _, c := range []struct{ in, home, want string }{
		{"~", `C:\Users\me`, `C:\Users\me`},
		{"~/", `C:\Users\me`, `C:\Users\me`},
		{`~\`, `C:\Users\me`, `C:\Users\me`},
		{"~/src/app", `C:\Users\me`, `C:\Users\me\src\app`},
		{`~\src\app`, `C:\Users\me`, `C:\Users\me\src\app`},
		{"~/../me/.persona", `C:\Users\me`, `C:\Users\me\.persona`},
		{`~\..\me\.persona`, `C:\Users\me`, `C:\Users\me\.persona`},
		{"~/../../etc", `C:\Users\me`, `C:\etc`},
		{`~\src\..\app`, `c:/Users/me/`, `C:\Users\me\app`},
		{"~/src/app", `\\server\share\users\me`, `\\server\share\users\me\src\app`},
		{`~\src\app`, `\\server\share\users\me`, `\\server\share\users\me\src\app`},
		{"~/../../../other", `\\server\share\users\me`, `\\server\share\other`},
		{`~other\app`, `C:\Users\me`, `~other\app`},
	} {
		if got := ExpandHome(c.in, c.home); got != c.want {
			t.Errorf("ExpandHome(%q, %q) = %q, want %q", c.in, c.home, got, c.want)
		}
	}
}
