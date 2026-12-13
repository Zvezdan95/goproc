package gormproc

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"gorm.io/gorm"
)

type pinnedSQLConn interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

type inoutCallRequest struct {
	procName       string
	args           []any
	inoutIndices   []int
	ioSlotByArgIdx map[int]int
	results        []any
}

func derefInputPointerArg(arg any) any {
	if arg == nil {
		return nil
	}
	rv := reflect.ValueOf(arg)
	if rv.Kind() != reflect.Ptr {
		return arg
	}
	if rv.IsNil() {
		return nil
	}
	return rv.Elem().Interface()
}

func makePointerOutputScanner(ptr any) any {
	if ptr == nil {
		var discard any
		return &discard
	}
	rv := reflect.ValueOf(ptr)
	if !rv.IsValid() || rv.Kind() != reflect.Ptr || rv.IsNil() {
		var discard any
		return &discard
	}
	return &flexFieldScanner{val: rv.Elem()}
}

func buildInOutSlotMap(args []any, inoutIndices []int) (map[int]int, error) {
	ioSlotByArgIdx := make(map[int]int, len(inoutIndices))
	for ioSeq, argIdx := range inoutIndices {
		if argIdx < 0 || argIdx >= len(args) {
			return nil, fmt.Errorf("gormproc: invalid INOUT parameter index %d (len=%d)", argIdx, len(args))
		}
		ioSlotByArgIdx[argIdx] = ioSeq
	}
	return ioSlotByArgIdx, nil
}

// CallInOut executes a stored procedure with top-level OUT/INOUT pointer parameters across MySQL and PostgreSQL.
// On MySQL, it pins a single *sql.Conn (or reuses an active transaction connection) and executes separate
// SET @gp_io_k = ?, CALL ..., and SELECT @gp_io_k statements so multiStatements=true is never required.
// On PostgreSQL, it executes CALL in 1 RTT for void procedures or SELECT JSONB envelope for value-returning procedures.
func CallInOut(tx *gorm.DB, procName string, args []any, inoutIndices []int, results ...any) error {
	if tx == nil {
		return errors.New("gormproc: db cannot be nil")
	}
	if tx.Error != nil {
		return tx.Error
	}
	if !isValidQualifiedSQLIdentifier(procName) {
		return fmt.Errorf("gormproc: unsafe SQL procedure identifier %q", procName)
	}

	ioSlotByArgIdx, err := buildInOutSlotMap(args, inoutIndices)
	if err != nil {
		return err
	}

	ctx := context.Background()
	if tx.Statement != nil && tx.Statement.Context != nil {
		ctx = tx.Statement.Context
	}

	dialect := ""
	if tx.Dialector != nil {
		dialect = tx.Dialector.Name()
	}
	strategy, err := newDialectStrategy(dialect)
	if err != nil {
		strategy = mysqlDialectStrategy{}
	}

	req := inoutCallRequest{
		procName:       procName,
		args:           args,
		inoutIndices:   inoutIndices,
		ioSlotByArgIdx: ioSlotByArgIdx,
		results:        results,
	}
	return strategy.callInOut(ctx, tx, req)
}

func callInOutPostgres(tx *gorm.DB, req inoutCallRequest) error {
	pgArgs := make([]any, len(req.args))
	qMarks := make([]string, len(req.args))
	for i, a := range req.args {
		qMarks[i] = "?"
		if _, isIO := req.ioSlotByArgIdx[i]; isIO {
			pgArgs[i] = derefInputPointerArg(a)
			continue
		}
		pgArgs[i] = a
	}

	if len(req.results) == 0 {
		return callInOutPostgresVoid(tx, qMarks, pgArgs, req)
	}
	return callInOutPostgresEnvelope(tx, qMarks, pgArgs, req)
}

func callInOutPostgresVoid(tx *gorm.DB, qMarks []string, pgArgs []any, req inoutCallRequest) error {
	callSQL := fmt.Sprintf("CALL %s(%s)", req.procName, strings.Join(qMarks, ", "))
	rows, err := tx.Raw(callSQL, pgArgs...).Rows()
	if err != nil {
		return err
	}
	defer rows.Close()

	if len(req.inoutIndices) == 0 || !rows.Next() {
		return rows.Err()
	}
	scanners := make([]any, len(req.inoutIndices))
	for k, argIdx := range req.inoutIndices {
		scanners[k] = makePointerOutputScanner(req.args[argIdx])
	}
	if err := rows.Scan(scanners...); err != nil {
		return err
	}
	return rows.Err()
}

func callInOutPostgresEnvelope(tx *gorm.DB, qMarks []string, pgArgs []any, req inoutCallRequest) error {
	selSQL := fmt.Sprintf("SELECT %s(%s)", req.procName, strings.Join(qMarks, ", "))
	rows, err := tx.Raw(selSQL, pgArgs...).Rows()
	if err != nil {
		return err
	}
	defer rows.Close()

	if !rows.Next() {
		return rows.Err()
	}
	var rawPayload any
	if err := rows.Scan(&rawPayload); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}

	payloadBytes, err := extractRawJSONBytes(rawPayload)
	if err != nil || len(payloadBytes) == 0 {
		return err
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(payloadBytes, &envelope); err != nil {
		return fmt.Errorf("gormproc: failed to unmarshal INOUT JSON payload: %w", err)
	}
	return decodeInOutEnvelope(envelope, req)
}

