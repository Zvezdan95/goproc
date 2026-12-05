package transpiler

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"reflect"
	"strconv"
	"strings"

	"github.com/user/gormproc/pkg/parser"
)

type structFieldInfo struct {
	GoName       string
	Column       string
	SQLType      string
	IsPointer    bool
	IsPrimaryKey bool
}

type localStructInfo struct {
	VarName    string
	TypeName   string
	TableName  string
	Fields     []structFieldInfo
	FieldByGo  map[string]structFieldInfo
	FieldByCol map[string]structFieldInfo
}

type procVarContext struct {
	ReturnVarNames map[string]bool
	SliceVars      map[string]bool
	LocalStructs   map[string]*localStructInfo
	ReturnStruct   *localStructInfo
}

type gormQueryKind int

const (
	gormQueryNone gormQueryKind = iota
	gormQueryExec
	gormQuerySelectInto
	gormQuerySelectResult
)

type gormParsedQuery struct {
	Kind        gormQueryKind
	SQL         string
	IsMultiline bool
	IntoVars    []string
}

func toSnakeCase(name string) string {
	if name == "" {
		return ""
	}
	var out strings.Builder
	runes := []rune(name)
	for i, r := range runes {
		isUpper := r >= 'A' && r <= 'Z'
		if isUpper {
			if i > 0 {
				prev := runes[i-1]
				prevLower := prev >= 'a' && prev <= 'z'
				prevDigit := prev >= '0' && prev <= '9'
				nextLower := i+1 < len(runes) && runes[i+1] >= 'a' && runes[i+1] <= 'z'
				if prevLower || prevDigit || (prev >= 'A' && prev <= 'Z' && nextLower) {
					out.WriteByte('_')
				}
			}
			out.WriteRune(r + ('a' - 'A'))
		} else {
			out.WriteRune(r)
		}
	}
	return out.String()
}

func parseGormTagInfo(rawTag string) (col string, ignore bool, isPK bool) {
	if rawTag == "" {
		return "", false, false
	}
	gormTag := reflect.StructTag(rawTag).Get("gorm")
	if strings.TrimSpace(gormTag) == "-" {
		return "", true, false
	}
	for _, part := range strings.Split(gormTag, ";") {
		p := strings.TrimSpace(part)
		lower := strings.ToLower(p)
		if strings.HasPrefix(lower, "column:") {
			col = strings.TrimSpace(p[len("column:"):])
		} else if lower == "primarykey" || lower == "primary_key" {
			isPK = true
		}
	}
	return col, false, isPK
}

func isExcludedNonModelStruct(t types.Type) bool {
	if t == nil {
		return true
	}
	for {
		if ptr, ok := t.(*types.Pointer); ok {
			t = ptr.Elem()
			continue
		}
		break
	}
	named, ok := t.(*types.Named)
	if !ok || named == nil || named.Obj() == nil {
		return false
	}
	if named.Obj().Pkg() != nil {
		pkgPath := named.Obj().Pkg().Path()
		if pkgPath == "time" || pkgPath == "database/sql" || pkgPath == "gorm.io/gorm/clause" ||
			(pkgPath == "gorm.io/gorm" && named.Obj().Name() == "DB") {
			return true
		}
	}
	return false
}

func astStructFieldTypeMap(st *ast.StructType, dialect string) map[string]struct {
	sqlType string
	isPtr   bool
} {
	res := make(map[string]struct {
		sqlType string
		isPtr   bool
	})
	if st == nil || st.Fields == nil {
		return res
	}
	for _, field := range st.Fields.List {
		_, isPtr := field.Type.(*ast.StarExpr)
		sqlTyp := resolveSQLParamType(field.Type, dialect)
		for _, name := range field.Names {
			res[name.Name] = struct {
				sqlType string
				isPtr   bool
			}{sqlType: sqlTyp, isPtr: isPtr}
		}
	}
	return res
}

func findASTStructDecl(proc *parser.Procedure, typeName string, named *types.Named) *ast.StructType {
	if proc != nil && proc.Program != nil && proc.Program.StructDecls != nil && named != nil {
		if st, ok := proc.Program.StructDecls[named]; ok && st != nil {
			return st
		}
	}
	if proc != nil && proc.File != nil && typeName != "" {
		for _, decl := range proc.File.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok || ts.Name.Name != typeName {
					continue
				}
				if st, ok := ts.Type.(*ast.StructType); ok {
					return st
				}
			}
		}
	}
	return nil
}

func findASTTableNameMethod(proc *parser.Procedure, typeName string) string {
	if proc == nil || proc.File == nil || typeName == "" {
		return ""
	}
	for _, decl := range proc.File.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Name == nil || fd.Name.Name != "TableName" || fd.Recv == nil || len(fd.Recv.List) == 0 || fd.Body == nil {
			continue
		}
		recvType := fd.Recv.List[0].Type
		if star, ok := recvType.(*ast.StarExpr); ok {
			recvType = star.X
		}
		if id, ok := recvType.(*ast.Ident); ok && id.Name == typeName {
			for _, st := range fd.Body.List {
				if ret, ok := st.(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
					if lit, ok := ret.Results[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if unq, err := strconv.Unquote(lit.Value); err == nil && unq != "" {
							return unq
						}
					}
				}
			}
		}
	}
	return ""
}

