package transpiler

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/token"
	"strconv"
	"strings"

	"github.com/Zvezdan95/goproc/pkg/parser"
)

// ToPostgres transpiles a parsed Go procedure into a formatted PL/pgSQL function or procedure definition.
func ToPostgres(proc *parser.Procedure, hash string) (string, error) {
	fn, err := parser.ResolveAndInline(proc)
	if err != nil {
		return "", err
	}
	if fn == nil {
		fn = proc.Func
	}
	t := newPostgresTranspiler(proc, fn, hash)
	return t.transpile(), nil
}

type postgresTranspiler struct {
	proc     *parser.Procedure
	fn       *ast.FuncDecl
	dialect  sqlDialect
	funcName string
	analysis *CallGraphAnalyzer
	varCtx   *procVarContext

	bodyBuf  bytes.Buffer
	varDecls bytes.Buffer

	params             []string
	inoutParamNames    []string
	localVarMap        map[string]bool
	paramMap           map[string]bool
	varSQLTypes        map[string]string
	declaredVars       map[string]bool
	usedConstVars      map[string]bool
	varComments        map[string]string
	returnFieldTypes   map[string]string
	topLevelInitedVars map[string]bool
	resVarTypes        map[string]string

	cursorQueries map[string]string
	cursorSeq     int

	useJSONBEnvelope bool
	isMultiModeA     bool
	jsonSlots        []multiReturnSlot
	scalarSliceVars  map[string]bool

	resFields                   []string
	resFieldSet                 map[string]bool
	hasResFieldAssignments      bool
	hasEmittedSelect            bool
	emittedResSelect            bool
	overwrittenQueries          map[ast.Expr]bool
	emittedReturnQueryCols      []returnColSpec
	hasEmittedEarlyScalarSelect bool

	loopStack     []loopContext
	loopSeq       int
	inSwitchDepth int
	stmtDepth     int
	inTxBody      bool
	scalarRetExpr string
}

func newPostgresTranspiler(proc *parser.Procedure, fn *ast.FuncDecl, hash string) *postgresTranspiler {
	analysis, _ := AnalyzeCallGraph(proc)
	t := &postgresTranspiler{
		proc:             proc,
		fn:               fn,
		dialect:          newSQLDialect("postgres"),
		funcName:         proc.SQLFullName(hash),
		analysis:         analysis,
		localVarMap:      make(map[string]bool),
		paramMap:         make(map[string]bool),
		varSQLTypes:      make(map[string]string),
		declaredVars:     make(map[string]bool),
		usedConstVars:    make(map[string]bool),
		varComments:      make(map[string]string),
		returnFieldTypes: extractReturnStructFieldTypes(proc),
		resVarTypes:      make(map[string]string),
		cursorQueries:    make(map[string]string),
		scalarSliceVars:  make(map[string]bool),
		resFieldSet:      make(map[string]bool),
	}
	if analysis != nil {
		for _, v := range analysis.LocalVars {
			t.localVarMap[v] = true
		}
		for _, p := range analysis.Parameters {
			t.paramMap[p] = true
		}
	}
	t.extractParams()
	t.registerProcConsts()
	t.varCtx = collectProcVarContext(proc, fn, analysis, "postgres")
	t.initMultiReturnModes()
	for varName, ls := range t.varCtx.LocalStructs {
		for _, fi := range ls.Fields {
			t.varSQLTypes[varName+"_"+fi.GoName] = fi.SQLType
		}
	}
	t.hasResFieldAssignments = detectResFieldAssignments(fn.Body, t.varCtx)
	t.overwrittenQueries = findOverwrittenReturnQueries(fn.Body, t.varCtx)
	return t
}

func (t *postgresTranspiler) transpile() string {
	if sqlComments := extractProcDocSQLComments(t.proc.Func); sqlComments != "" {
		t.bodyBuf.WriteString(sqlComments)
	}
	t.preCollectVarDecls()
	if t.fn.Body != nil {
		for _, stmt := range t.fn.Body.List {
			t.walkStmt(stmt)
		}
	}
	t.emitTrailingResult()
	return formatSQL(t.assembleOutput())
}

func (t *postgresTranspiler) extractParams() {
	if t.fn.Type.Params == nil {
		return
	}
	for _, field := range t.fn.Type.Params.List {
		_, isPtrParam := field.Type.(*ast.StarExpr)
		for _, name := range field.Names {
			if name.Name == "ctx" {
				continue
			}
			sqlType := resolveSQLParamType(field.Type, "postgres")
			t.varSQLTypes[name.Name] = sqlType
			if isPtrParam {
				if _, isIO := parser.ClassifyPointerParam(t.proc, name.Name); isIO {
					t.inoutParamNames = append(t.inoutParamNames, name.Name)
					t.params = append(t.params, fmt.Sprintf("INOUT p_%s %s", name.Name, sqlType))
					continue
				}
			}
			t.params = append(t.params, fmt.Sprintf("p_%s %s", name.Name, sqlType))
		}
	}
}

func (t *postgresTranspiler) initMultiReturnModes() {
	t.useJSONBEnvelope = (len(t.varCtx.MultiReturnSlots) >= 2 && t.varCtx.HasMultiReturnSlice) ||
		(t.analysis != nil && t.analysis.ReturnsResult && len(t.inoutParamNames) > 0)
	t.isMultiModeA = len(t.varCtx.MultiReturnSlots) >= 2 && !t.useJSONBEnvelope

	if !t.useJSONBEnvelope {
		return
	}
	if len(t.varCtx.MultiReturnSlots) >= 2 {
		t.jsonSlots = t.varCtx.MultiReturnSlots
	} else {
		t.jsonSlots, _ = analyzeAllNonErrorReturnSlots(t.proc, t.fn, "postgres")
		t.flattenSingleStructInOutReturn()
	}
	t.collectScalarSliceReturnVars()
}

func (t *postgresTranspiler) flattenSingleStructInOutReturn() {
	// When a single-struct return procedure also has top-level INOUT params, flatten the returned struct var into LocalStructs.
	if len(t.jsonSlots) != 1 || t.jsonSlots[0].Kind != multiSlotStruct || t.jsonSlots[0].StructInfo == nil || t.fn.Body == nil {
		return
	}
	ast.Inspect(t.fn.Body, func(n ast.Node) bool {
		if _, isLit := n.(*ast.FuncLit); isLit {
			return false
		}
		ret, ok := n.(*ast.ReturnStmt)
		if !ok || len(ret.Results) < 1 || isErrorOnlyMultiReturn(ret, 1) {
			return true
		}
		if id, ok := ret.Results[0].(*ast.Ident); ok && id.Name != "nil" && id.Name != "err" {
			delete(t.varCtx.ReturnVarNames, id.Name)
			if t.varCtx.LocalStructs[id.Name] == nil {
				copied := *t.jsonSlots[0].StructInfo
				copied.VarName = id.Name
				t.varCtx.LocalStructs[id.Name] = &copied
			}
		}
		return true
	})
	t.varCtx.ReturnStruct = nil
}

func (t *postgresTranspiler) collectScalarSliceReturnVars() {
	if t.fn.Body == nil {
		return
	}
	ast.Inspect(t.fn.Body, func(n ast.Node) bool {
		if _, isLit := n.(*ast.FuncLit); isLit {
			return false
		}
		ret, ok := n.(*ast.ReturnStmt)
		if !ok || len(ret.Results) < len(t.jsonSlots) || isErrorOnlyMultiReturn(ret, len(t.jsonSlots)) {
			return true
		}
		for k, sl := range t.jsonSlots {
			if sl.Kind == multiSlotSliceScalar {
				if id, ok := ret.Results[k].(*ast.Ident); ok && id.Name != "nil" {
					t.scalarSliceVars[id.Name] = true
				}
			}
		}
		return true
	})
}

func detectResFieldAssignments(body *ast.BlockStmt, varCtx *procVarContext) bool {
	if body == nil {
		return false
	}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		switch node := n.(type) {
		case *ast.AssignStmt:
			for _, l := range node.Lhs {
				if sel, ok := l.(*ast.SelectorExpr); ok {
					if xId, ok := sel.X.(*ast.Ident); ok && (xId.Name == "res" || (varCtx.ReturnVarNames[xId.Name] && varCtx.ReturnStruct != nil)) {
						found = true
						return false
					}
				} else if id, ok := l.(*ast.Ident); ok && (id.Name == "res" || (varCtx.ReturnVarNames[id.Name] && varCtx.ReturnStruct != nil)) && len(node.Rhs) > 0 {
					if _, ok := node.Rhs[0].(*ast.CompositeLit); ok {
						found = true
						return false
					}
				}
			}
		case *ast.ReturnStmt:
			for _, r := range node.Results {
				if _, ok := r.(*ast.CompositeLit); ok {
					found = true
					return false
				}
			}
		}
		return true
	})
	return found
}

func (t *postgresTranspiler) preCollectVarDecls() {
	t.topLevelInitedVars = collectTopLevelVarInits(t.fn.Body)
	if t.fn.Body == nil {
		return
	}
	ast.Inspect(t.fn.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.GenDecl:
			if node.Tok == token.VAR {
				t.preCollectGenDecl(node)
			}
		case *ast.AssignStmt:
			if node.Tok == token.DEFINE {
				t.preCollectDefineAssign(node)
			}
		}
		return true
	})
}

