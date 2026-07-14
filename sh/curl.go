package sh

import (
	"io"
	"net/http"
	"strings"
)

type curlCmd struct{}

func (curlCmd) Name() string { return "curl" }

type curlOpts struct {
	url, method, data, output string
	headers                   []string
	head                      bool
}

// Run fetches a URL through the sandbox's network policy. Flags: -X method,
// -H "Name: Value" (repeatable), -d data (implies POST), -o file (write to the
// sandbox filesystem), -I (HEAD), -s (silent). Network access must be enabled
// in the policy.
func (curlCmd) Run(ec *ExecContext) error {
	if ec.Net == nil || !ec.Net.Enabled() {
		return ec.Fail(1, "curl: network access is disabled\n")
	}
	o, ok := parseCurlArgs(ec)
	if !ok {
		return Exit(2)
	}
	if o.url == "" {
		return ec.Fail(2, "curl: no URL specified\n")
	}

	method := o.method
	if method == "" {
		switch {
		case o.head:
			method = http.MethodHead
		case o.data != "":
			method = http.MethodPost
		default:
			method = http.MethodGet
		}
	}

	var body io.Reader
	if o.data != "" {
		body = strings.NewReader(o.data)
	}
	req, err := http.NewRequestWithContext(ec.Ctx, method, o.url, body)
	if err != nil {
		return ec.Fail(2, "curl: %v\n", err)
	}
	for _, h := range o.headers {
		if name, val, found := strings.Cut(h, ":"); found {
			req.Header.Set(strings.TrimSpace(name), strings.TrimSpace(val))
		}
	}

	resp, err := ec.Net.HTTPClient().Do(req)
	if err != nil {
		return ec.Fail(1, "curl: %v\n", err)
	}
	defer func() { _ = resp.Body.Close() }()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return ec.Fail(1, "curl: %v\n", err)
	}
	if o.output != "" {
		if werr := ec.FS.WriteFile(ec.Resolve(o.output), data, 0o644); werr != nil {
			return ec.Fail(1, "curl: %s: %s\n", o.output, errMsg(werr))
		}
		return nil
	}
	if _, werr := ec.Stdout.Write(data); werr != nil {
		return Exit(1)
	}
	return nil
}

func parseCurlArgs(ec *ExecContext) (curlOpts, bool) {
	var o curlOpts
	args := ec.Args[1:]
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-s" || a == "--silent":
			// accepted; there is no progress meter to silence
		case a == "-I" || a == "--head":
			o.head = true
		case a == "-X" || a == "--request":
			i++
			if i < len(args) {
				o.method = args[i]
			}
		case a == "-H" || a == "--header":
			i++
			if i < len(args) {
				o.headers = append(o.headers, args[i])
			}
		case a == "-d" || a == "--data":
			i++
			if i < len(args) {
				o.data = args[i]
			}
		case a == "-o" || a == "--output":
			i++
			if i < len(args) {
				o.output = args[i]
			}
		case strings.HasPrefix(a, "-") && a != "-":
			ec.Errorf("curl: option %s: is unknown\n", a)
			return curlOpts{}, false
		default:
			o.url = a
		}
	}
	return o, true
}

// Curl fetches a URL through the sandbox network policy.
var Curl Command = curlCmd{}