func buildLocalStructInfoFromTypes(proc *parser.Procedure, varName string, t types.Type, dialect string) *localStructInfo {
	if t == nil || isExcludedNonModelStruct(t) {
		return nil
	}
	unwrapped := t
	for {
		if ptr, ok := unwrapped.(*types.Pointer); ok {
			unwrapped = ptr.Elem()
			continue
		}
		if sl, ok := unwrapped.(*types.Slice); ok {
			unwrapped = sl.Elem()
			continue
		}
		break
	}
	if isExcludedNonModelStruct(unwrapped) {
		return nil
	}
	st, ok := unwrapped.Underlying().(*types.Struct)
	if !ok {
		return nil
	}
	var named *types.Named
	typeName := ""
	tableName := ""
	if n, ok := unwrapped.(*types.Named); ok && n != nil && n.Obj() != nil {
		named = n
		typeName = n.Obj().Name()
		if proc != nil {
			tableName = parser.ResolveTypeTableName(proc.Program, n)
		}
		if tableName == "" {
			tableName = parser.DefaultGormTableName(typeName)
		}
	}

	astSt := findASTStructDecl(proc, typeName, named)
	astTypes := astStructFieldTypeMap(astSt, dialect)

	info := &localStructInfo{
		VarName:    varName,
		TypeName:   typeName,
		TableName:  tableName,
		FieldByGo:  make(map[string]structFieldInfo),
		FieldByCol: make(map[string]structFieldInfo),
	}

	var collectFields func(s *types.Struct, aMap map[string]struct {
		sqlType string
		isPtr   bool
	})
	collectFields = func(s *types.Struct, aMap map[string]struct {
		sqlType string
		isPtr   bool
	}) {
		for i := 0; i < s.NumFields(); i++ {
			f := s.Field(i)
			if !f.Exported() {
				continue
			}
			col, ignore, isPK := parseGormTagInfo(s.Tag(i))
			if ignore {
				continue
			}
			if f.Embedded() {
				ft := f.Type()
				if ptr, ok := ft.(*types.Pointer); ok {
					ft = ptr.Elem()
				}
				if embSt, ok := ft.Underlying().(*types.Struct); ok && !isExcludedNonModelStruct(ft) {
					var embNamed *types.Named
					embName := ""
					if n, ok := ft.(*types.Named); ok && n != nil && n.Obj() != nil {
						embNamed = n
						embName = n.Obj().Name()
					}
					embAstMap := astStructFieldTypeMap(findASTStructDecl(proc, embName, embNamed), dialect)
					collectFields(embSt, embAstMap)
					continue
				}
			}
			if col == "" {
				col = toSnakeCase(f.Name())
			}
			_, isPtr := f.Type().(*types.Pointer)
			var sqlType string
			if at, ok := aMap[f.Name()]; ok {
				sqlType = at.sqlType
				isPtr = at.isPtr
			} else if dialect == "mysql" {
				sqlType = goTypeToMySQLSQL(f.Type(), f.Name())
			} else {
				sqlType = goTypeToPostgresSQL(f.Type())
			}
			fi := structFieldInfo{
				GoName:       f.Name(),
				Column:       col,
				SQLType:      sqlType,
				IsPointer:    isPtr,
				IsPrimaryKey: isPK,
			}
			info.Fields = append(info.Fields, fi)
			info.FieldByGo[f.Name()] = fi
			info.FieldByCol[strings.ToLower(col)] = fi
			if _, exists := info.FieldByCol[strings.ToLower(f.Name())]; !exists {
				info.FieldByCol[strings.ToLower(f.Name())] = fi
			}
		}
	}
	collectFields(st, astTypes)
	if len(info.Fields) == 0 {
		return nil
	}
	return info
}

func buildLocalStructInfoFromAST(proc *parser.Procedure, varName string, typeExpr ast.Expr, dialect string) *localStructInfo {
	if typeExpr == nil {
		return nil
	}
	if star, ok := typeExpr.(*ast.StarExpr); ok {
		typeExpr = star.X
	}
	var st *ast.StructType
	typeName := ""
	switch te := typeExpr.(type) {
	case *ast.StructType:
		st = te
	case *ast.Ident:
		typeName = te.Name
		st = findASTStructDecl(proc, typeName, nil)
	}
	if st == nil || st.Fields == nil {
		return nil
	}
	tableName := ""
	if typeName != "" {
		tableName = findASTTableNameMethod(proc, typeName)
		if tableName == "" {
			tableName = parser.DefaultGormTableName(typeName)
		}
	}

	info := &localStructInfo{
		VarName:    varName,
		TypeName:   typeName,
		TableName:  tableName,
		FieldByGo:  make(map[string]structFieldInfo),
		FieldByCol: make(map[string]structFieldInfo),
	}
	for _, field := range st.Fields.List {
		rawTag := ""
		if field.Tag != nil {
			if unq, err := strconv.Unquote(field.Tag.Value); err == nil {
				rawTag = unq
			}
		}
		colTag, ignore, isPK := parseGormTagInfo(rawTag)
		if ignore {
			continue
		}
		_, isPtr := field.Type.(*ast.StarExpr)
		sqlTyp := resolveSQLParamType(field.Type, dialect)
		for _, name := range field.Names {
			if !ast.IsExported(name.Name) {
				continue
			}
			col := colTag
			if col == "" {
				col = toSnakeCase(name.Name)
			}
			fi := structFieldInfo{
				GoName:       name.Name,
				Column:       col,
				SQLType:      sqlTyp,
				IsPointer:    isPtr,
				IsPrimaryKey: isPK,
			}
			info.Fields = append(info.Fields, fi)
			info.FieldByGo[name.Name] = fi
			info.FieldByCol[strings.ToLower(col)] = fi
			if _, exists := info.FieldByCol[strings.ToLower(name.Name)]; !exists {
				info.FieldByCol[strings.ToLower(name.Name)] = fi
			}
		}
	}
	if len(info.Fields) == 0 {
		return nil
	}
	return info
}

