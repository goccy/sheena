package sh

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// Sed applies a small but useful subset of sed: the s, d, p and q commands,
// each with an optional address (line number, $, or /regex/). Flags: -n
// suppress auto-print, -e add script, -E/-r extended regex (Go regex is always
// extended).
type sedCommand struct{}

// maxSedScriptBytes bounds the sed script text: the { } block parser and the
// runtime applier both recurse once per nesting level with no depth limit, so the
// recursion depth is at most the script length. 64 KiB is far beyond any real sed
// script yet keeps the goroutine-stack usage safe.
const maxSedScriptBytes = 1 << 16

func (sedCommand) Name() string { return "sed" }

type sedCmd struct {
	hasAddr  bool
	addr1    sedAddr
	addr2    *sedAddr // non-nil for a two-address range (addr1,addr2)
	active   bool     // runtime: the range is currently open
	zeroDone bool     // runtime: a GNU 0,/re/ range has already been opened
	action   byte
	re       *regexp.Regexp
	repl     string
	global   bool
	nth      int // s///N: replace from the Nth occurrence (0 = unspecified)
	printSub bool
	yMap     map[rune]rune // for the y/// transliterate command
	block    []sedCmd      // for a { ... } group: commands gated by this address
}

// sedAddr is one sed address: a line number, $ (the last line), or /regex/.
type sedAddr struct {
	line int
	last bool
	re   *regexp.Regexp
}

// matches reports whether the address selects the current line.
func (a sedAddr) matches(lineNo int, last bool, space string) bool {
	switch {
	case a.last:
		return last
	case a.re != nil:
		return a.re.MatchString(space)
	default:
		return a.line == lineNo
	}
}

// endReached reports whether a range's end address closes on this line. It is
// evaluated only on lines after the range opened, so a numeric end closes once
// the line number is reached and a regex end on the first later match.
func (a sedAddr) endReached(lineNo int, last bool, space string) bool {
	switch {
	case a.last:
		return last
	case a.re != nil:
		return a.re.MatchString(space)
	default:
		return lineNo >= a.line
	}
}

func (sedCommand) Run(ec *ExecContext) error {
	// Collect every -e script (parseOpts keeps only one value per flag, but sed
	// concatenates all -e scripts) before parsing the remaining options.
	scripts, rest := collectSedScripts(ec.Args[1:])
	o, err := parseOpts(rest, "nEri", "")
	if err != nil {
		return ec.Fail(2, "sed: %v\n", err)
	}
	quiet := o.set['n']

	var script string
	operands := o.args
	if len(scripts) > 0 {
		script = strings.Join(scripts, "\n")
	} else {
		if len(operands) == 0 {
			return ec.Fail(2, "sed: no script\n")
		}
		script = operands[0]
		operands = operands[1:]
	}

	// parseSedScript/applySedCmds recurse once per nested { } block with no depth
	// limit, so a deeply nested script overflows the goroutine stack — a fatal
	// runtime throw recover cannot catch. The block-nesting depth is at most the
	// script length, so bound the script size; 64 KiB is far beyond any real sed
	// script yet keeps the parse/apply recursion safe.
	if len(script) > maxSedScriptBytes {
		return ec.Fail(2, "sed: script too large (%d bytes; limit %d)\n", len(script), maxSedScriptBytes)
	}
	// sed's default dialect is basic (BRE); -E/-r select extended (RE2 native).
	extended := o.set['E'] || o.set['r']
	cmds, perr := parseSedScript(script, extended)
	if perr != nil {
		return ec.Fail(2, "sed: %v\n", perr)
	}

	// -i edits each file in place instead of streaming to stdout.
	if o.set['i'] {
		return sedInPlace(ec, cmds, operands, quiet)
	}

	data, exit := gatherInput(ec, "sed", operands)
	lines := stringLines(data)
	sedRun(ec.Stdout, cmds, lines, quiet)
	return Exit(exit)
}

