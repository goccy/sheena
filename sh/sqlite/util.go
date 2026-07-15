package sqlite

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/goccy/sheena/sh"
)

var errUnsupported = errors.New("serialize/deserialize not supported by the driver")

func parseSQLiteArgs(ec *sh.ExecContext) (sqliteOpts, bool) {
	var o sqliteOpts
	args := ec.Args[1:]
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") && args[i] != "-" {
		switch args[i] {
		case "-header":
			o.header = true
		case "-csv":
			o.csvOut = true
		case "-json":
			o.jsonOut = true
		default:
			ec.Errorf("sqlite3: unknown option %s\n", args[i])
			return sqliteOpts{}, false
		}
		i++
	}
	operands := args[i:]
	switch len(operands) {
	case 0:
	case 1:
		if strings.ContainsAny(operands[0], " ;\t\n") {
			o.query = operands[0]
		} else {
			o.dbFile = operands[0]
		}
	default:
		o.dbFile, o.query = operands[0], operands[1]
	}
	return o, true
}

// splitStatements splits SQL into individual statements on unquoted semicolons.
func splitStatements(sqlText string) []string {
	var stmts []string
	var cur strings.Builder
	var quote rune
	for _, r := range sqlText {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
			cur.WriteRune(r)
		case r == '\'' || r == '"':
			quote = r
			cur.WriteRune(r)
		case r == ';':
			if s := strings.TrimSpace(cur.String()); s != "" {
				stmts = append(stmts, s)
			}
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	if s := strings.TrimSpace(cur.String()); s != "" {
		stmts = append(stmts, s)
	}
	return stmts
}

// returnsRows reports whether a statement is expected to return result rows.
func returnsRows(stmt string) bool {
	upper := strings.ToUpper(strings.TrimSpace(stmt))
	for _, kw := range []string{"SELECT", "PRAGMA", "WITH", "EXPLAIN", "VALUES"} {
		if strings.HasPrefix(upper, kw) {
			return true
		}
	}
	return false
}

// isHostDirPragma reports whether stmt is one of the deprecated directory
// pragmas whose only effect is a host-filesystem access() probe (an
// existence/writability oracle for arbitrary host paths). They are refused.
func isHostDirPragma(stmt string) bool {
	lower := strings.ToLower(strings.TrimSpace(stmt))
	if !strings.HasPrefix(lower, "pragma") {
		return false
	}
	return strings.Contains(lower, "temp_store_directory") ||
		strings.Contains(lower, "data_store_directory")
}

func toStrings(cells []any) []string {
	out := make([]string, len(cells))
	for i, c := range cells {
		switch v := c.(type) {
		case nil:
			out[i] = ""
		case []byte:
			out[i] = string(v)
		case string:
			out[i] = v
		default:
			out[i] = fmt.Sprint(v)
		}
	}
	return out
}

func writeRows(ec *sh.ExecContext, cols []string, rows [][]string, o sqliteOpts) error {
	switch {
	case o.jsonOut:
		objs := make([]map[string]string, 0, len(rows))
		for _, r := range rows {
			obj := make(map[string]string, len(cols))
			for i, c := range cols {
				obj[c] = r[i]
			}
			objs = append(objs, obj)
		}
		data, err := json.MarshalIndent(objs, "", "  ")
		if err != nil {
			return err
		}
		_, err = ec.Stdout.Write(append(data, '\n'))
		return err
	case o.csvOut:
		var buf bytes.Buffer
		w := csv.NewWriter(&buf)
		if o.header {
			_ = w.Write(cols)
		}
		for _, r := range rows {
			_ = w.Write(r)
		}
		w.Flush()
		if err := w.Error(); err != nil {
			return err
		}
		_, err := ec.Stdout.Write(buf.Bytes())
		return err
	default:
		if o.header {
			fmt.Fprintln(ec.Stdout, strings.Join(cols, "|"))
		}
		for _, r := range rows {
			fmt.Fprintln(ec.Stdout, strings.Join(r, "|"))
		}
		return nil
	}
}
