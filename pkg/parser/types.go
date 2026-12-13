package parser

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strconv"
	"strings"
)

var gormGenericAPITypes = map[string]bool{
	"Interface":                  true,
	"ChainInterface":             true,
	"ExecInterface":              true,
	"CreateInterface":            true,
	"SetUpdateOnlyInterface":     true,
	"SetCreateOrUpdateInterface": true,
	"JoinBuilder":                true,
	"PreloadBuilder":             true,
}

var gormSQLMethodNames = map[string]bool{
	"Exec": true, "Raw": true, "SelectInto": true, "Transaction": true,
	"Table": true, "Model": true, "First": true, "Take": true, "Last": true,
	"Find": true, "Pluck": true, "Count": true, "Scan": true, "Row": true, "Rows": true,
	"InnerJoins": true, "Unscoped": true, "Omit": true, "G": true,
	"Create": true, "CreateInBatches": true, "Save": true,
	"Update": true, "Updates": true, "UpdateColumn": true, "UpdateColumns": true, "Delete": true,
}

var gormQueryArgMethods = map[string]bool{
	"Where": true, "Or": true, "Not": true, "Select": true, "Omit": true, "Distinct": true,
	"Find": true, "First": true, "Take": true, "Last": true, "Scan": true, "Pluck": true,
	"Joins": true, "InnerJoins": true, "Having": true, "Order": true, "Clauses": true,
	"Raw": true, "Exec": true, "Table": true, "Model": true, "Group": true, "G": true,
	"AssociationFrom": true, "Has": true,
	"Create": true, "CreateInBatches": true, "Save": true,
	"Update": true, "Updates": true, "UpdateColumn": true, "UpdateColumns": true, "Delete": true,
	"AssignmentColumns": true, "Assignments": true, "Expr": true,
}

var basicKindNames = map[types.BasicKind]string{
	types.Bool:         "bool",
	types.UntypedBool:  "bool",
	types.Int:          "int64",
	types.UntypedInt:   "int64",
	types.Int8:         "int8",
	types.Int16:        "int16",
	types.Int32:        "int32",
	types.UntypedRune:  "int32",
	types.Int64:        "int64",
	types.Uint:         "uint64",
	types.Uint8:        "uint8",
	types.Uint16:       "uint16",
	types.Uint32:       "uint32",
	types.Uint64:       "uint64",
	types.Float32:      "float32",
	types.Float64:      "float64",
	types.UntypedFloat: "float64",
}

func unwrapNamed(t types.Type) *types.Named {
	if t == nil {
		return nil
	}
	if ptr, ok := t.(*types.Pointer); ok {
		t = ptr.Elem()
	}
	named, _ := t.(*types.Named)
	return named
}

func unwrapStructType(t types.Type) (*types.Struct, bool) {
	for t != nil {
		ptr, ok := t.(*types.Pointer)
		if !ok {
			break
		}
		t = ptr.Elem()
	}
	if t == nil {
		return nil, false
	}
	st, ok := t.Underlying().(*types.Struct)
	return st, ok
}

func isNamedTypeInPkg(t types.Type, pkgPath, name string) bool {
	named := unwrapNamed(t)
	if named == nil || named.Obj() == nil || named.Obj().Pkg() == nil {
		return false
	}
	return named.Obj().Name() == name && named.Obj().Pkg().Path() == pkgPath
}

func embedsBaseService(t types.Type) bool {
	named := unwrapNamed(t)
	if named == nil {
		return false
	}
	st, ok := named.Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for i := 0; i < st.NumFields(); i++ {
		f := st.Field(i)
		if !f.Embedded() {
			continue
		}
		fNamed := unwrapNamed(f.Type())
		if fNamed != nil && fNamed.Obj() != nil && fNamed.Obj().Name() == "BaseService" {
			if pkg := fNamed.Obj().Pkg(); pkg != nil && (isGormprocPkgPath(pkg.Path()) || pkg.Name() == "gormproc") {
				return true
			}
		}
		if embedsBaseService(f.Type()) {
			return true
		}
	}
	return false
}

func isGormDBType(t types.Type) bool {
	return isNamedTypeInPkg(t, "gorm.io/gorm", "DB")
}

func isSQLRowType(t types.Type) bool {
	return isNamedTypeInPkg(t, "database/sql", "Row")
}

func isSQLRowsType(t types.Type) bool {
	return isNamedTypeInPkg(t, "database/sql", "Rows")
}

