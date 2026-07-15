package sh

import (
	"regexp"
	"testing"
)

func TestBREToRE2(t *testing.T) {
	cases := []struct{ bre, want string }{
		// Escaped BRE operators become bare RE2 operators.
		{`\(ab\)`, `(ab)`},
		{`a\+`, `a+`},
		{`a\?`, `a?`},
		{`a\{2,3\}`, `a{2,3}`},
		{`a\|b`, `a|b`},
		// Bare metacharacters are literals in a BRE, so they get escaped.
		{`(ab)`, `\(ab\)`},
		{`a+`, `a\+`},
		{`a?`, `a\?`},
		{`a{2}`, `a\{2\}`},
		{`a|b`, `a\|b`},
		// Anchors keep their meaning at the ends of the (sub)expression.
		{`^a.c$`, `^a.c$`},
		{`a*`, `a*`},
		{`\.`, `\.`},
		{`\\`, `\\`},
		// ^ and $ are literal in the interior of a BRE; * with nothing to repeat
		// (at the start, or after ^) is a literal too.
		{`a^b`, `a\^b`},
		{`a$b`, `a\$b`},
		{`$5`, `\$5`},
		{`*abc`, `\*abc`},
		{`^*x`, `^\*x`},
		{`\(*x\)`, `(\*x)`},
		{`a\|^b`, `a|^b`},
		{`a$\|b`, `a$|b`},
		// A second ^ after the leading anchor is a literal, but a * after the
		// anchor is still a literal (nothing to repeat).
		{`^^`, `^\^`},
		{`^^*`, `^\^*`},
		{`^*x`, `^\*x`},
		// Genuine anchors still translate unchanged.
		{`^abc`, `^abc`},
		{`abc$`, `abc$`},
		{`^$`, `^$`},
		// Bracket expressions: metacharacters and POSIX classes and a leading ']'
		// are copied, but a backslash is doubled (literal in a POSIX class, an
		// escape in RE2).
		{`[a+()]`, `[a+()]`},
		{`[]x]`, `[]x]`},
		{`[^]]`, `[^]]`},
		{`[[:digit:]]\+`, `[[:digit:]]+`},
		{`[\]`, `[\\]`},
		{`[a\d]`, `[a\\d]`},
		{`[x\-z]`, `[x\\-z]`},
		// Intervals: a leading comma is filled with 0 (RE2 requires a lower bound).
		{`x\{,3\}`, `x{0,3}`},
		{`x\{2\}`, `x{2}`},
		{`x\{2,\}`, `x{2,}`},
		{`x\{2,5\}`, `x{2,5}`},
		// A quantifier with nothing to repeat (at the start) is a literal.
		{`\?a`, `\?a`},
		{`\+a`, `\+a`},
		{`\{2\}a`, `\{2\}a`},
		{`a\?b`, `a?b`}, // in the interior it is the operator
		// A \{ that cannot open an interval (followed by a non-interval char) is a
		// literal brace that a later interval may repeat.
		{`a\{b`, `a\{b`},
		{`\{\{,3\}`, `\{{0,3}`},
		// GNU word boundaries map to \b.
		{`\<w\>`, `\bw\b`},
		// A trailing backslash is emitted literally.
		{`a\`, `a\`},
	}
	for _, c := range cases {
		got, err := breToRE2(c.bre)
		if err != nil {
			t.Errorf("breToRE2(%q) unexpected error: %v", c.bre, err)
			continue
		}
		if got != c.want {
			t.Errorf("breToRE2(%q) = %q, want %q", c.bre, got, c.want)
		}
	}

	// Every well-formed BRE translates to a compilable RE2 (a trailing backslash
	// is malformed in both dialects and is deliberately excluded).
	for _, c := range cases {
		if c.bre == `a\` {
			continue
		}
		got, _ := breToRE2(c.bre)
		if _, err := regexp.Compile(got); err != nil {
			t.Errorf("breToRE2(%q) is not valid RE2: %v", c.bre, err)
		}
	}

	// An unmatched \{ is rejected, like real grep.
	for _, bad := range []string{`a\{`, `a\{2`, `\{`} {
		if _, err := breToRE2(bad); err == nil {
			t.Errorf("breToRE2(%q) should error on the unmatched \\{", bad)
		}
	}
}
