package sh

import (
	"fmt"
	"strconv"
	"strings"
)

// Diff compares two files line by line. The default output is the normal
// (ed-style) format; -u produces a unified diff. Exit code is 0 if the files
// are identical, 1 if they differ, and 2 on error.
type diffCmd struct{}

func (diffCmd) Name() string { return "diff" }

func (diffCmd) Run(ec *ExecContext) error {
	o, err := parseOpts(ec.Args[1:], "u", "")
	if err != nil {
		return ec.Fail(2, "diff: %v\n", err)
	}
	if len(o.args) != 2 {
		return ec.Fail(2, "diff: missing operand\n")
	}
	nameA, nameB := o.args[0], o.args[1]
	dataA, aerr := ec.FS.ReadFile(ec.Resolve(nameA))
	if aerr != nil {
		return ec.Fail(2, "diff: %s: %s\n", nameA, errMsg(aerr))
	}
	dataB, berr := ec.FS.ReadFile(ec.Resolve(nameB))
	if berr != nil {
		return ec.Fail(2, "diff: %s: %s\n", nameB, errMsg(berr))
	}

	a, b := stringLines(dataA), stringLines(dataB)
	// diffOps builds an O(n*m) table (8 bytes/cell). Refuse inputs whose product
	// would allocate an unbounded amount of host memory — otherwise two modest,
	// dissimilar files can demand many gigabytes, uninterruptibly.
	if int64(len(a)+1)*int64(len(b)+1) > maxDiffCells {
		return ec.Fail(2, "diff: inputs too large to compare\n")
	}
	ops := diffOps(a, b)
	if !hasChange(ops) {
		return nil
	}
	if o.set['u'] {
		writeUnified(ec, nameA, nameB, a, b, ops)
	} else {
		writeNormal(ec, a, b, ops)
	}
	return Exit(1)
}

type diffKind int

const (
	opEqual diffKind = iota
	opDel
	opIns
)

type diffOp struct {
	kind diffKind
	ai   int
	bi   int
}

func hasChange(ops []diffOp) bool {
	for _, op := range ops {
		if op.kind != opEqual {
			return true
		}
	}
	return false
}

// maxDiffCells bounds the O(n*m) LCS table so a diff of two large files cannot
// exhaust host memory. 16M cells is ~128 MiB of int, enough for ~4000x4000-line
// files; larger inputs are refused rather than allowed to OOM the host.
const maxDiffCells = 16 << 20

// diffOps computes a longest-common-subsequence edit script between a and b.
func diffOps(a, b []string) []diffOp {
	n, m := len(a), len(b)
	dp := make([][]int, n+1)
	for i := range dp {
		dp[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else {
				dp[i][j] = max(dp[i+1][j], dp[i][j+1])
			}
		}
	}
	var ops []diffOp
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			ops = append(ops, diffOp{opEqual, i, j})
			i, j = i+1, j+1
		case dp[i+1][j] >= dp[i][j+1]:
			ops = append(ops, diffOp{opDel, i, j})
			i++
		default:
			ops = append(ops, diffOp{opIns, i, j})
			j++
		}
	}
	for ; i < n; i++ {
		ops = append(ops, diffOp{opDel, i, j})
	}
	for ; j < m; j++ {
		ops = append(ops, diffOp{opIns, i, j})
	}
	return ops
}

// hunk groups a contiguous run of changes.
type hunk struct {
	aStart, aEnd int // 0-based [start,end)
	bStart, bEnd int
}

func changeHunks(ops []diffOp) []hunk {
	var hunks []hunk
	k := 0
	for k < len(ops) {
		if ops[k].kind == opEqual {
			k++
			continue
		}
		start := k
		for k < len(ops) && ops[k].kind != opEqual {
			k++
		}
		run := ops[start:k]
		hunks = append(hunks, hunkBounds(run))
	}
	return hunks
}

func hunkBounds(run []diffOp) hunk {
	h := hunk{aStart: -1, bStart: -1}
	for _, op := range run {
		if h.aStart < 0 {
			h.aStart = op.ai
		}
		if h.bStart < 0 {
			h.bStart = op.bi
		}
		if op.kind == opDel {
			h.aEnd = op.ai + 1
		} else {
			h.bEnd = op.bi + 1
		}
	}
	if h.aEnd == 0 {
		h.aEnd = h.aStart
	}
	if h.bEnd == 0 {
		h.bEnd = h.bStart
	}
	return h
}

func writeNormal(ec *ExecContext, a, b []string, ops []diffOp) {
	for _, h := range changeHunks(ops) {
		dels := h.aEnd > h.aStart
		inss := h.bEnd > h.bStart
		switch {
		case dels && inss:
			fmt.Fprintf(ec.Stdout, "%sc%s\n", rangeStr(h.aStart, h.aEnd), rangeStr(h.bStart, h.bEnd))
			writeLines(ec, "< ", a[h.aStart:h.aEnd])
			fmt.Fprintln(ec.Stdout, "---")
			writeLines(ec, "> ", b[h.bStart:h.bEnd])
		case dels:
			fmt.Fprintf(ec.Stdout, "%sd%d\n", rangeStr(h.aStart, h.aEnd), h.bStart)
			writeLines(ec, "< ", a[h.aStart:h.aEnd])
		default:
			fmt.Fprintf(ec.Stdout, "%da%s\n", h.aStart, rangeStr(h.bStart, h.bEnd))
			writeLines(ec, "> ", b[h.bStart:h.bEnd])
		}
	}
}

// rangeStr renders a 1-based inclusive range, collapsing single-line ranges.
func rangeStr(start, end int) string {
	if end-start <= 1 {
		return strconv.Itoa(start + 1)
	}
	return fmt.Sprintf("%d,%d", start+1, end)
}

func writeLines(ec *ExecContext, prefix string, lines []string) {
	for _, l := range lines {
		fmt.Fprintf(ec.Stdout, "%s%s\n", prefix, l)
	}
}

func writeUnified(ec *ExecContext, nameA, nameB string, a, b []string, ops []diffOp) {
	fmt.Fprintf(ec.Stdout, "--- %s\n", nameA)
	fmt.Fprintf(ec.Stdout, "+++ %s\n", nameB)
	var body strings.Builder
	aCount, bCount := 0, 0
	for _, op := range ops {
		switch op.kind {
		case opEqual:
			fmt.Fprintf(&body, " %s\n", a[op.ai])
			aCount++
			bCount++
		case opDel:
			fmt.Fprintf(&body, "-%s\n", a[op.ai])
			aCount++
		case opIns:
			fmt.Fprintf(&body, "+%s\n", b[op.bi])
			bCount++
		}
	}
	fmt.Fprintf(ec.Stdout, "@@ -1,%d +1,%d @@\n", aCount, bCount)
	fmt.Fprint(ec.Stdout, body.String())
}

var Diff Command = diffCmd{}