func (t *postgresTranspiler) preCollectGenDecl(gen *ast.GenDecl) {
	for _, spec := range gen.Specs {
		vSpec, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		cg := vSpec.Comment
		if cg == nil {
			cg = vSpec.Doc
		}
		if cg == nil && len(gen.Specs) == 1 {
			cg = gen.Doc
		}
		commentStr := formatInlineVarComment(cg)
		var val ast.Expr
		if len(vSpec.Values) > 0 {
			val = vSpec.Values[0]
		}
		for _, name := range vSpec.Names {
			if commentStr != "" && t.varComments[name.Name] == "" {
				t.varComments[name.Name] = commentStr
			}
			t.declareVar(name.Name, vSpec.Type, val)
		}
	}
}

func (t *postgresTranspiler) preCollectDefineAssign(assign *ast.AssignStmt) {
	for i, lhs := range assign.Lhs {
		id, ok := lhs.(*ast.Ident)
		if !ok {
			continue
		}
		var rhs ast.Expr
		if i < len(assign.Rhs) {
			rhs = assign.Rhs[i]
		}
		t.declareVar(id.Name, nil, rhs)
	}
}

func (t *postgresTranspiler) declareStructField(varName string, fi structFieldInfo) {
	flatName := varName + "_" + fi.GoName
	if t.declaredVars[flatName] {
		return
	}
	t.declaredVars[flatName] = true
	t.localVarMap[flatName] = true
	t.varSQLTypes[flatName] = fi.SQLType
	def := ""
	if !fi.IsPointer {
		if zeroVal := defaultZeroValueForSQLType(fi.SQLType); zeroVal != "" {
			def = " := " + zeroVal
		}
	}
	t.varDecls.WriteString(fmt.Sprintf("\t%s %s%s;\n", "v_"+flatName, fi.SQLType, def))
}

func (t *postgresTranspiler) declareVar(name string, typeNode ast.Expr, valExpr ast.Expr) {
	if t.declaredVars[name] || name == "res" || name == "err" || name == "_" || name == "tx" || name == "ctx" ||
		isGormDBTypeExpr(typeNode) || isContextTypeExpr(typeNode) || isContextCallExpr(valExpr) || isSQLRowsTypeExpr(typeNode) ||
		t.varCtx.isNonScalarVar(name) {
		return
	}
	t.declaredVars[name] = true
	t.localVarMap[name] = true

	typ, isPtr := resolveSQLVarTypeWithProc(t.proc, typeNode, valExpr, name, "postgres", t.varSQLTypes)
	if retTyp, ok := t.returnFieldTypes[name]; ok {
		typ = retTyp
	}
	t.varSQLTypes[name] = typ
	t.resVarTypes[name] = typ

	isAddr := false
	if u, ok := valExpr.(*ast.UnaryExpr); ok && u.Op == token.AND {
		isAddr = true
	}

	def := ""
	if !isPtr && !isAddr {
		def = t.defaultClauseForVar(valExpr, typ)
	}
	t.varDecls.WriteString(fmt.Sprintf("\t%s %s%s;%s\n", "v_"+name, typ, def, t.varComments[name]))
}

func (t *postgresTranspiler) defaultClauseForVar(valExpr ast.Expr, typ string) string {
	if valExpr != nil {
		if _, ok := valExpr.(*ast.BasicLit); ok {
			return " := " + t.extractArg(valExpr)
		}
		if id, ok := valExpr.(*ast.Ident); ok && (id.Name == "true" || id.Name == "false") {
			return " := " + strings.ToUpper(id.Name)
		}
	}
	if zeroVal := defaultZeroValueForSQLType(typ); zeroVal != "" {
		return " := " + zeroVal
	}
	return ""
}

func (t *postgresTranspiler) ensureRowsAffectedVar(flat string) string {
	if flat == "" {
		return ""
	}
	if !t.declaredVars[flat] {
		t.declaredVars[flat] = true
		t.localVarMap[flat] = true
		t.varSQLTypes[flat] = "BIGINT"
		t.varDecls.WriteString(fmt.Sprintf("\tv_%s BIGINT := 0;\n", flat))
	}
	return "v_" + flat
}

func (t *postgresTranspiler) ensureSliceJSONVar(sliceVarName string) string {
	flat := "_slice_" + sliceVarName
	if !t.declaredVars[flat] {
		t.declaredVars[flat] = true
		t.localVarMap[flat] = true
		t.varSQLTypes[flat] = "JSONB"
		t.varDecls.WriteString(fmt.Sprintf("\tv_%s JSONB := '[]'::jsonb;\n", flat))
	}
	return "v_" + flat
}

func (t *postgresTranspiler) registerProcConsts() {
	if t.proc == nil {
		return
	}
	for _, ci := range t.proc.UsedConsts {
		t.declaredVars[ci.Name] = true
		t.varSQLTypes[ci.Name] = resolveConstSQLType(ci, "postgres")
	}
}

func (t *postgresTranspiler) extractArg(expr ast.Expr) string {
	if expr == nil {
		return "''"
	}
	switch e := expr.(type) {
	case *ast.Ident:
		if isProcConst(t.proc, e.Name) {
			t.usedConstVars[e.Name] = true
			return "v_" + e.Name
		}
		return resolveIdentSQL(e.Name, t.localVarMap, t.paramMap, t.dialect)
	case *ast.BasicLit:
		return formatPostgresBasicLit(e)
	case *ast.UnaryExpr:
		return t.extractUnaryExpr(e)
	case *ast.StarExpr:
		return t.extractArg(e.X)
	case *ast.BinaryExpr:
		return formatBinarySQL(e.Op, t.extractArg(e.X), t.extractArg(e.Y))
	case *ast.ParenExpr:
		return "(" + t.extractArg(e.X) + ")"
	case *ast.SelectorExpr:
		return t.extractSelectorExpr(e)
	case *ast.CallExpr:
		return t.extractCallExpr(e)
	}
	return "''"
}

func formatPostgresBasicLit(e *ast.BasicLit) string {
	if e.Kind == token.STRING {
		if unq, err := strconv.Unquote(e.Value); err == nil {
			return "'" + strings.ReplaceAll(unq, "'", "''") + "'"
		}
	}
	if strings.HasPrefix(e.Value, "`") {
		raw := strings.Trim(e.Value, "`")
		return "'" + strings.ReplaceAll(raw, "'", "''") + "'"
	}
	if strings.HasPrefix(e.Value, "\"") {
		raw := strings.Trim(e.Value, "\"")
		return "'" + strings.ReplaceAll(raw, "'", "''") + "'"
	}
	return e.Value
}

func (t *postgresTranspiler) extractUnaryExpr(e *ast.UnaryExpr) string {
	switch e.Op {
	case token.SUB:
		return "-" + t.extractArg(e.X)
	case token.NOT:
		return "NOT " + t.extractArg(e.X)
	default:
		return t.extractArg(e.X)
	}
}

func (t *postgresTranspiler) extractSelectorExpr(e *ast.SelectorExpr) string {
	if xId, ok := e.X.(*ast.Ident); ok {
		if t.varCtx.GormResultVars[xId.Name] {
			if e.Sel.Name == "RowsAffected" {
				return t.ensureRowsAffectedVar(xId.Name + "_RowsAffected")
			}
			if e.Sel.Name == "Error" {
				return "NULL"
			}
		}
		if ls, ok := t.varCtx.LocalStructs[xId.Name]; ok {
			if fi, ok := ls.FieldByGo[e.Sel.Name]; ok {
				t.declareStructField(xId.Name, fi)
			}
			return "v_" + xId.Name + "_" + e.Sel.Name
		}
		if t.varCtx.ReturnVarNames[xId.Name] {
			return "v_" + e.Sel.Name
		}
	}
	if innerSel, ok := e.X.(*ast.SelectorExpr); ok {
		if rootId, ok := innerSel.X.(*ast.Ident); ok {
			if ls, ok := t.varCtx.LocalStructs[rootId.Name]; ok {
				if assoc, ok := ls.Associations[innerSel.Sel.Name]; ok && assoc.TargetStruct != nil {
					if fi, ok := assoc.TargetStruct.FieldByGo[e.Sel.Name]; ok {
						t.declareStructField(rootId.Name+"_"+innerSel.Sel.Name, fi)
					}
				}
				return "v_" + rootId.Name + "_" + innerSel.Sel.Name + "_" + e.Sel.Name
			}
		}
	}
	return "v_" + e.Sel.Name
}

func (t *postgresTranspiler) extractCallExpr(e *ast.CallExpr) string {
	if funId, ok := e.Fun.(*ast.Ident); ok {
		if goScalarCastTypes[funId.Name] && len(e.Args) == 1 {
			return t.extractArg(e.Args[0])
		}
		if funId.Name == "len" && len(e.Args) == 1 {
			return t.dialect.lenExpr(t.extractArg(e.Args[0]))
		}
	}

	if targetName, isBareErr, ok := isErrorsIsNotFoundCall(e); ok {
		if isBareErr || t.varCtx.GormResultVars[targetName] {
			return fmt.Sprintf("%s = 0", t.ensureRowsAffectedVar(targetName+"_RowsAffected"))
		}
	}
	if formatted, ok := t.extractSprintfCall(e); ok {
		return formatted
	}

	if sel, ok := unwrapIndexExpr(e.Fun).(*ast.SelectorExpr); ok {
		if res, handled := t.extractSelectorCallExpr(e, sel); handled {
			return res
		}
	}

	if funId, ok := e.Fun.(*ast.Ident); ok && !goScalarCastTypes[funId.Name] && funId.Name != "len" {
		argStrs := extractNonCtxArgs(e.Args, t.extractArg)
		if ext := t.proc.ResolveCallName(e); ext != "" {
			return fmt.Sprintf("%s(%s)", ext, strings.Join(argStrs, ", "))
		}
		return fmt.Sprintf("%s(%s)", funId.Name, strings.Join(argStrs, ", "))
	}
	return "''"
}

