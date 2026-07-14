// Package htmlmd provides the html-to-markdown command, backed by
// github.com/JohannesKaufmann/html-to-markdown. It lives in its own package so
// that dependency is only compiled and linked into binaries that reference
// htmlmd.HTMLToMarkdown.
package htmlmd

import (
	"io"
	"strings"

	htmltomarkdown "github.com/JohannesKaufmann/html-to-markdown/v2"

	"github.com/goccy/sheena/sh"
)

type htmlmdCmd struct{}

func (htmlmdCmd) Name() string { return "html-to-markdown" }

// Run converts HTML to Markdown. The HTML source is a URL operand (fetched
// through the sandbox network policy), a file operand read from the sandbox
// filesystem, or standard input when no operand is given.
func (htmlmdCmd) Run(ec *sh.ExecContext) error {
	html, exit := readHTML(ec)
	if exit != 0 {
		return sh.Exit(exit)
	}
	md, err := htmltomarkdown.ConvertString(html)
	if err != nil {
		return ec.Fail(1, "html-to-markdown: %v\n", err)
	}
	if _, err := io.WriteString(ec.Stdout, md+"\n"); err != nil {
		return sh.Exit(1)
	}
	return nil
}

func readHTML(ec *sh.ExecContext) (string, int) {
	args := ec.Args[1:]
	if len(args) == 0 {
		data, err := ec.ReadStdin()
		if err != nil {
			ec.Errorf("html-to-markdown: %v\n", err)
			return "", 1
		}
		return string(data), 0
	}
	src := args[0]
	if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
		return fetch(ec, src)
	}
	data, err := ec.FS.ReadFile(ec.Resolve(src))
	if err != nil {
		ec.Errorf("html-to-markdown: %s: %v\n", src, err)
		return "", 1
	}
	return string(data), 0
}

func fetch(ec *sh.ExecContext, rawURL string) (string, int) {
	if ec.Net == nil || !ec.Net.Enabled() {
		ec.Errorf("html-to-markdown: network access is disabled\n")
		return "", 1
	}
	resp, err := ec.Net.HTTPClient().Get(rawURL)
	if err != nil {
		ec.Errorf("html-to-markdown: %v\n", err)
		return "", 1
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		ec.Errorf("html-to-markdown: %v\n", err)
		return "", 1
	}
	return string(data), 0
}

// HTMLToMarkdown converts HTML to Markdown.
var HTMLToMarkdown sh.Command = htmlmdCmd{}
