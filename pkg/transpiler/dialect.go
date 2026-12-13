package transpiler

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"strings"
)

// sqlDialect encapsulates dialect-specific SQL formatting and type rules for
// MySQL and PostgreSQL transpilation.
type sqlDialect interface {
	name() string
	nowExpr() string
	boolLit(v bool) string
	zeroLiteral(zeroVal string) string
	lenExpr(arg string) string
	formatConcat(format string, args []string) string
	limitOffsetClause(hasLimit bool, limitExpr, offsetExpr string) string
	normalizeSQL(raw string) string
	typeForGoType(t types.Type, fieldName string) string
	defaultTextType() string
	defaultJSONType() string
	defaultTimestampType() string
	gormModelTimestampType() string
	sumAvgSQLType() string
	prepareRawSQL(rawSQL string, isMultiline bool, applyArgs func(string) string) string
	countDistinctExpr(expr string) string
	emptyInsertSQL(tableName string, doNothing bool) string
	insertPrefix(doNothing bool) string
	autoPKDefaultExpr() string
	excludedColRef(col string) string
	onConflictDoNothingSQL(baseSQL string, oc parsedOnConflict) string
	onConflictFallbackDoNothingSQL(baseSQL, tableName string, cols []string, rowTuples []string) string
	onConflictUpdateSQL(baseSQL string, oc parsedOnConflict, cols []string, modelStruct *localStructInfo, updatePairs []string) string
}

var (
	mysqlDialectSingleton    sqlDialect = mysqlDialect{}
	postgresDialectSingleton sqlDialect = postgresDialect{}
)

func newSQLDialect(name string) sqlDialect {
	if strings.EqualFold(name, "postgres") {
		return postgresDialectSingleton
	}
	return mysqlDialectSingleton
}

type mysqlDialect struct{}

func (mysqlDialect) name() string                   { return "mysql" }
func (mysqlDialect) nowExpr() string                { return "NOW(3)" }
func (mysqlDialect) defaultTextType() string        { return "VARCHAR(255)" }
func (mysqlDialect) defaultJSONType() string        { return "JSON" }
func (mysqlDialect) defaultTimestampType() string   { return "DATETIME(3)" }
func (mysqlDialect) gormModelTimestampType() string { return "DATETIME" }
func (mysqlDialect) sumAvgSQLType() string          { return "DOUBLE" }
func (mysqlDialect) lenExpr(arg string) string      { return "CHAR_LENGTH(" + arg + ")" }

func (mysqlDialect) prepareRawSQL(rawSQL string, isMultiline bool, applyArgs func(string) string) string {
	query := normalizeQueryForMySQL(rawSQL)
	if isMultiline {
		query = dedentSQL(query)
	}
	return strings.TrimSpace(applyArgs(query))
}

func (mysqlDialect) boolLit(v bool) string {
	if v {
		return "1"
	}
	return "0"
}

func (mysqlDialect) zeroLiteral(zeroVal string) string {
	if zeroVal == "FALSE" {
		return "0"
	}
	return zeroVal
}

func (mysqlDialect) formatConcat(format string, args []string) string {
	return formatToConcat(format, args)
}

func (mysqlDialect) limitOffsetClause(hasLimit bool, limitExpr, offsetExpr string) string {
	var sb strings.Builder
	if hasLimit && limitExpr != "" {
		sb.WriteString(" LIMIT ")
		sb.WriteString(limitExpr)
	} else if offsetExpr != "" {
		sb.WriteString(" LIMIT 18446744073709551615")
	}
	if offsetExpr != "" {
		sb.WriteString(" OFFSET ")
		sb.WriteString(offsetExpr)
	}
	return sb.String()
}

func (mysqlDialect) normalizeSQL(raw string) string {
	return normalizeQueryForMySQL(raw)
}

func (mysqlDialect) typeForGoType(t types.Type, fieldName string) string {
	return goTypeToMySQLSQL(t, fieldName)
}

func (mysqlDialect) countDistinctExpr(expr string) string {
	return fmt.Sprintf("COUNT(DISTINCT %s)", expr)
}

func (mysqlDialect) emptyInsertSQL(tableName string, doNothing bool) string {
	if doNothing {
		return fmt.Sprintf("INSERT IGNORE INTO %s () VALUES ()", tableName)
	}
	return fmt.Sprintf("INSERT INTO %s () VALUES ()", tableName)
}

func (mysqlDialect) insertPrefix(doNothing bool) string {
	if doNothing {
		return "INSERT IGNORE INTO"
	}
	return "INSERT INTO"
}