func collectProcVarContext(proc *parser.Procedure, fn *ast.FuncDecl, analysis *CallGraphAnalyzer, dialect string) *procVarContext {
	ctx := &procVarContext{
		ReturnVarNames: make(map[string]bool),
		SliceVars:      make(map[string]bool),
		LocalStructs:   make(map[string]*localStructInfo),
	}
	if analysis != nil && analysis.ReturnsResult {
		ctx.ReturnVarNames["res"] = true
	}

	// 1. Collect procedure return variable names (skipping returns inside Transaction closures)
	if fn != nil && fn.Body != nil && analysis != nil && analysis.ReturnsResult {
		var walkForReturns func(node ast.Node)
		walkForReturns = func(node ast.Node) {
			if node == nil {
				return
			}
			ast.Inspect(node, func(n ast.Node) bool {
				if _, isFuncLit := n.(*ast.FuncLit); isFuncLit {
					return false
				}
				if ret, ok := n.(*ast.ReturnStmt); ok && len(ret.Results) > 0 {
					if id, ok := ret.Results[0].(*ast.Ident); ok && id.Name != "nil" && id.Name != "err" && id.Name != "true" && id.Name != "false" {
						ctx.ReturnVarNames[id.Name] = true
					}
				}
				return true
			})
		}
		walkForReturns(fn.Body)
	}

	// 2. Collect return struct metadata if procedure returns a struct or []Struct
	if proc != nil && proc.Type != nil && proc.Type.Results() != nil {
		results := proc.Type.Results()
		for i := 0; i < results.Len(); i++ {
			rt := results.At(i).Type()
			if rt.String() == "error" {
				continue
			}
			if info := buildLocalStructInfoFromTypes(proc, "res", rt, dialect); info != nil {
				ctx.ReturnStruct = info
				break
			}
		}
	} else if fn != nil && fn.Type != nil && fn.Type.Results != nil {
		for _, field := range fn.Type.Results.List {
			te := field.Type
			if arr, ok := te.(*ast.ArrayType); ok {
				te = arr.Elt
			}
			if info := buildLocalStructInfoFromAST(proc, "res", te, dialect); info != nil {
				ctx.ReturnStruct = info
				break
			}
		}
	}

	// 3. Collect slice variables and local non-return struct variables from InlinedVarTypes and AST
	if proc != nil && proc.InlinedVarTypes != nil {
		for varName, t := range proc.InlinedVarTypes {
			if t == nil || varName == "_" || varName == "err" || varName == "tx" {
				continue
			}
			if _, isSlice := t.Underlying().(*types.Slice); isSlice {
				ctx.SliceVars[varName] = true
				continue
			}
			if ctx.ReturnVarNames[varName] {
				continue
			}
			if info := buildLocalStructInfoFromTypes(proc, varName, t, dialect); info != nil {
				ctx.LocalStructs[varName] = info
			}
		}
	}

	if fn != nil && fn.Body != nil {
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.GenDecl:
				if node.Tok != token.VAR {
					return true
				}
				for _, spec := range node.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for idx, name := range vs.Names {
						if name.Name == "_" || name.Name == "err" || name.Name == "tx" {
							continue
						}
						if _, isArr := vs.Type.(*ast.ArrayType); isArr {
							ctx.SliceVars[name.Name] = true
							continue
						}
						if ctx.ReturnVarNames[name.Name] || ctx.LocalStructs[name.Name] != nil {
							continue
						}
						typeExpr := vs.Type
						if typeExpr == nil && idx < len(vs.Values) {
							val := vs.Values[idx]
							if u, ok := val.(*ast.UnaryExpr); ok && u.Op == token.AND {
								val = u.X
							}
							if comp, ok := val.(*ast.CompositeLit); ok {
								typeExpr = comp.Type
							}
						}
						if info := buildLocalStructInfoFromAST(proc, name.Name, typeExpr, dialect); info != nil {
							ctx.LocalStructs[name.Name] = info
						}
					}
				}
			case *ast.AssignStmt:
				if node.Tok != token.DEFINE {
					return true
				}
				for i, lhs := range node.Lhs {
					id, ok := lhs.(*ast.Ident)
					if !ok || id.Name == "_" || id.Name == "err" || id.Name == "tx" || ctx.ReturnVarNames[id.Name] || ctx.LocalStructs[id.Name] != nil {
						continue
					}
					if i < len(node.Rhs) {
						rhs := node.Rhs[i]
						if u, ok := rhs.(*ast.UnaryExpr); ok && u.Op == token.AND {
							rhs = u.X
						}
						if comp, ok := rhs.(*ast.CompositeLit); ok {
							if info := buildLocalStructInfoFromAST(proc, id.Name, comp.Type, dialect); info != nil {
								ctx.LocalStructs[id.Name] = info
							}
						}
					}
				}
			}
			return true
		})
	}

	return ctx
}

// substitutePlaceholders replaces `?` placeholders outside single/double-quoted SQL literals.
func substitutePlaceholders(query string, args []string) string {
	if len(args) == 0 || !strings.Contains(query, "?") {
		return query
	}
	var out strings.Builder
	out.Grow(len(query) + 32)
	argIdx := 0
	for i := 0; i < len(query); {
		ch := query[i]
		if ch == '\'' || ch == '"' || ch == '`' {
			end := skipQuotedSpan(query, i)
			out.WriteString(query[i:end])
			i = end
			continue
		}
		if ch == '?' && argIdx < len(args) {
			out.WriteString(args[argIdx])
			argIdx++
			i++
			continue
		}
		out.WriteByte(ch)
		i++
	}
	return out.String()
}

func countPlaceholdersOutsideQuotes(query string) int {
	cnt := 0
	for i := 0; i < len(query); {
		ch := query[i]
		if ch == '\'' || ch == '"' || ch == '`' {
			i = skipQuotedSpan(query, i)
			continue
		}
		if ch == '?' {
			cnt++
		}
		i++
	}
	return cnt
}

func hasTopLevelOR(cond string) bool {
	upper := strings.ToUpper(cond)
	depth := 0
	for i := 0; i < len(upper); {
		ch := upper[i]
		if ch == '\'' || ch == '"' || ch == '`' {
			i = skipQuotedSpan(upper, i)
			continue
		}
		if ch == '(' {
			depth++
			i++
			continue
		}
		if ch == ')' {
			if depth > 0 {
				depth--
			}
			i++
			continue
		}
		if depth == 0 && matchKeywordAt(upper, i, "OR") {
			return true
		}
		i++
	}
	return false
}

func extractSQLStringLit(expr ast.Expr) (string, bool) {
	if expr == nil {
		return "", false
	}
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	if unq, err := strconv.Unquote(lit.Value); err == nil {
		return unq, true
	}
	return strings.Trim(lit.Value, "`\""), true
}

func parseLockingClause(arg ast.Expr) string {
	if arg == nil {
		return ""
	}
	if u, ok := arg.(*ast.UnaryExpr); ok && u.Op == token.AND {
		arg = u.X
	}
	comp, ok := arg.(*ast.CompositeLit)
	if !ok {
		return ""
	}
	typeName := ""
	switch te := comp.Type.(type) {
	case *ast.SelectorExpr:
		typeName = te.Sel.Name
	case *ast.Ident:
		typeName = te.Name
	}
	if typeName != "Locking" {
		return ""
	}
	strength := ""
	table := ""
	options := ""
	for _, elt := range comp.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		keyId, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		switch keyId.Name {
		case "Strength":
			if s, ok := extractSQLStringLit(kv.Value); ok {
				strength = strings.TrimSpace(s)
			}
		case "Options":
			if s, ok := extractSQLStringLit(kv.Value); ok {
				options = strings.TrimSpace(s)
			}
		case "Table":
			if tblComp, ok := kv.Value.(*ast.CompositeLit); ok {
				for _, tElt := range tblComp.Elts {
					if tkv, ok := tElt.(*ast.KeyValueExpr); ok {
						if tid, ok := tkv.Key.(*ast.Ident); ok && tid.Name == "Name" {
							if s, ok := extractSQLStringLit(tkv.Value); ok {
								table = strings.TrimSpace(s)
							}
						}
					}
				}
			}
		}
	}
	if strength == "" {
		strength = "UPDATE"
	}
	clauseStr := "FOR " + strings.ToUpper(strength)
	if table != "" {
		clauseStr += " OF " + table
	}
	if options != "" {
		clauseStr += " " + strings.ToUpper(options)
	}
	return clauseStr
}

