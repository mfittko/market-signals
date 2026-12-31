package testutil

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
)

// Answer gives the only row for a query, or nil for no row.
type Answer func(query string, args []driver.NamedValue) []driver.Value

// RowDB is a store in memory that answers each query with at most one row and refuses each write. It opens no file, so a
// test can use it on the clock of synctest.
func RowDB(answer Answer) *sql.DB { return sql.OpenDB(answer) }

func (a Answer) Connect(context.Context) (driver.Conn, error) { return rowConn{answer: a}, nil }
func (Answer) Driver() driver.Driver                          { return nil }

type rowConn struct {
	driver.Conn // nil: only the methods below work
	answer      Answer
}

func (c rowConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return &oneRow{row: c.answer(query, args)}, nil
}

func (rowConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return nil, driver.ErrBadConn
}
func (rowConn) Close() error { return nil }

type oneRow struct{ row []driver.Value }

func (r *oneRow) Columns() []string { return make([]string, len(r.row)) }
func (*oneRow) Close() error        { return nil }
func (r *oneRow) Next(dest []driver.Value) error {
	if r.row == nil {
		return io.EOF
	}
	copy(dest, r.row)
	r.row = nil
	return nil
}
