package sh

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Seq prints a sequence of numbers: `seq LAST`, `seq FIRST LAST`, or
// `seq FIRST STEP LAST`. Operands may be integers or decimals. Flags: -s SEP
// (separator, default newline), -w (equal width, zero-padded).
type seqCmd struct{}

func (seqCmd) Name() string { return "seq" }

func (seqCmd) Run(ec *ExecContext) error {
	// seq has its own option scan because a negative number (e.g. `seq -1 1`) is
	// an operand, not an option cluster, which the generic parser cannot know.
	sep, equalWidth, args, emsg := parseSeqArgs(ec.Args[1:])
	if emsg != "" {
		return ec.Fail(2, "seq: %s\n", emsg)
	}
	if len(args) == 0 || len(args) > 3 {
		return ec.Fail(2, "seq: expected 1 to 3 operands\n")
	}

	// Parse operands as floats and track the widest fractional precision, which
	// determines the output precision (like GNU seq).
	vals := make([]float64, len(args))
	prec := 0
	for i, a := range args {
		v, perr := strconv.ParseFloat(a, 64)
		if perr != nil {
			return ec.Fail(2, "seq: invalid floating point argument: '%s'\n", a)
		}
		vals[i] = v
		if d := decimalDigits(a); d > prec {
			prec = d
		}
	}
	first, step, last := 1.0, 1.0, 0.0
	switch len(vals) {
	case 1:
		last = vals[0]
	case 2:
		first, last = vals[0], vals[1]
	case 3:
		first, step, last = vals[0], vals[1], vals[2]
	}
	if step == 0 {
		return ec.Fail(2, "seq: zero increment\n")
	}

	count := seqCount(first, step, last)
	if count <= 0 {
		return nil
	}
	// Compute the i-th term as first+i*step (not repeated addition) to avoid
	// accumulating floating-point drift.
	format := func(i int64) string {
		return strconv.FormatFloat(first+float64(i)*step, 'f', prec, 64)
	}

	// For equal width, the widest term of a monotonic sequence is at one of the
	// two endpoints (the extreme magnitude carries the most integer digits and the
	// sign), so the pad width can be derived from just those two — without
	// materializing every term. Streaming term-by-term (rather than pre-allocating
	// a []string of length count) keeps `seq -w` bounded in memory and, like the
	// plain path, interruptible: a huge LAST value must not let a single command
	// buffer gigabytes or outrun the sandbox timeout.
	width := 0
	if equalWidth {
		width = max(len(format(0)), len(format(count-1)))
	}

	for i := range count {
		if i > 0 {
			fmt.Fprint(ec.Stdout, sep)
		}
		term := format(i)
		if equalWidth {
			term = seqPad(term, width)
		}
		fmt.Fprint(ec.Stdout, term)
		// Poll the context periodically so a huge range stays interruptible by the
		// sandbox timeout instead of running to completion.
		if i&0xfff == 0 && ec.Ctx.Err() != nil {
			return Exit(1)
		}
	}
	fmt.Fprintln(ec.Stdout)
	return nil
}

// parseSeqArgs scans seq's -s SEP and -w options, stopping at the operands. A
// token that parses as a number (including a negative one) is an operand, not an
// option. It returns the separator, the equal-width flag, the operands, and a
// non-empty message on an invalid option.
func parseSeqArgs(args []string) (string, bool, []string, string) {
	sep, equalWidth := "\n", false
	i := 0
	for ; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			i++
			break
		}
		if len(a) < 2 || a[0] != '-' || isNumberToken(a) {
			break // an operand (including a negative number)
		}
		j := 1
		for j < len(a) {
			switch a[j] {
			case 'w':
				equalWidth = true
				j++
			case 's':
				if a[j+1:] != "" {
					sep = a[j+1:]
				} else {
					i++
					if i >= len(args) {
						return sep, equalWidth, nil, "option requires an argument -- 's'"
					}
					sep = args[i]
				}
				j = len(a)
			default:
				return sep, equalWidth, nil, fmt.Sprintf("invalid option -- '%c'", a[j])
			}
		}
	}
	return sep, equalWidth, args[i:], ""
}

// isNumberToken reports whether s is a numeric literal (so a leading '-' marks a
// negative operand rather than an option).
func isNumberToken(s string) bool {
	_, err := strconv.ParseFloat(s, 64)
	return err == nil
}

// seqCount returns how many terms the sequence has, or 0 when the direction of
// step does not lead from first toward last. A count that overflows int64 (e.g.
// `seq 1 1 1e300`) is clamped to math.MaxInt64 so the caller streams and stays
// interruptible, rather than converting an out-of-range float to a garbage
// (possibly negative) int and printing nothing.
func seqCount(first, step, last float64) int64 {
	var terms float64
	switch {
	case step > 0:
		if last < first {
			return 0
		}
		terms = math.Floor((last-first)/step+1e-9) + 1
	default:
		if last > first {
			return 0
		}
		terms = math.Floor((first-last)/(-step)+1e-9) + 1
	}
	if terms >= math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(terms)
}

// decimalDigits returns the number of fractional digits in a numeric literal
// (the digits after '.', ignoring any exponent), used to size the output.
func decimalDigits(s string) int {
	i := strings.IndexByte(s, '.')
	if i < 0 {
		return 0
	}
	end := len(s)
	if e := strings.IndexAny(s[i:], "eE"); e >= 0 {
		end = i + e
	}
	return end - i - 1
}

// seqPad left-pads s with zeros to width, keeping a leading sign in front.
func seqPad(s string, width int) string {
	if len(s) >= width {
		return s
	}
	pad := strings.Repeat("0", width-len(s))
	if s != "" && s[0] == '-' {
		return "-" + pad + s[1:]
	}
	return pad + s
}

var Seq Command = seqCmd{}