func splitSelectTopLevelColumns(query string) []string {
	trimmed := strings.TrimSpace(query)
	upper := strings.ToUpper(trimmed)
	if !strings.HasPrefix(upper, "SELECT") {
		return nil
	}
	rest := strings.TrimSpace(trimmed[len("SELECT"):])
	restUpper := strings.ToUpper(rest)
	if strings.HasPrefix(restUpper, "DISTINCT") && (len(rest) == len("DISTINCT") || isSQLSpace(rest[len("DISTINCT")])) {
		rest = strings.TrimSpace(rest[len("DISTINCT"):])
	} else if strings.HasPrefix(restUpper, "ALL") && (len(rest) == len("ALL") || isSQLSpace(rest[len("ALL")])) {
		rest = strings.TrimSpace(rest[len("ALL"):])
	}
	idxFrom := findTopLevelFrom("SELECT " + rest)
	selectList := rest
	if idxFrom != -1 {
		selectList = strings.TrimSpace(rest[:idxFrom-len("SELECT ")])
	} else {
		selectList = strings.TrimSpace(strings.TrimSuffix(rest, ";"))
	}
	if selectList == "" {
		return nil
	}
	return splitTopLevelArgs(selectList)
}

func extractColumnAliasOrName(colExpr string) string {
	expr := strings.TrimSpace(colExpr)
	upper := strings.ToUpper(expr)
	depth := 0
	lastAsIdx := -1
	for i := 0; i < len(upper); {
		ch := upper[i]
		if ch == '\'' || ch == '"' || ch == '`' {
			i = skipQuotedSpan(upper, i)
			continue
		}
		if ch == '(' {
			depth++
			i++
			continue
		}
		if ch == ')' {
			if depth > 0 {
				depth--
			}
			i++
			continue
		}
		if depth == 0 && matchKeywordAt(upper, i, "AS") {
			lastAsIdx = i
		}
		i++
	}
	if lastAsIdx != -1 {
		alias := strings.TrimSpace(expr[lastAsIdx+2:])
		return strings.Trim(alias, "`\"'")
	}
	// Handle space-separated trailing alias like `COALESCE(x, 0) total` or `a.balance bal`
	lastSpaceAtDepth0 := -1
	depth = 0
	for i := 0; i < len(expr); {
		ch := expr[i]
		if ch == '\'' || ch == '"' || ch == '`' {
			i = skipQuotedSpan(expr, i)
			continue
		}
		if ch == '(' {
			depth++
			i++
			continue
		}
		if ch == ')' {
			if depth > 0 {
				depth--
			}
			i++
			continue
		}
		if depth == 0 && isSQLSpace(ch) {
			lastSpaceAtDepth0 = i
		}
		i++
	}
	if lastSpaceAtDepth0 != -1 {
		trailing := strings.Trim(strings.TrimSpace(expr[lastSpaceAtDepth0+1:]), "`\"'")
		before := strings.TrimSpace(expr[:lastSpaceAtDepth0])
		if isValidImplicitSQLAlias(before, trailing) {
			return trailing
		}
	}
	if dotIdx := strings.LastIndexByte(expr, '.'); dotIdx != -1 && !strings.ContainsAny(expr[dotIdx+1:], "() ") {
		return strings.Trim(expr[dotIdx+1:], "`\"'")
	}
	return strings.Trim(expr, "`\"'")
}

func isValidImplicitSQLAlias(before, trailing string) bool {
	if before == "" || trailing == "" {
		return false
	}
	first := trailing[0]
	if !((first >= 'a' && first <= 'z') || (first >= 'A' && first <= 'Z') || first == '_') {
		return false
	}
	for i := 0; i < len(trailing); i++ {
		if !isIdentByte(trailing[i]) {
			return false
		}
	}
	switch strings.ToUpper(trailing) {
	case "END", "NULL", "TRUE", "FALSE", "AND", "OR", "NOT", "IS", "ASC", "DESC",
		"CASE", "WHEN", "THEN", "ELSE", "IN", "LIKE", "BETWEEN", "FROM", "AS":
		return false
	}
	lastCh := before[len(before)-1]
	switch lastCh {
	case '+', '-', '*', '/', '%', '=', '<', '>', '!', '|', '&', '^', ',', '(':
		return false
	}
	// Check trailing word of `before` is not a prefix keyword
	wordStart := len(before)
	for wordStart > 0 && isIdentByte(before[wordStart-1]) {
		wordStart--
	}
	prevWord := strings.ToUpper(before[wordStart:])
	switch prevWord {
	case "NOT", "DISTINCT", "ALL", "CASE", "WHEN", "THEN", "ELSE", "AND", "OR", "IS", "IN", "LIKE", "BETWEEN", "AS":
		return false
	}
	return true
}

func matchColumnsToStructFields(cols []string, ls *localStructInfo) ([]structFieldInfo, bool) {
	if ls == nil || len(cols) == 0 {
		return nil, false
	}
	var matched []structFieldInfo
	allMatched := true
	for _, col := range cols {
		colName := strings.ToLower(extractColumnAliasOrName(col))
		if fi, ok := ls.FieldByCol[colName]; ok {
			matched = append(matched, fi)
			continue
		}
		allMatched = false
		break
	}
	if allMatched && len(matched) == len(cols) {
		return matched, true
	}
	if len(cols) == len(ls.Fields) {
		return ls.Fields, true
	}
	return nil, false
}

func resolveDestIdentName(expr ast.Expr) string {
	if expr == nil {
		return ""
	}
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
			continue
		case *ast.UnaryExpr:
			if e.Op == token.AND {
				expr = e.X
				continue
			}
		case *ast.StarExpr:
			expr = e.X
			continue
		}
		break
	}
	if id, ok := expr.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