func (t *postgresTranspiler) extractSprintfCall(e *ast.CallExpr) (string, bool) {
	sel, ok := e.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Sprintf" || len(e.Args) < 1 {
		return "", false
	}
	format, ok := extractSQLStringLit(e.Args[0], t.proc)
	if !ok {
		return "", false
	}
	strArgs := make([]string, 0, len(e.Args)-1)
	for i := 1; i < len(e.Args); i++ {
		strArgs = append(strArgs, t.extractArg(e.Args[i]))
	}
	return t.dialect.formatConcat(format, strArgs), true
}

func (t *postgresTranspiler) extractSelectorCallExpr(e *ast.CallExpr, sel *ast.SelectorExpr) (string, bool) {
	if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "math" {
		argStrs := make([]string, len(e.Args))
		for i, arg := range e.Args {
			argStrs[i] = t.extractArg(arg)
		}
		if res, matched := mapMathBuiltin(sel.Sel.Name, argStrs); matched {
			return res, true
		}
	}
	if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "gormproc" {
		if res, matched := evalPostgresPolyfill(sel.Sel.Name, e.Args, t.extractArg); matched {
			return res, true
		}
		return "", false
	}
	if ext := t.proc.ResolveCallName(e); ext != "" {
		argStrs := extractNonCtxArgs(e.Args, t.extractArg)
		if strings.EqualFold(ext, "IFNULL") && len(argStrs) >= 2 {
			if strings.HasPrefix(argStrs[1], "'") {
				return fmt.Sprintf("COALESCE((%s)::text, %s)", argStrs[0], argStrs[1]), true
			}
			return fmt.Sprintf("COALESCE(%s)", strings.Join(argStrs, ", ")), true
		}
		return fmt.Sprintf("%s(%s)", ext, strings.Join(argStrs, ", ")), true
	}
	if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name != "fmt" {
		argStrs := extractNonCtxArgs(e.Args, t.extractArg)
		if pkgId.Name == "s" || pkgId.Name == "b" {
			return fmt.Sprintf("%s(%s)", strings.ToLower(sel.Sel.Name), strings.Join(argStrs, ", ")), true
		}
		return fmt.Sprintf("%s.%s(%s)", pkgId.Name, sel.Sel.Name, strings.Join(argStrs, ", ")), true
	}
	return "", false
}

func (t *postgresTranspiler) emitResFieldsSelect() {
	if len(t.resFields) == 0 || t.emittedResSelect {
		return
	}
	selectCols := make([]string, 0, len(t.resFields))
	for _, field := range t.resFields {
		selectCols = append(selectCols, fmt.Sprintf("v_%s AS %s", field, field))
	}
	t.bodyBuf.WriteString(fmt.Sprintf("RETURN QUERY SELECT %s;\n", strings.Join(selectCols, ", ")))
	t.emittedResSelect = true
	t.hasEmittedSelect = true
}

func (t *postgresTranspiler) formatScalarReturnQuery(exprSQL string) string {
	cols := extractPostgresReturnColumns(t.proc, t.resFields, t.resVarTypes)
	if len(cols) == 1 && cols[0].name == "result" && cols[0].sqlType != "" {
		return fmt.Sprintf("RETURN QUERY SELECT (%s)::%s AS result;\n", exprSQL, cols[0].sqlType)
	}
	return fmt.Sprintf("RETURN QUERY SELECT %s AS result;\n", exprSQL)
}

func (t *postgresTranspiler) emitQuery(expr ast.Expr) bool {
	return t.emitQueryWithOpts(expr, "", "")
}

func (t *postgresTranspiler) emitQueryWithOpts(expr ast.Expr, lhsDestName string, resultVarName string) bool {
	pqs := parseGormQueryChains(t.proc, expr, lhsDestName, "postgres", t.varCtx, t.extractArg, t.declareStructField)
	if len(pqs) == 0 {
		return false
	}
	raVar := ""
	if resultVarName != "" && t.varCtx.GormResultNeedsRowsAffected[resultVarName] {
		raVar = t.ensureRowsAffectedVar(resultVarName + "_RowsAffected")
	} else if resultVarName == "" && t.varCtx.NeedsLastQueryRowsAffected {
		raVar = t.ensureRowsAffectedVar("err_RowsAffected")
	}

	for idx, pq := range pqs {
		curRA := ""
		if idx == len(pqs)-1 && pq.Kind != gormQueryCursor {
			curRA = raVar
		}
		t.emitParsedQuery(expr, pq, lhsDestName, curRA)
	}
	return true
}

func (t *postgresTranspiler) emitParsedQuery(expr ast.Expr, pq *gormParsedQuery, lhsDestName, curRA string) {
	switch pq.Kind {
	case gormQueryCursor:
		if lhsDestName != "" {
			t.cursorQueries[lhsDestName] = pq.SQL
		}
	case gormQuerySelectInto:
		emitPostgresSelectIntoQuery(&t.bodyBuf, pq.SQL, pq.IntoVars, pq.IsMultiline, curRA)
	case gormQuerySelectResult:
		t.emitSelectResultQuery(expr, pq, curRA)
	case gormQueryExec:
		t.emitExecQuery(pq, curRA)
	case gormQuerySaveUpsert:
		t.emitSaveUpsertQuery(pq, curRA)
	}
}

func (t *postgresTranspiler) emitSelectResultQuery(expr ast.Expr, pq *gormParsedQuery, curRA string) {
	trimmedQuery := strings.TrimSpace(pq.SQL)
	if t.useJSONBEnvelope && pq.DestName != "" && t.varCtx.SliceVars[pq.DestName] && !t.overwrittenQueries[expr] {
		compactQuery := collapseSQLWhitespace(trimmedQuery)
		targetJSONVar := t.ensureSliceJSONVar(pq.DestName)
		if t.scalarSliceVars[pq.DestName] {
			aliasedSQL, colAlias := ensureSingleSelectColumnAlias(compactQuery)
			t.bodyBuf.WriteString(fmt.Sprintf("SELECT COALESCE(jsonb_agg(_gp_q.%s), '[]'::jsonb) INTO %s FROM (%s) AS _gp_q;\n", colAlias, targetJSONVar, aliasedSQL))
		} else {
			t.bodyBuf.WriteString(fmt.Sprintf("SELECT COALESCE(jsonb_agg(to_jsonb(_gp_q)), '[]'::jsonb) INTO %s FROM (%s) AS _gp_q;\n", targetJSONVar, compactQuery))
		}
		if curRA != "" {
			t.bodyBuf.WriteString(fmt.Sprintf("GET DIAGNOSTICS %s = ROW_COUNT;\n", curRA))
		}
		return
	}
	isNonReturnedResult := len(t.resFields) > 0 || t.hasResFieldAssignments ||
		t.isMultiModeA || t.useJSONBEnvelope ||
		t.overwrittenQueries[expr] ||
		(t.analysis != nil && !t.analysis.ReturnsResult) ||
		(t.analysis != nil && t.analysis.ReturnsResult && t.varCtx.ReturnStruct == nil && pq.DestName != "" && !t.varCtx.ReturnVarNames[pq.DestName]) ||
		(t.analysis != nil && t.analysis.ReturnsResult && t.varCtx.ReturnStruct != nil && pq.DestName != "" && !t.varCtx.ReturnVarNames[pq.DestName])
	if isNonReturnedResult {
		if len(t.resFields) > 0 && !t.emittedResSelect {
			t.emitResFieldsSelect()
		}
		if strings.HasPrefix(strings.ToUpper(trimmedQuery), "SELECT") {
			rest := strings.TrimSpace(trimmedQuery[len("SELECT"):])
			t.bodyBuf.WriteString("PERFORM " + rest + ";\n")
		} else {
			t.bodyBuf.WriteString(trimmedQuery + ";\n")
		}
	} else {
		emitSQL := trimmedQuery
		if len(pq.ResultCols) > 0 {
			emitSQL = castPostgresReturnQuerySelect(trimmedQuery, pq.ResultCols)
			t.emittedReturnQueryCols = pq.ResultCols
		}
		t.bodyBuf.WriteString("RETURN QUERY " + emitSQL + ";\n")
		t.hasEmittedSelect = true
	}
	if curRA != "" {
		t.bodyBuf.WriteString(fmt.Sprintf("GET DIAGNOSTICS %s = ROW_COUNT;\n", curRA))
	}
}