func (mysqlDialect) autoPKDefaultExpr() string { return "NULL" }

func (mysqlDialect) excludedColRef(col string) string {
	return fmt.Sprintf("%s = VALUES(%s)", col, col)
}

func (mysqlDialect) onConflictDoNothingSQL(baseSQL string, _ parsedOnConflict) string {
	return baseSQL
}

func (mysqlDialect) onConflictFallbackDoNothingSQL(_ string, tableName string, cols []string, rowTuples []string) string {
	return fmt.Sprintf("INSERT IGNORE INTO %s (%s) VALUES %s", tableName, strings.Join(cols, ", "), strings.Join(rowTuples, ", "))
}

func (mysqlDialect) onConflictUpdateSQL(baseSQL string, _ parsedOnConflict, _ []string, _ *localStructInfo, updatePairs []string) string {
	return fmt.Sprintf("%s ON DUPLICATE KEY UPDATE %s", baseSQL, strings.Join(updatePairs, ", "))
}

type postgresDialect struct{}

func (postgresDialect) name() string                   { return "postgres" }
func (postgresDialect) nowExpr() string                { return "NOW()" }
func (postgresDialect) defaultTextType() string        { return "TEXT" }
func (postgresDialect) defaultJSONType() string        { return "JSONB" }
func (postgresDialect) defaultTimestampType() string   { return "TIMESTAMPTZ" }
func (postgresDialect) gormModelTimestampType() string { return "TIMESTAMP" }
func (postgresDialect) sumAvgSQLType() string          { return "NUMERIC" }
func (postgresDialect) lenExpr(arg string) string      { return "LENGTH(" + arg + ")" }

func (postgresDialect) prepareRawSQL(rawSQL string, isMultiline bool, applyArgs func(string) string) string {
	query := applyArgs(rawSQL)
	query = normalizeQueryForPostgres(query)
	if isMultiline {
		query = dedentSQL(query)
	}
	return strings.TrimSpace(query)
}

func (postgresDialect) boolLit(v bool) string {
	if v {
		return "TRUE"
	}
	return "FALSE"
}

func (postgresDialect) zeroLiteral(zeroVal string) string {
	return zeroVal
}

func (postgresDialect) formatConcat(format string, args []string) string {
	return formatToConcat(format, args, "postgres")
}

func (postgresDialect) limitOffsetClause(hasLimit bool, limitExpr, offsetExpr string) string {
	var sb strings.Builder
	if hasLimit && limitExpr != "" {
		sb.WriteString(" LIMIT ")
		sb.WriteString(limitExpr)
	}
	if offsetExpr != "" {
		sb.WriteString(" OFFSET ")
		sb.WriteString(offsetExpr)
	}
	return sb.String()
}

func (postgresDialect) normalizeSQL(raw string) string {
	return normalizeQueryForPostgres(raw)
}

func (postgresDialect) typeForGoType(t types.Type, _ string) string {
	return goTypeToPostgresSQL(t)
}

func (postgresDialect) countDistinctExpr(expr string) string {
	if len(splitTopLevelArgs(expr)) > 1 {
		return fmt.Sprintf("COUNT(DISTINCT (%s))", expr)
	}
	return fmt.Sprintf("COUNT(DISTINCT %s)", expr)
}

func (postgresDialect) emptyInsertSQL(tableName string, doNothing bool) string {
	sqlStr := fmt.Sprintf("INSERT INTO %s DEFAULT VALUES", tableName)
	if doNothing {
		sqlStr += " ON CONFLICT DO NOTHING"
	}
	return sqlStr
}

func (postgresDialect) insertPrefix(_ bool) string {
	return "INSERT INTO"
}

func (postgresDialect) autoPKDefaultExpr() string { return "DEFAULT" }

func (postgresDialect) excludedColRef(col string) string {
	return fmt.Sprintf("%s = EXCLUDED.%s", col, col)
}

func (postgresDialect) onConflictDoNothingSQL(baseSQL string, oc parsedOnConflict) string {
	if oc.OnConstraint != "" {
		return fmt.Sprintf("%s ON CONFLICT ON CONSTRAINT %s DO NOTHING", baseSQL, oc.OnConstraint)
	}
	if len(oc.Columns) > 0 {
		return fmt.Sprintf("%s ON CONFLICT (%s) DO NOTHING", baseSQL, strings.Join(oc.Columns, ", "))
	}
	return baseSQL + " ON CONFLICT DO NOTHING"
}

