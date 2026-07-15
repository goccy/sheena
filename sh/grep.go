package sh

import (
	"bytes"
	"fmt"
	iofs "io/fs"
	"path"
	"regexp"
	"strings"
)

// Grep implements a subset of grep: match a regular expression against lines
// from files or stdin. Flags: -i (ignore case), -v (invert), -n (line number),
// -c (count only), -r/-R (recurse into directories), -F (fixed string),
// -E (extended regex), -w (whole word), -o (print matches only), -l (list
// matching files), -q (quiet, exit status only). The default dialect is basic
// (BRE), like real grep.
type grepCmd struct{}

func (grepCmd) Name() string { return "grep" }

// grepOpts holds a grep invocation's compiled pattern and output flags.
type grepOpts struct {
	re        *regexp.Regexp
	invert    bool
	showNum   bool
	countOnly bool
	onlyMatch bool // -o
	filesOnly bool // -l
	quiet     bool // -q
	withName  bool
}

func (grepCmd) Run(ec *ExecContext) error {
	o, err := parseOpts(ec.Args[1:], "invcrRFEwolq", "")
	if err != nil {
		return ec.Fail(2, "grep: %v\n", err)
	}
	if len(o.args) == 0 {
		return ec.Fail(2, "grep: missing pattern\n")
	}
	pattern := o.args[0]
	files := o.args[1:]
	recursive := o.set['r'] || o.set['R']

	expr := pattern
	switch {
	case o.set['F']:
		expr = regexp.QuoteMeta(expr) // fixed string: match literally
	case !o.set['E']:
		converted, berr := breToRE2(expr) // default grep is BRE; RE2 is extended
		if berr != nil {
			return ec.Fail(2, "grep: %v\n", berr)
		}
		expr = converted
	}
	if o.set['w'] {
		expr = `\b(?:` + expr + `)\b` // whole-word match
	}
	if o.set['i'] {
		expr = "(?i)" + expr
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return ec.Fail(2, "grep: %v\n", err)
	}
	g := grepOpts{
		re:        re,
		invert:    o.set['v'],
		showNum:   o.set['n'],
		countOnly: o.set['c'],
		onlyMatch: o.set['o'],
		filesOnly: o.set['l'],
		quiet:     o.set['q'],
	}

	// Expand directories when recursive; collect (display name, absolute path).
	type target struct{ disp, abs string }
	var targets []target
	exit := 1 // no match yet
	if len(files) == 0 && !recursive {
		data, _ := readAll(ec)
		if grepData(ec, g, "", data) {
			exit = 0
		}
		return Exit(exit)
	}
	// `grep -r PATTERN` with no file operand searches the working directory,
	// like GNU grep (we only reach here with no files when recursive is set).
	if len(files) == 0 {
		files = []string{"."}
	}
	for _, f := range files {
		abs := ec.Resolve(f)
		info, serr := ec.FS.Stat(abs)
		if serr != nil {
			ec.Errorf("grep: %s: %s\n", f, errMsg(serr))
			exit = 2
			continue
		}
		if info.IsDir() {
			if !recursive {
				ec.Errorf("grep: %s: Is a directory\n", f)
				exit = 2
				continue
			}
			collectFiles(ec, abs, f, func(disp, abs string) { targets = append(targets, target{disp, abs}) })
			continue
		}
		targets = append(targets, target{f, abs})
	}

	g.withName = len(targets) > 1 || recursive
	for _, t := range targets {
		data, rerr := ec.FS.ReadFile(t.abs)
		if rerr != nil {
			ec.Errorf("grep: %s: %s\n", t.disp, errMsg(rerr))
			exit = 2
			continue
		}
		if grepData(ec, g, t.disp, data) && exit != 2 {
			exit = 0
		}
	}
	return Exit(exit)
}

// grepData scans data line by line and reports whether anything matched,
// emitting output according to g's flags.
func grepData(ec *ExecContext, g grepOpts, name string, data []byte) bool {
	matched := false
	cnt := 0
	lineNo := 0
	for _, raw := range splitLines(data) {
		lineNo++
		if g.re.Match(raw) == g.invert {
			continue
		}
		matched = true
		cnt++
		// -q/-l/-c suppress per-line output; -l prints the filename once.
		if g.quiet || g.countOnly {
			continue
		}
		if g.filesOnly {
			fmt.Fprintln(ec.Stdout, name)
			return true
		}
		if g.onlyMatch {
			grepPrintMatches(ec, g, name, lineNo, raw)
			continue
		}
		var b strings.Builder
		grepPrefix(&b, g, name, lineNo)
		b.Write(raw)
		fmt.Fprintln(ec.Stdout, b.String())
	}
	if g.countOnly {
		if g.withName {
			fmt.Fprintf(ec.Stdout, "%s:%d\n", name, cnt)
		} else {
			fmt.Fprintf(ec.Stdout, "%d\n", cnt)
		}
	}
	return matched
}

// grepPrefix writes the filename and/or line-number prefix for a match.
func grepPrefix(b *strings.Builder, g grepOpts, name string, lineNo int) {
	if g.withName {
		b.WriteString(name)
		b.WriteByte(':')
	}
	if g.showNum {
		fmt.Fprintf(b, "%d:", lineNo)
	}
}

// grepPrintMatches implements -o: print each non-empty match on its own line.
func grepPrintMatches(ec *ExecContext, g grepOpts, name string, lineNo int, raw []byte) {
	for _, m := range g.re.FindAll(raw, -1) {
		if len(m) == 0 {
			continue // GNU grep -o skips zero-length matches
		}
		var b strings.Builder
		grepPrefix(&b, g, name, lineNo)
		b.Write(m)
		fmt.Fprintln(ec.Stdout, b.String())
	}
}

// splitLines splits data into lines without a trailing empty element for a
// final newline.
func splitLines(data []byte) [][]byte {
	if len(data) == 0 {
		return nil
	}
	trimmed := bytes.TrimSuffix(data, []byte{'\n'})
	return bytes.Split(trimmed, []byte{'\n'})
}

// collectFiles walks abs, invoking fn for every regular file found.
func collectFiles(ec *ExecContext, abs, disp string, fn func(disp, abs string)) {
	entries, err := ec.FS.ReadDir(abs)
	if err != nil {
		return
	}
	for _, e := range entries {
		childAbs := path.Join(abs, e.Name())
		childDisp := joinDisp(disp, e.Name())
		if e.IsDir() {
			collectFiles(ec, childAbs, childDisp, fn)
			continue
		}
		if e.Type().IsRegular() || e.Type() == iofs.FileMode(0) {
			fn(childDisp, childAbs)
		}
	}
}

var Grep Command = grepCmd{}