func isGormDeletedAtType(t types.Type) bool {
	return isNamedTypeInPkg(t, "gorm.io/gorm", "DeletedAt")
}

func isContextType(t types.Type) bool {
	return isNamedTypeInPkg(t, "context", "Context")
}

func isGormGenericAPIType(t types.Type) bool {
	named := unwrapNamed(t)
	if named == nil || named.Obj() == nil || named.Obj().Pkg() == nil {
		return false
	}
	return named.Obj().Pkg().Path() == "gorm.io/gorm" && gormGenericAPITypes[named.Obj().Name()]
}

func isStdScalarStruct(t types.Type) bool {
	if isGormDeletedAtType(t) {
		return true
	}
	named := unwrapNamed(t)
	if named == nil || named.Obj() == nil || named.Obj().Pkg() == nil {
		return false
	}
	pkgPath := named.Obj().Pkg().Path()
	return pkgPath == "time" || pkgPath == "database/sql"
}

func isGormClauseType(t types.Type) bool {
	named := unwrapNamed(t)
	if named == nil || named.Obj() == nil || named.Obj().Pkg() == nil {
		return false
	}
	return named.Obj().Pkg().Path() == "gorm.io/gorm/clause"
}

func isErrorType(t types.Type) bool {
	return t != nil && t.String() == "error"
}

func isNonErrorInterface(t types.Type) bool {
	if t == nil || isErrorType(t) || isContextType(t) || isGormGenericAPIType(t) || isGormClauseType(t) {
		return false
	}
	_, ok := t.Underlying().(*types.Interface)
	return ok
}

