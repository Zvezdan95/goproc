package gormproc_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/Zvezdan95/goproc"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

type stubQueryResult struct {
	cols []string
	rows [][]driver.Value
	err  error
}

type stubConnector struct {
	handler func(query string, args []driver.NamedValue) stubQueryResult
}

func (c *stubConnector) Connect(ctx context.Context) (driver.Conn, error) {
	return &stubConn{handler: c.handler}, nil
}

func (c *stubConnector) Driver() driver.Driver { return nil }

type stubConn struct {
	handler func(query string, args []driver.NamedValue) stubQueryResult
}

func (c *stubConn) Prepare(query string) (driver.Stmt, error) { return nil, errors.New("not implemented") }
func (c *stubConn) Close() error                              { return nil }
func (c *stubConn) Begin() (driver.Tx, error)                 { return nil, errors.New("not implemented") }

func (c *stubConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	res := c.handler(query, args)
	if res.err != nil {
		return nil, res.err
	}
	return &stubRows{cols: res.cols, rows: res.rows}, nil
}

type stubRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *stubRows) Columns() []string { return r.cols }
func (r *stubRows) Close() error      { return nil }
func (r *stubRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

// namedStubDialector wraps gorm.io/driver/mysql dialector with a custom Name() so we can test
// postgres / sqlite / mysql dialect dispatch without external DB drivers.
type namedStubDialector struct {
	gorm.Dialector
	name string
}

func (d namedStubDialector) Name() string { return d.name }
func (d namedStubDialector) Initialize(db *gorm.DB) error {
	return d.Dialector.Initialize(db)
}
func (d namedStubDialector) DefaultValueOf(field *schema.Field) clause.Expression {
	return d.Dialector.DefaultValueOf(field)
}

func openStubGormDB(t *testing.T, dialectName string, handler func(query string, args []driver.NamedValue) stubQueryResult) *gorm.DB {
	t.Helper()
	sqlDB := sql.OpenDB(&stubConnector{handler: handler})
	t.Cleanup(func() { _ = sqlDB.Close() })
	baseDial := mysql.New(mysql.Config{
		Conn:                      sqlDB,
		SkipInitializeWithVersion: true,
	})
	var dial gorm.Dialector = baseDial
	if dialectName != "mysql" {
		dial = namedStubDialector{Dialector: baseDial, name: dialectName}
	}
	db, err := gorm.Open(dial, &gorm.Config{})
	if err != nil {
		t.Fatalf("gorm.Open(%s) failed: %v", dialectName, err)
	}
	return db
}

func TestLastInsertIDLiveDialects(t *testing.T) {
	if got := gormproc.LastInsertID(nil); got != 0 {
		t.Fatalf("LastInsertID(nil) = %d, want 0", got)
	}

	cases := []struct {
		dialect   string
		wantQuery string
		wantID    int64
	}{
		{"mysql", "SELECT LAST_INSERT_ID()", 42},
		{"postgres", "SELECT LASTVAL()", 99},
		{"sqlite", "SELECT last_insert_rowid()", 7},
	}

	for _, tc := range cases {
		t.Run(tc.dialect, func(t *testing.T) {
			var gotQuery string
			db := openStubGormDB(t, tc.dialect, func(query string, args []driver.NamedValue) stubQueryResult {
				gotQuery = strings.TrimSpace(query)
				return stubQueryResult{
					cols: []string{"id"},
					rows: [][]driver.Value{{tc.wantID}},
				}
			})
			got := gormproc.LastInsertID(db)
			if got != tc.wantID {
				t.Errorf("LastInsertID(%s) = %d, want %d", tc.dialect, got, tc.wantID)
			}
			if gotQuery != tc.wantQuery {
				t.Errorf("LastInsertID(%s) query = %q, want %q", tc.dialect, gotQuery, tc.wantQuery)
			}
		})
	}

	// Error from DB returns 0 safely
	errDB := openStubGormDB(t, "postgres", func(query string, args []driver.NamedValue) stubQueryResult {
		return stubQueryResult{err: errors.New("lastval is not yet defined in this session")}
	})
	if got := gormproc.LastInsertID(errDB); got != 0 {
		t.Errorf("LastInsertID(err) = %d, want 0", got)
	}
}

func TestSelectIntoPureGoBehavior(t *testing.T) {
	// 1. 0 rows returned -> returns nil and preserves prior values
	emptyDB := openStubGormDB(t, "mysql", func(query string, args []driver.NamedValue) stubQueryResult {
		return stubQueryResult{cols: []string{"a", "b"}, rows: nil}
	})
	prevInt := int64(777)
	prevStr := "keep-me"
	if err := gormproc.SelectInto(emptyDB, "SELECT a, b FROM tbl WHERE id = ?", 1, &prevInt, &prevStr); err != nil {
		t.Fatalf("SelectInto(0 rows) returned unexpected error: %v", err)
	}
	if prevInt != 777 || prevStr != "keep-me" {
		t.Errorf("SelectInto(0 rows) mutated destinations: prevInt=%d prevStr=%q", prevInt, prevStr)
	}

	// 2. NULL and []byte columns into non-pointer scalars and pointer targets, plus '?' inside quotes
	var capturedArgs []driver.NamedValue
	dataDB := openStubGormDB(t, "mysql", func(query string, args []driver.NamedValue) stubQueryResult {
		capturedArgs = args
		return stubQueryResult{
			cols: []string{"s_null", "f_bytes", "i_null", "b_bit", "p_null", "p_val"},
			rows: [][]driver.Value{{
				nil,
				[]byte("123.45"),
				nil,
				[]byte{1},
				nil,
				[]byte("hello"),
			}},
		}
	})
	sNull := "old"
	fBytes := 0.0
	iNull := int64(55)
	bBit := false
	existing := "non-nil"
	pNull := &existing
	var pVal *string

	err := gormproc.SelectInto(
		dataDB,
		"SELECT 'why?', 'it''s?', s_null, f_bytes, i_null, b_bit, p_null, p_val FROM tbl WHERE id = ?",
		int64(9),
		&sNull, &fBytes, &iNull, &bBit, &pNull, &pVal,
	)
	if err != nil {
		t.Fatalf("SelectInto(NULL/bytes/quoted ?) failed: %v", err)
	}
	if len(capturedArgs) != 1 || capturedArgs[0].Value != int64(9) {
		t.Errorf("SelectInto passed wrong input args: %+v", capturedArgs)
	}
	if sNull != "" {
		t.Errorf("expected sNull=\"\", got %q", sNull)
	}
	if fBytes != 123.45 {
		t.Errorf("expected fBytes=123.45, got %v", fBytes)
	}
	if iNull != 0 {
		t.Errorf("expected iNull=0, got %d", iNull)
	}
	if !bBit {
		t.Errorf("expected bBit=true, got false")
	}
	if pNull != nil {
		t.Errorf("expected pNull=nil, got %v", *pNull)
	}
	if pVal == nil || *pVal != "hello" {
		t.Errorf("expected pVal=\"hello\", got %v", pVal)
	}

	// 3. Invalid non-pointer / nil-pointer target rejected
	var nonPtr int64
	if err := gormproc.SelectInto(emptyDB, "SELECT 1", nonPtr); err == nil {
		t.Errorf("expected error for non-pointer destination")
	}
	var nilPtr *int64
	if err := gormproc.SelectInto(emptyDB, "SELECT 1", nilPtr); err == nil {
		t.Errorf("expected error for nil pointer destination")
	}
}

func TestRowCountLiveFallback(t *testing.T) {
	if got := gormproc.RowCount(nil); got != 0 {
		t.Fatalf("RowCount(nil) = %d, want 0", got)
	}

	// 1. db.RowsAffected > 0 returns directly without querying
	queried := false
	dbDirect := openStubGormDB(t, "mysql", func(query string, args []driver.NamedValue) stubQueryResult {
		queried = true
		return stubQueryResult{cols: []string{"cnt"}, rows: [][]driver.Value{{int64(99)}}}
	})
	dbDirect.RowsAffected = 5
	if got := gormproc.RowCount(dbDirect); got != 5 || queried {
		t.Errorf("RowCount(RowsAffected=5) = %d (queried=%v), want 5 (queried=false)", got, queried)
	}

	// 2. db.RowsAffected == 0 on mysql falls back to SELECT ROW_COUNT()
	var gotQuery string
	dbMySQL := openStubGormDB(t, "mysql", func(query string, args []driver.NamedValue) stubQueryResult {
		gotQuery = strings.TrimSpace(query)
		return stubQueryResult{cols: []string{"cnt"}, rows: [][]driver.Value{{int64(3)}}}
	})
	if got := gormproc.RowCount(dbMySQL); got != 3 || gotQuery != "SELECT ROW_COUNT()" {
		t.Errorf("RowCount(mysql fallback) = %d (query=%q), want 3 ('SELECT ROW_COUNT()')", got, gotQuery)
	}

	// 3. MySQL ROW_COUNT() returning -1 normalizes to 0
	dbNeg := openStubGormDB(t, "mysql", func(query string, args []driver.NamedValue) stubQueryResult {
		return stubQueryResult{cols: []string{"cnt"}, rows: [][]driver.Value{{int64(-1)}}}
	})
	if got := gormproc.RowCount(dbNeg); got != 0 {
		t.Errorf("RowCount(mysql -1) = %d, want 0", got)
	}
}
