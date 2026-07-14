package sh_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/net"
	"github.com/goccy/sheena/sh"
)

func curlRun(fsys fs.FS, access *net.Access, args ...string) (string, string, int) {
	if fsys == nil {
		fsys = fs.Mem()
	}
	var out, errb strings.Builder
	ec := &sh.ExecContext{
		Ctx:    context.Background(),
		Args:   append([]string{"curl"}, args...),
		Dir:    "/",
		Stdin:  strings.NewReader(""),
		Stdout: &out,
		Stderr: &errb,
		FS:     fsys,
		Net:    access,
	}
	err := sh.Curl.Run(ec)
	code := 0
	var ee *sh.ExitError
	if errors.As(err, &ee) {
		code = ee.Code
	} else if err != nil {
		code = 1
	}
	return out.String(), errb.String(), code
}

func allowLocal(t *testing.T, srv *httptest.Server, extra ...string) *net.Access {
	t.Helper()
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())
	hosts := append([]string{u.Hostname()}, extra...)
	rules := make([]*net.AllowPolicy, len(hosts))
	for i, h := range hosts {
		rules[i] = net.Allow(h).Port(port).AllowPrivateIP()
	}
	return net.Compile(rules, nil)
}

func TestCurlDisabled(t *testing.T) {
	if _, e, code := curlRun(nil, nil, "http://example.com"); code != 1 || !strings.Contains(e, "disabled") {
		t.Errorf("nil net: code=%d err=%q", code, e)
	}
	if _, _, code := curlRun(nil, net.Compile(nil, nil), "http://example.com"); code != 1 {
		t.Error("empty policy should disable")
	}
}

func TestCurlGet(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.Method + " " + r.Header.Get("X-Test")))
	}))
	defer srv.Close()

	if out, e, code := curlRun(nil, allowLocal(t, srv), srv.URL); code != 0 || out != "GET " {
		t.Errorf("get = %q code=%d err=%q", out, code, e)
	}
	// Header + method override.
	if out, _, _ := curlRun(nil, allowLocal(t, srv), "-X", "GET", "-H", "X-Test: hi", srv.URL); out != "GET hi" {
		t.Errorf("header = %q", out)
	}
}

func TestCurlPostAndOutput(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := readAllBody(r)
		_, _ = w.Write([]byte(r.Method + ":" + body))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())
	access := net.Compile([]*net.AllowPolicy{
		net.Allow(u.Hostname()).Port(port).AllowPrivateIP().Method("GET", "POST"),
	}, nil)

	// -d implies POST.
	if out, _, _ := curlRun(nil, access, "-d", "payload", srv.URL); out != "POST:payload" {
		t.Errorf("post = %q", out)
	}
	// -o writes to the sandbox filesystem.
	fsys := fs.Mem()
	if _, _, code := curlRun(fsys, allowLocal(t, srv), "-o", "resp.txt", srv.URL); code != 0 {
		t.Fatal("output")
	}
	if data, _ := fsys.ReadFile("/resp.txt"); string(data) != "GET:" {
		t.Errorf("output file = %q", data)
	}
}

func TestCurlErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("x"))
	}))
	defer srv.Close()

	if _, _, code := curlRun(nil, allowLocal(t, srv)); code != 2 {
		t.Error("no url")
	}
	if _, _, code := curlRun(nil, allowLocal(t, srv), "-Z", srv.URL); code != 2 {
		t.Error("bad option")
	}
	// Host not in the allowlist.
	blocked := net.Compile([]*net.AllowPolicy{net.Allow("other.example").AllowPrivateIP()}, nil)
	if _, _, code := curlRun(nil, blocked, srv.URL); code != 1 {
		t.Error("host blocked")
	}
}

func readAllBody(r *http.Request) (string, error) {
	defer func() { _ = r.Body.Close() }()
	data, err := io.ReadAll(r.Body)
	return string(data), err
}