func isTablerMethod(fn *types.Func) bool {
	if fn.Name() != "TableName" {
		return false
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok {
		return false
	}
	return (sig.Params() == nil || sig.Params().Len() == 0) &&
		sig.Results() != nil && sig.Results().Len() == 1 &&
		sig.Results().At(0).Type().String() == "string"
}

func hasNonTablerMethod(named *types.Named) bool {
	checkSet := func(ms *types.MethodSet) bool {
		for i := 0; i < ms.Len(); i++ {
			fn, ok := ms.At(i).Obj().(*types.Func)
			if ok && !isTablerMethod(fn) {
				return true
			}
		}
		return false
	}
	return checkSet(types.NewMethodSet(named)) || checkSet(types.NewMethodSet(types.NewPointer(named)))
}

func isHelperOrServiceStruct(t types.Type) bool {
	if t == nil || isGormDBType(t) || isContextType(t) || isGormClauseType(t) ||
		isGormGenericAPIType(t) || isSQLRowType(t) || isSQLRowsType(t) || isStdScalarStruct(t) {
		return false
	}
	named := unwrapNamed(t)
	if named == nil {
		return false
	}
	st, ok := named.Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for i := 0; i < st.NumFields(); i++ {
		ft := st.Field(i).Type()
		if isGormDBType(ft) || isNonErrorInterface(ft) {
			return true
		}
		if _, isSig := ft.Underlying().(*types.Signature); isSig {
			return true
		}
	}
	return hasNonTablerMethod(named)
}

func isFactoryStructReturn(t types.Type) bool {
	if t == nil {
		return false
	}
	if ptr, ok := t.(*types.Pointer); ok {
		if _, isStruct := ptr.Elem().Underlying().(*types.Struct); isStruct {
			return true
		}
	}
	return isHelperOrServiceStruct(t)
}

func isGormQueryArgMethod(name string) bool {
	return gormQueryArgMethods[name]
}

func bodyContainsGormSQL(body *ast.BlockStmt) bool {
	if body == nil {
		return false
	}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && gormSQLMethodNames[sel.Sel.Name] {
			found = true
			return false
		}
		if idx, ok := call.Fun.(*ast.IndexExpr); ok {
			if sel, ok := idx.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "G" {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

// DefaultGormTableName converts a Go struct name (e.g. UserAccount) to GORM's default
// snake_case pluralized table name (e.g. user_accounts).
func DefaultGormTableName(name string) string {
	if name == "" {
		return ""
	}
	snake := toSnakeCase(name)
	if strings.HasSuffix(snake, "s") || strings.HasSuffix(snake, "x") || strings.HasSuffix(snake, "z") ||
		strings.HasSuffix(snake, "ch") || strings.HasSuffix(snake, "sh") {
		return snake + "es"
	}
	if strings.HasSuffix(snake, "y") && len(snake) >= 2 {
		prev := snake[len(snake)-2]
		if prev != 'a' && prev != 'e' && prev != 'i' && prev != 'o' && prev != 'u' {
			return snake[:len(snake)-1] + "ies"
		}
	}
	return snake + "s"
}

func toSnakeCase(name string) string {
	var out strings.Builder
	runes := []rune(name)
	for i, r := range runes {
		if r < 'A' || r > 'Z' {
			out.WriteRune(r)
			continue
		}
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
	}
	return out.String()
}

// ResolveTypeTableName resolves the SQL table name for a Go model type by inspecting
// its TableName() string method in prog (if present), or falling back to DefaultGormTableName.
func ResolveTypeTableName(prog *Program, t types.Type) string {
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
	named, ok := t.(*types.Named)
	if !ok || named == nil || named.Obj() == nil {
		return ""
	}
	if custom := resolveCustomTableName(prog, named); custom != "" {
		return custom
	}
	return DefaultGormTableName(named.Obj().Name())
}

func resolveCustomTableName(prog *Program, named *types.Named) string {
	if prog == nil {
		return ""
	}
	mObj, _, _ := types.LookupFieldOrMethod(named, true, named.Obj().Pkg(), "TableName")
	fnObj, ok := mObj.(*types.Func)
	if !ok || fnObj == nil {
		return ""
	}
	fi, exists := prog.Funcs[fnObj]
	if !exists || fi.Decl == nil || fi.Decl.Body == nil {
		return ""
	}
	for _, st := range fi.Decl.Body.List {
		ret, ok := st.(*ast.ReturnStmt)
		if !ok || len(ret.Results) != 1 {
			continue
		}
		lit, ok := ret.Results[0].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			continue
		}
		if unq, err := strconv.Unquote(lit.Value); err == nil && unq != "" {
			return unq
		}
	}
	return ""
}

func typeToASTExpr(t types.Type) ast.Expr {
	if t == nil {
		return &ast.Ident{Name: "string"}
	}
	if ptr, ok := t.(*types.Pointer); ok {
		return &ast.StarExpr{X: typeToASTExpr(ptr.Elem())}
	}
	if named, ok := t.(*types.Named); ok {
		if basic, isBasic := named.Underlying().(*types.Basic); isBasic {
			return basicToIdent(basic)
		}
	}
	if basic, ok := t.Underlying().(*types.Basic); ok {
		return basicToIdent(basic)
	}
	return &ast.Ident{Name: "string"}
}

func basicToIdent(b *types.Basic) *ast.Ident {
	if name, ok := basicKindNames[b.Kind()]; ok {
		return &ast.Ident{Name: name}
	}
	return &ast.Ident{Name: "string"}
}

func constToASTExpr(c *types.Const) ast.Expr {
	if c == nil || c.Val() == nil {
		return nil
	}
	val := c.Val()
	switch val.Kind() {
	case constant.Bool:
		if constant.BoolVal(val) {
			return &ast.Ident{Name: "true"}
		}
		return &ast.Ident{Name: "false"}
	case constant.String:
		return &ast.BasicLit{Kind: token.STRING, Value: fmt.Sprintf("%q", constant.StringVal(val))}
	case constant.Int:
		return signedNumericLit(token.INT, val.ExactString())
	case constant.Float:
		f, _ := constant.Float64Val(val)
		return signedNumericLit(token.FLOAT, fmt.Sprintf("%g", f))
	}
	return nil
}

func signedNumericLit(kind token.Token, s string) ast.Expr {
	if strings.HasPrefix(s, "-") {
		return &ast.UnaryExpr{
			Op: token.SUB,
			X:  &ast.BasicLit{Kind: kind, Value: s[1:]},
		}
	}
	return &ast.BasicLit{Kind: kind, Value: s}
}

func makeVarDeclStmt(name string, typExpr ast.Expr, initVal ast.Expr) ast.Stmt {
	vs := &ast.ValueSpec{
		Names: []*ast.Ident{{Name: name}},
		Type:  typExpr,
	}
	if initVal != nil {
		vs.Values = []ast.Expr{initVal}
	}
	return &ast.DeclStmt{
		Decl: &ast.GenDecl{
			Tok:   token.VAR,
			Specs: []ast.Spec{vs},
		},
	}
}

func isParamMutatedInBody(info *types.Info, paramObj types.Object, body *ast.BlockStmt) bool {
	mutated := false
	ast.Inspect(body, func(n ast.Node) bool {
		if mutated || n == nil {
			return false
		}
		switch st := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range st.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && info.Uses[id] == paramObj {
					mutated = true
					return false
				}
			}
		case *ast.IncDecStmt:
			if id, ok := st.X.(*ast.Ident); ok && info.Uses[id] == paramObj {
				mutated = true
				return false
			}
		case *ast.UnaryExpr:
			if st.Op == token.AND {
				if id, ok := st.X.(*ast.Ident); ok && info.Uses[id] == paramObj {
					mutated = true
					return false
				}
			}
		}
		return true
	})
	return mutated
}

func isSimpleImmutableArg(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.Ident, *ast.BasicLit:
		return true
	case *ast.UnaryExpr:
		return (e.Op == token.SUB || e.Op == token.AND) && isSimpleImmutableArg(e.X)
	}
	return false
}