func resolveModelExprTableName(proc *parser.Procedure, arg ast.Expr, varCtx *procVarContext) string {
	if arg == nil {
		return ""
	}
	if u, ok := arg.(*ast.UnaryExpr); ok && u.Op == token.AND {
		arg = u.X
	}
	if id, ok := arg.(*ast.Ident); ok {
		if varCtx != nil {
			if ls, ok := varCtx.LocalStructs[id.Name]; ok && ls.TableName != "" {
				return ls.TableName
			}
			if varCtx.ReturnVarNames[id.Name] && varCtx.ReturnStruct != nil && varCtx.ReturnStruct.TableName != "" {
				return varCtx.ReturnStruct.TableName
			}
		}
		if proc != nil && proc.InlinedVarTypes != nil {
			if t, ok := proc.InlinedVarTypes[id.Name]; ok {
				if tbl := parser.ResolveTypeTableName(proc.Program, t); tbl != "" {
					return tbl
				}
			}
		}
	}
	if comp, ok := arg.(*ast.CompositeLit); ok {
		typeName := ""
		switch te := comp.Type.(type) {
		case *ast.Ident:
			typeName = te.Name
		case *ast.SelectorExpr:
			typeName = te.Sel.Name
		}
		if typeName != "" {
			if tbl := findASTTableNameMethod(proc, typeName); tbl != "" {
				return tbl
			}
			return parser.DefaultGormTableName(typeName)
		}
	}
	return ""
}

type gormChainStep struct {
	name string
	call *ast.CallExpr
}

type gormWhereTerm struct {
	op   string // "AND" or "OR"
	cond string
}

func isGormChainMethod(name string) bool {
	switch name {
	case "WithContext", "Exec", "Raw", "Table", "Model",
		"Select", "Distinct", "Where", "Or", "Not", "Joins",
		"Group", "Having", "Order", "Limit", "Offset", "Clauses",
		"Row", "Scan", "First", "Take", "Last", "Find", "Pluck", "Count":
		return true
	}
	return false
}

