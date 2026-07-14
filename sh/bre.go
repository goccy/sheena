package sh

import (
	"errors"
	"strings"
)

// breToRE2 translates a POSIX/GNU basic regular expression (the default grep and
// sed dialect) into equivalent Go RE2 (extended) syntax. In a BRE the grouping,
// interval and alternation operators are backslash-escaped (\( \) \{ \} \|, with
// \+ \? as GNU extensions) while bare ( ) { } + ? | are literal characters. RE2
// is an extended regex, so this swaps the two: an escaped operator becomes bare,
// and a bare metacharacter becomes an escaped literal.
//
// It also honors the BRE rules that make ^, $ and * position-sensitive: ^ is an
// anchor only at the start of the (sub)expression and is literal elsewhere; $ is
// an anchor only at the end (or right before \) or \|) and literal elsewhere; a
// * with nothing to repeat (at (sub)expression start, or just after ^) is a
// literal. Bracket expressions [...] are copied through with their backslashes
// doubled (a backslash is literal in a POSIX class). \< and \> word boundaries
// become \b; other escapes (\. \\ \w …) are preserved. Constructs RE2
// cannot express (e.g. a \1 backreference in the pattern) pass through and
// surface as a compile error rather than a silent mismatch. An unmatched \{
// (which no real grep accepts) is reported as an error.
func breToRE2(bre string) (string, error) {
	var b strings.Builder
	n := len(bre)
	// exprStart: at the start of the pattern or a subexpression (just after an
	// emitted ( or |), where ^ is an anchor and * is a literal.
	// afterCaret: just after an emitted ^ anchor, where a * is still a literal
	// (nothing to repeat) but a second ^ is an ordinary character.
	exprStart, afterCaret := true, false
	for i := 0; i < n; {
		wasExprStart := exprStart              // ^ is an anchor only here
		starLiteral := exprStart || afterCaret // * is a literal here (nothing to repeat)
		exprStart, afterCaret = false, false   // reset; each case re-sets as needed
		switch c := bre[i]; c {
		case '\\':
			nextI, opensSub, err := breEscape(&b, bre, i, starLiteral)
			if err != nil {
				return "", err
			}
			i, exprStart = nextI, opensSub
		case '(', ')', '{', '}', '+', '?', '|':
			b.WriteByte('\\') // bare metacharacter is literal in a BRE
			b.WriteByte(c)
			i++
		case '[':
			j := bracketEnd(bre, i)
			writeBracketRE2(&b, bre[i:j])
			i = j
		case '^':
			if wasExprStart { // an anchor; a following * stays literal
				b.WriteByte('^')
				afterCaret = true
			} else {
				b.WriteString(`\^`) // literal ^ in the interior (incl. a second ^)
			}
			i++
		case '$':
			if breDollarIsAnchor(bre, i) {
				b.WriteByte('$')
			} else {
				b.WriteString(`\$`)
			}
			i++
		case '*':
			if starLiteral {
				b.WriteString(`\*`) // nothing to repeat: a literal star
			} else {
				b.WriteByte('*')
			}
			i++
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String(), nil
}

// breEscape translates the backslash escape at bre[i] (i points at the '\'). It
// writes the result to b and returns the index past the escape, whether the
// position that follows is a subexpression start (after \( or \|), and an error
// for an unmatched \{. starLiteral says a \+/\?/\{ here has nothing to repeat.
func breEscape(b *strings.Builder, bre string, i int, starLiteral bool) (int, bool, error) {
	if i+1 >= len(bre) {
		b.WriteByte('\\') // trailing backslash, emit literally
		return i + 1, false, nil
	}
	next := bre[i+1]
	i += 2
	switch next {
	case '(', '|':
		b.WriteByte(next) // opens a new subexpression
		return i, true, nil
	case ')', '}':
		b.WriteByte(next) // BRE operator / orphan close: drop the backslash
	case '{':
		body, end, kind := breIntervalScan(bre, i)
		switch kind {
		case intervalError:
			return i, false, errors.New(`unmatched \{`)
		case intervalLiteral:
			b.WriteString(`\{`) // a \{ that can't open an interval is a literal
		default:
			writeInterval(b, body, starLiteral)
			i = end
		}
	case '+', '?':
		if starLiteral {
			b.WriteByte('\\') // nothing to repeat: a literal + or ?
		}
		b.WriteByte(next)
	case '<', '>':
		b.WriteString(`\b`) // GNU word boundary
	default:
		b.WriteByte('\\') // preserve any other escape (\. \\ \w …)
		b.WriteByte(next)
	}
	return i, false, nil
}

// The classification of a \{ by breIntervalScan.
const (
	intervalOK      = iota // a valid \{n,m\} interval
	intervalLiteral        // a \{ that cannot open an interval: a literal brace
	intervalError          // an unmatched \{: rejected, like real grep
)

// breIntervalScan classifies the \{ whose content begins at i (just past the
// \{). A valid interval is `[0-9,]*` immediately followed by \}. A \{ followed
// by a non-interval character (e.g. another \{) is a literal brace that a later
// interval may repeat, matching GNU. A \{ at the end, or with interval-looking
// content but no closing \}, is an unmatched-\{ error (GNU and BSD both reject).
func breIntervalScan(bre string, i int) (string, int, int) {
	j := i
	for j < len(bre) && (bre[j] == ',' || (bre[j] >= '0' && bre[j] <= '9')) {
		j++
	}
	if j+1 < len(bre) && bre[j] == '\\' && bre[j+1] == '}' {
		return bre[i:j], j + 2, intervalOK
	}
	if j == i && i < len(bre) {
		return "", i, intervalLiteral // no interval content follows the \{
	}
	return "", i, intervalError
}

// writeInterval emits an interval body: a leading comma is filled with 0
// (\{,m\} means {0,m}, which RE2 requires spelled out); when there is nothing to
// repeat (starLiteral) the whole interval is a literal instead.
func writeInterval(b *strings.Builder, body string, starLiteral bool) {
	if starLiteral {
		b.WriteString(`\{`)
		b.WriteString(body)
		b.WriteString(`\}`)
		return
	}
	if strings.HasPrefix(body, ",") {
		body = "0" + body
	}
	b.WriteByte('{')
	b.WriteString(body)
	b.WriteByte('}')
}

// writeBracketRE2 copies a bracket expression [...] to b, doubling each
// backslash. In a POSIX/BRE bracket expression '\' is an ordinary character,
// but RE2 treats it as an escape (so [\] would be an unterminated class and
// [\d] a digit class); doubling makes RE2 match a literal backslash, preserving
// the POSIX meaning.
func writeBracketRE2(b *strings.Builder, expr string) {
	for i := range len(expr) {
		if expr[i] == '\\' {
			b.WriteString(`\\`)
		} else {
			b.WriteByte(expr[i])
		}
	}
}

// breDollarIsAnchor reports whether the '$' at bre[i] is an end anchor, which in
// a BRE it is only at the very end of the expression or immediately before a
// \) or \|; anywhere else it is a literal dollar sign.
func breDollarIsAnchor(bre string, i int) bool {
	rest := bre[i+1:]
	return rest == "" || strings.HasPrefix(rest, `\)`) || strings.HasPrefix(rest, `\|`)
}

// bracketEnd returns the index just past the closing ']' of the bracket
// expression beginning at bre[i]=='['. A ']' immediately after '[' or '[^' is a
// literal member, and POSIX [:class:] / [.coll.] / [=eq=] sequences are skipped
// so their ']' does not close the expression. An unterminated expression
// returns len(bre), leaving the compiler to report it.
func bracketEnd(bre string, i int) int {
	n := len(bre)
	j := i + 1 // past '['
	if j < n && bre[j] == '^' {
		j++
	}
	if j < n && bre[j] == ']' { // literal ']' as the first member
		j++
	}
	for j < n {
		if bre[j] == '[' && j+1 < n && (bre[j+1] == ':' || bre[j+1] == '.' || bre[j+1] == '=') {
			closer := bre[j+1]
			j += 2
			for j+1 < n && (bre[j] != closer || bre[j+1] != ']') {
				j++
			}
			j += 2 // past the closing "<c>]"
			continue
		}
		if bre[j] == ']' {
			return j + 1
		}
		j++
	}
	return n
}