func decodeInOutEnvelope(envelope map[string]json.RawMessage, req inoutCallRequest) error {
	for i, resPtr := range req.results {
		rv := reflect.ValueOf(resPtr)
		if !rv.IsValid() || rv.Kind() != reflect.Ptr || rv.IsNil() {
			return fmt.Errorf("gormproc: CallInOut result %d must be a non-nil pointer", i)
		}
		rawSlot, ok := envelope[fmt.Sprintf("r%d", i)]
		if !ok {
			continue
		}
		if err := decodeMultiJSONValue(rawSlot, rv.Elem()); err != nil {
			return err
		}
	}
	for k, argIdx := range req.inoutIndices {
		ptr := req.args[argIdx]
		if ptr == nil {
			continue
		}
		rv := reflect.ValueOf(ptr)
		if !rv.IsValid() || rv.Kind() != reflect.Ptr || rv.IsNil() {
			continue
		}
		rawIO, ok := envelope[fmt.Sprintf("io%d", k)]
		if !ok {
			continue
		}
		if err := decodeMultiJSONValue(rawIO, rv.Elem()); err != nil {
			return err
		}
	}
	return nil
}

func unwrapConnPool(tx *gorm.DB) pinnedSQLConn {
	if tx.Statement == nil || tx.Statement.ConnPool == nil {
		return nil
	}
	cp := tx.Statement.ConnPool
	for cp != nil {
		switch w := cp.(type) {
		case *gorm.PreparedStmtDB:
			if w == nil {
				return nil
			}
			cp = w.ConnPool
		case *gorm.PreparedStmtTX:
			if w == nil {
				return nil
			}
			cp = w.Tx
		case *sql.Tx:
			return w
		case *sql.Conn:
			return w
		default:
			return nil
		}
	}
	return nil
}

func acquirePinnedConn(ctx context.Context, tx *gorm.DB) (pinnedSQLConn, func(), error) {
	if existing := unwrapConnPool(tx); existing != nil {
		return existing, nil, nil
	}
	sqlDB, err := tx.DB()
	if err != nil {
		return nil, nil, fmt.Errorf("gormproc: failed to obtain *sql.DB for INOUT call: %w", err)
	}
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("gormproc: failed to pin *sql.Conn for INOUT call: %w", err)
	}
	return conn, func() { _ = conn.Close() }, nil
}

func callInOutMySQL(ctx context.Context, tx *gorm.DB, req inoutCallRequest) error {
	pinned, closeFn, err := acquirePinnedConn(ctx, tx)
	if err != nil {
		return err
	}
	if closeFn != nil {
		defer closeFn()
	}
	return execMySQLInOutOnRunner(ctx, pinned, req)
}

func execMySQLInOutOnRunner(ctx context.Context, runner pinnedSQLConn, req inoutCallRequest) error {
	if err := setMySQLInOutVars(ctx, runner, req); err != nil {
		return err
	}
	if err := invokeMySQLInOutCall(ctx, runner, req); err != nil {
		return err
	}
	return readMySQLInOutVars(ctx, runner, req)
}

func setMySQLInOutVars(ctx context.Context, runner pinnedSQLConn, req inoutCallRequest) error {
	for k, argIdx := range req.inoutIndices {
		setSQL := fmt.Sprintf("SET @gp_io_%d = ?", k)
		if _, err := runner.ExecContext(ctx, setSQL, derefInputPointerArg(req.args[argIdx])); err != nil {
			return fmt.Errorf("gormproc: failed to set session var @gp_io_%d: %w", k, err)
		}
	}
	return nil
}

func invokeMySQLInOutCall(ctx context.Context, runner pinnedSQLConn, req inoutCallRequest) error {
	placeholders := make([]string, len(req.args))
	var bindArgs []any
	for i, a := range req.args {
		if ioSeq, isIO := req.ioSlotByArgIdx[i]; isIO {
			placeholders[i] = fmt.Sprintf("@gp_io_%d", ioSeq)
			continue
		}
		placeholders[i] = "?"
		bindArgs = append(bindArgs, a)
	}

	callSQL := fmt.Sprintf("CALL %s(%s)", req.procName, strings.Join(placeholders, ", "))
	if len(req.results) == 0 {
		_, err := runner.ExecContext(ctx, callSQL, bindArgs...)
		return err
	}

	rows, err := runner.QueryContext(ctx, callSQL, bindArgs...)
	if err != nil {
		return err
	}
	scanErr := scanMultiResultSets(rows, req.results)
	if closeErr := rows.Close(); scanErr == nil && closeErr != nil {
		return closeErr
	}
	return scanErr
}

func scanMultiResultSets(rows *sql.Rows, results []any) error {
	if err := ScanRows(rows, results[0]); err != nil {
		return err
	}
	for j := 1; j < len(results); j++ {
		if !rows.NextResultSet() {
			continue
		}
		if err := ScanRows(rows, results[j]); err != nil {
			return err
		}
	}
	return nil
}

func readMySQLInOutVars(ctx context.Context, runner pinnedSQLConn, req inoutCallRequest) error {
	if len(req.inoutIndices) == 0 {
		return nil
	}
	varNames := make([]string, len(req.inoutIndices))
	scanners := make([]any, len(req.inoutIndices))
	for k, argIdx := range req.inoutIndices {
		varNames[k] = fmt.Sprintf("@gp_io_%d", k)
		scanners[k] = makePointerOutputScanner(req.args[argIdx])
	}

	outRows, err := runner.QueryContext(ctx, "SELECT "+strings.Join(varNames, ", "))
	if err != nil {
		return fmt.Errorf("gormproc: failed to read INOUT session vars: %w", err)
	}
	defer outRows.Close()

	if outRows.Next() {
		if err := outRows.Scan(scanners...); err != nil {
			return err
		}
	}
	return outRows.Err()
}
