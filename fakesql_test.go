package lore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/luminyra/cask"
)

// fakeResult is a scripted answer to one statement.
type fakeResult struct {
	cols     []string
	rows     [][]driver.Value
	affected int64
	err      error
}

// fakeSQL is a database/sql driver that answers statements with a script,
// so the PostgreSQL store's code paths run without a server. The SQL itself
// is verified by the integration tests.
type fakeSQL struct {
	mu      sync.Mutex
	log     []string
	respond func(query string, args map[string]driver.Value) fakeResult
}

func newFakeDB(t *testing.T, respond func(query string, args map[string]driver.Value) fakeResult) (*cask.DB, *fakeSQL) {
	t.Helper()
	f := &fakeSQL{respond: respond}
	pool := sql.OpenDB(f)
	t.Cleanup(func() { pool.Close() })
	db, err := cask.New(pool, cask.Config{Dialect: cask.Postgres})
	if err != nil {
		t.Fatal(err)
	}
	return db, f
}

func (f *fakeSQL) statements() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.log...)
}

func (f *fakeSQL) run(query string, named []driver.NamedValue) fakeResult {
	f.mu.Lock()
	f.log = append(f.log, query)
	f.mu.Unlock()
	args := make(map[string]driver.Value, len(named))
	for _, a := range named {
		args["$"+strconv.Itoa(a.Ordinal)] = a.Value
	}
	if f.respond == nil {
		return fakeResult{}
	}
	return f.respond(query, args)
}

func (f *fakeSQL) Connect(context.Context) (driver.Conn, error) { return fakeConn{f}, nil }
func (f *fakeSQL) Driver() driver.Driver                        { return fakeDriver{f} }

type fakeDriver struct{ f *fakeSQL }

func (d fakeDriver) Open(string) (driver.Conn, error) { return fakeConn(d), nil }

type fakeConn struct{ f *fakeSQL }

func (c fakeConn) Prepare(query string) (driver.Stmt, error) { return fakeStmt{c.f, query}, nil }
func (c fakeConn) Close() error                              { return nil }
func (c fakeConn) Begin() (driver.Tx, error)                 { return fakeTx{c.f}, nil }
func (c fakeConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	if r := c.f.run("BEGIN", nil); r.err != nil {
		return nil, r.err
	}
	return fakeTx{c.f}, nil
}

func (c fakeConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	r := c.f.run(query, args)
	if r.err != nil {
		return nil, r.err
	}
	return driver.RowsAffected(r.affected), nil
}

func (c fakeConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	r := c.f.run(query, args)
	if r.err != nil {
		return nil, r.err
	}
	return &fakeRows{cols: r.cols, rows: r.rows}, nil
}

type fakeTx struct{ f *fakeSQL }

func (t fakeTx) Commit() error   { return t.f.run("COMMIT", nil).err }
func (t fakeTx) Rollback() error { t.f.run("ROLLBACK", nil); return nil }

type fakeStmt struct {
	f     *fakeSQL
	query string
}

func (s fakeStmt) Close() error  { return nil }
func (s fakeStmt) NumInput() int { return -1 }
func (s fakeStmt) Exec(args []driver.Value) (driver.Result, error) {
	return fakeConn{s.f}.ExecContext(context.Background(), s.query, named(args))
}
func (s fakeStmt) Query(args []driver.Value) (driver.Rows, error) {
	return fakeConn{s.f}.QueryContext(context.Background(), s.query, named(args))
}

func named(args []driver.Value) []driver.NamedValue {
	out := make([]driver.NamedValue, len(args))
	for i, a := range args {
		out[i] = driver.NamedValue{Ordinal: i + 1, Value: a}
	}
	return out
}

type fakeRows struct {
	cols []string
	rows [][]driver.Value
	i    int
}

func (r *fakeRows) Columns() []string { return r.cols }
func (r *fakeRows) Close() error      { return nil }
func (r *fakeRows) Next(dest []driver.Value) error {
	if r.i >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.i])
	r.i++
	return nil
}

var errFake = errors.New("fake failure")

// has reports whether q contains every part.
func has(q string, parts ...string) bool {
	for _, p := range parts {
		if !strings.Contains(q, p) {
			return false
		}
	}
	return true
}