func hasNonTailValueReturn(stmts []ast.Stmt) bool {
	effectiveLen := len(stmts)
	if effectiveLen > 1 && isNoOpReturn(stmts[effectiveLen-1]) {
		effectiveLen--
	}
	for i := 0; i < effectiveLen; i++ {
		s := stmts[i]
		if i < effectiveLen-1 {
			if containsNonErrorReturn(s) {
				return true
			}
			continue
		}
		if tailStmtHasNonTailReturn(s) {
			return true
		}
	}
	return false
}

func tailStmtHasNonTailReturn(s ast.Stmt) bool {
	switch st := s.(type) {
	case *ast.ForStmt, *ast.SwitchStmt:
		return containsNonErrorReturn(st)
	case *ast.IfStmt:
		if hasNonTailValueReturn(st.Body.List) {
			return true
		}
		switch eb := st.Else.(type) {
		case *ast.BlockStmt:
			return hasNonTailValueReturn(eb.List)
		case *ast.IfStmt:
			return hasNonTailValueReturn([]ast.Stmt{eb})
		}
	}
	return false
}

func isNoOpReturn(stmt ast.Stmt) bool {
	ret, ok := stmt.(*ast.ReturnStmt)
	if !ok {
		return false
	}
	if len(ret.Results) == 0 {
		return true
	}
	if len(ret.Results) == 1 {
		id, ok := ret.Results[0].(*ast.Ident)
		return ok && id.Name == "nil"
	}
	return false
}

func containsNonErrorReturn(stmt ast.Stmt) bool {
	found := false
	ast.Inspect(stmt, func(n ast.Node) bool {
		if found || n == nil {
			return false
		}
		ret, ok := n.(*ast.ReturnStmt)
		if ok && !isErrorPropagationReturn(ret) {
			found = true
			return false
		}
		return true
	})
	return found
}

func isErrorPropagationReturn(ret *ast.ReturnStmt) bool {
	if len(ret.Results) == 0 {
		return false
	}
	last := ret.Results[len(ret.Results)-1]
	if id, ok := last.(*ast.Ident); ok && id.Name == "err" {
		return true
	}
	if call, ok := last.(*ast.CallExpr); ok {
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "New" || sel.Sel.Name == "Errorf") {
			return true
		}
	}
	return false
}

func isBoilerplateErrCond(expr ast.Expr) bool {
	expr = unwrapParenAST(expr)
	if bin, ok := expr.(*ast.BinaryExpr); ok {
		if bin.Op == token.NEQ {
			if id, ok := bin.X.(*ast.Ident); ok && id.Name == "err" {
				return true
			}
			if id, ok := bin.Y.(*ast.Ident); ok && id.Name == "err" {
				return true
			}
		}
		if bin.Op == token.LAND {
			return isBoilerplateErrCond(bin.X) && isBoilerplateErrCond(bin.Y)
		}
	}
	un, ok := expr.(*ast.UnaryExpr)
	if !ok || un.Op != token.NOT {
		return false
	}
	call, ok := unwrapParenAST(un.X).(*ast.CallExpr)
	if !ok || len(call.Args) < 1 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Is" {
		return false
	}
	pkgId, ok := sel.X.(*ast.Ident)
	if !ok || pkgId.Name != "errors" {
		return false
	}
	arg0, ok := call.Args[0].(*ast.Ident)
	return ok && arg0.Name == "err"
}