func (postgresDialect) onConflictFallbackDoNothingSQL(baseSQL, _ string, _ []string, _ []string) string {
	return baseSQL + " ON CONFLICT DO NOTHING"
}

func (postgresDialect) onConflictUpdateSQL(baseSQL string, oc parsedOnConflict, cols []string, modelStruct *localStructInfo, updatePairs []string) string {
	conflictTarget := resolvePostgresConflictTarget(oc, cols, modelStruct)
	if conflictTarget != "" {
		return fmt.Sprintf("%s ON CONFLICT %s DO UPDATE SET %s", baseSQL, conflictTarget, strings.Join(updatePairs, ", "))
	}
	return fmt.Sprintf("%s ON CONFLICT DO UPDATE SET %s", baseSQL, strings.Join(updatePairs, ", "))
}

func resolvePostgresConflictTarget(oc parsedOnConflict, cols []string, modelStruct *localStructInfo) string {
	if oc.OnConstraint != "" {
		return "ON CONSTRAINT " + oc.OnConstraint
	}
	if len(oc.Columns) > 0 {
		return "(" + strings.Join(oc.Columns, ", ") + ")"
	}
	if modelStruct != nil {
		if pkCol, _ := primaryKeyColumn(modelStruct, false); pkCol != "" {
			return "(" + pkCol + ")"
		}
	}
	if len(cols) > 0 {
		return "(" + cols[0] + ")"
	}
	return ""
}

var implicitLocalVarNames = map[string]bool{
	"i": true, "m_i": true, "m_i2": true, "val": true,
	"absAmt": true, "fee": true, "mappedType": true, "amtNeg": true,
	"extAmount1": true, "extAmount2": true,
}

func resolveIdentSQL(name string, localVarMap, paramMap map[string]bool, d sqlDialect) string {
	switch name {
	case "nil", "err":
		return "NULL"
	case "true":
		return d.boolLit(true)
	case "false":
		return d.boolLit(false)
	case "_":
		return "''"
	}
	if localVarMap[name] {
		return "v_" + name
	}
	if paramMap[name] {
		return "p_" + name
	}
	if strings.HasPrefix(name, "cConst_") || strings.HasPrefix(name, "eError_") {
		return name
	}
	if implicitLocalVarNames[name] || strings.HasPrefix(name, "p_ext") {
		return "v_" + name
	}
	if strings.HasPrefix(name, "i_") || strings.HasPrefix(name, "io_") {
		return "p_" + name
	}
	return "v_" + name
}

func formatBinarySQL(tok token.Token, x, y string) string {
	op := tok.String()
	switch op {
	case "==":
		op = "="
	case "&&":
		op = "AND"
	case "||":
		op = "OR"
	}
	if y == "NULL" {
		if op == "=" {
			return x + " IS NULL"
		}
		if op == "!=" {
			return x + " IS NOT NULL"
		}
	}
	if x == "NULL" {
		if op == "=" {
			return y + " IS NULL"
		}
		if op == "!=" {
			return y + " IS NOT NULL"
		}
	}
	return x + " " + op + " " + y
}

func extractNonCtxArgs(exprs []ast.Expr, extract func(ast.Expr) string) []string {
	args := make([]string, 0, len(exprs))
	for _, arg := range exprs {
		if id, ok := arg.(*ast.Ident); ok && id.Name == "ctx" {
			continue
		}
		args = append(args, extract(arg))
	}
	return args
}

func isTrailingTxReturn(st ast.Stmt) bool {
	ret, ok := st.(*ast.ReturnStmt)
	if !ok {
		return false
	}
	if len(ret.Results) == 0 {
		return true
	}
	if len(ret.Results) == 1 {
		id, ok := ret.Results[0].(*ast.Ident)
		return ok && (id.Name == "nil" || id.Name == "err")
	}
	return false
}

func extractProcDocSQLComments(fn *ast.FuncDecl) string {
	if fn == nil || fn.Doc == nil {
		return ""
	}
	docLines := make([]string, 0, len(fn.Doc.List))
	for _, c := range fn.Doc.List {
		docLines = append(docLines, c.Text)
	}
	return formatSQLCommentLines(strings.Join(docLines, "\n"))
}

func collectTopLevelVarInits(body *ast.BlockStmt) map[string]bool {
	inited := make(map[string]bool)
	if body == nil {
		return inited
	}
	for _, topStmt := range body.List {
		ds, ok := topStmt.(*ast.DeclStmt)
		if !ok {
			continue
		}
		gen, ok := ds.Decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for _, n := range vs.Names {
				inited[n.Name] = true
			}
		}
	}
	return inited
}