func (t *postgresTranspiler) emitExecQuery(pq *gormParsedQuery, curRA string) {
	if pq.AutoIDVar != "" && pq.AutoIDCol != "" {
		t.bodyBuf.WriteString(fmt.Sprintf("%s RETURNING %s INTO %s;\n", pq.SQL, pq.AutoIDCol, pq.AutoIDVar))
	} else {
		t.bodyBuf.WriteString(pq.SQL + ";\n")
	}
	if curRA != "" {
		t.bodyBuf.WriteString(fmt.Sprintf("GET DIAGNOSTICS %s = ROW_COUNT;\n", curRA))
	}
	if pq.RowsAffectedVar != "" && pq.RowsAffectedVar != curRA {
		t.bodyBuf.WriteString(fmt.Sprintf("GET DIAGNOSTICS %s = ROW_COUNT;\n", pq.RowsAffectedVar))
	}
	if pq.AutoIDVar != "" && pq.AutoIDCol != "" && pq.IsOnConflictDoNothing {
		t.bodyBuf.WriteString(fmt.Sprintf("IF NOT FOUND THEN\n%s := 0;\nEND IF;\n", pq.AutoIDVar))
	}
	t.emitPostgresAutoTimeVars(pq.AutoTimeVars)
}

func (t *postgresTranspiler) emitSaveUpsertQuery(pq *gormParsedQuery, curRA string) {
	t.bodyBuf.WriteString(fmt.Sprintf("IF %s = %s THEN\n", pq.SavePKVar, pq.SavePKZeroLit))
	if pq.AutoIDVar != "" && pq.AutoIDCol != "" {
		t.bodyBuf.WriteString(fmt.Sprintf("%s RETURNING %s INTO %s;\n", pq.SaveInsertSQL, pq.AutoIDCol, pq.AutoIDVar))
	} else {
		t.bodyBuf.WriteString(pq.SaveInsertSQL + ";\n")
	}
	if curRA != "" {
		t.bodyBuf.WriteString(fmt.Sprintf("GET DIAGNOSTICS %s = ROW_COUNT;\n", curRA))
	}
	if pq.AutoIDVar != "" && pq.AutoIDCol != "" && pq.IsOnConflictDoNothing {
		t.bodyBuf.WriteString(fmt.Sprintf("IF NOT FOUND THEN\n%s := 0;\nEND IF;\n", pq.AutoIDVar))
	}
	t.bodyBuf.WriteString("ELSE\n")
	t.bodyBuf.WriteString(pq.SaveUpdateSQL + ";\n")
	if curRA != "" {
		t.bodyBuf.WriteString(fmt.Sprintf("GET DIAGNOSTICS %s = ROW_COUNT;\n", curRA))
	}
	t.bodyBuf.WriteString("END IF;\n")
	t.emitPostgresAutoTimeVars(pq.AutoTimeVars)
}

func (t *postgresTranspiler) emitPostgresAutoTimeVars(vars []string) {
	for _, tv := range vars {
		if t.declaredVars[strings.TrimPrefix(tv, "v_")] {
			t.bodyBuf.WriteString(fmt.Sprintf("%s := NOW();\n", tv))
		}
	}
}

func (t *postgresTranspiler) emitTxClosure(expr ast.Expr) bool {
	if sel, ok := expr.(*ast.SelectorExpr); ok && sel.Sel.Name == "Error" {
		expr = sel.X
	}
	call, ok := expr.(*ast.CallExpr)
	if !ok || len(call.Args) == 0 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Transaction" {
		return false
	}
	lit, ok := call.Args[0].(*ast.FuncLit)
	if !ok || lit.Body == nil {
		return false
	}
	prevInTx := t.inTxBody
	t.inTxBody = true
	for idx, st := range lit.Body.List {
		if idx == len(lit.Body.List)-1 && isTrailingTxReturn(st) {
			continue
		}
		t.walkStmt(st)
	}
	t.inTxBody = prevInTx
	return true
}

func (t *postgresTranspiler) walkStmt(stmt ast.Stmt) {
	switch s := stmt.(type) {
	case *ast.BlockStmt:
		for _, bs := range s.List {
			t.walkStmt(bs)
		}
	case *ast.IncDecStmt:
		op := "+"
		if s.Tok == token.DEC {
			op = "-"
		}
		target := t.extractArg(s.X)
		t.bodyBuf.WriteString(fmt.Sprintf("%s := %s %s 1;\n", target, target, op))
	case *ast.DeferStmt:
		return
	case *ast.DeclStmt:
		t.emitDeclStmt(s)
	case *ast.AssignStmt:
		t.emitAssignStmt(s)
	case *ast.ForStmt:
		t.emitForStmt(s)
	case *ast.BranchStmt:
		t.emitBranchStmt(s)
	case *ast.SwitchStmt:
		t.emitSwitchStmt(s)
	case *ast.CaseClause:
		t.emitCaseClause(s)
	case *ast.IfStmt:
		t.emitIfStmt(s)
	case *ast.ReturnStmt:
		t.emitReturnStmt(s)
	case *ast.ExprStmt:
		t.emitExprStmt(s)
	}
}

func (t *postgresTranspiler) emitDeclStmt(s *ast.DeclStmt) {
	gen, ok := s.Decl.(*ast.GenDecl)
	if !ok {
		return
	}
	for _, spec := range gen.Specs {
		vSpec, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		t.emitValueSpec(vSpec)
	}
}

func (t *postgresTranspiler) emitValueSpec(vSpec *ast.ValueSpec) {
	for idx, name := range vSpec.Names {
		var val ast.Expr
		if idx < len(vSpec.Values) {
			val = vSpec.Values[idx]
		} else if len(vSpec.Values) > 0 {
			val = vSpec.Values[0]
		}
		if name.Name == "ctx" || isContextTypeExpr(vSpec.Type) || isContextCallExpr(val) {
			continue
		}
		if val != nil && isNonTerminalGormBuilderExpr(val) {
			t.varCtx.SubqueryVars[name.Name] = val
			continue
		}
		if val != nil && isGormDBResultCallExpr(val) {
			t.emitQueryWithOpts(val, "", name.Name)
			continue
		}
		if val != nil && isGormRowsCallExpr(val) {
			t.emitQueryWithOpts(val, name.Name, "")
			continue
		}
		t.declareVar(name.Name, vSpec.Type, val)
		if ls := t.varCtx.LocalStructs[name.Name]; ls != nil {
			t.emitLocalStructLitInit(name.Name, ls, val)
			continue
		}
		if t.varCtx.isNonScalarVar(name.Name) {
			continue
		}
		if name.Name != "_" && name.Name != "res" && name.Name != "err" && name.Name != "tx" && !isGormDBTypeExpr(vSpec.Type) && val != nil {
			if isNonLiteralVarInit(val) || len(t.loopStack) > 0 || !t.topLevelInitedVars[name.Name] {
				t.bodyBuf.WriteString(fmt.Sprintf("v_%s := %s;\n", name.Name, t.extractArg(val)))
			}
		}
	}
}

func (t *postgresTranspiler) emitLocalStructLitInit(varName string, ls *localStructInfo, val ast.Expr) bool {
	if val == nil {
		return false
	}
	litExpr := val
	if u, ok := litExpr.(*ast.UnaryExpr); ok && u.Op == token.AND {
		litExpr = u.X
	}
	comp, ok := litExpr.(*ast.CompositeLit)
	if !ok {
		return false
	}
	recordStructPKInitFromCompLit(t.varCtx, varName, ls, comp, t.extractArg)
	for _, elt := range comp.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		keyId, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		if fi, ok := ls.FieldByGo[keyId.Name]; ok {
			t.declareStructField(varName, fi)
			t.bodyBuf.WriteString(fmt.Sprintf("v_%s_%s := %s;\n", varName, keyId.Name, t.extractArg(kv.Value)))
			continue
		}
		if assoc, ok := ls.Associations[keyId.Name]; ok && assoc.TargetStruct != nil {
			t.emitNestedAssocLitInit(varName, keyId.Name, assoc.TargetStruct, kv.Value)
			continue
		}
		t.bodyBuf.WriteString(fmt.Sprintf("v_%s_%s := %s;\n", varName, keyId.Name, t.extractArg(kv.Value)))
	}
	return true
}

func (t *postgresTranspiler) emitNestedAssocLitInit(varName, assocName string, target *localStructInfo, val ast.Expr) {
	subComp, ok := isStructLitExpr(val)
	if !ok {
		return
	}
	for _, sElt := range subComp.Elts {
		skv, ok := sElt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		skId, ok := skv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		if sfi, ok := target.FieldByGo[skId.Name]; ok {
			t.declareStructField(varName+"_"+assocName, sfi)
			t.bodyBuf.WriteString(fmt.Sprintf("v_%s_%s_%s := %s;\n", varName, assocName, skId.Name, t.extractArg(skv.Value)))
		}
	}
}

func (t *postgresTranspiler) emitAssignStmt(s *ast.AssignStmt) {
	if len(s.Rhs) == 1 && t.emitTxClosure(s.Rhs[0]) {
		return
	}
	if t.handleSpecialSingleRhsAssign(s) {
		return
	}
	if t.handleBlankOrErrAssign(s) {
		return
	}
	lhs, handled := t.resolveAssignLHS(s)
	if handled || len(s.Rhs) == 0 {
		return
	}
	if t.emitInterceptedGormprocAssign(lhs, s.Rhs[0]) {
		return
	}
	val := t.extractArg(s.Rhs[0])
	switch s.Tok {
	case token.ADD_ASSIGN:
		t.bodyBuf.WriteString(fmt.Sprintf("%s := %s + (%s);\n", lhs, lhs, val))
	case token.SUB_ASSIGN:
		t.bodyBuf.WriteString(fmt.Sprintf("%s := %s - (%s);\n", lhs, lhs, val))
	case token.MUL_ASSIGN:
		t.bodyBuf.WriteString(fmt.Sprintf("%s := %s * (%s);\n", lhs, lhs, val))
	case token.QUO_ASSIGN:
		t.bodyBuf.WriteString(fmt.Sprintf("%s := %s / (%s);\n", lhs, lhs, val))
	default:
		t.bodyBuf.WriteString(fmt.Sprintf("%s := %s;\n", lhs, val))
	}
}

