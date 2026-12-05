package transpiler

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"reflect"
	"strings"

	"github.com/Zvezdan95/goproc/pkg/parser"
)

type loopContext struct {
	label   string
	postSQL string
}

type returnColSpec struct {
	name    string
	sqlType string
}

func hasLoopBranchStmt(block *ast.BlockStmt) bool {
	if block == nil {
		return false
	}
	found := false
	var walk func(n ast.Node, inSwitch bool)
	walk = func(n ast.Node, inSwitch bool) {
		if found || n == nil {
			return
		}
		switch st := n.(type) {
		case *ast.ForStmt, *ast.FuncLit:
			// Nested loops handle their own unlabeled continue/break
			return
		case *ast.SwitchStmt:
			for _, sub := range st.Body.List {
				walk(sub, true)
			}
			return
		case *ast.BranchStmt:
			if st.Tok == token.CONTINUE {
				found = true
				return
			}
			if st.Tok == token.BREAK && (!inSwitch || st.Label != nil) {
				found = true
				return
			}
		}
		ast.Inspect(n, func(child ast.Node) bool {
			if child == n || child == nil || found {
				return !found
			}
			switch child.(type) {
			case *ast.ForStmt, *ast.FuncLit:
				return false
			case *ast.SwitchStmt:
				walk(child, true)
				return false
			case *ast.BranchStmt:
				walk(child, inSwitch)
				return false
			}
			return true
		})
	}
	walk(block, false)
	return found
}

func resolveSQLParamType(fieldType ast.Expr, dialect string) string {
	isPg := dialect == "postgres"
	defaultFloat := "DOUBLE"
	defaultInt := "INT"
	defaultStr := "TEXT"
	if isPg {
		defaultFloat = "NUMERIC"
		defaultInt = "INTEGER"
	}

	if star, ok := fieldType.(*ast.StarExpr); ok {
		fieldType = star.X
	}

	if sel, ok := fieldType.(*ast.SelectorExpr); ok {
		switch sel.Sel.Name {
		case "JSON":
			if isPg {
				return "TEXT"
			}
			return "JSON"
		case "Decimal":
			if isPg {
				return "NUMERIC"
			}
			return "DECIMAL(65,18)"
		case "Time", "DeletedAt", "NullTime":
			if isPg {
				return "TIMESTAMP"
			}
			return "DATETIME"
		case "NullString":
			return "TEXT"
		case "NullInt64", "NullInt32":
			return "BIGINT"
		case "NullInt16":
			return "SMALLINT"
		case "NullFloat64":
			return defaultFloat
		case "NullBool":
			return "BOOLEAN"
		}
	}

	if id, ok := fieldType.(*ast.Ident); ok {
		switch id.Name {
		case "int64", "uint64", "uint32", "uint":
			return "BIGINT"
		case "int", "int32":
			return defaultInt
		case "int16", "uint16":
			return "SMALLINT"
		case "int8", "uint8", "byte":
			if isPg {
				return "SMALLINT"
			}
			return "TINYINT"
		case "float64", "float32":
			return defaultFloat
		case "bool":
			return "BOOLEAN"
		case "string":
			return defaultStr
		}
	}

	return defaultFloat
}

func resolveSQLVarType(typeNode ast.Expr, valExpr ast.Expr, varName string, dialect string, knownTypes ...map[string]string) string {
	isPg := dialect == "postgres"
	if star, ok := typeNode.(*ast.StarExpr); ok {
		typeNode = star.X
	}

	if sel, ok := typeNode.(*ast.SelectorExpr); ok {
		switch sel.Sel.Name {
		case "JSON":
			if isPg {
				return "TEXT"
			}
			return "JSON"
		case "Decimal":
			if isPg {
				return "NUMERIC"
			}
			return "DECIMAL(65,18)"
		case "Time", "DeletedAt", "NullTime":
			if isPg {
				return "TIMESTAMP"
			}
			return "DATETIME"
		case "NullString":
			return "TEXT"
		case "NullInt64", "NullInt32":
			return "BIGINT"
		case "NullInt16":
			return "SMALLINT"
		case "NullFloat64":
			if isPg {
				return "NUMERIC"
			}
			return "DOUBLE"
		case "NullBool":
			return "BOOLEAN"
		}
	}

	if id, ok := typeNode.(*ast.Ident); ok {
		switch id.Name {
		case "int64", "uint64", "uint32", "uint":
			return "BIGINT"
		case "int", "int32":
			if isPg {
				return "INTEGER"
			}
			return "INT"
		case "int16", "uint16":
			return "SMALLINT"
		case "int8", "uint8", "byte":
			if isPg {
				return "SMALLINT"
			}
			return "TINYINT"
		case "float64", "float32":
			if isPg {
				return "NUMERIC"
			}
			return "DOUBLE"
		case "bool":
			return "BOOLEAN"
		case "string":
			return "TEXT"
		}
	}

	return inferTypeFromExpr(valExpr, varName, dialect, knownTypes...)
}

func resolveSQLVarTypeWithProc(proc *parser.Procedure, typeNode ast.Expr, valExpr ast.Expr, varName string, dialect string, knownTypes map[string]string) (string, bool) {
	_, isPtr := typeNode.(*ast.StarExpr)
	if typeNode != nil {
		if call, ok := valExpr.(*ast.CallExpr); ok && proc != nil {
			if retAST := proc.ResolveCallReturnType(call); retAST != nil {
				if _, retIsPtr := retAST.(*ast.StarExpr); retIsPtr {
					isPtr = true
				}
				inner := retAST
				if st, ok := inner.(*ast.StarExpr); ok {
					inner = st.X
				}
				if sel, ok := inner.(*ast.SelectorExpr); ok && (sel.Sel.Name == "JSON" || sel.Sel.Name == "Decimal") {
					return resolveSQLParamType(retAST, dialect), isPtr
				}
			}
		}
		return resolveSQLVarType(typeNode, valExpr, varName, dialect, knownTypes), isPtr
	}
	if call, ok := valExpr.(*ast.CallExpr); ok && proc != nil {
		if retAST := proc.ResolveCallReturnType(call); retAST != nil {
			_, retIsPtr := retAST.(*ast.StarExpr)
			return resolveSQLParamType(retAST, dialect), retIsPtr
		}
	}
	if t := inferConcreteTypeFromExpr(valExpr, dialect, knownTypes); t != "" {
		if proc != nil && proc.InlinedVarTypes != nil {
			if goT, ok := proc.InlinedVarTypes[varName]; ok {
				_, isPtr = goT.(*types.Pointer)
			}
		}
		return t, isPtr
	}
	if proc != nil && proc.InlinedVarTypes != nil {
		if goT, ok := proc.InlinedVarTypes[varName]; ok && goT != nil {
			_, isPtr = goT.(*types.Pointer)
			if dialect == "postgres" {
				return goTypeToPostgresSQL(goT), isPtr
			}
			return goTypeToMySQLSQL(goT, varName), isPtr
		}
	}
	return inferTypeFromExpr(valExpr, varName, dialect, knownTypes), isPtr
}

func goTypeToPostgresSQL(t types.Type) string {
	if t == nil {
		return "TEXT"
	}
	if ptr, ok := t.(*types.Pointer); ok {
		t = ptr.Elem()
	}
	if named, ok := t.(*types.Named); ok && named != nil && named.Obj() != nil && named.Obj().Pkg() != nil {
		pkgPath := named.Obj().Pkg().Path()
		name := named.Obj().Name()
		if (pkgPath == "time" && name == "Time") ||
			(pkgPath == "gorm.io/gorm" && name == "DeletedAt") ||
			(pkgPath == "database/sql" && name == "NullTime") {
			return "TIMESTAMP"
		}
		if pkgPath == "database/sql" {
			switch name {
			case "NullString":
				return "TEXT"
			case "NullInt64", "NullInt32":
				return "BIGINT"
			case "NullInt16":
				return "SMALLINT"
			case "NullFloat64":
				return "NUMERIC"
			case "NullBool":
				return "BOOLEAN"
			}
		}
	}
	if basic, ok := t.Underlying().(*types.Basic); ok {
		switch basic.Kind() {
		case types.Bool:
			return "BOOLEAN"
		case types.Int, types.Int32:
			return "INTEGER"
		case types.Int8, types.Int16, types.Uint8, types.Uint16:
			return "SMALLINT"
		case types.Int64, types.Uint, types.Uint32, types.Uint64:
			return "BIGINT"
		case types.Float32, types.Float64:
			return "NUMERIC"
		case types.String:
			return "TEXT"
		}
	}
	return "TEXT"
}

func unwrapReturnElementType(t types.Type) types.Type {
	for t != nil {
		if ptr, ok := t.(*types.Pointer); ok {
			t = ptr.Elem()
			continue
		}
		if sl, ok := t.(*types.Slice); ok {
			t = sl.Elem()
			continue
		}
		break
	}
	return t
}