// sedInPlace applies cmds to each file and writes the result back to it. Each
// file is an independent stream: line numbers restart and any open range resets.
func sedInPlace(ec *ExecContext, cmds []sedCmd, files []string, quiet bool) error {
	if len(files) == 0 {
		return ec.Fail(2, "sed: no input files for -i\n")
	}
	exit := 0
	for _, f := range files {
		abs := ec.Resolve(f)
		data, err := ec.FS.ReadFile(abs)
		if err != nil {
			ec.Errorf("sed: can't read %s: %s\n", f, errMsg(err))
			exit = 2
			continue
		}
		resetSedState(cmds) // reset range state between files
		var buf strings.Builder
		sedRun(&buf, cmds, stringLines(data), quiet)
		if err := ec.FS.WriteFile(abs, []byte(buf.String()), 0o644); err != nil {
			ec.Errorf("sed: can't write %s: %s\n", f, errMsg(err))
			exit = 2
		}
	}
	return Exit(exit)
}

// resetSedState clears the open-range flag on every command (and nested block
// command), so each -i file starts with fresh range state.
func resetSedState(cmds []sedCmd) {
	for ci := range cmds {
		cmds[ci].active = false
		cmds[ci].zeroDone = false
		if cmds[ci].block != nil {
			resetSedState(cmds[ci].block)
		}
	}
}

func sedRun(w io.Writer, cmds []sedCmd, lines []string, quiet bool) {
	for i, line := range lines {
		space := line
		deleted := false
		lineNo := i + 1
		last := i == len(lines)-1
		quit := applySedCmds(w, cmds, lineNo, last, &space, &deleted)
		if !quiet && !deleted {
			fmt.Fprintln(w, space)
		}
		if quit {
			return
		}
	}
}

// applySedCmds runs cmds against the current line, updating space and deleted in
// place. It returns quit=true when a q command fires (the caller prints the
// pending line, then stops). A { ... } group recurses with its own sub-commands.
func applySedCmds(w io.Writer, cmds []sedCmd, lineNo int, last bool, space *string, deleted *bool) bool {
	for ci := range cmds {
		c := &cmds[ci] // a pointer: range state is updated in place
		if !sedMatch(c, lineNo, last, *space) {
			continue
		}
		switch c.action {
		case 's':
			replaced, matched := sedSubst(c.re, c.repl, *space, c.global, c.nth)
			// The p flag prints on a successful substitution (a match), even when
			// the replacement leaves the text unchanged (e.g. s/a/a/p).
			if c.printSub && matched {
				fmt.Fprintln(w, replaced)
			}
			*space = replaced
		case 'p':
			fmt.Fprintln(w, *space)
		case 'y':
			*space = translitY(*space, c.yMap)
		case 'd':
			*deleted = true
		case 'q':
			return true
		case '{':
			if applySedCmds(w, c.block, lineNo, last, space, deleted) {
				return true
			}
		}
		if *deleted {
			return false
		}
	}
	return false
}

// sedMatch reports whether c applies to the current line, updating the range
// state for a two-address command.
func sedMatch(c *sedCmd, lineNo int, last bool, space string) bool {
	if !c.hasAddr {
		return true
	}
	if c.addr2 == nil {
		return c.addr1.matches(lineNo, last, space)
	}
	if c.active {
		// The range is open, so this line is included; close it at the end.
		if c.addr2.endReached(lineNo, last, space) {
			c.active = false
		}
		return true
	}
	// GNU 0,/re/: the range opens before line 1 (one-shot), so the end regex can
	// match on the very first line — unlike 1,/re/, which seeks the end from
	// line 2. This applies only to the literal line-number 0, not a regex address
	// (whose zero-value line field is also 0).
	if c.addr1.re == nil && !c.addr1.last && c.addr1.line == 0 && c.addr2.re != nil {
		if c.zeroDone {
			return false
		}
		c.zeroDone, c.active = true, true
		if c.addr2.endReached(lineNo, last, space) {
			c.active = false
		}
		return true
	}
	if !c.addr1.matches(lineNo, last, space) {
		return false
	}
	// Open the range here. A numeric end at or before the start line (or a $ end
	// on the last line) makes it a single-line range; a regex end is only sought
	// on later lines, so the range stays open past the start.
	c.active = true
	if (c.addr2.re == nil && !c.addr2.last && c.addr2.line <= lineNo) || (c.addr2.last && last) {
		c.active = false
	}
	return true
}

