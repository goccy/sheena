package sh

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Csv parses CSV input (RFC 4180: quoted fields, embedded commas and newlines)
// and re-emits it, selects columns (-c), or converts it to JSON (-j). Unlike
// cut it understands quoting, so a comma inside a quoted field is not treated as
// a delimiter.
//
// Flags:
//
//	-d CHAR  field delimiter (default ",")
//	-H       input has no header row; columns are referenced by 1-based index,
//	         and -j emits arrays instead of objects
//	-c LIST  comma-separated columns to keep, by header name or 1-based index;
//	         output is CSV (or JSON with -j)
//	-j       output JSON: an array of objects keyed by header, or with -H an
//	         array of arrays
type csvCmd struct{}

func (csvCmd) Name() string { return "csv" }

func (csvCmd) Run(ec *ExecContext) error {
	o, err := parseOpts(ec.Args[1:], "Hj", "dc")
	if err != nil {
		return ec.Fail(2, "csv: %v\n", err)
	}
	noHeader, toJSON := o.set['H'], o.set['j']

	delim := ','
	if d, ok := o.vals['d']; ok {
		r := []rune(d)
		if len(r) != 1 {
			return ec.Fail(2, "csv: delimiter must be a single character\n")
		}
		delim = r[0]
	}

	data, exit := gatherInput(ec, "csv", o.args)
	if exit != 0 {
		return Exit(exit)
	}

	reader := csv.NewReader(bytes.NewReader(data))
	reader.Comma = delim
	reader.FieldsPerRecord = -1 // allow ragged rows
	records, rerr := reader.ReadAll()
	if rerr != nil {
		return ec.Fail(1, "csv: %v\n", rerr)
	}
	if len(records) == 0 {
		return nil
	}

	var header []string
	rows := records
	if !noHeader {
		header, rows = records[0], records[1:]
	}

	var idx []int
	if sel, ok := o.vals['c']; ok {
		idx, err = resolveColumns(sel, header, noHeader)
		if err != nil {
			return ec.Fail(2, "csv: %v\n", err)
		}
	}

	if toJSON {
		return emitCSVAsJSON(ec, header, rows, idx, noHeader)
	}
	return emitCSVRows(ec, delim, header, rows, idx, noHeader)
}

// resolveColumns turns a -c selector into 0-based column indices. Each part is a
// 1-based index or, when a header is present, a column name.
func resolveColumns(sel string, header []string, noHeader bool) ([]int, error) {
	idx := make([]int, 0)
	for part := range strings.SplitSeq(sel, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if n, err := strconv.Atoi(part); err == nil {
			if n < 1 {
				return nil, fmt.Errorf("column index must be at least 1: %q", part)
			}
			idx = append(idx, n-1)
			continue
		}
		if noHeader {
			return nil, fmt.Errorf("column %q is not a number and there is no header", part)
		}
		found := -1
		for i, h := range header {
			if h == part {
				found = i
				break
			}
		}
		if found < 0 {
			return nil, fmt.Errorf("no such column: %q", part)
		}
		idx = append(idx, found)
	}
	if len(idx) == 0 {
		return nil, errors.New("no columns selected")
	}
	return idx, nil
}

// projectRow selects the columns in idx from row (nil idx is the identity).
// Out-of-range indices yield empty fields, so ragged rows are handled.
func projectRow(row []string, idx []int) []string {
	if idx == nil {
		return row
	}
	out := make([]string, len(idx))
	for i, j := range idx {
		if j >= 0 && j < len(row) {
			out[i] = row[j]
		}
	}
	return out
}

func emitCSVRows(ec *ExecContext, delim rune, header []string, rows [][]string, idx []int, noHeader bool) error {
	w := csv.NewWriter(ec.Stdout)
	w.Comma = delim
	if !noHeader {
		if err := w.Write(projectRow(header, idx)); err != nil {
			return ec.Fail(1, "csv: %v\n", err)
		}
	}
	for _, r := range rows {
		if err := w.Write(projectRow(r, idx)); err != nil {
			return ec.Fail(1, "csv: %v\n", err)
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return ec.Fail(1, "csv: %v\n", err)
	}
	return nil
}

func emitCSVAsJSON(ec *ExecContext, header []string, rows [][]string, idx []int, noHeader bool) error {
	var value any
	if noHeader {
		arr := make([][]string, 0, len(rows))
		for _, r := range rows {
			arr = append(arr, projectRow(r, idx))
		}
		value = arr
	} else {
		names := projectRow(header, idx)
		objs := make([]map[string]string, 0, len(rows))
		for _, r := range rows {
			pr := projectRow(r, idx)
			m := make(map[string]string, len(names))
			for i, name := range names {
				if i < len(pr) {
					m[name] = pr[i]
				}
			}
			objs = append(objs, m)
		}
		value = objs
	}
	enc, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return ec.Fail(1, "csv: %v\n", err)
	}
	_, _ = ec.Stdout.Write(append(enc, '\n'))
	return nil
}

// Csv parses and transforms CSV input.
var Csv Command = csvCmd{}