func (t *postgresTranspiler) handleSpecialSingleRhsAssign(s *ast.AssignStmt) bool {
	if len(s.Lhs) == 0 || len(s.Rhs) != 1 {
		return false
	}
	id, ok := s.Lhs[0].(*ast.Ident)
	if !ok {
		return false
	}
	rhs := s.Rhs[0]
	if id.Name == "ctx" && isContextCallExpr(rhs) {
		return true
	}
	if _, isMap := isMapLitExpr(rhs); isMap && t.varCtx.MapDestVars[id.Name] {
		return true
	}
	if comp, isSlice := isSliceLitExpr(rhs, nil); isSlice {
		t.varCtx.LocalSliceLits[id.Name] = comp
		return true
	}
	if isNonTerminalGormBuilderExpr(rhs) {
		t.varCtx.SubqueryVars[id.Name] = rhs
		return true
	}
	if isGormRowsCallExpr(rhs) {
		t.emitQueryWithOpts(rhs, id.Name, "")
		return true
	}
	if isGormDBResultCallExpr(rhs) {
		t.emitQueryWithOpts(rhs, "", id.Name)
		return true
	}
	if _, isGen, okChain := collectGormChainSteps(rhs); okChain && isGen {
		destLhs := id.Name
		if destLhs == "_" || destLhs == "err" {
			destLhs = ""
		}
		if t.emitQueryWithOpts(rhs, destLhs, "") {
			return true
		}
	}
	return false
}

func (t *postgresTranspiler) handleBlankOrErrAssign(s *ast.AssignStmt) bool {
	if len(s.Lhs) == 0 {
		return false
	}
	id, ok := s.Lhs[0].(*ast.Ident)
	if !ok || (id.Name != "_" && id.Name != "err") {
		return false
	}
	if len(s.Rhs) == 0 {
		return true
	}
	if t.emitQuery(s.Rhs[0]) {
		return true
	}
	if call, ok := s.Rhs[0].(*ast.CallExpr); ok {
		t.emitSubProcOrSelectIntoCall(call)
	}
	return true
}

func (t *postgresTranspiler) emitSubProcOrSelectIntoCall(call *ast.CallExpr) bool {
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
		if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "gormproc" && sel.Sel.Name == "SelectInto" {
			return emitPostgresSelectInto(&t.bodyBuf, call, t.extractArg, t.proc)
		}
		args := extractNonCtxArgs(call.Args, t.extractArg)
		subName := resolveSubProcCallName(t.proc, call, sel.Sel.Name)
		t.bodyBuf.WriteString(formatCallStmt(subName, args))
		return true
	}
	if fnId, ok := call.Fun.(*ast.Ident); ok {
		args := extractNonCtxArgs(call.Args, t.extractArg)
		subName := resolveSubProcCallName(t.proc, call, fnId.Name)
		t.bodyBuf.WriteString(formatCallStmt(subName, args))
		return true
	}
	return false
}

func (t *postgresTranspiler) resolveAssignLHS(s *ast.AssignStmt) (string, bool) {
	if len(s.Lhs) == 0 {
		return "", false
	}
	lhsExpr := s.Lhs[0]
	if star, ok := lhsExpr.(*ast.StarExpr); ok {
		lhsExpr = star.X
	}
	if id, ok := lhsExpr.(*ast.Ident); ok {
		return t.resolveIdentAssignLHS(id, s)
	}
	if sel, ok := lhsExpr.(*ast.SelectorExpr); ok {
		return t.resolveSelectorAssignLHS(sel, s), false
	}
	return "", false
}

func (t *postgresTranspiler) resolveIdentAssignLHS(id *ast.Ident, s *ast.AssignStmt) (string, bool) {
	if ls := t.varCtx.LocalStructs[id.Name]; ls != nil && len(s.Rhs) > 0 {
		if t.emitLocalStructLitInit(id.Name, ls, s.Rhs[0]) {
			return "", true
		}
	}
	if (id.Name == "res" || (t.varCtx.ReturnVarNames[id.Name] && t.varCtx.ReturnStruct != nil)) && len(s.Rhs) > 0 {
		if comp, ok := s.Rhs[0].(*ast.CompositeLit); ok {
			t.emitResCompositeLitFields(comp)
			return "", true
		}
	}
	if s.Tok == token.DEFINE {
		t.localVarMap[id.Name] = true
	}
	if t.paramMap[id.Name] || (!t.localVarMap[id.Name] && (strings.HasPrefix(id.Name, "io_") || strings.HasPrefix(id.Name, "o_") || strings.HasPrefix(id.Name, "i_"))) {
		return "p_" + id.Name, false
	}
	return "v_" + id.Name, false
}

func (t *postgresTranspiler) resolveSelectorAssignLHS(sel *ast.SelectorExpr, s *ast.AssignStmt) string {
	fieldName := sel.Sel.Name
	xId, ok := sel.X.(*ast.Ident)
	if !ok {
		return "v_" + fieldName
	}
	if ls := t.varCtx.LocalStructs[xId.Name]; ls != nil {
		if fi, ok := ls.FieldByGo[fieldName]; ok {
			t.declareStructField(xId.Name, fi)
		}
		if len(s.Rhs) > 0 {
			recordStructFieldAssign(t.varCtx, xId.Name, ls, fieldName, s.Rhs[0], t.extractArg)
			if _, pkGo := primaryKeyColumn(ls, false); pkGo == fieldName {
				if isZeroLitExpr(s.Rhs[0], t.proc) {
					delete(t.varCtx.StructPKInit, xId.Name)
				} else {
					t.varCtx.StructPKInit[xId.Name] = t.extractArg(s.Rhs[0])
				}
			}
		}
		return "v_" + xId.Name + "_" + fieldName
	}
	if xId.Name == "res" || (t.varCtx.ReturnVarNames[xId.Name] && t.varCtx.ReturnStruct != nil) {
		var rhs ast.Expr
		if len(s.Rhs) > 0 {
			rhs = s.Rhs[0]
		}
		t.trackResField(fieldName, rhs)
	}
	return "v_" + fieldName
}

func (t *postgresTranspiler) trackResField(fieldName string, rhs ast.Expr) {
	if !t.resFieldSet[fieldName] {
		t.resFieldSet[fieldName] = true
		t.resFields = append(t.resFields, fieldName)
	}
	if !t.declaredVars[fieldName] {
		t.declareVar(fieldName, nil, rhs)
	}
}

func (t *postgresTranspiler) emitResCompositeLitFields(comp *ast.CompositeLit) {
	for _, elt := range comp.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		keyId, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		t.trackResField(keyId.Name, kv.Value)
		t.bodyBuf.WriteString(fmt.Sprintf("v_%s := %s;\n", keyId.Name, t.extractArg(kv.Value)))
	}
}

func (t *postgresTranspiler) emitInterceptedGormprocAssign(lhs string, rhs ast.Expr) bool {
	call, ok := rhs.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkgId, ok := sel.X.(*ast.Ident)
	if !ok || pkgId.Name != "gormproc" {
		return false
	}
	switch sel.Sel.Name {
	case "JSONExtractString":
		t.bodyBuf.WriteString(fmt.Sprintf("%s := %s ->> %s;\n", lhs, t.extractArg(call.Args[0]), t.extractArg(call.Args[1])))
		return true
	case "JSONLength":
		t.bodyBuf.WriteString(fmt.Sprintf("%s := jsonb_array_length((%s)::jsonb);\n", lhs, t.extractArg(call.Args[0])))
		return true
	case "RowCount":
		t.bodyBuf.WriteString(fmt.Sprintf("GET DIAGNOSTICS %s = ROW_COUNT;\n", lhs))
		return true
	}
	return false
}

func (t *postgresTranspiler) emitForStmt(s *ast.ForStmt) {
	if rowsVar := extractRowsNextVar(s.Cond); rowsVar != "" {
		if cursorSQL, ok := t.cursorQueries[rowsVar]; ok && s.Body != nil {
			t.emitCursorLoop(s, rowsVar, cursorSQL)
			return
		}
	}

	if initAssign, ok := s.Init.(*ast.AssignStmt); ok {
		if id, ok := initAssign.Lhs[0].(*ast.Ident); ok {
			t.bodyBuf.WriteString(fmt.Sprintf("v_%s := %s;\n", id.Name, t.extractArg(initAssign.Rhs[0])))
		}
	}

	postSQL := t.buildLoopPostSQL(s.Post)
	needsLabel := hasLoopBranchStmt(s.Body)
	t.stmtDepth++
	if needsLabel {
		t.loopSeq++
		label := fmt.Sprintf("loop_%d", t.loopSeq)
		t.loopStack = append(t.loopStack, loopContext{label: label, postSQL: postSQL})
		t.bodyBuf.WriteString(fmt.Sprintf("<<%s>>\nWHILE %s LOOP\n", label, t.extractArg(s.Cond)))
		t.walkStmt(s.Body)
		t.loopStack = t.loopStack[:len(t.loopStack)-1]
		t.bodyBuf.WriteString(postSQL)
		t.bodyBuf.WriteString(fmt.Sprintf("END LOOP %s;\n", label))
	} else {
		t.bodyBuf.WriteString("WHILE " + t.extractArg(s.Cond) + " LOOP\n")
		t.walkStmt(s.Body)
		t.bodyBuf.WriteString(postSQL)
		t.bodyBuf.WriteString("END LOOP;\n")
	}
	t.stmtDepth--
}