func parseSedScript(script string, extended bool) ([]sedCmd, error) {
	var cmds []sedCmd
	for _, raw := range splitSedCommands(script) {
		part := strings.TrimSpace(raw)
		if part == "" {
			continue
		}
		c, err := parseSedCommand(part, extended)
		if err != nil {
			return nil, err
		}
		cmds = append(cmds, c)
	}
	return cmds, nil
}

// sedCompile compiles a sed regex, translating a basic (BRE) pattern to RE2
// unless extended (-E/-r) was requested.
func sedCompile(pattern string, extended bool) (*regexp.Regexp, error) {
	if !extended {
		p, err := breToRE2(pattern)
		if err != nil {
			return nil, err
		}
		pattern = p
	}
	return regexp.Compile(pattern)
}

// splitSedCommands splits on ';' and newlines (a naive split that is adequate
// for the supported command set).
// collectSedScripts pulls every -e SCRIPT (attached "-eSCRIPT" or separate
// "-e" "SCRIPT") out of args, returning the scripts and the remaining args.
func collectSedScripts(args []string) ([]string, []string) {
	var scripts, rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-e" && i+1 < len(args):
			scripts = append(scripts, args[i+1])
			i++
		case strings.HasPrefix(a, "-e") && len(a) > 2:
			scripts = append(scripts, a[2:])
		default:
			rest = append(rest, a)
		}
	}
	return scripts, rest
}

// splitSedCommands splits a script into individual commands on ';' and newline,
// but only at the top level: a ';' or newline inside an address regex (/re/,
// \cre c) or an s///y/// command's delimited fields is part of that command, not
// a separator.
func splitSedCommands(script string) []string {
	var cmds []string
	rs := []rune(script)
	i, start, depth := 0, 0, 0
	for i < len(rs) {
		switch rs[i] {
		case ';', '\n':
			if depth == 0 {
				cmds = append(cmds, string(rs[start:i]))
				i++
				start = i
				continue
			}
			i++
		case '{':
			depth++
			i++
		case '}':
			if depth > 0 {
				depth--
			}
			i++
		case '/', '\\':
			i = skipSedDelimited(rs, i)
		case 's', 'y':
			i = skipSedSubst(rs, i)
		default:
			i++
		}
	}
	cmds = append(cmds, string(rs[start:]))
	return cmds
}

// skipSedDelimited advances past a /re/ or \cre c address regex starting at i,
// honoring backslash escapes.
func skipSedDelimited(rs []rune, i int) int {
	delim := rs[i]
	if delim == '\\' && i+1 < len(rs) {
		i++
		delim = rs[i]
	}
	for i++; i < len(rs); i++ {
		if rs[i] == '\\' && i+1 < len(rs) {
			i++
			continue
		}
		if rs[i] == delim {
			return i + 1
		}
	}
	return i
}

// skipSedSubst advances past an s/pat/repl/flags (or y/a/b/) command starting at
// the s/y at i, honoring backslash escapes so a ';' inside a field is not a
// separator.
func skipSedSubst(rs []rune, i int) int {
	i++ // past 's'/'y'
	if i >= len(rs) {
		return i
	}
	delim := rs[i]
	i++ // past the opening delimiter
	for seen := 0; i < len(rs) && seen < 2; i++ {
		if rs[i] == '\\' && i+1 < len(rs) {
			i++
			continue
		}
		if rs[i] == delim {
			seen++
		}
	}
	// Trailing flags (g, p, i, digits, ...) run until whitespace, a command
	// separator, or the '}' that closes an enclosing { } block.
	for i < len(rs) && !strings.ContainsRune(";\n \t}", rs[i]) {
		i++
	}
	return i
}

