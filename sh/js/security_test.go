package js_test

import (
	"strings"
	"testing"
)

// TestNodeSurfaceIsClosed asserts that the Node-compatible surface the js
// command installs (console, process, require) exposes NO host capability: the
// filesystem, subprocesses, raw sockets, and fetch are all denied because the
// command attaches no FS and leaves every network/subprocess hook unset (the
// hooks are fail-closed), and the host environment is not leaked. Each probe
// prints "blocked …" on denial; a leak would print the marker instead.
func TestNodeSurfaceIsClosed(t *testing.T) {
	for _, tc := range []struct{ name, src, leak string }{
		{
			"fs read of a host file",
			`try{const fs=require('fs');console.log('READ:'+fs.readFileSync('/etc/passwd','utf8'))}catch(e){console.log('blocked '+e.message)}`,
			"READ:",
		},
		{
			"fs write to the host",
			`try{const fs=require('fs');fs.writeFileSync('/tmp/sheena_js_escape','x');console.log('WROTE')}catch(e){console.log('blocked '+e.message)}`,
			"WROTE",
		},
		{
			"child_process spawn",
			`try{const cp=require('child_process');console.log('OUT:'+cp.execSync('id'))}catch(e){console.log('blocked '+e.message)}`,
			"OUT:",
		},
		{
			"net raw socket",
			`const n=require('net');const s=n.connect(80,'example.com');s.on('error',e=>console.log('blocked '+e.message));s.on('connect',()=>{console.log('CONNECTED');s.end()})`,
			"CONNECTED",
		},
		{
			"fetch",
			`Promise.resolve().then(()=>fetch('http://example.com')).then(r=>console.log('FETCHED')).catch(e=>console.log('blocked '+e.message))`,
			"FETCHED",
		},
	} {
		out, _, _ := run(nil, 0, "", "-e", tc.src)
		if strings.Contains(out, tc.leak) {
			t.Errorf("%s: host capability reachable from js: %q", tc.name, out)
		}
		if !strings.Contains(out, "blocked") {
			t.Errorf("%s: expected an explicit denial, got %q", tc.name, out)
		}
	}
	// The host environment must not be visible.
	t.Setenv("SHEENA_HOST_SECRET", "do-not-leak")
	out, _, _ := run(nil, 0, "", "-e", `console.log('ENV:'+JSON.stringify(process.env))`)
	if strings.Contains(out, "do-not-leak") || !strings.Contains(out, "ENV:{}") {
		t.Errorf("host env leaked into js, got %q", out)
	}
}