func (t *postgresTranspiler) buildLoopPostSQL(post ast.Stmt) string {
	if postInc, ok := post.(*ast.IncDecStmt); ok {
		if id, ok := postInc.X.(*ast.Ident); ok {
			if op := postInc.Tok.String()[:1]; op == "+" || op == "-" {
				return fmt.Sprintf("v_%s := v_%s %s 1;\n", id.Name, id.Name, op)
			}
		}
		return ""
	}
	postAssign, ok := post.(*ast.AssignStmt)
	if !ok || len(postAssign.Lhs) == 0 || len(postAssign.Rhs) == 0 {
		return ""
	}
	target := t.extractArg(postAssign.Lhs[0])
	val := t.extractArg(postAssign.Rhs[0])
	switch postAssign.Tok {
	case token.ADD_ASSIGN:
		return fmt.Sprintf("%s := %s + (%s);\n", target, target, val)
	case token.SUB_ASSIGN:
		return fmt.Sprintf("%s := %s - (%s);\n", target, target, val)
	default:
		return fmt.Sprintf("%s := %s;\n", target, val)
	}
}

func (t *postgresTranspiler) emitCursorLoop(s *ast.ForStmt, rowsVar, cursorSQL string) {
	t.cursorSeq++
	recVar := fmt.Sprintf("v_rec_%s", rowsVar)
	loopLabel := fmt.Sprintf("cur_%s_loop", rowsVar)
	if t.cursorSeq > 1 {
		recVar = fmt.Sprintf("v_rec_%s_%d", rowsVar, t.cursorSeq)
		loopLabel = fmt.Sprintf("cur_%s_%d_loop", rowsVar, t.cursorSeq)
	}
	t.varDecls.WriteString(fmt.Sprintf("\t%s RECORD;\n", recVar))

	var scanVars []string
	scanStmtIdx := -1
	for idx, bs := range s.Body.List {
		if vars, matched := extractRowsScanStmt(bs, rowsVar, cursorSQL, t.varCtx, t.extractArg, t.declareStructField); matched {
			scanVars = vars
			scanStmtIdx = idx
			break
		}
	}

	cols := splitSelectTopLevelColumns(cursorSQL)
	needsLabel := hasLoopBranchStmt(s.Body)
	t.stmtDepth++
	loopSep := " LOOP\n"
	if strings.Contains(cursorSQL, "\n") {
		loopSep = "\nLOOP\n"
	}
	if needsLabel {
		t.loopStack = append(t.loopStack, loopContext{label: loopLabel})
		t.bodyBuf.WriteString(fmt.Sprintf("<<%s>>\nFOR %s IN %s%s", loopLabel, recVar, cursorSQL, loopSep))
	} else {
		t.bodyBuf.WriteString(fmt.Sprintf("FOR %s IN %s%s", recVar, cursorSQL, loopSep))
	}
	for i, sv := range scanVars {
		if i < len(cols) {
			if colAlias := extractColumnAliasOrName(cols[i]); colAlias != "" {
				t.bodyBuf.WriteString(fmt.Sprintf("%s := %s.%s;\n", sv, recVar, colAlias))
			}
		}
	}
	for idx, bs := range s.Body.List {
		if idx == scanStmtIdx {
			continue
		}
		t.walkStmt(bs)
	}
	if needsLabel {
		t.loopStack = t.loopStack[:len(t.loopStack)-1]
		t.bodyBuf.WriteString(fmt.Sprintf("END LOOP %s;\n", loopLabel))
	} else {
		t.bodyBuf.WriteString("END LOOP;\n")
	}
	t.stmtDepth--
}

func (t *postgresTranspiler) emitBranchStmt(s *ast.BranchStmt) {
	if len(t.loopStack) == 0 {
		return
	}
	top := t.loopStack[len(t.loopStack)-1]
	if s.Tok == token.CONTINUE {
		if top.postSQL != "" {
			t.bodyBuf.WriteString(top.postSQL)
		}
		t.bodyBuf.WriteString(fmt.Sprintf("CONTINUE %s;\n", top.label))
		return
	}
	if s.Tok == token.BREAK && (t.inSwitchDepth == 0 || s.Label != nil) {
		t.bodyBuf.WriteString(fmt.Sprintf("EXIT %s;\n", top.label))
	}
}

func (t *postgresTranspiler) emitSwitchStmt(s *ast.SwitchStmt) {
	t.inSwitchDepth++
	t.stmtDepth++
	t.bodyBuf.WriteString(fmt.Sprintf("CASE %s\n", t.extractArg(s.Tag)))
	t.walkStmt(s.Body)
	t.bodyBuf.WriteString("END CASE;\n")
	t.stmtDepth--
	t.inSwitchDepth--
}

func (t *postgresTranspiler) emitCaseClause(s *ast.CaseClause) {
	if len(s.List) > 0 {
		conds := make([]string, 0, len(s.List))
		for _, expr := range s.List {
			conds = append(conds, t.extractArg(expr))
		}
		t.bodyBuf.WriteString(fmt.Sprintf("WHEN %s THEN\n", strings.Join(conds, ", ")))
	} else {
		t.bodyBuf.WriteString("ELSE\n")
	}
	for _, stmt := range s.Body {
		t.walkStmt(stmt)
	}
}

func (t *postgresTranspiler) emitIfStmt(s *ast.IfStmt) {
	handledInit := t.emitIfInit(s.Init)
	if (handledInit || s.Init == nil) && isErrCheck(s.Cond) && isBoilerplateErrorReturn(s.Body) && s.Else == nil {
		return
	}

	cond := cleanErrCondition(s.Cond)
	if id, ok := cond.(*ast.Ident); ok && strings.EqualFold(id.Name, "TRUE") {
		t.walkStmt(s.Body)
		return
	}

	t.bodyBuf.WriteString("IF " + t.extractArg(cond) + " THEN\n")
	t.stmtDepth++
	t.walkStmt(s.Body)
	if s.Else != nil {
		t.bodyBuf.WriteString("ELSE\n")
		t.walkStmt(s.Else)
	}
	t.stmtDepth--
	t.bodyBuf.WriteString("END IF;\n")
}

func (t *postgresTranspiler) emitIfInit(init ast.Stmt) bool {
	assign, ok := init.(*ast.AssignStmt)
	if !ok || len(assign.Rhs) == 0 {
		return false
	}
	initLhs, initResVar := "", ""
	if len(assign.Lhs) > 0 {
		if id, ok := assign.Lhs[0].(*ast.Ident); ok && id.Name != "_" && id.Name != "err" {
			if isGormDBResultCallExpr(assign.Rhs[0]) {
				initResVar = id.Name
			} else {
				initLhs = id.Name
			}
		}
	}
	if t.emitTxClosure(assign.Rhs[0]) {
		return true
	}
	if t.emitQueryWithOpts(assign.Rhs[0], initLhs, initResVar) {
		return true
	}
	if call, ok := assign.Rhs[0].(*ast.CallExpr); ok {
		return t.emitSubProcOrSelectIntoCall(call)
	}
	return false
}

func (t *postgresTranspiler) emitReturnStmt(s *ast.ReturnStmt) {
	if len(s.Results) == 1 && t.emitTxClosure(s.Results[0]) {
		return
	}
	if t.isMultiModeA && len(s.Results) >= len(t.varCtx.MultiReturnSlots) {
		t.emitMultiReturnModeA(s)
		return
	}
	if t.useJSONBEnvelope && len(s.Results) >= len(t.jsonSlots) && len(t.jsonSlots) > 0 {
		t.emitMultiReturnModeB(s)
		return
	}
	t.emitSingleReturnStmt(s)
}

func (t *postgresTranspiler) emitRaiseExceptionCall(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "gormproc" && sel.Sel.Name == "SignalError" && len(call.Args) >= 2 {
		if lit, ok := call.Args[1].(*ast.BasicLit); ok {
			msg := strings.Trim(lit.Value, "\"'`")
			t.bodyBuf.WriteString(fmt.Sprintf("RAISE EXCEPTION '%s' USING ERRCODE = '45000';\n", strings.ReplaceAll(msg, "'", "''")))
		} else {
			t.bodyBuf.WriteString(fmt.Sprintf("RAISE EXCEPTION '%%', %s USING ERRCODE = '45000';\n", t.extractArg(call.Args[1])))
		}
		return true
	}
	if (sel.Sel.Name == "New" || sel.Sel.Name == "Errorf") && len(call.Args) > 0 {
		if lit, ok := call.Args[0].(*ast.BasicLit); ok {
			msg := strings.Trim(lit.Value, "\"'`")
			t.bodyBuf.WriteString(fmt.Sprintf("RAISE EXCEPTION '%s';\n", strings.ReplaceAll(msg, "'", "''")))
			return true
		}
		if id, ok := call.Args[0].(*ast.Ident); ok && isProcConst(t.proc, id.Name) {
			t.bodyBuf.WriteString(fmt.Sprintf("RAISE EXCEPTION '%%', %s;\n", t.extractArg(call.Args[0])))
			return true
		}
	}
	return false
}