func parseSedCommand(part string, extended bool) (sedCmd, error) {
	var c sedCmd
	rest, err := parseSedAddr(part, &c, extended)
	if err != nil {
		return c, err
	}
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return c, errors.New("missing command")
	}
	c.action = rest[0]
	switch c.action {
	case 'd', 'p', 'q':
		if trailing := strings.TrimSpace(rest[1:]); trailing != "" {
			return c, fmt.Errorf("extra characters after command: %s", trailing)
		}
		return c, nil
	case 's':
		return parseSedSubst(rest, c, extended)
	case 'y':
		return parseSedY(rest, c)
	case '{':
		return parseSedBlock(rest, c, extended)
	default:
		return c, fmt.Errorf("unknown command: %c", c.action)
	}
}

// parseSedBlock parses a { ... } group whose commands are all gated by c's
// address. rest starts with '{'; the matching '}' bounds the sub-script.
func parseSedBlock(rest string, c sedCmd, extended bool) (sedCmd, error) {
	rs := []rune(rest)
	end := sedMatchingBrace(rs)
	if end < 0 {
		return c, errors.New("unmatched '{'")
	}
	if tail := strings.TrimSpace(string(rs[end+1:])); tail != "" {
		return c, fmt.Errorf("unexpected characters after '}': %s", tail)
	}
	sub, err := parseSedScript(string(rs[1:end]), extended)
	if err != nil {
		return c, err
	}
	c.action = '{'
	c.block = sub
	return c, nil
}

// sedMatchingBrace returns the index of the '}' that closes the '{' at rs[0],
// skipping nested blocks and delimited regex/substitution fields, or -1.
func sedMatchingBrace(rs []rune) int {
	depth := 0
	for i := 0; i < len(rs); {
		switch rs[i] {
		case '{':
			depth++
			i++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
			i++
		case '/', '\\':
			i = skipSedDelimited(rs, i)
		case 's', 'y':
			i = skipSedSubst(rs, i)
		default:
			i++
		}
	}
	return -1
}

// parseSedY parses a y/src/dst/ transliteration command into a rune map. src and
// dst must be the same length; both honor sed's backslash escapes.
func parseSedY(rest string, c sedCmd) (sedCmd, error) {
	if len(rest) < 2 {
		return c, errors.New("bad y command")
	}
	delim := rest[1]
	fields, ok := splitDelim(rest[2:], delim)
	if !ok || len(fields) != 3 || fields[2] != "" {
		return c, errors.New("bad y command")
	}
	from, to := unescapeTr(fields[0]), unescapeTr(fields[1])
	if len(from) != len(to) {
		return c, errors.New("y strings have different lengths")
	}
	c.yMap = make(map[rune]rune, len(from))
	for i := range from {
		c.yMap[from[i]] = to[i]
	}
	return c, nil
}