func isBoilerplateErrIf(ifStmt *ast.IfStmt) bool {
	if ifStmt.Else != nil || !isBoilerplateErrCond(ifStmt.Cond) || len(ifStmt.Body.List) != 1 {
		return false
	}
	ret, ok := ifStmt.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) == 0 {
		return false
	}
	id, ok := ret.Results[len(ret.Results)-1].(*ast.Ident)
	return ok && id.Name == "err"
}

func stmtMaySetRetDone(stmts []ast.Stmt, retDoneName string) bool {
	if retDoneName == "" {
		return false
	}
	found := false
	for _, s := range stmts {
		ast.Inspect(s, func(n ast.Node) bool {
			if found || n == nil {
				return false
			}
			as, ok := n.(*ast.AssignStmt)
			if !ok {
				return true
			}
			for _, l := range as.Lhs {
				if id, ok := l.(*ast.Ident); ok && id.Name == retDoneName {
					found = true
					return false
				}
			}
			return true
		})
	}
	return found
}

func collectCommentsBetween(fset *token.FileSet, file *ast.File, startPos, endPos token.Pos, skipSameLine bool) []ast.Stmt {
	if file == nil || !startPos.IsValid() || !endPos.IsValid() || startPos >= endPos {
		return nil
	}
	startLine := 0
	if skipSameLine && fset != nil {
		startLine = fset.Position(startPos).Line
	}
	var out []ast.Stmt
	for _, cg := range file.Comments {
		if cg.Pos() <= startPos || cg.End() >= endPos {
			continue
		}
		if skipSameLine && fset != nil && fset.Position(cg.Pos()).Line == startLine {
			continue
		}
		var lines []string
		for _, c := range cg.List {
			if !strings.HasPrefix(strings.TrimSpace(c.Text), "//gorm:") {
				lines = append(lines, c.Text)
			}
		}
		if len(lines) == 0 {
			continue
		}
		out = append(out, &ast.ExprStmt{
			X: &ast.CallExpr{
				Fun:  &ast.Ident{Name: "__gormproc_comment__"},
				Args: []ast.Expr{&ast.BasicLit{Kind: token.STRING, Value: strconv.Quote(strings.Join(lines, "\n"))}},
			},
		})
	}
	return out
}

func cloneExprBasic(expr ast.Expr) ast.Expr {
	if expr == nil {
		return nil
	}
	switch ex := expr.(type) {
	case *ast.Ident:
		return &ast.Ident{Name: ex.Name}
	case *ast.BasicLit:
		return &ast.BasicLit{Kind: ex.Kind, Value: ex.Value}
	case *ast.StarExpr:
		return &ast.StarExpr{X: cloneExprBasic(ex.X)}
	case *ast.UnaryExpr:
		return &ast.UnaryExpr{Op: ex.Op, X: cloneExprBasic(ex.X)}
	case *ast.BinaryExpr:
		return &ast.BinaryExpr{X: cloneExprBasic(ex.X), Op: ex.Op, Y: cloneExprBasic(ex.Y)}
	case *ast.ParenExpr:
		return &ast.ParenExpr{X: cloneExprBasic(ex.X)}
	case *ast.SelectorExpr:
		return &ast.SelectorExpr{X: cloneExprBasic(ex.X), Sel: &ast.Ident{Name: ex.Sel.Name}}
	case *ast.IndexExpr:
		return &ast.IndexExpr{X: cloneExprBasic(ex.X), Index: cloneExprBasic(ex.Index)}
	case *ast.IndexListExpr:
		return &ast.IndexListExpr{X: cloneExprBasic(ex.X), Indices: cloneExprSlice(ex.Indices)}
	case *ast.ArrayType:
		return &ast.ArrayType{Len: cloneExprBasic(ex.Len), Elt: cloneExprBasic(ex.Elt)}
	case *ast.MapType:
		return &ast.MapType{Key: cloneExprBasic(ex.Key), Value: cloneExprBasic(ex.Value)}
	case *ast.KeyValueExpr:
		return &ast.KeyValueExpr{Key: cloneExprBasic(ex.Key), Value: cloneExprBasic(ex.Value)}
	case *ast.CompositeLit:
		return &ast.CompositeLit{Type: cloneExprBasic(ex.Type), Elts: cloneExprSlice(ex.Elts)}
	}
	return expr
}

func cloneExprSlice(exprs []ast.Expr) []ast.Expr {
	cloned := make([]ast.Expr, len(exprs))
	for i, e := range exprs {
		cloned[i] = cloneExprBasic(e)
	}
	return cloned
}
