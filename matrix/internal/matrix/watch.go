package matrix

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"

	"modernc.org/sqlite" // the driver, in go and with no cgo
)

// watched is the sqlite driver, which tells note about each error of each
// connection. The library writes some errors in its log and goes on, and its
// own logger does not see those of a query for one row. Under database/sql
// nothing gets past, whichever query a later version of the library makes.
type watched struct {
	driver.Connector
	note func(error)
}

func watch(address string, note func(error)) (driver.Connector, error) {
	c, err := sqlite.NewConnector(address)
	return watched{c, note}, err
}

// seen notes an error. The end of the rows is none.
func (w watched) seen(err error) error {
	if err != nil && !errors.Is(err, io.EOF) {
		w.note(err)
	}
	return err
}

// These are what database/sql uses of a connection and of its rows.
type (
	fullConn interface {
		driver.Conn
		driver.ConnBeginTx
		driver.ConnPrepareContext
		driver.ExecerContext
		driver.QueryerContext
		driver.SessionResetter
		driver.Validator
	}
	fullStmt interface {
		driver.Stmt
		driver.StmtExecContext
		driver.StmtQueryContext
	}
)

func (w watched) Connect(ctx context.Context) (driver.Conn, error) {
	c, err := w.Connector.Connect(ctx)
	if err != nil {
		return nil, w.seen(err)
	}
	full, ok := c.(fullConn)
	if !ok {
		_ = c.Close()
		return nil, w.seen(fmt.Errorf("the sqlite driver has changed: %T", c))
	}
	return watchedConn{full, w}, nil
}

type watchedConn struct {
	fullConn
	w watched
}

func (c watchedConn) BeginTx(ctx context.Context, o driver.TxOptions) (driver.Tx, error) {
	tx, err := c.fullConn.BeginTx(ctx, o)
	if err != nil {
		return nil, c.w.seen(err)
	}
	return watchedTx{tx, c.w}, nil
}

func (c watchedConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	s, err := c.fullConn.PrepareContext(ctx, query)
	if err != nil {
		return nil, c.w.seen(err)
	}
	full, ok := s.(fullStmt)
	if !ok {
		_ = s.Close()
		return nil, c.w.seen(fmt.Errorf("the sqlite driver has changed: %T", s))
	}
	return watchedStmt{full, c.w}, nil
}

func (c watchedConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	r, err := c.fullConn.ExecContext(ctx, query, args)
	return r, c.w.seen(err)
}

func (c watchedConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return c.w.rows(c.fullConn.QueryContext(ctx, query, args))
}

type watchedTx struct {
	driver.Tx
	w watched
}

func (t watchedTx) Commit() error   { return t.w.seen(t.Tx.Commit()) }
func (t watchedTx) Rollback() error { return t.w.seen(t.Tx.Rollback()) }

type watchedStmt struct {
	fullStmt
	w watched
}

func (s watchedStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	r, err := s.fullStmt.ExecContext(ctx, args)
	return r, s.w.seen(err)
}

func (s watchedStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	return s.w.rows(s.fullStmt.QueryContext(ctx, args))
}

func (w watched) rows(r driver.Rows, err error) (driver.Rows, error) {
	if err != nil {
		return nil, w.seen(err)
	}
	full, ok := r.(driver.RowsColumnScanner)
	if !ok {
		_ = r.Close()
		return nil, w.seen(fmt.Errorf("the sqlite driver has changed: %T", r))
	}
	return watchedRows{full, w}, nil
}

// watchedRows also sees a value that does not fit into its variable.
type watchedRows struct {
	driver.RowsColumnScanner
	w watched
}

func (r watchedRows) Close() error                   { return r.w.seen(r.RowsColumnScanner.Close()) }
func (r watchedRows) Next(dest []driver.Value) error { return r.w.seen(r.RowsColumnScanner.Next(dest)) }
func (r watchedRows) NextRow() error                 { return r.w.seen(r.RowsColumnScanner.NextRow()) }
func (r watchedRows) ScanColumn(c driver.ScanContext, index int, dest any) error {
	return r.w.seen(r.RowsColumnScanner.ScanColumn(c, index, dest))
}

// The codes with which sqlite says that the content of the file is wrong.
const (
	sqliteCorrupt = 11
	sqliteNotADB  = 26
)

// damaging reports whether a code of sqlite means damage. The low byte is the kind of
// the error, and the rest says more about it.
func damaging(code int) bool { return code&0xff == sqliteCorrupt || code&0xff == sqliteNotADB }

// damage adds ErrDamaged to an error of sqlite about the content of the file.
func damage(err error) error {
	if e, ok := errors.AsType[*sqlite.Error](err); ok && damaging(e.Code()) && !errors.Is(err, ErrDamaged) {
		return fmt.Errorf("%w: %w", ErrDamaged, err)
	}
	return err
}