func goTypeToMySQLSQL(t types.Type, fieldName string) string {
	if t == nil {
		return "TEXT"
	}
	if ptr, ok := t.(*types.Pointer); ok {
		t = ptr.Elem()
	}
	if named, ok := t.(*types.Named); ok && named != nil && named.Obj() != nil && named.Obj().Pkg() != nil {
		pkgPath := named.Obj().Pkg().Path()
		name := named.Obj().Name()
		if (pkgPath == "time" && name == "Time") ||
			(pkgPath == "gorm.io/gorm" && name == "DeletedAt") ||
			(pkgPath == "database/sql" && name == "NullTime") {
			return "DATETIME"
		}
		if pkgPath == "database/sql" {
			switch name {
			case "NullString":
				return "TEXT"
			case "NullInt64", "NullInt32":
				return "BIGINT"
			case "NullInt16":
				return "SMALLINT"
			case "NullFloat64":
				return "DOUBLE"
			case "NullBool":
				return "BOOLEAN"
			}
		}
	}
	if basic, ok := t.Underlying().(*types.Basic); ok {
		switch basic.Kind() {
		case types.Bool:
			return "BOOLEAN"
		case types.Int, types.Int32:
			return "INT"
		case types.Int8, types.Uint8:
			return "TINYINT"
		case types.Int16, types.Uint16:
			return "SMALLINT"
		case types.Int64, types.Uint, types.Uint32, types.Uint64:
			return "BIGINT"
		case types.Float32, types.Float64:
			return "DOUBLE"
		case types.String:
			lower := strings.ToLower(fieldName)
			if strings.Contains(lower, "error") || strings.Contains(lower, "warning") || strings.Contains(lower, "json") || strings.Contains(lower, "data") || strings.Contains(lower, "payload") {
				return "JSON"
			}
			return "TEXT"
		}
	}
	return "TEXT"
}

func extractPostgresReturnColumns(proc *parser.Procedure, resFields []string, resVarTypes map[string]string) []returnColSpec {
	// 1. If we have full go/types signature on proc, extract exact struct columns or scalar return
	if proc.Type != nil && proc.Type.Results() != nil {
		res := proc.Type.Results()
		for i := 0; i < res.Len(); i++ {
			rt := res.At(i).Type()
			if rt.String() == "error" {
				continue
			}
			unwrapped := unwrapReturnElementType(rt)
			if st, ok := unwrapped.Underlying().(*types.Struct); ok {
				var cols []returnColSpec
				fieldTypeByName := make(map[string]string)
				var collectCols func(s *types.Struct)
				collectCols = func(s *types.Struct) {
					for fIdx := 0; fIdx < s.NumFields(); fIdx++ {
						f := s.Field(fIdx)
						if !f.Exported() {
							continue
						}
						tag := reflect.StructTag(s.Tag(fIdx)).Get("gorm")
						if strings.TrimSpace(tag) == "-" {
							continue
						}
						if f.Embedded() {
							ft := f.Type()
							if ptr, ok := ft.(*types.Pointer); ok {
								ft = ptr.Elem()
							}
							if embSt, ok := ft.Underlying().(*types.Struct); ok && !isExcludedNonModelStruct(ft) {
								collectCols(embSt)
								continue
							}
						}
						// Skip non-scalar association struct / slice-of-struct fields
						if isAssociationFieldType(f.Type()) {
							continue
						}
						colName := f.Name()
						for _, part := range strings.Split(tag, ";") {
							p := strings.TrimSpace(part)
							if strings.HasPrefix(strings.ToLower(p), "column:") {
								colName = strings.TrimSpace(p[len("column:"):])
							}
						}
						pgTyp := goTypeToPostgresSQL(f.Type())
						fieldTypeByName[f.Name()] = pgTyp
						cols = append(cols, returnColSpec{
							name:    colName,
							sqlType: pgTyp,
						})
					}
				}
				collectCols(st)
				if len(resFields) > 0 && len(resFields) == len(cols) {
					// Match exact projected alias names from SELECT v_X AS X
					var aligned []returnColSpec
					for _, rf := range resFields {
						stType := fieldTypeByName[rf]
						if stType == "" {
							stType = "TEXT"
						}
						aligned = append(aligned, returnColSpec{name: rf, sqlType: stType})
					}
					return aligned
				}
				return cols
			}
			if _, ok := unwrapped.Underlying().(*types.Basic); ok {
				return []returnColSpec{{
					name:    "result",
					sqlType: goTypeToPostgresSQL(unwrapped),
				}}
			}
		}
	}

	// 2. Fallback for raw AST unit tests without go/types
	if len(resFields) > 0 {
		var cols []returnColSpec
		for _, f := range resFields {
			t := resVarTypes[f]
			if t == "" {
				t = "TEXT"
			}
			cols = append(cols, returnColSpec{name: f, sqlType: t})
		}
		return cols
	}

	return nil
}

// extractReturnStructFieldTypes maps Go struct field names of a procedure's return struct
// to their exact SQL column types for the given dialect ("postgres" or "mysql").
func extractReturnStructFieldTypes(proc *parser.Procedure, dialect ...string) map[string]string {
	res := make(map[string]string)
	if proc == nil {
		return res
	}
	isMySQL := len(dialect) > 0 && dialect[0] == "mysql"

	// Also check AST struct declaration in proc.File for gormproc.JSON / gormproc.Decimal aliases!
	astFieldTypes := extractASTReturnStructFieldTypes(proc, isMySQL)

	if proc.Type != nil && proc.Type.Results() != nil {
		results := proc.Type.Results()
		for i := 0; i < results.Len(); i++ {
			t := results.At(i).Type()
			if t.String() == "error" {
				continue
			}
			unwrapped := unwrapReturnElementType(t)
			if st, ok := unwrapped.Underlying().(*types.Struct); ok {
				for fIdx := 0; fIdx < st.NumFields(); fIdx++ {
					f := st.Field(fIdx)
					if astTyp, ok := astFieldTypes[f.Name()]; ok {
						res[f.Name()] = astTyp
						continue
					}
					if isMySQL {
						res[f.Name()] = goTypeToMySQLSQL(f.Type(), f.Name())
					} else {
						res[f.Name()] = goTypeToPostgresSQL(f.Type())
					}
				}
				return res
			}
		}
	}
	for k, v := range astFieldTypes {
		res[k] = v
	}
	return res
}

func extractASTReturnStructFieldTypes(proc *parser.Procedure, isMySQL bool) map[string]string {
	out := make(map[string]string)
	if proc == nil || proc.Func == nil || proc.Func.Type == nil || proc.Func.Type.Results == nil {
		return out
	}
	dialect := "postgres"
	if isMySQL {
		dialect = "mysql"
	}
	var retTypeName string
	for _, field := range proc.Func.Type.Results.List {
		tExpr := field.Type
		for {
			if star, ok := tExpr.(*ast.StarExpr); ok {
				tExpr = star.X
				continue
			}
			if arr, ok := tExpr.(*ast.ArrayType); ok {
				tExpr = arr.Elt
				continue
			}
			break
		}
		if id, ok := tExpr.(*ast.Ident); ok && id.Name != "error" {
			retTypeName = id.Name
			break
		}
	}
	if retTypeName == "" {
		return out
	}
	var files []*ast.File
	if proc.File != nil {
		files = append(files, proc.File)
	}
	if proc.Pkg != nil {
		files = append(files, proc.Pkg.Syntax...)
	}
	for _, f := range files {
		if f == nil {
			continue
		}
		for _, decl := range f.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.TYPE {
				continue
			}
			for _, spec := range gen.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok || ts.Name.Name != retTypeName {
					continue
				}
				st, ok := ts.Type.(*ast.StructType)
				if !ok || st.Fields == nil {
					continue
				}
				for _, sf := range st.Fields.List {
					sqlTyp := resolveSQLParamType(sf.Type, dialect)
					for _, name := range sf.Names {
						out[name.Name] = sqlTyp
					}
				}
				return out
			}
		}
	}
	return out
}

func resolveSubProcCallName(proc *parser.Procedure, call *ast.CallExpr, defaultName string) string {
	if ext := proc.ResolveCallName(call); ext != "" {
		return ext
	}
	return strings.ToLower(defaultName)
}

func isIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

// normalizeQueryForPostgres translates common MySQL SQL dialect functions (IFNULL, IF(c,a,b),
// JSON_ARRAYAGG, JSON_EXTRACT, JSON_LENGTH, JSON_OBJECT, CAST(... AS UNSIGNED)), temporary tables,
// FROM dual, and ON DUPLICATE KEY UPDATE, and strips MySQL index hints inside raw SQL strings into
// standard PostgreSQL equivalents.
func normalizeQueryForPostgres(query string) string {
	out := stripMySQLIndexHints(query)
	out = replaceFuncNameOutsideQuotes(out, "IFNULL", "COALESCE")
	out = rewriteInlineIfToCase(out)
	out = rewriteAsUnsigned(out)
	out = rewriteDropTemporaryTable(out)
	out = rewriteUnsignedTypesAndCharsets(out)
	out = rewriteTempTableSchemaPrefix(out)
	out = rewriteJSONLength(out)
	out = rewriteJSONExtract(out)
	out = rewriteJSONObject(out)
	out = rewriteJSONArrayAgg(out)
	out = stripFromDual(out)
	out = rewriteOnDuplicateKeyUpdate(out)
	out = rewriteHavingCountAlias(out)
	return out
}

