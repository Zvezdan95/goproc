package gormproc_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Zvezdan95/goproc"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

type stubResultSet struct {
	cols []string
	rows [][]driver.Value
}

type stubQueryResult struct {
	cols      []string
	rows      [][]driver.Value
	extraSets []stubResultSet
	err       error
}

type stubConnector struct {
	nextConnID atomic.Int64
	handler    func(query string, args []driver.NamedValue) stubQueryResult
	onConn     func(connID int64, query string, args []driver.NamedValue) stubQueryResult
}

func (c *stubConnector) Connect(ctx context.Context) (driver.Conn, error) {
	id := c.nextConnID.Add(1)
	return &stubConn{connID: id, handler: c.handler, onConn: c.onConn}, nil
}

func (c *stubConnector) Driver() driver.Driver { return nil }

type stubTx struct{}

func (stubTx) Commit() error   { return nil }
func (stubTx) Rollback() error { return nil }

type stubDriverResult struct {
	rowsAffected int64
}

func (r stubDriverResult) LastInsertId() (int64, error) { return 0, nil }
func (r stubDriverResult) RowsAffected() (int64, error) { return r.rowsAffected, nil }

type stubConn struct {
	connID  int64
	handler func(query string, args []driver.NamedValue) stubQueryResult
	onConn  func(connID int64, query string, args []driver.NamedValue) stubQueryResult
}

func (c *stubConn) dispatch(query string, args []driver.NamedValue) stubQueryResult {
	if c.onConn != nil {
		return c.onConn(c.connID, query, args)
	}
	return c.handler(query, args)
}

type stubStmt struct {
	conn  *stubConn
	query string
}

func (s *stubStmt) Close() error  { return nil }
func (s *stubStmt) NumInput() int { return -1 }
func (s *stubStmt) Exec(args []driver.Value) (driver.Result, error) {
	named := make([]driver.NamedValue, len(args))
	for i, v := range args {
		named[i] = driver.NamedValue{Ordinal: i + 1, Value: v}
	}
	return s.conn.ExecContext(context.Background(), s.query, named)
}
func (s *stubStmt) Query(args []driver.Value) (driver.Rows, error) {
	named := make([]driver.NamedValue, len(args))
	for i, v := range args {
		named[i] = driver.NamedValue{Ordinal: i + 1, Value: v}
	}
	return s.conn.QueryContext(context.Background(), s.query, named)
}

func (c *stubConn) Prepare(query string) (driver.Stmt, error) {
	return &stubStmt{conn: c, query: query}, nil
}
func (c *stubConn) Close() error              { return nil }
func (c *stubConn) Begin() (driver.Tx, error) { return stubTx{}, nil }
func (c *stubConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return stubTx{}, nil
}

func (c *stubConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	res := c.dispatch(query, args)
	if res.err != nil {
		return nil, res.err
	}
	return stubDriverResult{rowsAffected: 1}, nil
}

func (c *stubConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	res := c.dispatch(query, args)
	if res.err != nil {
		return nil, res.err
	}
	sets := append([]stubResultSet{{cols: res.cols, rows: res.rows}}, res.extraSets...)
	return &stubRows{sets: sets}, nil
}

type stubRows struct {
	sets   []stubResultSet
	setIdx int
	rowIdx int
}