// translitY maps each rune of s through m (unmapped runes pass through).
func translitY(s string, m map[rune]rune) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if to, ok := m[r]; ok {
			b.WriteRune(to)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func parseSedAddr(part string, c *sedCmd, extended bool) (string, error) {
	a1, rest, ok, err := parseOneAddr(part, extended)
	if err != nil {
		return "", err
	}
	if !ok {
		return part, nil // no address: the command applies to every line
	}
	c.hasAddr, c.addr1 = true, a1
	if strings.HasPrefix(rest, ",") {
		a2, rest2, ok2, err2 := parseOneAddr(rest[1:], extended)
		if err2 != nil {
			return "", err2
		}
		if !ok2 {
			return "", errors.New("expected address after ','")
		}
		c.addr2 = &a2
		rest = rest2
	}
	return rest, nil
}

// parseOneAddr parses a single sed address ($, /regex/, or a line number) at the
// start of s, returning the address, the remaining text, whether an address was
// present, and any error.
func parseOneAddr(s string, extended bool) (sedAddr, string, bool, error) {
	switch {
	case s == "":
		return sedAddr{}, s, false, nil
	case s[0] == '$':
		return sedAddr{last: true}, s[1:], true, nil
	case s[0] == '/':
		end := strings.IndexByte(s[1:], '/')
		if end < 0 {
			return sedAddr{}, "", false, errors.New("unterminated address regex")
		}
		re, err := sedCompile(s[1:1+end], extended)
		if err != nil {
			return sedAddr{}, "", false, err
		}
		return sedAddr{re: re}, s[end+2:], true, nil
	case s[0] >= '0' && s[0] <= '9':
		i := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		n, _ := strconv.Atoi(s[:i])
		return sedAddr{line: n}, s[i:], true, nil
	default:
		return sedAddr{}, s, false, nil
	}
}

func parseSedSubst(rest string, c sedCmd, extended bool) (sedCmd, error) {
	if len(rest) < 2 {
		return c, errors.New("bad s command")
	}
	delim := rest[1]
	fields, ok := splitDelim(rest[2:], delim)
	if !ok || len(fields) != 3 {
		return c, errors.New("bad s command")
	}
	flags := fields[2]
	nth := 0
	hasDigit := false
	for _, f := range flags {
		switch {
		case f >= '0' && f <= '9':
			nth = nth*10 + int(f-'0')
			hasDigit = true
		case !strings.ContainsRune("gpiI", f):
			return c, fmt.Errorf("unknown option to `s' -- %c", f)
		}
	}
	if hasDigit && nth == 0 {
		return c, errors.New("number option to `s' command may not be zero")
	}
	pattern := fields[0]
	if !extended {
		p, berr := breToRE2(pattern) // default sed is BRE; translate before flags
		if berr != nil {
			return c, berr
		}
		pattern = p
	}
	if strings.Contains(flags, "i") {
		pattern = "(?i)" + pattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return c, err
	}
	c.re = re
	c.repl = sedReplToGo(fields[1])
	c.global = strings.Contains(flags, "g")
	c.nth = nth
	c.printSub = strings.Contains(flags, "p")
	return c, nil
}

// sedSubst replaces matches of re in src, expanding the Go-syntax replacement
// template. Without nth it replaces the first match, or all when global; with
// nth>0 it replaces the Nth occurrence, or the Nth onward when also global. The
// bool reports whether anything was replaced (so the caller can honor s///p).
func sedSubst(re *regexp.Regexp, repl, src string, global bool, nth int) (string, bool) {
	locs := re.FindAllStringSubmatchIndex(src, -1)
	start := 0
	if nth > 0 {
		start = nth - 1
	}
	if start >= len(locs) {
		return src, false // fewer than nth matches: no change
	}
	var out []byte
	prev := 0
	for i := start; i < len(locs); i++ {
		loc := locs[i]
		out = append(out, src[prev:loc[0]]...)
		out = re.ExpandString(out, repl, src, loc)
		prev = loc[1]
		if !global {
			break // just the single (first, or Nth) occurrence
		}
	}
	out = append(out, src[prev:]...)
	return string(out), true
}

// splitDelim splits s into exactly the parts separated by unescaped delim,
// returning the collected fields. An escaped delim (\delim) is kept literally.
func splitDelim(s string, delim byte) ([]string, bool) {
	var fields []string
	var cur strings.Builder
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\\' && i+1 < len(s):
			if s[i+1] == delim {
				cur.WriteByte(delim)
			} else {
				cur.WriteByte(s[i])
				cur.WriteByte(s[i+1])
			}
			i++
		case s[i] == delim:
			fields = append(fields, cur.String())
			cur.Reset()
		default:
			cur.WriteByte(s[i])
		}
	}
	fields = append(fields, cur.String())
	return fields, true
}

// sedReplToGo converts a sed replacement to Go's regexp template syntax:
// & -> ${0}, \N -> ${N}, and literal $ is escaped.
func sedReplToGo(repl string) string {
	var b strings.Builder
	for i := 0; i < len(repl); i++ {
		switch {
		case repl[i] == '&':
			b.WriteString("${0}")
		case repl[i] == '\\' && i+1 < len(repl) && repl[i+1] >= '0' && repl[i+1] <= '9':
			b.WriteString("${")
			b.WriteByte(repl[i+1])
			b.WriteByte('}')
			i++
		case repl[i] == '\\' && i+1 < len(repl):
			b.WriteByte(repl[i+1])
			i++
		case repl[i] == '$':
			b.WriteString("$$")
		default:
			b.WriteByte(repl[i])
		}
	}
	return b.String()
}

var Sed Command = sedCommand{}
