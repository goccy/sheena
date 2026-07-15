package fs

import "testing"

func TestClean(t *testing.T) {
	cases := map[string]string{
		"a":            "/a",
		"/a":           "/a",
		"a/b":          "/a/b",
		"/a/b/":        "/a/b",
		"/a/../b":      "/b",
		"/../../etc":   "/etc",
		"a/../../../x": "/x",
		".":            "/",
		"":             "/",
		"/":            "/",
		"./a/./b":      "/a/b",
	}
	for in, want := range cases {
		if got := Clean(in); got != want {
			t.Errorf("Clean(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestResolve(t *testing.T) {
	cases := []struct{ dir, name, want string }{
		{"/work", "a.txt", "/work/a.txt"},
		{"/work", "/abs.txt", "/abs.txt"},
		{"/work", "../a.txt", "/a.txt"},
		{"", "a.txt", "/a.txt"},
		{"/work/sub", "../../../etc", "/etc"},
		{"/work", "./x", "/work/x"},
	}
	for _, c := range cases {
		if got := Resolve(c.dir, c.name); got != c.want {
			t.Errorf("Resolve(%q, %q) = %q, want %q", c.dir, c.name, got, c.want)
		}
	}
}
