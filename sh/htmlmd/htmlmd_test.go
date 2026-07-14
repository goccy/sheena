package htmlmd_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/net"
	"github.com/goccy/sheena/sh"
	"github.com/goccy/sheena/sh/htmlmd"
)

func run(fsys fs.FS, access *net.Access, stdin string, args ...string) (string, string, int) {
	if fsys == nil {
		fsys = fs.Mem()
	}
	var out, errb strings.Builder
	ec := &sh.ExecContext{
		Ctx:    context.Background(),
		Args:   append([]string{"html-to-markdown"}, args...),
		Dir:    "/",
		Stdin:  strings.NewReader(stdin),
		Stdout: &out,
		Stderr: &errb,
		FS:     fsys,
		Net:    access,
	}
	err := htmlmd.HTMLToMarkdown.Run(ec)
	code := 0
	var ee *sh.ExitError
	if errors.As(err, &ee) {
		code = ee.Code
	} else if err != nil {
		code = 1
	}
	return out.String(), errb.String(), code
}

func TestName(t *testing.T) {
	if htmlmd.HTMLToMarkdown.Name() != "html-to-markdown" {
		t.Fatalf("name = %q", htmlmd.HTMLToMarkdown.Name())
	}
}

func TestStdinAndFile(t *testing.T) {
	if out, _, _ := run(nil, nil, "<h1>Title</h1><p>Hello <b>world</b></p>"); !strings.Contains(out, "# Title") || !strings.Contains(out, "**world**") {
		t.Errorf("stdin = %q", out)
	}
	fsys := fs.Mem().Seed(map[string]string{"/page.html": "<a href='https://x'>link</a>"})
	if out, _, _ := run(fsys, nil, "", "page.html"); !strings.Contains(out, "[link](https://x)") {
		t.Errorf("file = %q", out)
	}
	if _, _, code := run(nil, nil, "", "missing.html"); code != 1 {
		t.Error("missing file")
	}
}

type errRW struct{}

func (errRW) Read([]byte) (int, error)  { return 0, errors.New("read fail") }
func (errRW) Write([]byte) (int, error) { return 0, errors.New("write fail") }

func TestIOErrors(t *testing.T) {
	// Stdin read failure.
	ec := &sh.ExecContext{
		Ctx: context.Background(), Args: []string{"html-to-markdown"},
		Dir: "/", Stdin: errRW{}, Stdout: &strings.Builder{}, Stderr: &strings.Builder{}, FS: fs.Mem(),
	}
	if err := htmlmd.HTMLToMarkdown.Run(ec); err == nil {
		t.Error("stdin read error should fail")
	}
	// Stdout write failure.
	ec2 := &sh.ExecContext{
		Ctx: context.Background(), Args: []string{"html-to-markdown"},
		Dir: "/", Stdin: strings.NewReader("<p>hi</p>"), Stdout: errRW{}, Stderr: &strings.Builder{}, FS: fs.Mem(),
	}
	if err := htmlmd.HTMLToMarkdown.Run(ec2); err == nil {
		t.Error("stdout write error should fail")
	}
}

func TestFetch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<h2>Fetched</h2>"))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())
	access := net.Compile([]*net.AllowPolicy{net.Allow(u.Hostname()).Port(port).AllowPrivateIP()}, nil)

	if out, _, code := run(nil, access, "", srv.URL); code != 0 || !strings.Contains(out, "## Fetched") {
		t.Errorf("fetch = %q code=%d", out, code)
	}
	// Fetch with network disabled.
	if _, _, code := run(nil, nil, "", "http://example.com"); code != 1 {
		t.Error("fetch disabled")
	}
	// Host not allowed.
	if _, _, code := run(nil, net.Compile([]*net.AllowPolicy{net.Allow("other").AllowPrivateIP()}, nil), "", srv.URL); code != 1 {
		t.Error("host blocked")
	}
}