// skipQuotedOrAdvance writes/skips a quoted string literal starting at s[i].
func skipQuotedSpan(s string, i int) int {
	q := s[i]
	i++
	for i < len(s) {
		if s[i] == q {
			return i + 1
		}
		i++
	}
	return i
}

// findMatchingParen returns the index of the ')' matching '(' at openIdx, or -1.
func findMatchingParen(s string, openIdx int) int {
	depth := 0
	for i := openIdx; i < len(s); i++ {
		c := s[i]
		if c == '\'' || c == '"' || c == '`' {
			i = skipQuotedSpan(s, i) - 1
			continue
		}
		if c == '(' {
			depth++
		} else if c == ')' {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// splitTopLevelArgs splits a comma-separated argument list at depth 0 outside quotes.
func splitTopLevelArgs(argList string) []string {
	var args []string
	depth := 0
	start := 0
	for i := 0; i < len(argList); i++ {
		c := argList[i]
		if c == '\'' || c == '"' || c == '`' {
			i = skipQuotedSpan(argList, i) - 1
			continue
		}
		if c == '(' {
			depth++
		} else if c == ')' && depth > 0 {
			depth--
		} else if c == ',' && depth == 0 {
			args = append(args, strings.TrimSpace(argList[start:i]))
			start = i + 1
		}
	}
	args = append(args, strings.TrimSpace(argList[start:]))
	return args
}

// matchKeywordAt checks if upper[i:] starts with kw with word boundaries on both sides.
func matchKeywordAt(upper string, i int, kw string) bool {
	if i+len(kw) > len(upper) {
		return false
	}
	if i > 0 && isIdentByte(upper[i-1]) {
		return false
	}
	if upper[i:i+len(kw)] != kw {
		return false
	}
	if i+len(kw) < len(upper) && isIdentByte(upper[i+len(kw)]) {
		return false
	}
	return true
}

func stripMySQLIndexHints(s string) string {
	var b strings.Builder
	upper := strings.ToUpper(s)
	n := len(s)
	for i := 0; i < n; {
		c := s[i]
		if c == '\'' || c == '"' || c == '`' {
			end := skipQuotedSpan(s, i)
			b.WriteString(s[i:end])
			i = end
			continue
		}
		matchedHint := ""
		for _, kw := range []string{"USE", "FORCE", "IGNORE"} {
			if matchKeywordAt(upper, i, kw) {
				matchedHint = kw
				break
			}
		}
		if matchedHint != "" {
			j := i + len(matchedHint)
			for j < n && isSQLSpace(s[j]) {
				j++
			}
			if matchKeywordAt(upper, j, "INDEX") {
				j += len("INDEX")
				for j < n && isSQLSpace(s[j]) {
					j++
				}
				if j < n && s[j] == '(' {
					closeIdx := findMatchingParen(s, j)
					if closeIdx != -1 {
						// Trim a single preceding space/tab if there is also space after ')' or end of line/string
						cur := b.String()
						if len(cur) > 0 && (cur[len(cur)-1] == ' ' || cur[len(cur)-1] == '\t') {
							if closeIdx+1 >= n || isSQLSpace(s[closeIdx+1]) {
								trimmed := cur[:len(cur)-1]
								b.Reset()
								b.WriteString(trimmed)
							}
						}
						i = closeIdx + 1
						continue
					}
				}
			}
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

func rewriteAsUnsigned(s string) string {
	var b strings.Builder
	upper := strings.ToUpper(s)
	n := len(s)
	for i := 0; i < n; {
		c := s[i]
		if c == '\'' || c == '"' || c == '`' {
			end := skipQuotedSpan(s, i)
			b.WriteString(s[i:end])
			i = end
			continue
		}
		if matchKeywordAt(upper, i, "AS") {
			j := i + 2
			wsStart := j
			for j < n && isSQLSpace(s[j]) {
				j++
			}
			if j > wsStart && matchKeywordAt(upper, j, "UNSIGNED") {
				b.WriteString("AS BIGINT")
				i = j + len("UNSIGNED")
				continue
			}
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

func rewriteJSONLength(s string) string {
	var b strings.Builder
	upper := strings.ToUpper(s)
	n := len(s)
	const fn = "JSON_LENGTH"
	for i := 0; i < n; {
		c := s[i]
		if c == '\'' || c == '"' || c == '`' {
			end := skipQuotedSpan(s, i)
			b.WriteString(s[i:end])
			i = end
			continue
		}
		if matchKeywordAt(upper, i, fn) {
			j := i + len(fn)
			for j < n && (s[j] == ' ' || s[j] == '\t') {
				j++
			}
			if j < n && s[j] == '(' {
				closeIdx := findMatchingParen(s, j)
				if closeIdx != -1 {
					args := splitTopLevelArgs(s[j+1 : closeIdx])
					if len(args) == 1 {
						b.WriteString(fmt.Sprintf("jsonb_array_length((%s)::jsonb)", rewriteJSONLength(args[0])))
						i = closeIdx + 1
						continue
					} else if len(args) >= 2 {
						b.WriteString(fmt.Sprintf("jsonb_array_length(jsonb_path_query_first((%s)::jsonb, (%s)::jsonpath))", rewriteJSONLength(args[0]), args[1]))
						i = closeIdx + 1
						continue
					}
				}
			}
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

func rewriteJSONExtract(s string) string {
	var b strings.Builder
	upper := strings.ToUpper(s)
	n := len(s)
	const fn = "JSON_EXTRACT"
	for i := 0; i < n; {
		c := s[i]
		if c == '\'' || c == '"' || c == '`' {
			end := skipQuotedSpan(s, i)
			b.WriteString(s[i:end])
			i = end
			continue
		}
		if matchKeywordAt(upper, i, fn) {
			j := i + len(fn)
			for j < n && (s[j] == ' ' || s[j] == '\t') {
				j++
			}
			if j < n && s[j] == '(' {
				closeIdx := findMatchingParen(s, j)
				if closeIdx != -1 {
					args := splitTopLevelArgs(s[j+1 : closeIdx])
					if len(args) >= 2 {
						doc := rewriteJSONExtract(args[0])
						path := args[1]
						b.WriteString(fmt.Sprintf("(jsonb_path_query_first((%s)::jsonb, (%s)::jsonpath) #>> '{}')", doc, path))
						i = closeIdx + 1
						continue
					}
				}
			}
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

func hasTopLevelKeyword(s, kw1, kw2 string) int {
	upper := strings.ToUpper(s)
	depth := 0
	n := len(s)
	for i := 0; i < n; i++ {
		c := s[i]
		if c == '\'' || c == '"' || c == '`' {
			i = skipQuotedSpan(s, i) - 1
			continue
		}
		if c == '(' {
			depth++
			continue
		}
		if c == ')' && depth > 0 {
			depth--
			continue
		}
		if depth == 0 && matchKeywordAt(upper, i, kw1) {
			if kw2 == "" {
				return i
			}
			j := i + len(kw1)
			wsStart := j
			for j < n && isSQLSpace(s[j]) {
				j++
			}
			if j > wsStart && matchKeywordAt(upper, j, kw2) {
				return i
			}
		}
	}
	return -1
}

func rewriteJSONArrayAgg(s string) string {
	upper := strings.ToUpper(s)
	const fn = "JSON_ARRAYAGG"
	// Find first top-level JSON_ARRAYAGG(
	aggIdx := -1
	openIdx := -1
	closeIdx := -1
	depth := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\'' || c == '"' || c == '`' {
			i = skipQuotedSpan(s, i) - 1
			continue
		}
		if c == '(' {
			depth++
			continue
		}
		if c == ')' && depth > 0 {
			depth--
			continue
		}
		if depth == 0 && matchKeywordAt(upper, i, fn) {
			j := i + len(fn)
			for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
				j++
			}
			if j < len(s) && s[j] == '(' {
				cl := findMatchingParen(s, j)
				if cl != -1 {
					aggIdx = i
					openIdx = j
					closeIdx = cl
					break
				}
			}
		}
	}
	if aggIdx == -1 {
		return s
	}

	expr := strings.TrimSpace(s[openIdx+1 : closeIdx])
	hasGroupBy := hasTopLevelKeyword(s, "GROUP", "BY") != -1
	if !hasGroupBy {
		tail := s[closeIdx+1:]
		orderIdx := hasTopLevelKeyword(tail, "ORDER", "BY")
		if orderIdx != -1 {
			// Advance past "ORDER" + whitespace + "BY" + whitespace
			j := orderIdx + len("ORDER")
			for j < len(tail) && isSQLSpace(tail[j]) {
				j++
			}
			j += len("BY")
			for j < len(tail) && isSQLSpace(tail[j]) {
				j++
			}
			// Find end of ORDER BY expression (stop at LIMIT, OFFSET, FETCH, FOR, ;, or end)
			orderEnd := len(tail)
			tailUpper := strings.ToUpper(tail)
			d := 0
			for k := j; k < len(tail); k++ {
				c := tail[k]
				if c == '\'' || c == '"' || c == '`' {
					k = skipQuotedSpan(tail, k) - 1
					continue
				}
				if c == '(' {
					d++
					continue
				}
				if c == ')' && d > 0 {
					d--
					continue
				}
				if d == 0 {
					if c == ';' || matchKeywordAt(tailUpper, k, "LIMIT") || matchKeywordAt(tailUpper, k, "OFFSET") || matchKeywordAt(tailUpper, k, "FETCH") || matchKeywordAt(tailUpper, k, "FOR") {
						orderEnd = k
						break
					}
				}
			}
			orderExpr := strings.TrimSpace(tail[j:orderEnd])
			if orderExpr != "" {
				beforeOrder := strings.TrimRight(tail[:orderIdx], " \t\r\n")
				afterOrder := strings.TrimLeft(tail[orderEnd:], " \t")
				newTail := beforeOrder
				if afterOrder != "" {
					newTail += " " + afterOrder
				}
				return s[:aggIdx] + fmt.Sprintf("jsonb_agg(%s ORDER BY %s)::text", expr, orderExpr) + newTail
			}
		}
	}

	return s[:aggIdx] + fmt.Sprintf("jsonb_agg(%s)::text", expr) + rewriteJSONArrayAgg(s[closeIdx+1:])
}

// normalizeQueryForMySQL strips trailing top-level ORDER BY clauses from JSON_ARRAYAGG queries
// without GROUP BY to avoid MySQL 8.0 ONLY_FULL_GROUP_BY (Error 1140).
func normalizeQueryForMySQL(query string) string {
	if hasTopLevelKeyword(query, "JSON_ARRAYAGG", "") == -1 || hasTopLevelKeyword(query, "GROUP", "BY") != -1 {
		return query
	}
	orderIdx := hasTopLevelKeyword(query, "ORDER", "BY")
	if orderIdx == -1 {
		return query
	}
	j := orderIdx + len("ORDER")
	for j < len(query) && isSQLSpace(query[j]) {
		j++
	}
	j += len("BY")
	for j < len(query) && isSQLSpace(query[j]) {
		j++
	}
	orderEnd := len(query)
	upper := strings.ToUpper(query)
	d := 0
	for k := j; k < len(query); k++ {
		c := query[k]
		if c == '\'' || c == '"' || c == '`' {
			k = skipQuotedSpan(query, k) - 1
			continue
		}
		if c == '(' {
			d++
			continue
		}
		if c == ')' && d > 0 {
			d--
			continue
		}
		if d == 0 {
			if c == ';' || matchKeywordAt(upper, k, "LIMIT") || matchKeywordAt(upper, k, "OFFSET") || matchKeywordAt(upper, k, "FETCH") || matchKeywordAt(upper, k, "FOR") {
				orderEnd = k
				break
			}
		}
	}
	beforeOrder := strings.TrimRight(query[:orderIdx], " \t\r\n")
	afterOrder := strings.TrimLeft(query[orderEnd:], " \t")
	if afterOrder != "" {
		return beforeOrder + " " + afterOrder
	}
	return beforeOrder
}

func replaceFuncNameOutsideQuotes(s, oldFn, newFn string) string {
	var b strings.Builder
	inQuote := false
	var qChar byte
	upper := strings.ToUpper(s)
	n := len(s)
	fnLen := len(oldFn)

	for i := 0; i < n; {
		c := s[i]
		if inQuote {
			b.WriteByte(c)
			if c == qChar {
				inQuote = false
			}
			i++
			continue
		}
		if c == '\'' || c == '"' || c == '`' {
			inQuote = true
			qChar = c
			b.WriteByte(c)
			i++
			continue
		}
		if i+fnLen < n && upper[i:i+fnLen] == oldFn && (i == 0 || !isIdentByte(s[i-1])) {
			j := i + fnLen
			for j < n && (s[j] == ' ' || s[j] == '\t') {
				j++
			}
			if j < n && s[j] == '(' {
				b.WriteString(newFn)
				i += fnLen
				continue
			}
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

func rewriteInlineIfToCase(s string) string {
	var b strings.Builder
	inQuote := false
	var qChar byte
	upper := strings.ToUpper(s)
	n := len(s)

	for i := 0; i < n; {
		c := s[i]
		if inQuote {
			b.WriteByte(c)
			if c == qChar {
				inQuote = false
			}
			i++
			continue
		}
		if c == '\'' || c == '"' || c == '`' {
			inQuote = true
			qChar = c
			b.WriteByte(c)
			i++
			continue
		}
		if i+3 < n && upper[i:i+2] == "IF" && (i == 0 || !isIdentByte(s[i-1])) && !isIdentByte(s[i+2]) {
			j := i + 2
			for j < n && (s[j] == ' ' || s[j] == '\t') {
				j++
			}
			if j < n && s[j] == '(' {
				endParen, args, ok := splitCallArgs(s, j)
				if ok && len(args) == 3 {
					arg0 := rewriteInlineIfToCase(strings.TrimSpace(args[0]))
					arg1 := rewriteInlineIfToCase(strings.TrimSpace(args[1]))
					arg2 := rewriteInlineIfToCase(strings.TrimSpace(args[2]))
					b.WriteString(fmt.Sprintf("(CASE WHEN %s THEN %s ELSE %s END)", arg0, arg1, arg2))
					i = endParen + 1
					continue
				}
			}
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

func splitCallArgs(s string, openParenIdx int) (int, []string, bool) {
	depth := 0
	inQuote := false
	var qChar byte
	start := openParenIdx + 1
	var args []string

	for i := openParenIdx; i < len(s); i++ {
		c := s[i]
		if inQuote {
			if c == qChar {
				inQuote = false
			}
			continue
		}
		if c == '\'' || c == '"' || c == '`' {
			inQuote = true
			qChar = c
			continue
		}
		if c == '(' {
			depth++
			continue
		}
		if c == ')' {
			depth--
			if depth == 0 {
				args = append(args, s[start:i])
				return i, args, true
			}
			continue
		}
		if c == ',' && depth == 1 {
			args = append(args, s[start:i])
			start = i + 1
		}
	}
	return -1, nil, false
}

func findTopLevelFrom(query string) int {
	depth := 0
	inQuote := false
	var quoteChar byte
	upper := strings.ToUpper(query)
	for i := 0; i < len(query); i++ {
		c := query[i]
		if inQuote {
			if c == quoteChar {
				inQuote = false
			}
			continue
		}
		if c == '\'' || c == '"' || c == '`' {
			inQuote = true
			quoteChar = c
			continue
		}
		if c == '(' {
			depth++
			continue
		}
		if c == ')' {
			if depth > 0 {
				depth--
			}
			continue
		}
		if depth == 0 && i+6 <= len(upper) {
			if isSQLSpace(upper[i]) && upper[i+1:i+5] == "FROM" && isSQLSpace(upper[i+5]) {
				return i
			}
		}
	}
	return -1
}

func isSQLSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

func formatToConcat(format string, args []string, dialect ...string) string {
	isPg := len(dialect) > 0 && dialect[0] == "postgres"
	quoteLit := func(s string) string {
		if isPg {
			s = strings.ReplaceAll(s, "'", "''")
		}
		return "'" + s + "'"
	}
	var parts []string
	argIdx := 0
	last := 0
	i := 0
	for i < len(format) {
		if format[i] == '%' && i+1 < len(format) {
			spec := format[i+1]
			if spec == 'd' || spec == 's' || spec == 'v' || spec == 'f' {
				if i > last {
					parts = append(parts, quoteLit(format[last:i]))
				}
				if argIdx < len(args) {
					parts = append(parts, args[argIdx])
					argIdx++
				}
				i += 2
				last = i
				continue
			}
		}
		i++
	}
	if last < len(format) {
		parts = append(parts, quoteLit(format[last:]))
	}
	if len(parts) == 0 {
		return "''"
	}
	if len(parts) == 1 {
		return parts[0]
	}
	return "CONCAT(" + strings.Join(parts, ", ") + ")"
}

func isErrExprRef(expr ast.Expr) bool {
	if expr == nil {
		return false
	}
	if id, ok := expr.(*ast.Ident); ok && id.Name == "err" {
		return true
	}
	if sel, ok := expr.(*ast.SelectorExpr); ok && sel.Sel.Name == "Error" {
		if _, ok := sel.X.(*ast.Ident); ok {
			return true
		}
	}
	return false
}

func isSingleErrGuard(expr ast.Expr) bool {
	for {
		if p, ok := expr.(*ast.ParenExpr); ok {
			expr = p.X
			continue
		}
		break
	}
	if bin, ok := expr.(*ast.BinaryExpr); ok && bin.Op == token.NEQ {
		if isErrExprRef(bin.X) || isErrExprRef(bin.Y) {
			return true
		}
	}
	if un, ok := expr.(*ast.UnaryExpr); ok && un.Op == token.NOT {
		inner := un.X
		for {
			if p, ok := inner.(*ast.ParenExpr); ok {
				inner = p.X
				continue
			}
			break
		}
		if call, ok := inner.(*ast.CallExpr); ok && len(call.Args) >= 1 {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Is" {
				if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "errors" {
					if isErrExprRef(call.Args[0]) {
						return true
					}
				}
			}
		}
	}
	return false
}

func isErrCheck(expr ast.Expr) bool {
	for {
		if p, ok := expr.(*ast.ParenExpr); ok {
			expr = p.X
			continue
		}
		break
	}
	if isSingleErrGuard(expr) {
		return true
	}
	if bin, ok := expr.(*ast.BinaryExpr); ok && bin.Op == token.LAND {
		return isErrCheck(bin.X) && isErrCheck(bin.Y)
	}
	return false
}

func isErrNilCheck(expr ast.Expr) bool {
	if bin, ok := expr.(*ast.BinaryExpr); ok && bin.Op == token.EQL {
		if isErrExprRef(bin.X) {
			if idY, ok := bin.Y.(*ast.Ident); ok && idY.Name == "nil" {
				return true
			}
		}
		if isErrExprRef(bin.Y) {
			if idX, ok := bin.X.(*ast.Ident); ok && idX.Name == "nil" {
				return true
			}
		}
	}
	return false
}

func cleanErrCondition(expr ast.Expr) ast.Expr {
	if expr == nil {
		return nil
	}
	if isErrNilCheck(expr) {
		return &ast.Ident{Name: "TRUE"}
	}
	if bin, ok := expr.(*ast.BinaryExpr); ok {
		if bin.Op == token.LAND {
			leftIsErr := isErrNilCheck(bin.X)
			rightIsErr := isErrNilCheck(bin.Y)
			if leftIsErr && rightIsErr {
				return &ast.Ident{Name: "TRUE"}
			}
			if leftIsErr {
				return cleanErrCondition(bin.Y)
			}
			if rightIsErr {
				return cleanErrCondition(bin.X)
			}
			return &ast.BinaryExpr{
				X:  cleanErrCondition(bin.X),
				Op: bin.Op,
				Y:  cleanErrCondition(bin.Y),
			}
		}
	}
	return expr
}

func isBoilerplateErrorReturn(stmt ast.Stmt) bool {
	if stmt == nil {
		return true
	}
	if ret, ok := stmt.(*ast.ReturnStmt); ok {
		if len(ret.Results) == 1 {
			if isErrExprRef(ret.Results[0]) {
				return true
			}
		} else if len(ret.Results) == 2 {
			if isErrExprRef(ret.Results[1]) {
				return true
			}
		}
	}
	if block, ok := stmt.(*ast.BlockStmt); ok {
		if len(block.List) == 1 {
			return isBoilerplateErrorReturn(block.List[0])
		}
	}
	return false
}

func inferConcreteTypeFromExpr(expr ast.Expr, dialect string, kt map[string]string) string {
	if expr == nil {
		return ""
	}
	intType := "BIGINT"
	floatType := "DOUBLE"
	strType := "VARCHAR(255)"
	if dialect == "postgres" {
		floatType = "NUMERIC"
		strType = "TEXT"
	}

	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind == token.INT {
			if strings.Contains(e.Value, ".") {
				return floatType
			}
			return intType
		}
		if e.Kind == token.FLOAT {
			return floatType
		}
		if e.Kind == token.STRING {
			return strType
		}
	case *ast.Ident:
		if e.Name == "true" || e.Name == "false" {
			return "BOOLEAN"
		}
		if kt != nil {
			if t, ok := kt[e.Name]; ok && t != "" {
				return t
			}
		}
	case *ast.SelectorExpr:
		if kt != nil {
			if xId, ok := e.X.(*ast.Ident); ok {
				if t, ok := kt[xId.Name+"_"+e.Sel.Name]; ok && t != "" {
					return t
				}
			}
			if t, ok := kt[e.Sel.Name]; ok && t != "" {
				return t
			}
		}
	case *ast.ParenExpr:
		return inferConcreteTypeFromExpr(e.X, dialect, kt)
	case *ast.StarExpr:
		return inferConcreteTypeFromExpr(e.X, dialect, kt)
	case *ast.UnaryExpr:
		if e.Op == token.NOT {
			return "BOOLEAN"
		}
		if e.Op == token.AND || e.Op == token.SUB {
			return inferConcreteTypeFromExpr(e.X, dialect, kt)
		}
	case *ast.BinaryExpr:
		switch e.Op {
		case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ, token.LAND, token.LOR:
			return "BOOLEAN"
		default:
			if t := inferConcreteTypeFromExpr(e.X, dialect, kt); t != "" {
				return t
			}
			if t := inferConcreteTypeFromExpr(e.Y, dialect, kt); t != "" {
				return t
			}
		}
	case *ast.CallExpr:
		callFun := e.Fun
		if idxExpr, ok := callFun.(*ast.IndexExpr); ok {
			callFun = idxExpr.X
		} else if idxListExpr, ok := callFun.(*ast.IndexListExpr); ok {
			callFun = idxListExpr.X
		}
		if id, ok := callFun.(*ast.Ident); ok {
			switch id.Name {
			case "int64", "uint64", "uint32", "uint", "int", "int32", "int16", "uint16", "len":
				return intType
			case "float64", "float32", "ABS", "FLOOR", "CEIL", "ROUND", "POW", "POWER":
				return floatType
			case "string":
				return strType
			case "bool":
				return "BOOLEAN"
			}
		} else if sel, ok := callFun.(*ast.SelectorExpr); ok {
			switch sel.Sel.Name {
			case "JSONLength", "LastInsertID",
				"Mod", "BitCount", "CharLength", "ByteLength", "FindInSet", "Locate",
				"DateDiff", "TimestampDiff", "UnixTimestamp", "RowCount":
				return intType
			case "JSONExtractString", "Now",
				"JSONArrayAppend", "JSONMergePreserve", "JSONObject", "JSONArray", "JSONSet", "JSONInsert", "JSONReplace", "JSONRemove",
				"JSONKeys", "JSONQuote", "JSONUnquote", "JSONExtract", "JSONType", "JSONSearch",
				"Concat", "ConcatWS", "Lower", "Upper", "Trim", "LTrim", "RTrim", "TrimTrailing", "TrimLeading",
				"Replace", "Substring", "SubstringIndex", "Left", "Right", "LPad", "RPad", "Format",
				"DateFormat", "DateAdd", "DateSub", "FromUnixTime", "CurDate", "UTCDate", "UTCTimestamp",
				"UUID", "MD5", "SHA2", "Sprintf", "IfNullString", "JSON":
				return strType
			case "JSONExtractFloat64",
				"Abs", "Round", "Floor", "Ceil", "Pow", "Rand", "Decimal":
				return floatType
			case "JSONOverlaps", "JSONContains", "JSONContainsPath", "JSONValid":
				return "BOOLEAN"
			case "If":
				for i := 1; i < len(e.Args); i++ {
					if t := inferConcreteTypeFromExpr(e.Args[i], dialect, kt); t != "" {
						return t
					}
				}
			case "IfNull", "Coalesce", "NullIf", "Greatest", "Least":
				for _, arg := range e.Args {
					if t := inferConcreteTypeFromExpr(arg, dialect, kt); t != "" {
						return t
					}
				}
			}
		}
	}
	return ""
}

func inferTypeFromExpr(expr ast.Expr, varName string, dialect string, knownTypes ...map[string]string) string {
	intType := "BIGINT"
	floatType := "DOUBLE"
	strType := "VARCHAR(255)"
	if dialect == "postgres" {
		floatType = "NUMERIC"
		strType = "TEXT"
	}

	var kt map[string]string
	if len(knownTypes) > 0 {
		kt = knownTypes[0]
	}
	if t := inferConcreteTypeFromExpr(expr, dialect, kt); t != "" {
		return t
	}

	lower := strings.ToLower(varName)
	if strings.Contains(lower, "id") || strings.Contains(lower, "count") || strings.Contains(lower, "num") || strings.Contains(lower, "status") || strings.Contains(lower, "index") {
		return intType
	}
	if strings.Contains(lower, "amount") || strings.Contains(lower, "balance") || strings.Contains(lower, "price") || strings.Contains(lower, "fee") || strings.Contains(lower, "cont") {
		return floatType
	}
	if strings.Contains(lower, "flag") || strings.Contains(lower, "is") || strings.Contains(lower, "has") || strings.Contains(lower, "trigger") {
		return "BOOLEAN"
	}

	return strType
}

// defaultZeroValueForSQLType returns the SQL literal representing Go's zero value for the given SQL type.
func defaultZeroValueForSQLType(sqlType string) string {
	upper := strings.ToUpper(strings.TrimSpace(sqlType))
	switch {
	case upper == "BIGINT" || upper == "INT" || upper == "INTEGER" || upper == "SMALLINT" || upper == "TINYINT" ||
		upper == "DOUBLE" || upper == "FLOAT" || upper == "REAL" ||
		strings.HasPrefix(upper, "NUMERIC") || strings.HasPrefix(upper, "DECIMAL"):
		return "0"
	case upper == "BOOLEAN" || upper == "BOOL":
		return "FALSE"
	case upper == "TEXT" || strings.HasPrefix(upper, "VARCHAR") || strings.HasPrefix(upper, "CHAR"):
		return "''"
	default:
		return ""
	}
}

// dedentSQL strips leading/trailing blank lines and removes the common leading whitespace
// prefix from all non-empty lines of a multi-line SQL string.
func dedentSQL(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	start := 0
	for start < len(lines) && strings.TrimSpace(lines[start]) == "" {
		start++
	}
	end := len(lines)
	for end > start && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	lines = lines[start:end]
	if len(lines) == 0 {
		return ""
	}
	for i, line := range lines {
		lines[i] = strings.ReplaceAll(line, "\t", "    ")
	}
	minIndent := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		indent := 0
		for indent < len(line) && line[indent] == ' ' {
			indent++
		}
		if i == 0 && indent == 0 && len(lines) > 1 {
			continue
		}
		if minIndent == -1 || indent < minIndent {
			minIndent = indent
		}
	}
	if minIndent > 0 {
		for i, line := range lines {
			if strings.TrimSpace(line) == "" {
				lines[i] = ""
				continue
			}
			indent := 0
			for indent < len(line) && line[indent] == ' ' {
				indent++
			}
			if indent >= minIndent {
				lines[i] = line[minIndent:]
			}
		}
	}
	return strings.Join(lines, "\n")
}

// formatSQLCommentLines converts Go comment text (// or /* ... */) to SQL comment lines (-- or /* ... */).
func formatSQLCommentLines(text string) string {
	rawLines := strings.Split(text, "\n")
	var out []string
	for _, l := range rawLines {
		trimmed := strings.TrimSpace(l)
		if trimmed == "" || strings.HasPrefix(trimmed, "//gorm:") {
			continue
		}
		if strings.HasPrefix(trimmed, "//") {
			body := strings.TrimPrefix(trimmed, "//")
			body = strings.TrimPrefix(body, " ")
			if body == "" {
				out = append(out, "--")
			} else {
				out = append(out, "-- "+body)
			}
		} else {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return ""
	}
	return strings.Join(out, "\n") + "\n"
}

// formatInlineVarComment formats a Go CommentGroup on a var declaration into an inline SQL /* ... */ comment.
func formatInlineVarComment(cg *ast.CommentGroup) string {
	if cg == nil {
		return ""
	}
	var parts []string
	for _, c := range cg.List {
		t := strings.TrimSpace(c.Text)
		if strings.HasPrefix(t, "//gorm:") {
			continue
		}
		if strings.HasPrefix(t, "//") {
			t = strings.TrimSpace(strings.TrimPrefix(t, "//"))
		} else if strings.HasPrefix(t, "/*") && strings.HasSuffix(t, "*/") {
			t = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(t, "/*"), "*/"))
		}
		t = strings.ReplaceAll(t, "/*", "")
		t = strings.ReplaceAll(t, "*/", "")
		if t != "" {
			parts = append(parts, t)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return " /* " + strings.Join(parts, " ") + " */"
}

// formatCallStmt formats a SQL CALL statement onto a single line when <= 4 args,
// or across multiple lines (1 arg per line) when > 4 args.
func formatCallStmt(subName string, args []string) string {
	if len(args) <= 4 {
		return fmt.Sprintf("CALL %s(%s);\n", subName, strings.Join(args, ", "))
	}
	return fmt.Sprintf("CALL %s(\n\t%s\n);\n", subName, strings.Join(args, ",\n\t"))
}

// emitPostgresSelectInto emits a PL/pgSQL SELECT ... INTO statement wrapped in a sub-block that
// preserves target variables' prior values when 0 rows are returned (matching Go and MySQL semantics),
// while keeping legitimate NULL column values when a row IS found.
func emitPostgresSelectInto(bodyBuf *bytes.Buffer, call *ast.CallExpr, extractArg func(ast.Expr) string) bool {
	if len(call.Args) < 2 {
		return false
	}
	queryLit, ok := call.Args[1].(*ast.BasicLit)
	if !ok {
		return false
	}
	rawQuery := strings.Trim(queryLit.Value, "`\"")
	isMultiline := strings.Contains(rawQuery, "\n")
	query := normalizeQueryForPostgres(rawQuery)
	if isMultiline {
		query = dedentSQL(query)
	} else {
		query = strings.ReplaceAll(query, "\t", " ")
	}

	numQs := strings.Count(query, "?")
	if 2+numQs > len(call.Args) {
		return false
	}
	inArgs := call.Args[2 : 2+numQs]
	outArgs := call.Args[2+numQs:]

	for _, inArg := range inArgs {
		query = strings.Replace(query, "?", extractArg(inArg), 1)
	}

	var outs []string
	for _, outArg := range outArgs {
		outs = append(outs, extractArg(outArg))
	}

	emitPostgresSelectIntoQuery(bodyBuf, query, outs, isMultiline)
	return true
}

// mysqlDateFormatToPostgres converts a MySQL DATE_FORMAT specifier string into a PostgreSQL to_char format string.
func mysqlDateFormatToPostgres(fmtExpr string) string {
	isSingleQuoted := strings.HasPrefix(fmtExpr, "'") && strings.HasSuffix(fmtExpr, "'")
	raw := strings.Trim(fmtExpr, "'\"`")
	replacer := strings.NewReplacer(
		"%Y", "YYYY",
		"%y", "YY",
		"%m", "MM",
		"%c", "FMMM",
		"%d", "DD",
		"%e", "FMDD",
		"%H", "HH24",
		"%h", "HH12",
		"%I", "HH12",
		"%i", "MI",
		"%s", "SS",
		"%S", "SS",
		"%f", "US",
		"%p", "AM",
		"%W", "FMDay",
		"%a", "Dy",
		"%M", "FMMonth",
		"%b", "Mon",
		"%T", "HH24:MI:SS",
		"%%", "%",
	)
	converted := replacer.Replace(raw)
	if isSingleQuoted || strings.HasPrefix(fmtExpr, "\"") || strings.HasPrefix(fmtExpr, "`") {
		return "'" + converted + "'"
	}
	return fmtExpr
}

// isNonLiteralVarInit returns true when a var declaration's initializer expression
// cannot be emitted as a static DEFAULT / DECLARE literal and must be assigned in the body.
func isNonLiteralVarInit(valExpr ast.Expr) bool {
	if valExpr == nil {
		return false
	}
	switch v := valExpr.(type) {
	case *ast.BasicLit:
		return false
	case *ast.Ident:
		if v.Name == "true" || v.Name == "false" || v.Name == "nil" {
			return false
		}
		return true
	case *ast.UnaryExpr:
		if v.Op == token.AND {
			return false
		}
		return true
	default:
		return true
	}
}

func formatPostgresIntervalExpr(amountExpr, unitExpr string) string {
	unit := strings.ToUpper(strings.Trim(unitExpr, "'\"`"))
	if unit == "QUARTER" || unit == "QUARTERS" {
		return fmt.Sprintf("(((%s) * 3)::text || ' MONTH')::interval", amountExpr)
	}
	return fmt.Sprintf("((%s)::text || ' %s')::interval", amountExpr, unit)
}

func isGormDBTypeExpr(typeNode ast.Expr) bool {
	if typeNode == nil {
		return false
	}
	if star, ok := typeNode.(*ast.StarExpr); ok {
		typeNode = star.X
	}
	if sel, ok := typeNode.(*ast.SelectorExpr); ok {
		if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "gorm" && sel.Sel.Name == "DB" {
			return true
		}
	}
	return false
}

func isContextTypeExpr(typeNode ast.Expr) bool {
	if typeNode == nil {
		return false
	}
	if sel, ok := typeNode.(*ast.SelectorExpr); ok {
		if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "context" && sel.Sel.Name == "Context" {
			return true
		}
	}
	return false
}

func isContextCallExpr(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "context" && (sel.Sel.Name == "Background" || sel.Sel.Name == "TODO") {
		return true
	}
	return false
}

func isSQLRowsTypeExpr(typeNode ast.Expr) bool {
	if typeNode == nil {
		return false
	}
	if star, ok := typeNode.(*ast.StarExpr); ok {
		typeNode = star.X
	}
	if sel, ok := typeNode.(*ast.SelectorExpr); ok {
		if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "sql" && (sel.Sel.Name == "Rows" || sel.Sel.Name == "Row") {
			return true
		}
	}
	return false
}

// isPtrParamAssigned returns true if paramName is mutated via pointer dereference (*paramName = ...)
// inside body.
func isPtrParamAssigned(body *ast.BlockStmt, paramName string) bool {
	if body == nil || paramName == "" {
		return false
	}
	assigned := false
	ast.Inspect(body, func(n ast.Node) bool {
		if assigned || n == nil {
			return false
		}
		if as, ok := n.(*ast.AssignStmt); ok {
			for _, lhs := range as.Lhs {
				if star, ok := lhs.(*ast.StarExpr); ok {
					if id, ok := star.X.(*ast.Ident); ok && id.Name == paramName {
						assigned = true
						return false
					}
				}
			}
		}
		return true
	})
	return assigned
}

func rewriteUnsignedTypesAndCharsets(s string) string {
	var b strings.Builder
	upper := strings.ToUpper(s)
	isTempTable := strings.Contains(upper, "TEMPORARY TABLE") || strings.Contains(upper, "TEMP TABLE")
	n := len(s)
	for i := 0; i < n; {
		c := s[i]
		if c == '\'' || c == '"' || c == '`' {
			end := skipQuotedSpan(s, i)
			b.WriteString(s[i:end])
			i = end
			continue
		}
		// 0. In CREATE TEMPORARY TABLE, rewrite VARCHAR(n) / CHAR(n) to TEXT so RETURN QUERY matches RETURNS TABLE(..., TEXT)
		if isTempTable && (matchKeywordAt(upper, i, "VARCHAR") || matchKeywordAt(upper, i, "CHAR")) {
			kwLen := len("VARCHAR")
			if matchKeywordAt(upper, i, "CHAR") {
				kwLen = len("CHAR")
			}
			j := i + kwLen
			for j < n && (s[j] == ' ' || s[j] == '\t') {
				j++
			}
			if j < n && s[j] == '(' {
				closeIdx := findMatchingParen(s, j)
				if closeIdx != -1 {
					b.WriteString("TEXT")
					i = closeIdx + 1
					continue
				}
			}
		}
		// 1. Check INT UNSIGNED, BIGINT UNSIGNED, SMALLINT UNSIGNED, TINYINT UNSIGNED, INTEGER UNSIGNED
		matchedType := ""
		replacementType := ""
		for _, pair := range [][2]string{
			{"BIGINT", "BIGINT"},
			{"INTEGER", "BIGINT"},
			{"INT", "BIGINT"},
			{"SMALLINT", "INTEGER"},
			{"TINYINT", "SMALLINT"},
		} {
			if matchKeywordAt(upper, i, pair[0]) {
				j := i + len(pair[0])
				wsStart := j
				for j < n && isSQLSpace(s[j]) {
					j++
				}
				if j > wsStart && matchKeywordAt(upper, j, "UNSIGNED") {
					matchedType = pair[0]
					replacementType = pair[1]
					i = j + len("UNSIGNED")
					break
				}
			}
		}
		if matchedType != "" {
			b.WriteString(replacementType)
			continue
		}

		// 2. Check CHARACTER SET <ident> / CHARSET <ident> / COLLATE <ident>
		if matchKeywordAt(upper, i, "CHARACTER") {
			j := i + len("CHARACTER")
			ws1 := j
			for j < n && isSQLSpace(s[j]) {
				j++
			}
			if j > ws1 && matchKeywordAt(upper, j, "SET") {
				j += len("SET")
				ws2 := j
				for j < n && isSQLSpace(s[j]) {
					j++
				}
				if j > ws2 && j < n && isIdentByte(s[j]) {
					for j < n && isIdentByte(s[j]) {
						j++
					}
					cur := b.String()
					if len(cur) > 0 && (cur[len(cur)-1] == ' ' || cur[len(cur)-1] == '\t') && (j >= n || isSQLSpace(s[j]) || s[j] == ',' || s[j] == ')') {
						b.Reset()
						b.WriteString(cur[:len(cur)-1])
						upper = strings.ToUpper(s)
					}
					i = j
					continue
				}
			}
		}
		skippedKw := false
		for _, kw := range []string{"CHARSET", "COLLATE", "ENGINE"} {
			if matchKeywordAt(upper, i, kw) {
				j := i + len(kw)
				for j < n && (isSQLSpace(s[j]) || s[j] == '=') {
					j++
				}
				if j < n && isIdentByte(s[j]) {
					for j < n && isIdentByte(s[j]) {
						j++
					}
					cur := b.String()
					if len(cur) > 0 && (cur[len(cur)-1] == ' ' || cur[len(cur)-1] == '\t') && (j >= n || isSQLSpace(s[j]) || s[j] == ',' || s[j] == ')' || s[j] == ';') {
						b.Reset()
						b.WriteString(cur[:len(cur)-1])
					}
					i = j
					skippedKw = true
					break
				}
			}
		}
		if skippedKw {
			continue
		}

		b.WriteByte(c)
		i++
	}
	return b.String()
}

func rewriteDropTemporaryTable(s string) string {
	var b strings.Builder
	upper := strings.ToUpper(s)
	n := len(s)
	for i := 0; i < n; {
		c := s[i]
		if c == '\'' || c == '"' || c == '`' {
			end := skipQuotedSpan(s, i)
			b.WriteString(s[i:end])
			i = end
			continue
		}
		if matchKeywordAt(upper, i, "DROP") {
			j := i + len("DROP")
			ws1 := j
			for j < n && isSQLSpace(s[j]) {
				j++
			}
			if j > ws1 {
				tempKw := ""
				if matchKeywordAt(upper, j, "TEMPORARY") {
					tempKw = "TEMPORARY"
				} else if matchKeywordAt(upper, j, "TEMP") {
					tempKw = "TEMP"
				}
				if tempKw != "" {
					k := j + len(tempKw)
					ws2 := k
					for k < n && isSQLSpace(s[k]) {
						k++
					}
					if k > ws2 && matchKeywordAt(upper, k, "TABLE") {
						b.WriteString("DROP TABLE")
						i = k + len("TABLE")
						continue
					}
				}
			}
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

func rewriteTempTableSchemaPrefix(s string) string {
	var b strings.Builder
	n := len(s)
	for i := 0; i < n; {
		c := s[i]
		if c == '\'' || c == '"' || c == '`' {
			end := skipQuotedSpan(s, i)
			b.WriteString(s[i:end])
			i = end
			continue
		}
		if (i == 0 || !isIdentByte(s[i-1])) && isIdentByte(c) {
			j := i
			for j < n && isIdentByte(s[j]) {
				j++
			}
			if j+5 <= n && s[j] == '.' && strings.EqualFold(s[j+1:j+5], "tmp_") {
				// Strip `<schema>.` before `tmp_`
				i = j + 1
				continue
			}
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

func rewriteJSONObject(s string) string {
	var b strings.Builder
	upper := strings.ToUpper(s)
	n := len(s)
	const fn = "JSON_OBJECT"
	for i := 0; i < n; {
		c := s[i]
		if c == '\'' || c == '"' || c == '`' {
			end := skipQuotedSpan(s, i)
			b.WriteString(s[i:end])
			i = end
			continue
		}
		if matchKeywordAt(upper, i, fn) {
			j := i + len(fn)
			for j < n && (s[j] == ' ' || s[j] == '\t') {
				j++
			}
			if j < n && s[j] == '(' {
				closeIdx := findMatchingParen(s, j)
				if closeIdx != -1 {
					inner := rewriteJSONObject(s[j+1 : closeIdx])
					b.WriteString(fmt.Sprintf("jsonb_build_object(%s)::text", inner))
					i = closeIdx + 1
					continue
				}
			}
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

func stripFromDual(s string) string {
	idxFrom := findTopLevelFrom(s)
	if idxFrom == -1 {
		return s
	}
	tail := strings.TrimSpace(s[idxFrom:])
	hasSemi := strings.HasSuffix(tail, ";")
	cleanTail := strings.TrimSpace(strings.TrimSuffix(tail, ";"))
	if strings.EqualFold(cleanTail, "FROM dual") {
		prefix := strings.TrimRight(s[:idxFrom], " \t\r\n")
		if hasSemi {
			return prefix + ";"
		}
		return prefix
	}
	return s
}

func rewriteOnDuplicateKeyUpdate(s string) string {
	upper := strings.ToUpper(s)
	idxOn := hasTopLevelKeyword(s, "ON", "DUPLICATE")
	if idxOn == -1 {
		return s
	}
	// Advance past ON DUPLICATE KEY UPDATE
	j := idxOn
	for _, kw := range []string{"ON", "DUPLICATE", "KEY", "UPDATE"} {
		for j < len(s) && isSQLSpace(s[j]) {
			j++
		}
		if !matchKeywordAt(upper, j, kw) {
			return s
		}
		j += len(kw)
	}
	updateClause := strings.TrimSpace(s[j:])
	hasSemi := strings.HasSuffix(updateClause, ";")
	updateClause = strings.TrimSpace(strings.TrimSuffix(updateClause, ";"))
	prefix := strings.TrimRight(s[:idxOn], " \t\r\n")

	assignments := splitTopLevelArgs(updateClause)
	// Check if single assignment is a self-assignment no-op (e.g. col = col or col = inserted_val)
	if len(assignments) == 1 {
		parts := strings.SplitN(assignments[0], "=", 2)
		if len(parts) == 2 {
			lhs := strings.Trim(strings.TrimSpace(parts[0]), "`\"")
			rhs := strings.Trim(strings.TrimSpace(parts[1]), "`\"")
			if strings.EqualFold(lhs, rhs) || isOnDupSameAsInsertedValue(prefix, lhs, rhs) {
				if hasSemi {
					return prefix + " ON CONFLICT DO NOTHING;"
				}
				return prefix + " ON CONFLICT DO NOTHING"
			}
		}
	}

	// Extract target baseTable and insertCols from prefix
	baseTable, insertCols := extractInsertTableAndCols(prefix)
	insertColMap := make(map[string]string, len(insertCols))
	for _, ic := range insertCols {
		insertColMap[strings.ToLower(ic)] = ic
	}

	updatedSet := make(map[string]bool, len(assignments))
	var pgAssigns []string
	for _, a := range assignments {
		withExcluded := rewriteValuesFuncToExcluded(a)
		parts := strings.SplitN(withExcluded, "=", 2)
		if len(parts) == 2 {
			lhsCol := strings.Trim(strings.TrimSpace(parts[0]), "`\"")
			updatedSet[strings.ToLower(lhsCol)] = true
			rhsExpr := strings.TrimSpace(parts[1])
			if baseTable != "" && len(insertColMap) > 0 {
				rhsExpr = qualifyUnqualifiedCols(rhsExpr, baseTable, insertColMap)
			}
			pgAssigns = append(pgAssigns, fmt.Sprintf("%s = %s", strings.TrimSpace(parts[0]), rhsExpr))
		} else {
			pgAssigns = append(pgAssigns, withExcluded)
		}
	}

	var conflictCols []string
	for _, ic := range insertCols {
		if !updatedSet[strings.ToLower(ic)] {
			conflictCols = append(conflictCols, ic)
		}
	}
	if len(conflictCols) == 0 && len(insertCols) > 0 {
		conflictCols = []string{insertCols[0]}
	}

	var suffix string
	if len(conflictCols) > 0 {
		suffix = fmt.Sprintf(" ON CONFLICT (%s) DO UPDATE SET %s", strings.Join(conflictCols, ", "), strings.Join(pgAssigns, ", "))
	} else {
		suffix = fmt.Sprintf(" ON CONFLICT DO UPDATE SET %s", strings.Join(pgAssigns, ", "))
	}
	if hasSemi {
		suffix += ";"
	}
	return prefix + suffix
}

func extractInsertTableAndCols(insertPrefix string) (string, []string) {
	upper := strings.ToUpper(insertPrefix)
	valIdx := hasTopLevelKeyword(insertPrefix, "VALUES", "")
	beforeValues := insertPrefix
	if valIdx != -1 {
		beforeValues = insertPrefix[:valIdx]
	}
	colOpen := strings.IndexByte(beforeValues, '(')
	if colOpen == -1 {
		return "", nil
	}
	colClose := findMatchingParen(beforeValues, colOpen)
	if colClose == -1 {
		return "", nil
	}
	rawCols := splitTopLevelArgs(beforeValues[colOpen+1 : colClose])
	var cols []string
	for _, c := range rawCols {
		clean := strings.Trim(strings.TrimSpace(c), "`\"")
		if clean != "" {
			cols = append(cols, clean)
		}
	}

	// Find table name between INTO and colOpen
	intoIdx := hasTopLevelKeyword(beforeValues[:colOpen], "INTO", "")
	if intoIdx == -1 {
		_ = upper
		return "", cols
	}
	tblRaw := strings.TrimSpace(beforeValues[intoIdx+len("INTO") : colOpen])
	if dotIdx := strings.LastIndexByte(tblRaw, '.'); dotIdx != -1 {
		tblRaw = tblRaw[dotIdx+1:]
	}
	baseTable := strings.Trim(strings.TrimSpace(tblRaw), "`\"")
	return baseTable, cols
}

func qualifyUnqualifiedCols(rhsExpr, baseTable string, insertColMap map[string]string) string {
	var b strings.Builder
	n := len(rhsExpr)
	for i := 0; i < n; {
		c := rhsExpr[i]
		if c == '\'' || c == '"' {
			end := skipQuotedSpan(rhsExpr, i)
			b.WriteString(rhsExpr[i:end])
			i = end
			continue
		}
		if c == '`' {
			end := skipQuotedSpan(rhsExpr, i)
			ident := strings.Trim(rhsExpr[i:end], "`")
			prevDot := i > 0 && rhsExpr[i-1] == '.'
			if !prevDot {
				if canon, ok := insertColMap[strings.ToLower(ident)]; ok {
					b.WriteString(baseTable + "." + canon)
					i = end
					continue
				}
			}
			b.WriteString(rhsExpr[i:end])
			i = end
			continue
		}
		if isIdentByte(c) && (i == 0 || !isIdentByte(rhsExpr[i-1])) {
			j := i
			for j < n && isIdentByte(rhsExpr[j]) {
				j++
			}
			ident := rhsExpr[i:j]
			prevDot := i > 0 && rhsExpr[i-1] == '.'
			nextDot := j < n && rhsExpr[j] == '.'
			// Check if followed by '(' (function call)
			k := j
			for k < n && (rhsExpr[k] == ' ' || rhsExpr[k] == '\t') {
				k++
			}
			isFuncCall := k < n && rhsExpr[k] == '('
			if !prevDot && !nextDot && !isFuncCall {
				if canon, ok := insertColMap[strings.ToLower(ident)]; ok {
					b.WriteString(baseTable + "." + canon)
					i = j
					continue
				}
			}
			b.WriteString(ident)
			i = j
			continue
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

func rewriteHavingCountAlias(s string) string {
	var b strings.Builder
	upper := strings.ToUpper(s)
	n := len(s)
	for i := 0; i < n; {
		c := s[i]
		if c == '\'' || c == '"' || c == '`' {
			end := skipQuotedSpan(s, i)
			b.WriteString(s[i:end])
			i = end
			continue
		}
		if matchKeywordAt(upper, i, "HAVING") {
			j := i + len("HAVING")
			wsStart := j
			for j < n && isSQLSpace(s[j]) {
				j++
			}
			if j > wsStart && matchKeywordAt(upper, j, "CNT") {
				b.WriteString(s[i:j])
				b.WriteString("COUNT(*)")
				i = j + len("CNT")
				continue
			}
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

func isOnDupSameAsInsertedValue(insertPrefix, colName, rhsVal string) bool {
	upper := strings.ToUpper(insertPrefix)
	valIdx := hasTopLevelKeyword(insertPrefix, "VALUES", "")
	if valIdx == -1 {
		return false
	}
	// Find the column list (...) before VALUES
	beforeValues := insertPrefix[:valIdx]
	colOpen := strings.IndexByte(beforeValues, '(')
	if colOpen == -1 {
		return false
	}
	colClose := findMatchingParen(beforeValues, colOpen)
	if colClose == -1 {
		return false
	}
	// Find the value list (...) after VALUES
	afterValuesIdx := valIdx + len("VALUES")
	for afterValuesIdx < len(insertPrefix) && isSQLSpace(insertPrefix[afterValuesIdx]) {
		afterValuesIdx++
	}
	if afterValuesIdx >= len(insertPrefix) || insertPrefix[afterValuesIdx] != '(' {
		return false
	}
	valClose := findMatchingParen(insertPrefix, afterValuesIdx)
	if valClose == -1 {
		return false
	}
	_ = upper
	cols := splitTopLevelArgs(beforeValues[colOpen+1 : colClose])
	vals := splitTopLevelArgs(insertPrefix[afterValuesIdx+1 : valClose])
	if len(cols) != len(vals) {
		return false
	}
	for i, c := range cols {
		cleanCol := strings.Trim(strings.TrimSpace(c), "`\"")
		if strings.EqualFold(cleanCol, colName) {
			cleanVal := strings.Trim(strings.TrimSpace(vals[i]), "`\"")
			return strings.EqualFold(cleanVal, rhsVal)
		}
	}
	return false
}

func rewriteValuesFuncToExcluded(s string) string {
	var b strings.Builder
	upper := strings.ToUpper(s)
	n := len(s)
	const fn = "VALUES"
	for i := 0; i < n; {
		c := s[i]
		if c == '\'' || c == '"' || c == '`' {
			end := skipQuotedSpan(s, i)
			b.WriteString(s[i:end])
			i = end
			continue
		}
		if matchKeywordAt(upper, i, fn) {
			j := i + len(fn)
			for j < n && (s[j] == ' ' || s[j] == '\t') {
				j++
			}
			if j < n && s[j] == '(' {
				closeIdx := findMatchingParen(s, j)
				if closeIdx != -1 {
					col := strings.Trim(strings.TrimSpace(s[j+1:closeIdx]), "`\"")
					b.WriteString("EXCLUDED." + col)
					i = closeIdx + 1
					continue
				}
			}
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}



