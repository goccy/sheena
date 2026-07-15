package sheena_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/goccy/sheena"
	"github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/net"
)

func TestResourceFS(t *testing.T) {
	sb, _ := sheena.New(sheena.Policy{FS: fs.Mem().Seed(map[string]string{"/a.txt": "hi"})})
	res := sb.Resources()
	if data, err := res.FS().ReadFile("/a.txt"); err != nil || string(data) != "hi" {
		t.Errorf("resource FS read = %q, %v", data, err)
	}
	// It is the same filesystem the sandbox uses.
	if res.FS() != sb.FS() {
		t.Error("Resource.FS should be the sandbox filesystem")
	}
}

func TestResourceHTTPClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())

	// Allowed policy: the resource client can reach the host.
	sb, _ := sheena.New(sheena.Policy{
		Network: sheena.NetworkPolicy{Allow: []*net.AllowPolicy{
			net.Allow(u.Hostname()).Port(port).AllowPrivateIP(),
		}},
	})
	resp, err := sb.Resources().HTTPClient().Get(srv.URL)
	if err != nil {
		t.Fatalf("allowed get: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "ok" {
		t.Errorf("body = %q", body)
	}

	// No network policy: the resource client denies everything.
	denied, _ := sheena.New(sheena.Policy{})
	if _, err := denied.Resources().HTTPClient().Get(srv.URL); err == nil {
		t.Error("default policy should deny network")
	}
	// Dialer is also denying by default.
	if _, err := denied.Resources().Dialer().Dial("tcp", u.Host); err == nil {
		t.Error("default dialer should deny")
	}
}

func TestResourceContext(t *testing.T) {
	// With a timeout, the derived context has a deadline.
	sb, _ := sheena.New(sheena.Policy{Limits: sheena.Limits{Timeout: time.Minute}})
	ctx, cancel := sb.Resources().Context(context.Background())
	defer cancel()
	if _, ok := ctx.Deadline(); !ok {
		t.Error("expected a deadline")
	}

	// Without a timeout, it is a plain cancelable context.
	sb2, _ := sheena.New(sheena.Policy{})
	ctx2, cancel2 := sb2.Resources().Context(context.Background())
	if _, ok := ctx2.Deadline(); ok {
		t.Error("no timeout should mean no deadline")
	}
	cancel2()
	if ctx2.Err() == nil {
		t.Error("cancel should cancel the context")
	}
}