func (t *postgresTranspiler) emitMultiReturnModeA(s *ast.ReturnStmt) {
	if isErrorOnlyMultiReturn(s, len(t.varCtx.MultiReturnSlots)) {
		t.emitRaiseExceptionCall(s.Results[len(s.Results)-1])
		return
	}
	var projCols []string
	for k, sl := range t.varCtx.MultiReturnSlots {
		projCols = append(projCols, t.buildModeASlotCols(k, sl, s.Results[k])...)
	}
	if len(projCols) > 0 {
		t.bodyBuf.WriteString(fmt.Sprintf("RETURN QUERY SELECT %s;\n", strings.Join(projCols, ", ")))
		t.hasEmittedSelect = true
	}
	if t.stmtDepth > 0 && !t.inTxBody {
		t.bodyBuf.WriteString("RETURN;\n")
	}
}

func (t *postgresTranspiler) buildModeASlotCols(k int, sl multiReturnSlot, resExpr ast.Expr) []string {
	if sl.Kind == multiSlotScalar {
		return []string{fmt.Sprintf("(%s)::%s AS _r%d", t.extractArg(resExpr), sl.SQLType, k)}
	}
	if sl.Kind != multiSlotStruct || sl.StructInfo == nil {
		return nil
	}
	unwrappedRes := resExpr
	if u, ok := unwrappedRes.(*ast.UnaryExpr); ok && u.Op == token.AND {
		unwrappedRes = u.X
	}
	cols := make([]string, 0, len(sl.StructInfo.Fields))
	if stComp, isLit := isStructLitExpr(resExpr); isLit {
		fm := buildStructLitFieldMap(stComp)
		for _, fi := range sl.StructInfo.Fields {
			valStr := formatDefaultFieldZeroSQL(fi, "postgres")
			if ve, exists := fm[fi.GoName]; exists {
				valStr = t.extractArg(ve)
			}
			cols = append(cols, fmt.Sprintf("(%s)::%s AS _r%d_%s", valStr, fi.SQLType, k, fi.Column))
		}
		return cols
	}
	if id, isId := unwrappedRes.(*ast.Ident); isId && id.Name != "nil" {
		for _, fi := range sl.StructInfo.Fields {
			t.declareStructField(id.Name, fi)
			cols = append(cols, fmt.Sprintf("(v_%s_%s)::%s AS _r%d_%s", id.Name, fi.GoName, fi.SQLType, k, fi.Column))
		}
		return cols
	}
	for _, fi := range sl.StructInfo.Fields {
		cols = append(cols, fmt.Sprintf("NULL::%s AS _r%d_%s", fi.SQLType, k, fi.Column))
	}
	return cols
}

func (t *postgresTranspiler) emitMultiReturnModeB(s *ast.ReturnStmt) {
	if isErrorOnlyMultiReturn(s, len(t.jsonSlots)) {
		t.emitRaiseExceptionCall(s.Results[len(s.Results)-1])
		return
	}
	kvPairs := make([]string, 0, len(t.jsonSlots)+len(t.inoutParamNames))
	for k, sl := range t.jsonSlots {
		kvPairs = append(kvPairs, fmt.Sprintf("'r%d', %s", k, t.buildModeBSlotJSON(sl, s.Results[k])))
	}
	kvPairs = append(kvPairs, t.buildInOutJSONPairs()...)
	t.bodyBuf.WriteString(fmt.Sprintf("RETURN jsonb_build_object(%s);\n", strings.Join(kvPairs, ", ")))
	t.hasEmittedSelect = true
}

func (t *postgresTranspiler) buildModeBSlotJSON(sl multiReturnSlot, resExpr ast.Expr) string {
	switch sl.Kind {
	case multiSlotSliceStruct, multiSlotSliceScalar:
		if id, isId := resExpr.(*ast.Ident); isId && id.Name != "nil" {
			return t.ensureSliceJSONVar(id.Name)
		}
		return "'[]'::jsonb"
	case multiSlotStruct:
		return t.buildModeBStructJSON(sl, resExpr)
	default:
		return fmt.Sprintf("to_jsonb((%s)::%s)", t.extractArg(resExpr), sl.SQLType)
	}
}

func (t *postgresTranspiler) buildModeBStructJSON(sl multiReturnSlot, resExpr ast.Expr) string {
	if sl.StructInfo == nil {
		return "'null'::jsonb"
	}
	unwrappedRes := resExpr
	if u, ok := unwrappedRes.(*ast.UnaryExpr); ok && u.Op == token.AND {
		unwrappedRes = u.X
	}
	fPairs := make([]string, 0, len(sl.StructInfo.Fields))
	if stComp, isLit := isStructLitExpr(resExpr); isLit {
		fm := buildStructLitFieldMap(stComp)
		for _, fi := range sl.StructInfo.Fields {
			valStr := formatDefaultFieldZeroSQL(fi, "postgres")
			if ve, exists := fm[fi.GoName]; exists {
				valStr = t.extractArg(ve)
			}
			fPairs = append(fPairs, fmt.Sprintf("'%s', (%s)::%s", fi.Column, valStr, fi.SQLType))
		}
		return fmt.Sprintf("jsonb_build_object(%s)", strings.Join(fPairs, ", "))
	}
	if id, isId := unwrappedRes.(*ast.Ident); isId && id.Name != "nil" {
		for _, fi := range sl.StructInfo.Fields {
			t.declareStructField(id.Name, fi)
			fPairs = append(fPairs, fmt.Sprintf("'%s', v_%s_%s", fi.Column, id.Name, fi.GoName))
		}
		return fmt.Sprintf("jsonb_build_object(%s)", strings.Join(fPairs, ", "))
	}
	return "'null'::jsonb"
}

func (t *postgresTranspiler) buildInOutJSONPairs() []string {
	pairs := make([]string, 0, len(t.inoutParamNames))
	for ioIdx, ioName := range t.inoutParamNames {
		ioType := t.varSQLTypes[ioName]
		if ioType == "" {
			ioType = "TEXT"
		}
		pairs = append(pairs, fmt.Sprintf("'io%d', to_jsonb((p_%s)::%s)", ioIdx, ioName, ioType))
	}
	return pairs
}

func (t *postgresTranspiler) emitSingleReturnStmt(s *ast.ReturnStmt) {
	emittedSignalOrQuery := false
	isErrReturn := false
	if len(s.Results) > 0 {
		lastRes := s.Results[len(s.Results)-1]
		if id, ok := lastRes.(*ast.Ident); ok && id.Name == "err" {
			isErrReturn = true
		} else if sel, ok := lastRes.(*ast.SelectorExpr); ok && sel.Sel.Name == "Error" {
			isErrReturn = true
		}
	}
	localScalarRetExpr := ""
	for idx, res := range s.Results {
		if t.emitQuery(res) {
			emittedSignalOrQuery = true
			continue
		}
		if comp, ok := res.(*ast.CompositeLit); ok {
			t.emitResCompositeLitFields(comp)
			continue
		}
		if call, ok := res.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				if t.emitRaiseExceptionCall(call) {
					emittedSignalOrQuery = true
					continue
				}
				if sel.Sel.Name == "New" || sel.Sel.Name == "Errorf" {
					continue
				}
			}
		}
		if idx == 0 && t.analysis != nil && t.analysis.ReturnsResult && !t.inTxBody {
			if id, ok := res.(*ast.Ident); !ok || (id.Name != "res" && id.Name != "nil" && id.Name != "err" && !t.varCtx.SliceVars[id.Name] && !(t.varCtx.ReturnVarNames[id.Name] && t.varCtx.ReturnStruct != nil)) {
				localScalarRetExpr = t.extractArg(res)
				if t.stmtDepth == 0 {
					t.scalarRetExpr = localScalarRetExpr
				}
			}
		}
	}
	if t.stmtDepth > 0 && !emittedSignalOrQuery && !isErrReturn && !t.inTxBody {
		if len(t.resFields) > 0 {
			selectCols := make([]string, 0, len(t.resFields))
			for _, field := range t.resFields {
				selectCols = append(selectCols, fmt.Sprintf("v_%s AS %s", field, field))
			}
			t.bodyBuf.WriteString(fmt.Sprintf("RETURN QUERY SELECT %s;\n", strings.Join(selectCols, ", ")))
			t.hasEmittedSelect = true
		} else if localScalarRetExpr != "" && localScalarRetExpr != "NULL" && localScalarRetExpr != "''" && t.varCtx.ReturnStruct == nil {
			t.bodyBuf.WriteString(t.formatScalarReturnQuery(localScalarRetExpr))
			t.hasEmittedEarlyScalarSelect = true
		}
		t.bodyBuf.WriteString("RETURN;\n")
	}
}

func (t *postgresTranspiler) emitExprStmt(s *ast.ExprStmt) {
	if t.emitTxClosure(s.X) || t.emitQuery(s.X) {
		return
	}
	call, ok := s.X.(*ast.CallExpr)
	if !ok {
		return
	}
	if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "__gormproc_comment__" {
		if len(call.Args) == 1 {
			if lit, ok := call.Args[0].(*ast.BasicLit); ok {
				if text, err := strconv.Unquote(lit.Value); err == nil {
					t.bodyBuf.WriteString(formatSQLCommentLines(text))
				}
			}
		}
		return
	}
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
		if xId, ok := sel.X.(*ast.Ident); ok && t.varCtx.CursorVars[xId.Name] && sel.Sel.Name == "Close" {
			return
		}
		if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "gormproc" {
			if sel.Sel.Name == "SelectInto" {
				emitPostgresSelectInto(&t.bodyBuf, call, t.extractArg, t.proc)
			}
			return
		}
	}
	t.emitSubProcOrSelectIntoCall(call)
}