func (r *stubRows) Columns() []string {
	if r.setIdx >= len(r.sets) {
		return nil
	}
	return r.sets[r.setIdx].cols
}
func (r *stubRows) Close() error { return nil }
func (r *stubRows) Next(dest []driver.Value) error {
	if r.setIdx >= len(r.sets) || r.rowIdx >= len(r.sets[r.setIdx].rows) {
		return io.EOF
	}
	copy(dest, r.sets[r.setIdx].rows[r.rowIdx])
	r.rowIdx++
	return nil
}
func (r *stubRows) HasNextResultSet() bool {
	return r.setIdx+1 < len(r.sets)
}
func (r *stubRows) NextResultSet() error {
	if r.setIdx+1 >= len(r.sets) {
		return io.EOF
	}
	r.setIdx++
	r.rowIdx = 0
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

func TestPruneProceduresAndOptions(t *testing.T) {
	now := time.Now().UTC()
	tOld := now.Add(-48 * time.Hour)
	tMid := now.Add(-24 * time.Hour)
	tRecent := now.Add(-5 * time.Minute)

	// 1. Missing gorm_procedure_registry table returns cleanly with nil, nil
	missingDB := openStubGormDB(t, "mysql", func(query string, args []driver.NamedValue) stubQueryResult {
		return stubQueryResult{err: errors.New("Error 1146: Table 'app.gorm_procedure_registry' doesn't exist")}
	})
	if err := gormproc.PruneProcedures(missingDB); err != nil {
		t.Fatalf("PruneProcedures(missing table) returned unexpected error: %v", err)
	}

	// Build registry rows ordered by base_name ASC, created_at DESC, full_name DESC:
	// - billing.processorder: active v3, inactive v2 (recent), inactive v1 (old)
	// - legacyproc (removed procedure not in activeProcs): v1 (old)
	// - transferfunds: active v4, inactive v3 (mid), inactive v2 (old), inactive v1 (old)
	makeRegistryRows := func(dialect string) [][]driver.Value {
		return [][]driver.Value{
			{"legacyproc", "00001111", "legacyproc_00001111", dialect, tOld.Format("2006-01-02 15:04:05")},
			{"processorder", "aaaa3333", "billing.processorder_aaaa3333", dialect, now},
			{"processorder", "aaaa2222", "billing.processorder_aaaa2222", dialect, tRecent},
			{"processorder", "aaaa1111", "billing.processorder_aaaa1111", dialect, tOld},
			{"transferfunds", "bbbb4444", "transferfunds_bbbb4444", dialect, now},
			{"transferfunds", "bbbb3333", "transferfunds_bbbb3333", dialect, tMid},
			{"transferfunds", "bbbb2222", "transferfunds_bbbb2222", dialect, tOld},
			{"transferfunds", "bbbb1111", "transferfunds_bbbb1111", dialect, tOld},
		}
	}

	active := []gormproc.ProcedureMeta{
		{Schema: "billing", BaseName: "processorder", Hash: "aaaa3333", FullName: "billing.processorder_aaaa3333"},
		{BaseName: "transferfunds", Hash: "bbbb4444", FullName: "transferfunds_bbbb4444"},
	}

	// 2. DryRun + KeepVersions=1 + OlderThan=1h + IncludeRemovedProcedures=false
	var executedSQL []string
	dryDB := openStubGormDB(t, "mysql", func(query string, args []driver.NamedValue) stubQueryResult {
		executedSQL = append(executedSQL, strings.TrimSpace(query))
		return stubQueryResult{
			cols: []string{"base_name", "hash", "full_name", "dialect", "created_at"},
			rows: makeRegistryRows("mysql"),
		}
	})
	// Expected with KeepVersions=1, OlderThan=1h, IncludeRemovedProcedures=false:
	// - legacyproc skipped (removed procedure)
	// - billing.processorder: v3 active, v2 kept (1st inactive), v1 (>1h old, 2nd inactive) -> PRUNED!
	// - transferfunds: v4 active, v3 kept (1st inactive), v2 & v1 (>1h old, 2nd & 3rd inactive) -> PRUNED!
	prunedDry, err := gormproc.PruneProceduresWithOptions(dryDB, gormproc.PruneOptions{
		KeepVersions:             1,
		OlderThan:                time.Hour,
		IncludeRemovedProcedures: false,
		DryRun:                   true,
	}, active...)
	if err != nil {
		t.Fatalf("PruneProceduresWithOptions(DryRun) failed: %v", err)
	}
	wantDry := []string{
		"billing.processorder_aaaa1111",
		"transferfunds_bbbb2222",
		"transferfunds_bbbb1111",
	}
	if !reflect.DeepEqual(prunedDry, wantDry) {
		t.Errorf("DryRun pruned = %v, want %v", prunedDry, wantDry)
	}
	if len(executedSQL) != 1 {
		t.Errorf("DryRun executed unexpected mutation queries: %v", executedSQL)
	}

	// 3. MySQL live execution with IncludeRemovedProcedures=true and OlderThan=1h (v2 of processorder is 5m old -> preserved!)
	var mysqlStmts []string
	mysqlDB := openStubGormDB(t, "mysql", func(query string, args []driver.NamedValue) stubQueryResult {
		q := strings.TrimSpace(query)
		mysqlStmts = append(mysqlStmts, q)
		if strings.HasPrefix(q, "SELECT") {
			return stubQueryResult{
				cols: []string{"base_name", "hash", "full_name", "dialect", "created_at"},
				rows: makeRegistryRows("mysql"),
			}
		}
		return stubQueryResult{}
	})
	prunedMySQL, err := gormproc.PruneProceduresWithOptions(mysqlDB, gormproc.PruneOptions{
		OlderThan:                time.Hour,
		IncludeRemovedProcedures: true,
	}, active...)
	if err != nil {
		t.Fatalf("PruneProceduresWithOptions(mysql) failed: %v", err)
	}
	wantMySQL := []string{
		"legacyproc_00001111",
		"billing.processorder_aaaa1111",
		"transferfunds_bbbb3333",
		"transferfunds_bbbb2222",
		"transferfunds_bbbb1111",
	}
	if !reflect.DeepEqual(prunedMySQL, wantMySQL) {
		t.Errorf("MySQL pruned = %v, want %v", prunedMySQL, wantMySQL)
	}
	foundDropSchema := false
	foundDelete := false
	for _, s := range mysqlStmts {
		if s == "DROP PROCEDURE IF EXISTS billing.processorder_aaaa1111" {
			foundDropSchema = true
		}
		if strings.HasPrefix(s, "DELETE FROM gorm_procedure_registry") {
			foundDelete = true
		}
	}
	if !foundDropSchema || !foundDelete {
		t.Errorf("MySQL prune missing expected DROP/DELETE statements: %v", mysqlStmts)
	}

	// 4. PostgreSQL live execution verifies DROP FUNCTION IF EXISTS ... CASCADE + DROP PROCEDURE IF EXISTS ... CASCADE + DELETE
	var pgStmts []string
	pgDB := openStubGormDB(t, "postgres", func(query string, args []driver.NamedValue) stubQueryResult {
		q := strings.TrimSpace(query)
		pgStmts = append(pgStmts, q)
		if strings.HasPrefix(q, "SELECT") {
			return stubQueryResult{
				cols: []string{"base_name", "hash", "full_name", "dialect", "created_at"},
				rows: [][]driver.Value{
					{"processorder", "aaaa3333", "billing.processorder_aaaa3333", "postgres", now},
					{"processorder", "aaaa1111", "billing.processorder_aaaa1111", "postgres", tOld},
				},
			}
		}
		return stubQueryResult{}
	})
	if err := gormproc.PruneProcedures(pgDB, active...); err != nil {
		t.Fatalf("PruneProcedures(postgres) failed: %v", err)
	}
	wantPG := "DROP ROUTINE IF EXISTS billing.processorder_aaaa1111 CASCADE"
	matchedPG := false
	for _, s := range pgStmts {
		if s == wantPG {
			matchedPG = true
		}
		if strings.Contains(s, "DROP FUNCTION") || strings.Contains(s, "DROP PROCEDURE") {
			t.Errorf("Postgres prune must use DROP ROUTINE (not DROP FUNCTION/PROCEDURE) inside a transaction, got: %s", s)
		}
	}
	if !matchedPG {
		t.Errorf("Postgres prune missing %q; got %v", wantPG, pgStmts)
	}

	// 5. SQLite execution deletes registry rows without issuing DROP PROCEDURE
	var sqliteStmts []string
	sqliteDB := openStubGormDB(t, "sqlite", func(query string, args []driver.NamedValue) stubQueryResult {
		q := strings.TrimSpace(query)
		sqliteStmts = append(sqliteStmts, q)
		if strings.HasPrefix(q, "SELECT") {
			return stubQueryResult{
				cols: []string{"base_name", "hash", "full_name", "dialect", "created_at"},
				rows: [][]driver.Value{
					{"transferfunds", "bbbb1111", "transferfunds_bbbb1111", "sqlite", tOld},
				},
			}
		}
		return stubQueryResult{}
	})
	if err := gormproc.PruneProcedures(sqliteDB, active...); err != nil {
		t.Fatalf("PruneProcedures(sqlite) failed: %v", err)
	}
	for _, s := range sqliteStmts {
		if strings.Contains(s, "DROP ") {
			t.Errorf("SQLite prune must not issue DROP DDL, got: %s", s)
		}
	}

	// 6. Unsafe SQL identifier in registry is rejected before DROP
	unsafeDB := openStubGormDB(t, "mysql", func(query string, args []driver.NamedValue) stubQueryResult {
		return stubQueryResult{
			cols: []string{"base_name", "hash", "full_name", "dialect", "created_at"},
			rows: [][]driver.Value{
				{"transferfunds", "bad", "bad; DROP TABLE users;--", "mysql", tOld},
			},
		}
	})
	if err := gormproc.PruneProcedures(unsafeDB, active...); err == nil {
		t.Errorf("expected error for unsafe SQL identifier in registry")
	}
}

func TestScanMultiRowAndScanMultiJSON(t *testing.T) {
	type multiUser struct {
		ID        int64          `gorm:"column:id"`
		FullName  string         `gorm:"column:full_name"`
		CreatedAt time.Time      `gorm:"column:created_at"`
		DeletedAt gorm.DeletedAt `gorm:"column:deleted_at"`
	}
	type multiAccount struct {
		AcctID  int64   `gorm:"column:acct_id"`
		Balance float64 `gorm:"column:balance"`
	}

	// 1. ScanMultiRow with Postgres Mode A _r0_ / _r1_ prefixed columns (Struct + Struct + Scalar)
	rowDB := openStubGormDB(t, "postgres", func(query string, args []driver.NamedValue) stubQueryResult {
		return stubQueryResult{
			cols: []string{"_r0_id", "_r0_full_name", "_r0_created_at", "_r0_deleted_at", "_r1_acct_id", "_r1_balance", "_r2"},
			rows: [][]driver.Value{{
				int64(7),
				"Alice",
				"2026-04-10 12:30:45.123",
				nil,
				int64(99),
				float64(1250.75),
				int64(3),
			}},
		}
	})
	var u multiUser
	var a multiAccount
	var count int64
	if err := gormproc.ScanMultiRow(rowDB.Raw("SELECT * FROM get_user_account_12345678(7)"), &u, &a, &count); err != nil {
		t.Fatalf("ScanMultiRow failed: %v", err)
	}
	if u.ID != 7 || u.FullName != "Alice" || u.CreatedAt.Year() != 2026 || u.DeletedAt.Valid {
		t.Errorf("unexpected multiUser from ScanMultiRow: %+v", u)
	}
	if a.AcctID != 99 || a.Balance != 1250.75 || count != 3 {
		t.Errorf("unexpected multiAccount/count from ScanMultiRow: a=%+v count=%d", a, count)
	}

	// 2. ScanMultiJSON with Postgres Mode B JSONB payload (including gorm:"column:...", snake_case, timestamps without timezone, DeletedAt, NullTime, slices + scalars + structs)
	type multiOrder struct {
		ID         uint         `gorm:"column:id"`
		OrderTotal float64      `json:"order_total"`
		FinishedAt time.Time    `gorm:"column:finished_at"`
		ShippedAt  sql.NullTime `gorm:"column:shipped_at"`
	}
	jsonPayload := `{
		"r0": [
			{"id": 1, "full_name": "Alice", "created_at": "2026-05-01T08:15:30.123456", "deleted_at": null},
			{"id": 2, "full_name": "Bob", "created_at": "2026-05-02 09:00:00", "deleted_at": "2026-05-03T10:00:00"}
		],
		"r1": [
			{"id": 100, "order_total": 49.95, "finished_at": "2026-05-01T12:00:00Z", "shipped_at": "2026-05-01 15:30:00"}
		],
		"r2": 149.95,
		"r3": ["vip", "early"]
	}`
	jsonDB := openStubGormDB(t, "postgres", func(query string, args []driver.NamedValue) stubQueryResult {
		return stubQueryResult{
			cols: []string{"payload"},
			rows: [][]driver.Value{{[]byte(jsonPayload)}},
		}
	})
	var users []multiUser
	var orders []multiOrder
	var grandTotal float64
	var tags []string
	if err := gormproc.ScanMultiJSON(jsonDB.Raw("SELECT get_dashboard_12345678(1)"), &users, &orders, &grandTotal, &tags); err != nil {
		t.Fatalf("ScanMultiJSON failed: %v", err)
	}
	if len(users) != 2 || users[0].FullName != "Alice" || users[0].DeletedAt.Valid || !users[1].DeletedAt.Valid {
		t.Errorf("unexpected users from ScanMultiJSON: %+v", users)
	}
	if len(orders) != 1 || orders[0].OrderTotal != 49.95 || !orders[0].ShippedAt.Valid || orders[0].FinishedAt.IsZero() {
		t.Errorf("unexpected orders from ScanMultiJSON: %+v", orders)
	}
	if grandTotal != 149.95 || !reflect.DeepEqual(tags, []string{"vip", "early"}) {
		t.Errorf("unexpected scalar/slice slots from ScanMultiJSON: total=%v tags=%v", grandTotal, tags)
	}
}

func TestCallInOutMySQLPinnedConnAndPostgres(t *testing.T) {
	// 1. MySQL: verify all 3 steps (SET @gp_io_*, CALL ..., SELECT @gp_io_*) execute on the EXACT SAME pinned *sql.Conn
	// without multiStatements, AND support result-set scanning + []byte / NULL session-variable outputs.
	type recordedStmt struct {
		connID int64
		query  string
		args   []driver.NamedValue
	}
	var mysqlLog []recordedStmt
	connector := &stubConnector{
		onConn: func(connID int64, query string, args []driver.NamedValue) stubQueryResult {
			q := strings.TrimSpace(query)
			mysqlLog = append(mysqlLog, recordedStmt{connID: connID, query: q, args: args})
			switch {
			case strings.HasPrefix(q, "CALL "):
				return stubQueryResult{
					cols: []string{"result"},
					rows: [][]driver.Value{{"PROCESSED"}},
				}
			case strings.HasPrefix(q, "SELECT @gp_io_0"):
				return stubQueryResult{
					cols: []string{"@gp_io_0", "@gp_io_1"},
					rows: [][]driver.Value{{[]byte("42"), []byte("updated-note")}},
				}
			default:
				return stubQueryResult{}
			}
		},
	}
	sqlDB := sql.OpenDB(connector)
	t.Cleanup(func() { _ = sqlDB.Close() })
	// Force multiple connections in pool capability to prove sqlDB.Conn(ctx) pins 1 single connID
	sqlDB.SetMaxOpenConns(8)
	myDB, err := gorm.Open(mysql.New(mysql.Config{Conn: sqlDB, SkipInitializeWithVersion: true}), &gorm.Config{})
	if err != nil {
		t.Fatalf("gorm.Open failed: %v", err)
	}

	counter := int64(10)
	note := "init"
	var statusResult string
	err = gormproc.CallInOut(
		myDB.WithContext(context.Background()),
		"billing.bumpcounter_12345678",
		[]any{int64(99), &counter, &note},
		[]int{1, 2},
		&statusResult,
	)
	if err != nil {
		t.Fatalf("CallInOut(mysql) failed: %v", err)
	}
	if counter != 42 || note != "updated-note" || statusResult != "PROCESSED" {
		t.Errorf("CallInOut(mysql) unexpected outputs: counter=%d note=%q status=%q", counter, note, statusResult)
	}
	if len(mysqlLog) != 4 {
		t.Fatalf("expected 4 separate single-statement SQL calls on MySQL, got %d: %+v", len(mysqlLog), mysqlLog)
	}
	pinnedID := mysqlLog[0].connID
	wantQueries := []string{
		"SET @gp_io_0 = ?",
		"SET @gp_io_1 = ?",
		"CALL billing.bumpcounter_12345678(?, @gp_io_0, @gp_io_1)",
		"SELECT @gp_io_0, @gp_io_1",
	}
	for i, wq := range wantQueries {
		if mysqlLog[i].connID != pinnedID {
			t.Errorf("step %d ran on conn %d, expected pinned conn %d", i, mysqlLog[i].connID, pinnedID)
		}
		if mysqlLog[i].query != wq {
			t.Errorf("step %d query = %q, want %q", i, mysqlLog[i].query, wq)
		}
		if strings.Contains(mysqlLog[i].query, ";") {
			t.Errorf("step %d must not use multiStatements ';': %q", i, mysqlLog[i].query)
		}
	}

	// 2. PostgreSQL void procedure: 1-RTT CALL scans updated INOUT columns directly
	var gotPGQuery string
	pgVoidDB := openStubGormDB(t, "postgres", func(query string, args []driver.NamedValue) stubQueryResult {
		gotPGQuery = strings.TrimSpace(query)
		return stubQueryResult{
			cols: []string{"p_counter", "p_note"},
			rows: [][]driver.Value{{int64(77), "pg-out"}},
		}
	})
	pgCounter := int64(5)
	pgNote := "start"
	if err := gormproc.CallInOut(pgVoidDB, "billing.voidinout_12345678", []any{int64(1), &pgCounter, &pgNote}, []int{1, 2}); err != nil {
		t.Fatalf("CallInOut(postgres void) failed: %v", err)
	}
	if gotPGQuery != "CALL billing.voidinout_12345678(?, ?, ?)" || pgCounter != 77 || pgNote != "pg-out" {
		t.Errorf("CallInOut(postgres void) got query=%q counter=%d note=%q", gotPGQuery, pgCounter, pgNote)
	}

	// 3. PostgreSQL value-returning function + INOUT: 1-RTT SELECT JSONB envelope decodes r0 and io0
	pgFnDB := openStubGormDB(t, "postgres", func(query string, args []driver.NamedValue) stubQueryResult {
		return stubQueryResult{
			cols: []string{"payload"},
			rows: [][]driver.Value{{[]byte(`{"r0": "OK", "io0": 555}`)}},
		}
	})
	fnCounter := int64(1)
	var fnRes string
	if err := gormproc.CallInOut(pgFnDB, "fninout_12345678", []any{int64(1), &fnCounter}, []int{1}, &fnRes); err != nil {
		t.Fatalf("CallInOut(postgres fn) failed: %v", err)
	}
	if fnRes != "OK" || fnCounter != 555 {
		t.Errorf("CallInOut(postgres fn) got res=%q counter=%d", fnRes, fnCounter)
	}
}

func TestCallInOutTransactionAndNilPointers(t *testing.T) {
	type recordedStmt struct {
		connID int64
		query  string
		args   []driver.NamedValue
	}

	// 1. MySQL CallInOut inside db.Transaction(...) both with PrepareStmt: false and PrepareStmt: true
	// must reuse the exact active *sql.Tx connection without opening a second out-of-transaction *sql.Conn.
	for _, prepareStmt := range []bool{false, true} {
		name := "MySQL_Transaction_Default"
		if prepareStmt {
			name = "MySQL_Transaction_PrepareStmt"
		}
		t.Run(name, func(t *testing.T) {
			var log []recordedStmt
			connector := &stubConnector{
				onConn: func(connID int64, query string, args []driver.NamedValue) stubQueryResult {
					q := strings.TrimSpace(query)
					log = append(log, recordedStmt{connID: connID, query: q, args: args})
					switch {
					case strings.HasPrefix(q, "CALL "):
						return stubQueryResult{
							cols: []string{"result"},
							rows: [][]driver.Value{{"TX_OK"}},
						}
					case strings.HasPrefix(q, "SELECT @gp_io_0"):
						return stubQueryResult{
							cols: []string{"@gp_io_0"},
							rows: [][]driver.Value{{[]byte("99")}},
						}
					default:
						return stubQueryResult{}
					}
				},
			}
			sqlDB := sql.OpenDB(connector)
			t.Cleanup(func() { _ = sqlDB.Close() })
			sqlDB.SetMaxOpenConns(8)

			myDB, err := gorm.Open(mysql.New(mysql.Config{Conn: sqlDB, SkipInitializeWithVersion: true}), &gorm.Config{
				PrepareStmt: prepareStmt,
			})
			if err != nil {
				t.Fatalf("gorm.Open(PrepareStmt=%v) failed: %v", prepareStmt, err)
			}

			counter := int64(7)
			var status string
			err = myDB.Transaction(func(tx *gorm.DB) error {
				if err := tx.Exec("SELECT 1").Error; err != nil {
					return err
				}
				return gormproc.CallInOut(tx, "billing.txbump_12345678", []any{int64(1), &counter}, []int{1}, &status)
			})
			if err != nil {
				t.Fatalf("Transaction+CallInOut(PrepareStmt=%v) failed: %v", prepareStmt, err)
			}
			if counter != 99 || status != "TX_OK" {
				t.Errorf("unexpected outputs: counter=%d status=%q", counter, status)
			}
			if gotConns := connector.nextConnID.Load(); gotConns != 1 {
				t.Errorf("expected CallInOut inside Transaction(PrepareStmt=%v) to reuse the single tx conn, but opened %d connections", prepareStmt, gotConns)
			}
			if len(log) != 4 {
				t.Fatalf("expected 4 SQL calls (SELECT 1 + SET + CALL + SELECT @gp_io_0), got %d: %+v", len(log), log)
			}
			txConnID := log[0].connID
			for i, entry := range log {
				if entry.connID != txConnID {
					t.Errorf("step %d (%q) ran on conn %d, want tx conn %d", i, entry.query, entry.connID, txConnID)
				}
			}
		})
	}

	// 2. Untyped nil and typed-nil (*int64)(nil) pointer arguments on MySQL and PostgreSQL
	t.Run("NilAndTypedNilPointerArgs_MySQL", func(t *testing.T) {
		var setArgs []any
		connector := &stubConnector{
			onConn: func(connID int64, query string, args []driver.NamedValue) stubQueryResult {
				q := strings.TrimSpace(query)
				if strings.HasPrefix(q, "SET @gp_io_") && len(args) == 1 {
					setArgs = append(setArgs, args[0].Value)
				}
				if strings.HasPrefix(q, "SELECT @gp_io_0") {
					return stubQueryResult{
						cols: []string{"@gp_io_0", "@gp_io_1", "@gp_io_2"},
						rows: [][]driver.Value{{[]byte("123"), []byte("ignored"), []byte("77")}},
					}
				}
				return stubQueryResult{}
			},
		}
		sqlDB := sql.OpenDB(connector)
		t.Cleanup(func() { _ = sqlDB.Close() })
		myDB, err := gorm.Open(mysql.New(mysql.Config{Conn: sqlDB, SkipInitializeWithVersion: true}), &gorm.Config{})
		if err != nil {
			t.Fatalf("gorm.Open failed: %v", err)
		}

		var nilInt *int64
		liveCounter := int64(5)
		err = gormproc.CallInOut(
			myDB,
			"nilinout_12345678",
			[]any{nilInt, nil, &liveCounter},
			[]int{0, 1, 2},
		)
		if err != nil {
			t.Fatalf("CallInOut(mysql nil ptrs) failed: %v", err)
		}
		if liveCounter != 77 {
			t.Errorf("expected liveCounter=77, got %d", liveCounter)
		}
		if len(setArgs) != 3 || setArgs[0] != nil || setArgs[1] != nil || setArgs[2] != int64(5) {
			t.Errorf("unexpected SET @gp_io_* args for nil/typed-nil inputs: %#v", setArgs)
		}
	})

	t.Run("NilAndTypedNilPointerArgs_Postgres", func(t *testing.T) {
		// Void CALL with typed-nil and untyped-nil INOUT args
		var voidArgs []driver.NamedValue
		pgVoidDB := openStubGormDB(t, "postgres", func(query string, args []driver.NamedValue) stubQueryResult {
			voidArgs = args
			return stubQueryResult{
				cols: []string{"p_a", "p_b", "p_c"},
				rows: [][]driver.Value{{int64(10), "ignored", int64(88)}},
			}
		})
		var nilInt *int64
		liveVal := int64(3)
		if err := gormproc.CallInOut(pgVoidDB, "pgnilvoid_12345678", []any{nilInt, nil, &liveVal}, []int{0, 1, 2}); err != nil {
			t.Fatalf("CallInOut(postgres void nil ptrs) failed: %v", err)
		}
		if liveVal != 88 {
			t.Errorf("expected liveVal=88, got %d", liveVal)
		}
		if len(voidArgs) != 3 || voidArgs[0].Value != nil || voidArgs[1].Value != nil || voidArgs[2].Value != int64(3) {
			t.Errorf("unexpected PG void CALL args for nil/typed-nil inputs: %#v", voidArgs)
		}

		// Value-returning JSONB function with typed-nil and untyped-nil INOUT args
		var fnArgs []driver.NamedValue
		pgFnDB := openStubGormDB(t, "postgres", func(query string, args []driver.NamedValue) stubQueryResult {
			fnArgs = args
			return stubQueryResult{
				cols: []string{"payload"},
				rows: [][]driver.Value{{[]byte(`{"r0": "DONE", "io0": 11, "io1": "skip", "io2": 222}`)}},
			}
		})
		var fnRes string
		liveFn := int64(9)
		if err := gormproc.CallInOut(pgFnDB, "pgnilfn_12345678", []any{nilInt, nil, &liveFn}, []int{0, 1, 2}, &fnRes); err != nil {
			t.Fatalf("CallInOut(postgres fn nil ptrs) failed: %v", err)
		}
		if fnRes != "DONE" || liveFn != 222 {
			t.Errorf("unexpected PG fn outputs: res=%q liveFn=%d", fnRes, liveFn)
		}
		if len(fnArgs) != 3 || fnArgs[0].Value != nil || fnArgs[1].Value != nil || fnArgs[2].Value != int64(9) {
			t.Errorf("unexpected PG fn SELECT args for nil/typed-nil inputs: %#v", fnArgs)
		}
	})
}
