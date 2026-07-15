// Package sqlite provides the sqlite3 command, backed by the pure-Go
// modernc.org/sqlite. The database always lives in memory: a database file
// named as an operand is read from the sandbox filesystem into memory (via
// SQLite serialize/deserialize) and written back afterwards, so SQLite never
// touches the host filesystem. It lives in its own package so the large
// modernc dependency is only compiled and linked when sqlite.Sqlite is used.
package sqlite

import (
	"database/sql"
	"errors"
	iofs "io/fs"

	msqlite "modernc.org/sqlite" // registers the "sqlite" driver; also exposes Limit

	"github.com/goccy/sheena/sh"
)

type sqliteCmd struct{}

func (sqliteCmd) Name() string { return "sqlite3" }

// sqliteLimitAttached is SQLite's SQLITE_LIMIT_ATTACHED run-time limit id. Set to
// zero it forbids ATTACH DATABASE, which is otherwise a host-filesystem escape.
const sqliteLimitAttached = 7

type sqliteOpts struct {
	header, csvOut, jsonOut bool
	dbFile, query           string
}

// Run executes SQL against an in-memory SQLite database. Usage:
// sqlite3 [-header] [-csv|-json] [DBFILE] [SQL]. With no SQL operand the
// statements are read from stdin.
func (sqliteCmd) Run(ec *sh.ExecContext) error {
	o, ok := parseSQLiteArgs(ec)
	if !ok {
		return sh.Exit(2)
	}

	sqlText := o.query
	if sqlText == "" {
		data, err := ec.ReadStdin()
		if err != nil {
			return ec.Fail(1, "sqlite3: %v\n", err)
		}
		sqlText = string(data)
	}

	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return ec.Fail(1, "sqlite3: %v\n", err)
	}
	defer func() { _ = db.Close() }()

	conn, err := db.Conn(ec.Ctx)
	if err != nil {
		return ec.Fail(1, "sqlite3: %v\n", err)
	}
	defer func() { _ = conn.Close() }()

	// Block ATTACH DATABASE. It is core SQL that reaches the host OS VFS and can
	// read or write arbitrary host files, bypassing the in-memory +
	// serialize/deserialize confinement this package is built around. Capping the
	// attached-database limit to zero makes any ATTACH fail closed.
	if _, err := msqlite.Limit(conn, sqliteLimitAttached, 0); err != nil {
		return ec.Fail(1, "sqlite3: %v\n", err)
	}
	// Keep all temporary storage in memory so a large sort/temp table can never
	// spill to a host temp file (defense-in-depth alongside rejecting the
	// temp_store_directory pragma).
	if _, err := conn.ExecContext(ec.Ctx, "PRAGMA temp_store = MEMORY"); err != nil {
		return ec.Fail(1, "sqlite3: %v\n", err)
	}

	loaded, lerr := loadDB(ec, conn, o.dbFile)
	if lerr != nil {
		return ec.Fail(1, "sqlite3: %s: %v\n", o.dbFile, lerr)
	}

	if err := runSQL(ec, conn, sqlText, o); err != nil {
		return ec.Fail(1, "sqlite3: %v\n", err)
	}

	if loaded {
		if err := saveDB(ec, conn, o.dbFile); err != nil {
			return ec.Fail(1, "sqlite3: %s: %v\n", o.dbFile, err)
		}
	}
	return nil
}

// loadDB deserializes an existing database file from the sandbox filesystem into
// the in-memory connection. It reports whether a file was loaded.
func loadDB(ec *sh.ExecContext, conn *sql.Conn, dbFile string) (bool, error) {
	if dbFile == "" || dbFile == ":memory:" {
		return false, nil
	}
	data, err := ec.FS.ReadFile(ec.Resolve(dbFile))
	if err != nil {
		if errors.Is(err, iofs.ErrNotExist) {
			return true, nil // new database to be created and saved
		}
		return false, err
	}
	if len(data) == 0 {
		return true, nil
	}
	err = conn.Raw(func(dc any) error {
		d, ok := dc.(interface{ Deserialize(buf []byte) error })
		if !ok {
			return errUnsupported
		}
		return d.Deserialize(data)
	})
	return true, err
}

// saveDB serializes the in-memory database back to the sandbox filesystem.
func saveDB(ec *sh.ExecContext, conn *sql.Conn, dbFile string) error {
	var buf []byte
	err := conn.Raw(func(dc any) error {
		s, ok := dc.(interface{ Serialize() ([]byte, error) })
		if !ok {
			return errUnsupported
		}
		var e error
		buf, e = s.Serialize()
		return e
	})
	if err != nil {
		return err
	}
	return ec.FS.WriteFile(ec.Resolve(dbFile), buf, 0o644)
}

// runSQL executes each statement, printing the rows of statements that return
// them.
func runSQL(ec *sh.ExecContext, conn *sql.Conn, sqlText string, o sqliteOpts) error {
	for _, stmt := range splitStatements(sqlText) {
		if isHostDirPragma(stmt) {
			return errors.New("PRAGMA temp_store_directory/data_store_directory is not permitted in the sandbox")
		}
		if setsTempStoreUnsafe(stmt) {
			return errors.New("PRAGMA temp_store may only be MEMORY in the sandbox")
		}
		if returnsRows(stmt) {
			if err := queryStmt(ec, conn, stmt, o); err != nil {
				return err
			}
			continue
		}
		if _, err := conn.ExecContext(ec.Ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

func queryStmt(ec *sh.ExecContext, conn *sql.Conn, stmt string, o sqliteOpts) error {
	rows, err := conn.QueryContext(ec.Ctx, stmt)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	var all [][]string
	for rows.Next() {
		cells := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range cells {
			ptrs[i] = &cells[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		all = append(all, toStrings(cells))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return writeRows(ec, cols, all, o)
}

// Sqlite runs SQL against an in-memory SQLite database.
var Sqlite sh.Command = sqliteCmd{}