// parseGormQueryChain parses raw GORM Exec/Raw calls, .Row().Scan(...) chains,
// and idiomatic GORM query builder chains into a dialect-normalized SQL statement.
func parseGormQueryChain(
	proc *parser.Procedure,
	expr ast.Expr,
	dialect string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(varName string, fi structFieldInfo),
) *gormParsedQuery {
	if expr == nil {
		return nil
	}
	if sel, ok := expr.(*ast.SelectorExpr); ok && sel.Sel.Name == "Error" {
		expr = sel.X
	}
	outerCall, ok := expr.(*ast.CallExpr)
	if !ok {
		return nil
	}

	// Collect chain steps outermost -> innermost
	var revSteps []gormChainStep
	cur := outerCall
	for cur != nil {
		sel, ok := cur.Fun.(*ast.SelectorExpr)
		if !ok {
			return nil
		}
		if !isGormChainMethod(sel.Sel.Name) {
			return nil
		}
		revSteps = append(revSteps, gormChainStep{name: sel.Sel.Name, call: cur})
		if nextCall, ok := sel.X.(*ast.CallExpr); ok {
			cur = nextCall
		} else {
			cur = nil
		}
	}
	if len(revSteps) == 0 {
		return nil
	}

	// Reverse to innermost -> outermost
	steps := make([]gormChainStep, len(revSteps))
	for i := range revSteps {
		steps[i] = revSteps[len(revSteps)-1-i]
	}

	last := steps[len(steps)-1]

	// Helper to normalize SQL for target dialect
	normalizeSQL := func(q string, isMultiline bool) string {
		if dialect == "mysql" {
			q = normalizeQueryForMySQL(q)
		} else {
			q = normalizeQueryForPostgres(q)
		}
		if isMultiline {
			q = dedentSQL(q)
		} else {
			q = strings.ReplaceAll(q, "\t", " ")
		}
		return strings.TrimSpace(q)
	}

	// Helper to substitute args into a SQL fragment
	applyArgs := func(fragment string, args []ast.Expr) string {
		if len(args) == 0 {
			return fragment
		}
		var vals []string
		for _, a := range args {
			vals = append(vals, extractArg(a))
		}
		return substitutePlaceholders(fragment, vals)
	}

	// 1. Check for Raw / Exec based chains (e.g. tx.Exec(...), tx.Raw(...), tx.Raw(...).Scan(&x), tx.Raw(...).Row().Scan(&a, &b))
	if steps[0].name == "WithContext" && len(steps) > 1 {
		steps = steps[1:]
	}
	if steps[0].name == "Exec" || steps[0].name == "Raw" {
		rawCall := steps[0].call
		if len(rawCall.Args) == 0 {
			return nil
		}
		rawSQL, ok := extractSQLStringLit(rawCall.Args[0])
		if !ok {
			return nil
		}
		isMultiline := strings.Contains(rawSQL, "\n")
		query := rawSQL
		if dialect == "mysql" {
			query = normalizeQueryForMySQL(query)
			if isMultiline {
				query = dedentSQL(query)
			}
			query = applyArgs(query, rawCall.Args[1:])
		} else {
			query = applyArgs(query, rawCall.Args[1:])
			query = normalizeQueryForPostgres(query)
			if isMultiline {
				query = dedentSQL(query)
			}
		}
		query = strings.TrimSpace(query)

		// Pattern B: tx.Raw("SELECT ...", args...).Row().Scan(&a, &b)
		if len(steps) >= 3 && steps[len(steps)-2].name == "Row" && last.name == "Scan" {
			var outs []string
			for _, arg := range last.call.Args {
				outs = append(outs, extractArg(arg))
			}
			return &gormParsedQuery{
				Kind:        gormQuerySelectInto,
				SQL:         query,
				IsMultiline: isMultiline,
				IntoVars:    outs,
			}
		}

		// Pattern C: tx.Raw("SELECT ...", args...).Scan(&dest)
		if len(steps) >= 2 && last.name == "Scan" && len(last.call.Args) == 1 {
			destName := resolveDestIdentName(last.call.Args[0])
			isRetOrSlice := destName != "" && varCtx != nil && (varCtx.SliceVars[destName] || (varCtx.ReturnVarNames[destName] && varCtx.ReturnStruct != nil))
			if !isRetOrSlice && strings.HasPrefix(strings.ToUpper(query), "SELECT") {
				cols := splitSelectTopLevelColumns(query)
				if destName != "" && varCtx != nil && varCtx.LocalStructs[destName] != nil {
					ls := varCtx.LocalStructs[destName]
					if matchedFields, ok := matchColumnsToStructFields(cols, ls); ok {
						var outs []string
						for _, fi := range matchedFields {
							declareStructField(destName, fi)
							outs = append(outs, "v_"+destName+"_"+fi.GoName)
						}
						return &gormParsedQuery{
							Kind:        gormQuerySelectInto,
							SQL:         query,
							IsMultiline: isMultiline,
							IntoVars:    outs,
						}
					}
				} else if len(cols) == 1 && strings.TrimSpace(cols[0]) != "*" && !strings.HasSuffix(strings.TrimSpace(cols[0]), ".*") {
					return &gormParsedQuery{
						Kind:        gormQuerySelectInto,
						SQL:         query,
						IsMultiline: isMultiline,
						IntoVars:    []string{extractArg(last.call.Args[0])},
					}
				}
			}
		}

		if strings.HasPrefix(strings.ToUpper(query), "SELECT") {
			return &gormParsedQuery{
				Kind:        gormQuerySelectResult,
				SQL:         query,
				IsMultiline: isMultiline,
			}
		}
		return &gormParsedQuery{
			Kind:        gormQueryExec,
			SQL:         query,
			IsMultiline: isMultiline,
		}
	}

	// 2. GORM Query Builder Chain
	// Must end in a terminal read/scan method: Scan, Row().Scan, First, Take, Last, Find, Pluck, Count
	hasRow := len(steps) >= 2 && steps[len(steps)-2].name == "Row" && last.name == "Scan"
	switch last.name {
	case "Scan", "First", "Take", "Last", "Find", "Pluck", "Count":
		// valid terminal
	default:
		return nil
	}

	var (
		tableName     string
		selectExpr    string
		distinct      bool
		whereTerms    []gormWhereTerm
		joins         []string
		groupBy       string
		havingClauses []string
		orders        []string
		limitExpr     string
		hasLimit      bool
		offsetExpr    string
		lockingClause string
	)

	addWhereCond := func(op string, cond string, negate bool) {
		cond = strings.TrimSpace(cond)
		if cond == "" {
			return
		}
		if negate {
			cond = "NOT (" + cond + ")"
		}
		whereTerms = append(whereTerms, gormWhereTerm{op: op, cond: cond})
	}

	addInlineConds := func(condArgs []ast.Expr, pkCol string) {
		if len(condArgs) == 0 {
			return
		}
		if strLit, ok := extractSQLStringLit(condArgs[0]); ok {
			if len(condArgs) > 1 || strings.ContainsAny(strLit, " \t\n\r?=<>()") {
				addWhereCond("AND", applyArgs(strLit, condArgs[1:]), false)
				return
			}
		}
		if pkCol == "" {
			pkCol = "id"
		}
		addWhereCond("AND", fmt.Sprintf("%s = %s", pkCol, extractArg(condArgs[0])), false)
	}

	builderEnd := len(steps) - 1
	if hasRow {
		builderEnd = len(steps) - 2
	}

	for i := 0; i < builderEnd; i++ {
		st := steps[i]
		args := st.call.Args
		switch st.name {
		case "WithContext":
			// pass-through
		case "Table":
			if len(args) > 0 {
				if tbl, ok := extractSQLStringLit(args[0]); ok {
					tableName = applyArgs(tbl, args[1:])
				}
			}
		case "Model":
			if len(args) > 0 {
				if tbl := proc.ResolveModelTableName(st.call); tbl != "" {
					tableName = tbl
				} else if tbl := resolveModelExprTableName(proc, args[0], varCtx); tbl != "" {
					tableName = tbl
				}
			}
		case "Select":
			if len(args) > 0 {
				if s0, ok := extractSQLStringLit(args[0]); ok {
					if countPlaceholdersOutsideQuotes(s0) > 0 {
						selectExpr = applyArgs(s0, args[1:])
					} else if len(args) > 1 {
						parts := []string{s0}
						allStr := true
						for _, a := range args[1:] {
							if s, ok := extractSQLStringLit(a); ok {
								parts = append(parts, s)
							} else {
								allStr = false
								break
							}
						}
						if allStr {
							selectExpr = strings.Join(parts, ", ")
						} else {
							selectExpr = s0
						}
					} else {
						selectExpr = s0
					}
				}
			}
		case "Distinct":
			distinct = true
			if len(args) > 0 {
				var parts []string
				for _, a := range args {
					if s, ok := extractSQLStringLit(a); ok {
						parts = append(parts, s)
					}
				}
				if len(parts) > 0 {
					selectExpr = strings.Join(parts, ", ")
				}
			}
		case "Where":
			if len(args) > 0 {
				if cond, ok := extractSQLStringLit(args[0]); ok {
					addWhereCond("AND", applyArgs(cond, args[1:]), false)
				}
			}
		case "Or":
			if len(args) > 0 {
				if cond, ok := extractSQLStringLit(args[0]); ok {
					addWhereCond("OR", applyArgs(cond, args[1:]), false)
				}
			}
		case "Not":
			if len(args) > 0 {
				if cond, ok := extractSQLStringLit(args[0]); ok {
					addWhereCond("AND", applyArgs(cond, args[1:]), true)
				}
			}
		case "Joins":
			if len(args) > 0 {
				if j, ok := extractSQLStringLit(args[0]); ok {
					joins = append(joins, applyArgs(j, args[1:]))
				}
			}
		case "Group":
			if len(args) > 0 {
				if g, ok := extractSQLStringLit(args[0]); ok {
					groupBy = strings.TrimSpace(g)
				}
			}
		case "Having":
			if len(args) > 0 {
				if h, ok := extractSQLStringLit(args[0]); ok {
					havingClauses = append(havingClauses, applyArgs(h, args[1:]))
				}
			}
		case "Order":
			if len(args) > 0 {
				if o, ok := extractSQLStringLit(args[0]); ok {
					orders = append(orders, strings.TrimSpace(o))
				}
			}
		case "Limit":
			if len(args) > 0 {
				val := strings.TrimSpace(extractArg(args[0]))
				if val == "-1" {
					hasLimit = false
					limitExpr = ""
				} else {
					hasLimit = true
					limitExpr = val
				}
			}
		case "Offset":
			if len(args) > 0 {
				val := strings.TrimSpace(extractArg(args[0]))
				if val != "-1" {
					offsetExpr = val
				}
			}
		case "Clauses":
			for _, a := range args {
				if lc := parseLockingClause(a); lc != "" {
					lockingClause = lc
				}
			}
		}
	}

	// Determine destination & terminal behavior
	var (
		destExpr   ast.Expr
		destName   string
		intoVars   []string
		isInto     bool
		destStruct *localStructInfo
	)

	switch last.name {
	case "Scan":
		if hasRow {
			isInto = true
			for _, arg := range last.call.Args {
				intoVars = append(intoVars, extractArg(arg))
			}
		} else if len(last.call.Args) >= 1 {
			destExpr = last.call.Args[0]
			destName = resolveDestIdentName(destExpr)
		}
	case "First", "Take", "Last":
		if len(last.call.Args) >= 1 {
			destExpr = last.call.Args[0]
			destName = resolveDestIdentName(destExpr)
		}
		if !hasLimit {
			hasLimit = true
			limitExpr = "1"
		}
	case "Find":
		if len(last.call.Args) >= 1 {
			destExpr = last.call.Args[0]
			destName = resolveDestIdentName(destExpr)
		}
	case "Pluck":
		if len(last.call.Args) >= 2 {
			if col, ok := extractSQLStringLit(last.call.Args[0]); ok {
				selectExpr = strings.TrimSpace(col)
			}
			destExpr = last.call.Args[1]
			destName = resolveDestIdentName(destExpr)
		}
	case "Count":
		if distinct && selectExpr != "" {
			selectExpr = fmt.Sprintf("COUNT(DISTINCT %s)", selectExpr)
			distinct = false
		} else {
			selectExpr = "COUNT(*)"
		}
		if len(last.call.Args) >= 1 {
			isInto = true
			intoVars = []string{extractArg(last.call.Args[0])}
		}
	}

	// Inspect destination metadata (return struct/slice vs local struct vs local scalar)
	isRetOrSlice := false
	if destName != "" && varCtx != nil {
		if varCtx.SliceVars[destName] || (varCtx.ReturnVarNames[destName] && varCtx.ReturnStruct != nil) {
			isRetOrSlice = true
			if varCtx.ReturnStruct != nil {
				destStruct = varCtx.ReturnStruct
			}
		} else if ls, ok := varCtx.LocalStructs[destName]; ok {
			destStruct = ls
		}
	}

	// Infer table name from dest struct if Table/Model was not explicitly specified
	if tableName == "" && destStruct != nil && destStruct.TableName != "" {
		tableName = destStruct.TableName
	}
	if tableName == "" {
		return nil
	}

	// Determine primary key column for inline PK conditions / Last ordering
	pkCol := ""
	if destStruct != nil {
		for _, fi := range destStruct.Fields {
			if fi.IsPrimaryKey {
				pkCol = fi.Column
				break
			}
		}
		if pkCol == "" && len(destStruct.Fields) > 0 {
			for _, fi := range destStruct.Fields {
				if strings.EqualFold(fi.Column, "id") {
					pkCol = fi.Column
					break
				}
			}
		}
	}

	// Determine optional table qualifier prefix when Select uses `alias.*`
	wildcardPrefix := ""
	trimmedSelInit := strings.TrimSpace(selectExpr)
	if strings.HasSuffix(trimmedSelInit, ".*") && !strings.Contains(trimmedSelInit, ",") {
		wildcardPrefix = strings.TrimSuffix(trimmedSelInit, "*")
	}

	// Apply inline conditions for First/Take/Last/Find (e.g. First(&acct, "id = ?", id))
	if (last.name == "First" || last.name == "Take" || last.name == "Last" || last.name == "Find") && len(last.call.Args) > 1 {
		qualifiedPK := pkCol
		if qualifiedPK == "" {
			qualifiedPK = "id"
		}
		addInlineConds(last.call.Args[1:], wildcardPrefix+qualifiedPK)
	}

	// For First/Last without explicit Order, order by primary key ASC/DESC if known (matching GORM semantics)
	if len(orders) == 0 && pkCol != "" {
		if last.name == "First" {
			orders = append(orders, wildcardPrefix+pkCol+" ASC")
		} else if last.name == "Last" {
			orders = append(orders, wildcardPrefix+pkCol+" DESC")
		}
	}

	// Determine SELECT projection and INTO targets
	if !hasRow && last.name != "Count" {
		if isRetOrSlice {
			isInto = false
			if trimmedSelInit == "" || trimmedSelInit == "*" || wildcardPrefix != "" {
				if destStruct != nil && len(destStruct.Fields) > 0 {
					var cols []string
					for _, fi := range destStruct.Fields {
						cols = append(cols, wildcardPrefix+fi.Column)
					}
					selectExpr = strings.Join(cols, ", ")
				} else if trimmedSelInit == "" {
					selectExpr = "*"
				}
			}
		} else if destStruct != nil {
			// Scanning into a local non-return struct variable -> flatten to v_<var>_<Field>
			isInto = true
			if trimmedSelInit == "" || trimmedSelInit == "*" || wildcardPrefix != "" {
				var cols []string
				for _, fi := range destStruct.Fields {
					cols = append(cols, wildcardPrefix+fi.Column)
					declareStructField(destStruct.VarName, fi)
					intoVars = append(intoVars, "v_"+destStruct.VarName+"_"+fi.GoName)
				}
				selectExpr = strings.Join(cols, ", ")
			} else {
				cols := splitTopLevelArgs(selectExpr)
				if matchedFields, ok := matchColumnsToStructFields(cols, destStruct); ok {
					for _, fi := range matchedFields {
						declareStructField(destStruct.VarName, fi)
						intoVars = append(intoVars, "v_"+destStruct.VarName+"_"+fi.GoName)
					}
				} else {
					// Fallback: select all struct columns and rebuild selectExpr so column count matches INTO count
					var fallbackCols []string
					for _, fi := range destStruct.Fields {
						fallbackCols = append(fallbackCols, fi.Column)
						declareStructField(destStruct.VarName, fi)
						intoVars = append(intoVars, "v_"+destStruct.VarName+"_"+fi.GoName)
					}
					selectExpr = strings.Join(fallbackCols, ", ")
				}
			}
		} else if destExpr != nil {
			// Scanning into a local scalar variable or parameter pointer
			isInto = true
			intoVars = []string{extractArg(destExpr)}
		}
	}

	if selectExpr == "" {
		selectExpr = "*"
	}

	// Assemble SQL SELECT query
	var sb strings.Builder
	sb.WriteString("SELECT ")
	if distinct {
		sb.WriteString("DISTINCT ")
	}
	sb.WriteString(selectExpr)
	sb.WriteString(" FROM ")
	sb.WriteString(tableName)
	for _, j := range joins {
		sb.WriteString(" ")
		sb.WriteString(strings.TrimSpace(j))
	}
	if len(whereTerms) > 0 {
		sb.WriteString(" WHERE ")
		whereExpr := ""
		hasTopOr := false
		for idx, wt := range whereTerms {
			cond := wt.cond
			if idx == 0 {
				whereExpr = cond
				hasTopOr = hasTopLevelOR(cond)
				continue
			}
			if wt.op == "AND" {
				if hasTopOr {
					whereExpr = "(" + whereExpr + ")"
					hasTopOr = false
				}
				if hasTopLevelOR(cond) {
					cond = "(" + cond + ")"
				}
				whereExpr += " AND " + cond
			} else {
				whereExpr += " OR " + cond
				hasTopOr = true
			}
		}
		sb.WriteString(whereExpr)
	}
	if groupBy != "" {
		sb.WriteString(" GROUP BY ")
		sb.WriteString(groupBy)
	}
	if len(havingClauses) > 0 {
		sb.WriteString(" HAVING ")
		sb.WriteString(strings.Join(havingClauses, " AND "))
	}
	if len(orders) > 0 {
		sb.WriteString(" ORDER BY ")
		sb.WriteString(strings.Join(orders, ", "))
	}
	if hasLimit && limitExpr != "" {
		sb.WriteString(" LIMIT ")
		sb.WriteString(limitExpr)
	}
	if offsetExpr != "" {
		sb.WriteString(" OFFSET ")
		sb.WriteString(offsetExpr)
	}
	if lockingClause != "" {
		sb.WriteString(" ")
		sb.WriteString(lockingClause)
	}

	finalSQL := normalizeSQL(sb.String(), false)
	if isInto {
		return &gormParsedQuery{
			Kind:     gormQuerySelectInto,
			SQL:      finalSQL,
			IntoVars: intoVars,
		}
	}
	return &gormParsedQuery{
		Kind: gormQuerySelectResult,
		SQL:  finalSQL,
	}
}