func (t *postgresTranspiler) emitTrailingResult() {
	if t.useJSONBEnvelope && !t.hasEmittedSelect {
		kvPairs := make([]string, 0, len(t.jsonSlots)+len(t.inoutParamNames))
		for k, sl := range t.jsonSlots {
			switch sl.Kind {
			case multiSlotSliceStruct, multiSlotSliceScalar:
				kvPairs = append(kvPairs, fmt.Sprintf("'r%d', '[]'::jsonb", k))
			case multiSlotStruct:
				kvPairs = append(kvPairs, fmt.Sprintf("'r%d', '{}'::jsonb", k))
			default:
				kvPairs = append(kvPairs, fmt.Sprintf("'r%d', 'null'::jsonb", k))
			}
		}
		kvPairs = append(kvPairs, t.buildInOutJSONPairs()...)
		t.bodyBuf.WriteString(fmt.Sprintf("RETURN jsonb_build_object(%s);\n", strings.Join(kvPairs, ", ")))
		t.hasEmittedSelect = true
		return
	}
	if t.isMultiModeA || t.useJSONBEnvelope {
		return
	}
	if len(t.resFields) > 0 && !t.emittedResSelect {
		t.emitResFieldsSelect()
	} else if t.analysis != nil && t.analysis.ReturnsResult && !t.hasEmittedSelect && t.scalarRetExpr != "" && t.scalarRetExpr != "NULL" && t.scalarRetExpr != "''" {
		t.bodyBuf.WriteString(t.formatScalarReturnQuery(t.scalarRetExpr))
		t.hasEmittedSelect = true
	} else if t.hasEmittedEarlyScalarSelect {
		t.hasEmittedSelect = true
	}
}

func (t *postgresTranspiler) fnParamsWithoutInOut() []string {
	fnParams := make([]string, 0, len(t.params))
	for _, p := range t.params {
		fnParams = append(fnParams, strings.TrimPrefix(p, "INOUT "))
	}
	return fnParams
}

func (t *postgresTranspiler) writeHeader(finalBuf *bytes.Buffer) {
	if t.useJSONBEnvelope {
		finalBuf.WriteString(fmt.Sprintf("CREATE OR REPLACE FUNCTION\n%s(%s)\nRETURNS JSONB\nLANGUAGE plpgsql AS $$\n#variable_conflict use_variable\n", t.funcName, strings.Join(t.fnParamsWithoutInOut(), ", ")))
		return
	}
	if t.isMultiModeA {
		var colSpecs []string
		for k, sl := range t.varCtx.MultiReturnSlots {
			switch sl.Kind {
			case multiSlotScalar:
				colSpecs = append(colSpecs, fmt.Sprintf("_r%d %s", k, sl.SQLType))
			case multiSlotStruct:
				if sl.StructInfo != nil {
					for _, fi := range sl.StructInfo.Fields {
						colSpecs = append(colSpecs, fmt.Sprintf("_r%d_%s %s", k, fi.Column, fi.SQLType))
					}
				}
			}
		}
		finalBuf.WriteString(fmt.Sprintf("CREATE OR REPLACE FUNCTION\n%s(%s)\nRETURNS TABLE(%s)\nLANGUAGE plpgsql AS $$\n#variable_conflict use_column\n", t.funcName, strings.Join(t.fnParamsWithoutInOut(), ", "), strings.Join(colSpecs, ", ")))
		return
	}
	retCols := extractPostgresReturnColumns(t.proc, t.resFields, t.resVarTypes)
	if len(t.emittedReturnQueryCols) > 0 && len(t.resFields) == 0 {
		retCols = t.emittedReturnQueryCols
	}
	if (t.analysis != nil && t.analysis.ReturnsResult) && (len(retCols) > 0 || t.hasEmittedSelect) {
		fnParams := t.fnParamsWithoutInOut()
		if len(retCols) > 0 {
			colSpecs := make([]string, 0, len(retCols))
			for _, rc := range retCols {
				colSpecs = append(colSpecs, fmt.Sprintf("%s %s", rc.name, rc.sqlType))
			}
			finalBuf.WriteString(fmt.Sprintf("CREATE OR REPLACE FUNCTION\n%s(%s)\nRETURNS TABLE(%s)\nLANGUAGE plpgsql AS $$\n#variable_conflict use_column\n", t.funcName, strings.Join(fnParams, ", "), strings.Join(colSpecs, ", ")))
		} else {
			finalBuf.WriteString(fmt.Sprintf("CREATE OR REPLACE FUNCTION\n%s(%s)\nRETURNS SETOF RECORD\nLANGUAGE plpgsql AS $$\n#variable_conflict use_column\n", t.funcName, strings.Join(fnParams, ", ")))
		}
		return
	}
	finalBuf.WriteString(fmt.Sprintf("CREATE OR REPLACE PROCEDURE\n%s(%s)\nLANGUAGE plpgsql AS $$\n#variable_conflict use_variable\n", t.funcName, strings.Join(t.params, ", ")))
}

func (t *postgresTranspiler) assembleOutput() string {
	var finalBuf bytes.Buffer
	t.writeHeader(&finalBuf)
	constDecls := formatPostgresConstDecls(t.proc, t.varSQLTypes, t.usedConstVars)
	if constDecls != "" || t.varDecls.Len() > 0 {
		finalBuf.WriteString("DECLARE\n")
		if constDecls != "" {
			finalBuf.WriteString(constDecls)
		}
		finalBuf.WriteString(t.varDecls.String())
	}
	finalBuf.WriteString("BEGIN\n")
	finalBuf.WriteString(t.bodyBuf.String())
	finalBuf.WriteString("END;\n$$;")
	return finalBuf.String()
}

func castPostgresReturnQuerySelect(query string, cols []returnColSpec) string {
	if len(cols) == 0 {
		return query
	}
	trimmed := strings.TrimSpace(query)
	upper := strings.ToUpper(trimmed)
	if !strings.HasPrefix(upper, "SELECT") {
		return query
	}
	prefixEnd := len("SELECT")
	rest := trimmed[prefixEnd:]
	leadSpace := len(rest) - len(strings.TrimLeft(rest, " \t\n\r"))
	prefixEnd += leadSpace
	restTrimmed := trimmed[prefixEnd:]
	restUpper := strings.ToUpper(restTrimmed)
	if strings.HasPrefix(restUpper, "DISTINCT") && len(restTrimmed) > len("DISTINCT") && isSQLSpace(restTrimmed[len("DISTINCT")]) {
		prefixEnd += len("DISTINCT")
		rem := trimmed[prefixEnd:]
		prefixEnd += len(rem) - len(strings.TrimLeft(rem, " \t\n\r"))
	}

	idxFrom := findTopLevelFrom(trimmed)
	selectListEnd := len(trimmed)
	if idxFrom != -1 {
		selectListEnd = idxFrom
	}
	if prefixEnd >= selectListEnd {
		return query
	}

	selectItems := splitTopLevelArgs(strings.TrimSpace(trimmed[prefixEnd:selectListEnd]))
	if len(selectItems) != len(cols) {
		return query
	}

	casted := make([]string, len(selectItems))
	for i, item := range selectItems {
		casted[i] = castSinglePostgresSelectExpr(item, cols[i].sqlType)
	}
	prefix := trimmed[:prefixEnd]
	suffix := ""
	if idxFrom != -1 {
		if strings.Contains(trimmed[:idxFrom], "\n") {
			fromIndent := extractFromLineIndent(trimmed, idxFrom)
			suffix = "\n" + fromIndent + strings.TrimSpace(trimmed[idxFrom:])
		} else {
			suffix = " " + strings.TrimSpace(trimmed[idxFrom:])
		}
	}
	return prefix + strings.Join(casted, ", ") + suffix
}

func castSinglePostgresSelectExpr(item, sqlType string) string {
	expr := strings.TrimSpace(item)
	sqlType = strings.TrimSpace(sqlType)
	if expr == "" || expr == "*" || strings.HasSuffix(expr, ".*") || sqlType == "" {
		return expr
	}
	base, alias := splitTopLevelAsAlias(expr)
	if strings.Contains(base, "::") {
		return expr
	}
	castExpr := base + "::" + sqlType
	if !isSimpleColumnRef(base) {
		castExpr = "(" + base + ")::" + sqlType
	}
	if alias != "" {
		return castExpr + " " + alias
	}
	return castExpr
}

func splitTopLevelAsAlias(expr string) (base, alias string) {
	upper := strings.ToUpper(expr)
	depth := 0
	lastAs := -1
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
		if ch == ')' && depth > 0 {
			depth--
			i++
			continue
		}
		if depth == 0 && matchKeywordAt(upper, i, "AS") {
			lastAs = i
		}
		i++
	}
	if lastAs == -1 {
		return strings.TrimSpace(expr), ""
	}
	return strings.TrimSpace(expr[:lastAs]), strings.TrimSpace(expr[lastAs:])
}

func isSimpleColumnRef(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isIdentByte(c) || c == '.' || c == '"' {
			continue
		}
		return false
	}
	return true
}