// emitMySQLSelectIntoQuery emits a MySQL SELECT ... INTO statement from a normalized query string and target vars.
func emitMySQLSelectIntoQuery(bodyBuf *bytes.Buffer, query string, outs []string, isMultiline bool) {
	idxFrom := findTopLevelFrom(query)
	if idxFrom == -1 {
		selectPart := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(query), ";"))
		if isMultiline {
			bodyBuf.WriteString(fmt.Sprintf("%s\nINTO %s;\n", selectPart, strings.Join(outs, ", ")))
		} else {
			bodyBuf.WriteString(fmt.Sprintf("%s INTO %s;\n", selectPart, strings.Join(outs, ", ")))
		}
		return
	}
	selectPart := strings.TrimSpace(query[:idxFrom])
	fromPart := strings.TrimSpace(query[idxFrom:])
	if isMultiline {
		bodyBuf.WriteString(fmt.Sprintf("%s\nINTO %s\n%s;\n", selectPart, strings.Join(outs, ", "), fromPart))
	} else {
		bodyBuf.WriteString(fmt.Sprintf("%s INTO %s %s;\n", selectPart, strings.Join(outs, ", "), fromPart))
	}
}

// emitPostgresSelectIntoQuery emits a PL/pgSQL SELECT ... INTO wrapped in a sub-block that
// preserves target variables' prior values when 0 rows are returned (matching Go and MySQL semantics).
func emitPostgresSelectIntoQuery(bodyBuf *bytes.Buffer, query string, outs []string, isMultiline bool) {
	idxFrom := findTopLevelFrom(query)
	var selectPart, fromPart string
	if idxFrom == -1 {
		selectPart = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(query), ";"))
		fromPart = ""
	} else {
		selectPart = strings.TrimSpace(query[:idxFrom])
		fromPart = strings.TrimSpace(query[idxFrom:])
		if strings.EqualFold(strings.TrimSuffix(fromPart, ";"), "FROM dual") {
			fromPart = ""
		}
	}

	if len(outs) == 0 {
		if fromPart == "" {
			bodyBuf.WriteString(fmt.Sprintf("%s;\n", selectPart))
		} else if isMultiline {
			bodyBuf.WriteString(fmt.Sprintf("%s\n%s;\n", selectPart, fromPart))
		} else {
			bodyBuf.WriteString(fmt.Sprintf("%s %s;\n", selectPart, fromPart))
		}
		return
	}

	var selectStmt string
	if fromPart == "" {
		if isMultiline {
			selectStmt = fmt.Sprintf("%s\nINTO %s;", selectPart, strings.Join(outs, ", "))
		} else {
			selectStmt = fmt.Sprintf("%s INTO %s;", selectPart, strings.Join(outs, ", "))
		}
	} else if isMultiline {
		selectStmt = fmt.Sprintf("%s\nINTO %s\n%s;", selectPart, strings.Join(outs, ", "), fromPart)
	} else {
		selectStmt = fmt.Sprintf("%s INTO %s %s;", selectPart, strings.Join(outs, ", "), fromPart)
	}

	bodyBuf.WriteString("DECLARE\n")
	for i, outVar := range outs {
		bodyBuf.WriteString(fmt.Sprintf("\t_prev_%d %s%%TYPE := %s;\n", i, outVar, outVar))
	}
	bodyBuf.WriteString("BEGIN\n")
	for _, line := range strings.Split(selectStmt, "\n") {
		bodyBuf.WriteString("\t" + line + "\n")
	}
	bodyBuf.WriteString("\tIF NOT FOUND THEN\n")
	for i, outVar := range outs {
		bodyBuf.WriteString(fmt.Sprintf("\t\t%s := _prev_%d;\n", outVar, i))
	}
	bodyBuf.WriteString("\tEND IF;\n")
	bodyBuf.WriteString("END;\n")
}
