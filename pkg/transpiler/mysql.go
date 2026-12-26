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

// ToMySQL transpiles a parsed Go procedure into a formatted MySQL stored procedure definition.
func ToMySQL(proc *parser.Procedure, hash string) (string, error) {
	fn, err := parser.ResolveAndInline(proc)
	if err != nil {
		return "", err
	}
	if fn == nil {
		fn = proc.Func
	}
	t := newMySQLTranspiler(proc, fn, hash)
	return t.transpile(), nil
}

type mysqlSwitchFrame struct {
	searched bool
	tagExpr  string
}

type mysqlTranspiler struct {
	proc     *parser.Procedure
	fn       *ast.FuncDecl
	dialect  sqlDialect
	funcName string
	analysis *CallGraphAnalyzer
	varCtx   *procVarContext

	bodyBuf     bytes.Buffer
	declsBuf    bytes.Buffer
	cursorsBuf  bytes.Buffer
	handlersBuf bytes.Buffer

	params             []string
	localVarMap        map[string]bool
	paramMap           map[string]bool
	varSQLTypes        map[string]string
	declaredVars       map[string]bool
	usedConstVars      map[string]bool
	varComments        map[string]string
	returnFieldTypes   map[string]string
	topLevelInitedVars map[string]bool

	cursorDoneVars []string
	cursorQueries  map[string]string
	cursorSeq      int

	isMultiReturn          bool
	materializeMultiSlices bool
	materializedSliceVars  map[string]bool

	resFields        []string
	resFieldSet      map[string]bool
	hasEmittedSelect bool
	emittedResSelect bool
	hasSelectInto    bool

	loopStack      []loopContext
	loopSeq        int
	inSwitchDepth  int
	switchStack    []mysqlSwitchFrame
	stmtDepth      int
	inTxBody       bool
	hasTransaction bool
	needsProcLabel bool
	scalarRetExpr  string
}

func newMySQLTranspiler(proc *parser.Procedure, fn *ast.FuncDecl, hash string) *mysqlTranspiler {
	analysis, _ := AnalyzeCallGraph(proc)
	t := &mysqlTranspiler{
		proc:                  proc,
		fn:                    fn,
		dialect:               newSQLDialect("mysql"),
		funcName:              proc.SQLFullName(hash),
		analysis:              analysis,
		localVarMap:           make(map[string]bool),
		paramMap:              make(map[string]bool),
		varSQLTypes:           make(map[string]string),
		declaredVars:          make(map[string]bool),
		usedConstVars:         make(map[string]bool),
		varComments:           make(map[string]string),
		returnFieldTypes:      extractReturnStructFieldTypes(proc, "mysql"),
		cursorQueries:         make(map[string]string),
		materializedSliceVars: make(map[string]bool),
		resFieldSet:           make(map[string]bool),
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
	t.varCtx = collectProcVarContext(proc, fn, analysis, "mysql")
	for varName, ls := range t.varCtx.LocalStructs {
		for _, fi := range ls.Fields {
			t.varSQLTypes[varName+"_"+fi.GoName] = fi.SQLType
		}
	}
	t.isMultiReturn = len(t.varCtx.MultiReturnSlots) >= 2
	t.materializeMultiSlices = shouldMaterializeMySQLMultiReturnSlices(fn.Body, t.varCtx)
	return t
}

func (t *mysqlTranspiler) transpile() string {
	if sqlComments := extractProcDocSQLComments(t.proc.Func); sqlComments != "" {
		t.bodyBuf.WriteString(sqlComments)
	}
	t.preCollectVarDecls()
	if t.fn.Body != nil {
		for _, stmt := range t.fn.Body.List {
			t.walkStmt(stmt)
		}
	}
	t.emitHandlers()
	t.emitTrailingResultSelect()
	return formatSQL(t.assembleOutput())
}

func (t *mysqlTranspiler) extractParams() {
	if t.fn.Type.Params == nil {
		return
	}
	for _, field := range t.fn.Type.Params.List {
		_, isPtrParam := field.Type.(*ast.StarExpr)
		for _, name := range field.Names {
			if name.Name == "ctx" {
				continue
			}
			sqlType := resolveSQLParamType(field.Type, "mysql")
			t.varSQLTypes[name.Name] = sqlType
			dir := "IN"
			if isPtrParam {
				dir, _ = parser.ClassifyPointerParam(t.proc, name.Name)
			}
			t.params = append(t.params, fmt.Sprintf("%s p_%s %s", dir, name.Name, sqlType))
		}
	}
}

func (t *mysqlTranspiler) preCollectVarDecls() {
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

func (t *mysqlTranspiler) preCollectGenDecl(gen *ast.GenDecl) {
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

func (t *mysqlTranspiler) preCollectDefineAssign(assign *ast.AssignStmt) {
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

func (t *mysqlTranspiler) declareStructField(varName string, fi structFieldInfo) {
	flatName := varName + "_" + fi.GoName
	if t.declaredVars[flatName] {
		return
	}
	t.declaredVars[flatName] = true
	t.localVarMap[flatName] = true
	t.varSQLTypes[flatName] = fi.SQLType
	def := ""
	if !fi.IsPointer && strings.ToUpper(fi.SQLType) != "JSON" {
		if zeroVal := defaultZeroValueForSQLType(fi.SQLType); zeroVal != "" {
			def = " DEFAULT " + zeroVal
		}
	}
	t.declsBuf.WriteString(fmt.Sprintf("DECLARE v_%s %s%s;\n", flatName, fi.SQLType, def))
}

func (t *mysqlTranspiler) declareVar(name string, typeNode ast.Expr, valExpr ast.Expr) {
	if t.declaredVars[name] || name == "res" || name == "err" || name == "_" || name == "tx" || name == "ctx" ||
		isGormDBTypeExpr(typeNode) || isContextTypeExpr(typeNode) || isContextCallExpr(valExpr) || isSQLRowsTypeExpr(typeNode) ||
		t.varCtx.isNonScalarVar(name) {
		return
	}
	t.declaredVars[name] = true
	t.localVarMap[name] = true

	typ, isPtr := resolveSQLVarTypeWithProc(t.proc, typeNode, valExpr, name, "mysql", t.varSQLTypes)
	if retTyp, ok := t.returnFieldTypes[name]; ok {
		typ = retTyp
	}
	t.varSQLTypes[name] = typ

	isAddr := false
	if u, ok := valExpr.(*ast.UnaryExpr); ok && u.Op == token.AND {
		isAddr = true
	}

	def := ""
	if !isPtr && !isAddr && strings.ToUpper(typ) != "JSON" {
		def = t.defaultClauseForVar(valExpr, typ)
	}
	t.declsBuf.WriteString(fmt.Sprintf("DECLARE v_%s %s%s;%s\n", name, typ, def, t.varComments[name]))
}

func (t *mysqlTranspiler) defaultClauseForVar(valExpr ast.Expr, typ string) string {
	if valExpr != nil {
		if _, ok := valExpr.(*ast.BasicLit); ok {
			return " DEFAULT " + t.extractArg(valExpr)
		}
		if id, ok := valExpr.(*ast.Ident); ok && (id.Name == "true" || id.Name == "false") {
			return " DEFAULT " + strings.ToUpper(id.Name)
		}
	}
	if zeroVal := defaultZeroValueForSQLType(typ); zeroVal != "" {
		return " DEFAULT " + zeroVal
	}
	return ""
}

func (t *mysqlTranspiler) ensureRowsAffectedVar(raFlat string) string {
	if raFlat == "" {
		return ""
	}
	if !t.declaredVars[raFlat] {
		t.declaredVars[raFlat] = true
		t.localVarMap[raFlat] = true
		t.varSQLTypes[raFlat] = "BIGINT"
		t.declsBuf.WriteString(fmt.Sprintf("DECLARE v_%s BIGINT DEFAULT 0;\n", raFlat))
	}
	return "v_" + raFlat
}

func (t *mysqlTranspiler) registerProcConsts() {
	if t.proc == nil {
		return
	}
	for _, ci := range t.proc.UsedConsts {
		t.declaredVars[ci.Name] = true
		t.varSQLTypes[ci.Name] = resolveConstSQLType(ci, "mysql")
	}
}

func (t *mysqlTranspiler) extractArg(expr ast.Expr) string {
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
		if strings.HasPrefix(e.Value, "`") {
			return "\"" + strings.Trim(e.Value, "`") + "\""
		}
		return e.Value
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

func (t *mysqlTranspiler) extractUnaryExpr(e *ast.UnaryExpr) string {
	switch e.Op {
	case token.SUB:
		return "-" + t.extractArg(e.X)
	case token.NOT:
		return "NOT " + t.extractArg(e.X)
	default:
		return t.extractArg(e.X)
	}
}

func (t *mysqlTranspiler) extractSelectorExpr(e *ast.SelectorExpr) string {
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

func (t *mysqlTranspiler) extractCallExpr(e *ast.CallExpr) string {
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

func (t *mysqlTranspiler) extractSprintfCall(e *ast.CallExpr) (string, bool) {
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

func (t *mysqlTranspiler) extractSelectorCallExpr(e *ast.CallExpr, sel *ast.SelectorExpr) (string, bool) {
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
		mapper, ok := lookupMySQLPolyfill(sel.Sel.Name)
		if !ok {
			return "", false
		}
		argStrs := make([]string, len(e.Args))
		for i, arg := range e.Args {
			argStrs[i] = t.extractArg(arg)
		}
		return mapper(argStrs), true
	}
	if ext := t.proc.ResolveCallName(e); ext != "" {
		argStrs := extractNonCtxArgs(e.Args, t.extractArg)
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

func (t *mysqlTranspiler) emitResFieldsSelect() {
	if len(t.resFields) == 0 || t.emittedResSelect {
		return
	}
	selectCols := make([]string, 0, len(t.resFields))
	for _, field := range t.resFields {
		selectCols = append(selectCols, fmt.Sprintf("v_%s AS %s", field, field))
	}
	t.bodyBuf.WriteString(fmt.Sprintf("SELECT %s;\n", strings.Join(selectCols, ", ")))
	t.emittedResSelect = true
}

func (t *mysqlTranspiler) emitQuery(expr ast.Expr) bool {
	return t.emitQueryWithOpts(expr, "", "")
}

func (t *mysqlTranspiler) emitQueryWithOpts(expr ast.Expr, lhsDestName string, resultVarName string) bool {
	pqs := parseGormQueryChains(t.proc, expr, lhsDestName, "mysql", t.varCtx, t.extractArg, t.declareStructField)
	if len(pqs) == 0 {
		return false
	}
	raFlat := t.resolveRowsAffectedFlat(resultVarName)
	for idx, pq := range pqs {
		curRAVar := ""
		if idx == len(pqs)-1 && raFlat != "" && pq.Kind != gormQueryCursor {
			curRAVar = t.ensureRowsAffectedVar(raFlat)
		}
		t.emitParsedQuery(pq, lhsDestName, curRAVar)
	}
	return true
}

func (t *mysqlTranspiler) resolveRowsAffectedFlat(resultVarName string) string {
	if resultVarName != "" && t.varCtx.GormResultNeedsRowsAffected[resultVarName] {
		return resultVarName + "_RowsAffected"
	}
	if resultVarName == "" && t.varCtx.NeedsLastQueryRowsAffected {
		return "err_RowsAffected"
	}
	return ""
}

func (t *mysqlTranspiler) emitParsedQuery(pq *gormParsedQuery, lhsDestName, curRAVar string) {
	switch pq.Kind {
	case gormQueryCursor:
		if lhsDestName != "" {
			t.cursorQueries[lhsDestName] = pq.SQL
		}
	case gormQuerySelectInto:
		emitMySQLSelectIntoQuery(&t.bodyBuf, pq.SQL, pq.IntoVars, pq.IsMultiline)
		t.hasSelectInto = true
		if curRAVar != "" {
			t.bodyBuf.WriteString(fmt.Sprintf("SET %s = FOUND_ROWS();\n", curRAVar))
		}
	case gormQuerySelectResult:
		t.emitSelectResultQuery(pq, curRAVar)
	case gormQueryExec:
		t.emitExecQuery(pq, curRAVar)
	case gormQuerySaveUpsert:
		t.emitSaveUpsertQuery(pq, curRAVar)
	}
}

func (t *mysqlTranspiler) emitSelectResultQuery(pq *gormParsedQuery, curRAVar string) {
	if t.isMultiReturn && t.materializeMultiSlices && pq.DestName != "" && t.varCtx.SliceVars[pq.DestName] {
		t.materializedSliceVars[pq.DestName] = true
		t.bodyBuf.WriteString(fmt.Sprintf("DROP TEMPORARY TABLE IF EXISTS _gp_tmp_%s;\n", pq.DestName))
		t.bodyBuf.WriteString(fmt.Sprintf("CREATE TEMPORARY TABLE _gp_tmp_%s AS %s;\n", pq.DestName, pq.SQL))
		if curRAVar != "" {
			t.bodyBuf.WriteString(fmt.Sprintf("SET %s = ROW_COUNT();\n", curRAVar))
		}
		return
	}
	if len(t.resFields) > 0 && !t.emittedResSelect {
		t.emitResFieldsSelect()
	}
	if t.varCtx.ReturnStruct != nil || pq.DestName == "" || t.varCtx.ReturnVarNames[pq.DestName] {
		t.hasEmittedSelect = true
	}
	t.bodyBuf.WriteString(pq.SQL + ";\n")
	if curRAVar != "" {
		t.bodyBuf.WriteString(fmt.Sprintf("SET %s = FOUND_ROWS();\n", curRAVar))
	}
}

func (t *mysqlTranspiler) emitExecQuery(pq *gormParsedQuery, curRAVar string) {
	t.bodyBuf.WriteString(pq.SQL + ";\n")
	// Capture ROW_COUNT() before any subsequent SET statements, since SET resets ROW_COUNT() in MySQL.
	raCapturedVar := ""
	if curRAVar != "" {
		t.bodyBuf.WriteString(fmt.Sprintf("SET %s = ROW_COUNT();\n", curRAVar))
		raCapturedVar = curRAVar
	}
	if pq.RowsAffectedVar != "" && pq.RowsAffectedVar != curRAVar {
		if raCapturedVar != "" {
			t.bodyBuf.WriteString(fmt.Sprintf("SET %s = %s;\n", pq.RowsAffectedVar, raCapturedVar))
		} else {
			t.bodyBuf.WriteString(fmt.Sprintf("SET %s = ROW_COUNT();\n", pq.RowsAffectedVar))
			raCapturedVar = pq.RowsAffectedVar
		}
	}
	t.emitMySQLAutoIDCapture(pq, raCapturedVar)
	t.emitMySQLAutoTimeVars(pq.AutoTimeVars)
}

func (t *mysqlTranspiler) emitSaveUpsertQuery(pq *gormParsedQuery, curRAVar string) {
	t.bodyBuf.WriteString(fmt.Sprintf("IF %s = %s THEN\n", pq.SavePKVar, pq.SavePKZeroLit))
	t.bodyBuf.WriteString(pq.SaveInsertSQL + ";\n")
	if curRAVar != "" {
		t.bodyBuf.WriteString(fmt.Sprintf("SET %s = ROW_COUNT();\n", curRAVar))
	}
	t.emitMySQLAutoIDCapture(pq, curRAVar)
	t.bodyBuf.WriteString("ELSE\n")
	t.bodyBuf.WriteString(pq.SaveUpdateSQL + ";\n")
	if curRAVar != "" {
		t.bodyBuf.WriteString(fmt.Sprintf("SET %s = ROW_COUNT();\n", curRAVar))
	}
	t.bodyBuf.WriteString("END IF;\n")
	t.emitMySQLAutoTimeVars(pq.AutoTimeVars)
}

func (t *mysqlTranspiler) emitMySQLAutoIDCapture(pq *gormParsedQuery, raCapturedVar string) {
	if pq.AutoIDVar == "" {
		return
	}
	if pq.IsOnConflictDoNothing {
		condExpr := "ROW_COUNT()"
		if raCapturedVar != "" {
			condExpr = raCapturedVar
		}
		t.bodyBuf.WriteString(fmt.Sprintf("IF %s > 0 THEN\nSET %s = LAST_INSERT_ID();\nEND IF;\n", condExpr, pq.AutoIDVar))
		return
	}
	t.bodyBuf.WriteString(fmt.Sprintf("SET %s = LAST_INSERT_ID();\n", pq.AutoIDVar))
}

func (t *mysqlTranspiler) emitMySQLAutoTimeVars(vars []string) {
	for _, tv := range vars {
		if t.declaredVars[strings.TrimPrefix(tv, "v_")] {
			t.bodyBuf.WriteString(fmt.Sprintf("SET %s = NOW(3);\n", tv))
		}
	}
}

func (t *mysqlTranspiler) emitSelectInto(call *ast.CallExpr) bool {
	if len(call.Args) < 2 {
		return false
	}
	rawQuery, ok := extractSQLStringLit(call.Args[1], t.proc)
	if !ok {
		return false
	}
	isMultiline := strings.Contains(rawQuery, "\n")
	query := normalizeQueryForMySQL(rawQuery)
	if isMultiline {
		query = dedentSQL(query)
	} else {
		query = strings.ReplaceAll(query, "\t", " ")
	}

	numQs := strings.Count(query, "?")
	if 2+numQs > len(call.Args) {
		return false
	}
	for _, inArg := range call.Args[2 : 2+numQs] {
		query = strings.Replace(query, "?", t.extractArg(inArg), 1)
	}
	outs := make([]string, 0, len(call.Args)-(2+numQs))
	for _, outArg := range call.Args[2+numQs:] {
		outs = append(outs, t.extractArg(outArg))
	}

	idxFrom := findTopLevelFrom(query)
	if idxFrom == -1 {
		selectPart := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(query), ";"))
		if isMultiline {
			t.bodyBuf.WriteString(fmt.Sprintf("%s\nINTO %s;\n", selectPart, strings.Join(outs, ", ")))
		} else {
			t.bodyBuf.WriteString(fmt.Sprintf("%s INTO %s;\n", selectPart, strings.Join(outs, ", ")))
		}
		t.hasSelectInto = true
		return true
	}
	selectPart := strings.TrimSpace(query[:idxFrom])
	fromPart := strings.TrimSpace(query[idxFrom:])
	if isMultiline {
		t.bodyBuf.WriteString(fmt.Sprintf("%s\nINTO %s\n%s;\n", selectPart, strings.Join(outs, ", "), fromPart))
	} else {
		t.bodyBuf.WriteString(fmt.Sprintf("%s INTO %s %s;\n", selectPart, strings.Join(outs, ", "), fromPart))
	}
	t.hasSelectInto = true
	return true
}

func (t *mysqlTranspiler) emitTxClosure(expr ast.Expr) bool {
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
	t.hasTransaction = true
	t.bodyBuf.WriteString("SET TRANSACTION ISOLATION LEVEL READ COMMITTED;\n")
	t.bodyBuf.WriteString("START TRANSACTION;\n")
	prevInTx := t.inTxBody
	t.inTxBody = true
	for idx, st := range lit.Body.List {
		if idx == len(lit.Body.List)-1 && isTrailingTxReturn(st) {
			continue
		}
		t.walkStmt(st)
	}
	t.inTxBody = prevInTx
	t.bodyBuf.WriteString("COMMIT AND NO CHAIN;\n")
	return true
}

func (t *mysqlTranspiler) walkStmt(stmt ast.Stmt) {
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
		t.bodyBuf.WriteString(fmt.Sprintf("SET %s = %s %s 1;\n", target, target, op))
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

func (t *mysqlTranspiler) emitDeclStmt(s *ast.DeclStmt) {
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

func (t *mysqlTranspiler) emitValueSpec(vSpec *ast.ValueSpec) {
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
			if isNonLiteralVarInit(val) || len(t.loopStack) > 0 || !t.topLevelInitedVars[name.Name] || strings.EqualFold(t.varSQLTypes[name.Name], "JSON") {
				t.bodyBuf.WriteString(fmt.Sprintf("SET v_%s = %s;\n", name.Name, t.extractArg(val)))
			}
		}
	}
}

func (t *mysqlTranspiler) emitLocalStructLitInit(varName string, ls *localStructInfo, val ast.Expr) bool {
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
			t.bodyBuf.WriteString(fmt.Sprintf("SET v_%s_%s = %s;\n", varName, keyId.Name, t.extractArg(kv.Value)))
			continue
		}
		if assoc, ok := ls.Associations[keyId.Name]; ok && assoc.TargetStruct != nil {
			t.emitNestedAssocLitInit(varName, keyId.Name, assoc.TargetStruct, kv.Value)
			continue
		}
		t.bodyBuf.WriteString(fmt.Sprintf("SET v_%s_%s = %s;\n", varName, keyId.Name, t.extractArg(kv.Value)))
	}
	return true
}

func (t *mysqlTranspiler) emitNestedAssocLitInit(varName, assocName string, target *localStructInfo, val ast.Expr) {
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
			t.bodyBuf.WriteString(fmt.Sprintf("SET v_%s_%s_%s = %s;\n", varName, assocName, skId.Name, t.extractArg(skv.Value)))
		}
	}
}

func (t *mysqlTranspiler) emitAssignStmt(s *ast.AssignStmt) {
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
		t.bodyBuf.WriteString(fmt.Sprintf("SET %s = %s + (%s);\n", lhs, lhs, val))
	case token.SUB_ASSIGN:
		t.bodyBuf.WriteString(fmt.Sprintf("SET %s = %s - (%s);\n", lhs, lhs, val))
	case token.MUL_ASSIGN:
		t.bodyBuf.WriteString(fmt.Sprintf("SET %s = %s * (%s);\n", lhs, lhs, val))
	case token.QUO_ASSIGN:
		t.bodyBuf.WriteString(fmt.Sprintf("SET %s = %s / (%s);\n", lhs, lhs, val))
	default:
		t.bodyBuf.WriteString(fmt.Sprintf("SET %s = %s;\n", lhs, val))
	}
}

func (t *mysqlTranspiler) handleSpecialSingleRhsAssign(s *ast.AssignStmt) bool {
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

func (t *mysqlTranspiler) handleBlankOrErrAssign(s *ast.AssignStmt) bool {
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

func (t *mysqlTranspiler) emitSubProcOrSelectIntoCall(call *ast.CallExpr) bool {
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
		if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "gormproc" && sel.Sel.Name == "SelectInto" {
			return t.emitSelectInto(call)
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

func (t *mysqlTranspiler) resolveAssignLHS(s *ast.AssignStmt) (string, bool) {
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

func (t *mysqlTranspiler) resolveIdentAssignLHS(id *ast.Ident, s *ast.AssignStmt) (string, bool) {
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

func (t *mysqlTranspiler) resolveSelectorAssignLHS(sel *ast.SelectorExpr, s *ast.AssignStmt) string {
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

func (t *mysqlTranspiler) trackResField(fieldName string, rhs ast.Expr) {
	if !t.resFieldSet[fieldName] {
		t.resFieldSet[fieldName] = true
		t.resFields = append(t.resFields, fieldName)
	}
	if !t.declaredVars[fieldName] {
		t.declareVar(fieldName, nil, rhs)
	}
}

func (t *mysqlTranspiler) emitResCompositeLitFields(comp *ast.CompositeLit) {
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
		t.bodyBuf.WriteString(fmt.Sprintf("SET v_%s = %s;\n", keyId.Name, t.extractArg(kv.Value)))
	}
}

func (t *mysqlTranspiler) emitInterceptedGormprocAssign(lhs string, rhs ast.Expr) bool {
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
		t.bodyBuf.WriteString(fmt.Sprintf("SET %s = JSON_UNQUOTE(JSON_EXTRACT(%s, %s));\n", lhs, t.extractArg(call.Args[0]), t.extractArg(call.Args[1])))
		return true
	case "JSONLength":
		t.bodyBuf.WriteString(fmt.Sprintf("SET %s = JSON_LENGTH(%s, %s);\n", lhs, t.extractArg(call.Args[0]), t.extractArg(call.Args[1])))
		return true
	}
	return false
}

func (t *mysqlTranspiler) emitForStmt(s *ast.ForStmt) {
	if rowsVar := extractRowsNextVar(s.Cond); rowsVar != "" {
		if cursorSQL, ok := t.cursorQueries[rowsVar]; ok && s.Body != nil {
			t.emitCursorLoop(s, rowsVar, cursorSQL)
			return
		}
	}

	if initAssign, ok := s.Init.(*ast.AssignStmt); ok {
		if id, ok := initAssign.Lhs[0].(*ast.Ident); ok {
			t.bodyBuf.WriteString(fmt.Sprintf("SET v_%s = %s;\n", id.Name, t.extractArg(initAssign.Rhs[0])))
		}
	}

	postSQL := t.buildLoopPostSQL(s.Post)
	needsLabel := hasLoopBranchStmt(s.Body)
	t.stmtDepth++
	if needsLabel {
		t.loopSeq++
		label := fmt.Sprintf("loop_%d", t.loopSeq)
		t.loopStack = append(t.loopStack, loopContext{label: label, postSQL: postSQL})
		t.bodyBuf.WriteString(fmt.Sprintf("%s: WHILE %s DO\n", label, t.extractArg(s.Cond)))
		t.walkStmt(s.Body)
		t.loopStack = t.loopStack[:len(t.loopStack)-1]
		t.bodyBuf.WriteString(postSQL)
		t.bodyBuf.WriteString(fmt.Sprintf("END WHILE %s;\n", label))
	} else {
		t.bodyBuf.WriteString("WHILE " + t.extractArg(s.Cond) + " DO\n")
		t.walkStmt(s.Body)
		t.bodyBuf.WriteString(postSQL)
		t.bodyBuf.WriteString("END WHILE;\n")
	}
	t.stmtDepth--
}

func (t *mysqlTranspiler) buildLoopPostSQL(post ast.Stmt) string {
	if postInc, ok := post.(*ast.IncDecStmt); ok {
		if id, ok := postInc.X.(*ast.Ident); ok {
			if op := postInc.Tok.String()[:1]; op == "+" || op == "-" {
				return fmt.Sprintf("SET v_%s = v_%s %s 1;\n", id.Name, id.Name, op)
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
		return fmt.Sprintf("SET %s = %s + (%s);\n", target, target, val)
	case token.SUB_ASSIGN:
		return fmt.Sprintf("SET %s = %s - (%s);\n", target, target, val)
	default:
		return fmt.Sprintf("SET %s = %s;\n", target, val)
	}
}

func (t *mysqlTranspiler) emitCursorLoop(s *ast.ForStmt, rowsVar, cursorSQL string) {
	t.cursorSeq++
	curName := fmt.Sprintf("cur_%s", rowsVar)
	doneVar := fmt.Sprintf("v_done_%s", rowsVar)
	if t.cursorSeq > 1 {
		curName = fmt.Sprintf("cur_%s_%d", rowsVar, t.cursorSeq)
		doneVar = fmt.Sprintf("v_done_%s_%d", rowsVar, t.cursorSeq)
	}
	loopLabel := fmt.Sprintf("%s_loop", curName)
	t.declsBuf.WriteString(fmt.Sprintf("DECLARE %s BOOLEAN DEFAULT FALSE;\n", doneVar))
	t.cursorsBuf.WriteString(fmt.Sprintf("DECLARE %s CURSOR FOR %s;\n", curName, cursorSQL))
	t.cursorDoneVars = append(t.cursorDoneVars, doneVar)

	var scanVars []string
	scanStmtIdx := -1
	for idx, bs := range s.Body.List {
		if vars, matched := extractRowsScanStmt(bs, rowsVar, cursorSQL, t.varCtx, t.extractArg, t.declareStructField); matched {
			scanVars = vars
			scanStmtIdx = idx
			break
		}
	}

	t.bodyBuf.WriteString(fmt.Sprintf("OPEN %s;\n", curName))
	t.bodyBuf.WriteString(fmt.Sprintf("%s: LOOP\n", loopLabel))
	t.bodyBuf.WriteString(fmt.Sprintf("SET %s = FALSE;\n", doneVar))
	if len(scanVars) > 0 {
		t.bodyBuf.WriteString(fmt.Sprintf("FETCH %s INTO %s;\n", curName, strings.Join(scanVars, ", ")))
	}
	t.bodyBuf.WriteString(fmt.Sprintf("IF %s THEN\nLEAVE %s;\nEND IF;\n", doneVar, loopLabel))
	t.stmtDepth++
	t.loopStack = append(t.loopStack, loopContext{label: loopLabel})
	for idx, bs := range s.Body.List {
		if idx == scanStmtIdx {
			continue
		}
		t.walkStmt(bs)
	}
	t.loopStack = t.loopStack[:len(t.loopStack)-1]
	t.stmtDepth--
	t.bodyBuf.WriteString(fmt.Sprintf("END LOOP %s;\n", loopLabel))
	t.bodyBuf.WriteString(fmt.Sprintf("CLOSE %s;\n", curName))
}

func (t *mysqlTranspiler) emitBranchStmt(s *ast.BranchStmt) {
	if len(t.loopStack) == 0 {
		return
	}
	top := t.loopStack[len(t.loopStack)-1]
	if s.Tok == token.CONTINUE {
		if top.postSQL != "" {
			t.bodyBuf.WriteString(top.postSQL)
		}
		t.bodyBuf.WriteString(fmt.Sprintf("ITERATE %s;\n", top.label))
		return
	}
	if s.Tok == token.BREAK && (t.inSwitchDepth == 0 || s.Label != nil) {
		t.bodyBuf.WriteString(fmt.Sprintf("LEAVE %s;\n", top.label))
	}
}

func switchNeedsSearchedCase(s *ast.SwitchStmt) bool {
	if s.Tag == nil {
		return true
	}
	if s.Body == nil {
		return false
	}
	for _, st := range s.Body.List {
		if cc, ok := st.(*ast.CaseClause); ok && len(cc.List) > 1 {
			return true
		}
	}
	return false
}

func (t *mysqlTranspiler) emitSwitchStmt(s *ast.SwitchStmt) {
	t.inSwitchDepth++
	t.stmtDepth++
	searched := switchNeedsSearchedCase(s)
	tagSQL := ""
	if s.Tag != nil {
		tagSQL = t.extractArg(s.Tag)
	}
	t.switchStack = append(t.switchStack, mysqlSwitchFrame{searched: searched, tagExpr: tagSQL})
	if searched {
		t.bodyBuf.WriteString("CASE\n")
	} else {
		t.bodyBuf.WriteString(fmt.Sprintf("CASE %s\n", tagSQL))
	}
	t.walkStmt(s.Body)
	t.bodyBuf.WriteString("END CASE;\n")
	t.switchStack = t.switchStack[:len(t.switchStack)-1]
	t.stmtDepth--
	t.inSwitchDepth--
}

func (t *mysqlTranspiler) emitCaseClause(s *ast.CaseClause) {
	if len(s.List) > 0 {
		conds := make([]string, 0, len(s.List))
		for _, expr := range s.List {
			conds = append(conds, t.extractArg(expr))
		}
		t.bodyBuf.WriteString(fmt.Sprintf("WHEN %s THEN\n", t.formatCaseWhenExpr(conds)))
	} else {
		t.bodyBuf.WriteString("ELSE\n")
	}
	for _, stmt := range s.Body {
		t.walkStmt(stmt)
	}
}

func (t *mysqlTranspiler) formatCaseWhenExpr(conds []string) string {
	if len(t.switchStack) == 0 {
		return strings.Join(conds, ", ")
	}
	top := t.switchStack[len(t.switchStack)-1]
	if !top.searched {
		return strings.Join(conds, ", ")
	}
	if top.tagExpr == "" {
		return strings.Join(conds, " OR ")
	}
	if len(conds) > 1 {
		return fmt.Sprintf("%s IN (%s)", top.tagExpr, strings.Join(conds, ", "))
	}
	return fmt.Sprintf("%s = %s", top.tagExpr, conds[0])
}

func (t *mysqlTranspiler) emitIfStmt(s *ast.IfStmt) {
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

func (t *mysqlTranspiler) emitIfInit(init ast.Stmt) bool {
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

func (t *mysqlTranspiler) emitReturnStmt(s *ast.ReturnStmt) {
	if len(s.Results) == 1 && t.emitTxClosure(s.Results[0]) {
		return
	}
	if t.isMultiReturn && len(s.Results) >= len(t.varCtx.MultiReturnSlots) {
		t.emitMultiReturnStmt(s)
		return
	}
	t.emitSingleReturnStmt(s)
}

func (t *mysqlTranspiler) emitSignalErrorCall(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "gormproc" && sel.Sel.Name == "SignalError" && len(call.Args) >= 2 {
		t.bodyBuf.WriteString(fmt.Sprintf("SIGNAL SQLSTATE '45000' SET\n\tMYSQL_ERRNO = %s,\n\tMESSAGE_TEXT = %s;\n", t.extractArg(call.Args[0]), t.extractArg(call.Args[1])))
		return true
	}
	if (sel.Sel.Name == "New" || sel.Sel.Name == "Errorf") && len(call.Args) > 0 {
		if lit, ok := call.Args[0].(*ast.BasicLit); ok {
			t.bodyBuf.WriteString(fmt.Sprintf("SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = %s;\n", lit.Value))
			return true
		}
		if id, ok := call.Args[0].(*ast.Ident); ok && isProcConst(t.proc, id.Name) {
			t.bodyBuf.WriteString(fmt.Sprintf("SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = %s;\n", t.extractArg(call.Args[0])))
			return true
		}
	}
	return false
}

func (t *mysqlTranspiler) emitMultiReturnStmt(s *ast.ReturnStmt) {
	if isErrorOnlyMultiReturn(s, len(t.varCtx.MultiReturnSlots)) {
		t.emitSignalErrorCall(s.Results[len(s.Results)-1])
		return
	}
	for k, sl := range t.varCtx.MultiReturnSlots {
		t.emitMultiReturnSlot(sl, s.Results[k])
	}
	if t.stmtDepth > 0 && !t.inTxBody {
		t.needsProcLabel = true
		t.bodyBuf.WriteString("LEAVE proc;\n")
	}
}

func (t *mysqlTranspiler) emitMultiReturnSlot(sl multiReturnSlot, resExpr ast.Expr) {
	if t.emitQuery(resExpr) {
		t.hasEmittedSelect = true
		return
	}
	switch sl.Kind {
	case multiSlotScalar:
		t.bodyBuf.WriteString(fmt.Sprintf("SELECT %s AS result;\n", t.extractArg(resExpr)))
		t.hasEmittedSelect = true
	case multiSlotStruct:
		t.emitMultiReturnStructSlot(sl, resExpr)
	case multiSlotSliceStruct, multiSlotSliceScalar:
		t.emitMultiReturnSliceSlot(sl, resExpr)
	}
}

func (t *mysqlTranspiler) emitMultiReturnStructSlot(sl multiReturnSlot, resExpr ast.Expr) {
	if sl.StructInfo == nil {
		return
	}
	unwrappedRes := resExpr
	if u, ok := unwrappedRes.(*ast.UnaryExpr); ok && u.Op == token.AND {
		unwrappedRes = u.X
	}
	var cols []string
	if stComp, isLit := isStructLitExpr(resExpr); isLit {
		fm := buildStructLitFieldMap(stComp)
		for _, fi := range sl.StructInfo.Fields {
			if valExpr, exists := fm[fi.GoName]; exists {
				cols = append(cols, fmt.Sprintf("%s AS %s", t.extractArg(valExpr), fi.Column))
			} else {
				cols = append(cols, fmt.Sprintf("%s AS %s", formatDefaultFieldZeroSQL(fi, "mysql"), fi.Column))
			}
		}
		if len(cols) > 0 {
			t.bodyBuf.WriteString(fmt.Sprintf("SELECT %s;\n", strings.Join(cols, ", ")))
			t.hasEmittedSelect = true
		}
		return
	}
	if id, isId := unwrappedRes.(*ast.Ident); isId && id.Name != "nil" {
		for _, fi := range sl.StructInfo.Fields {
			t.declareStructField(id.Name, fi)
			cols = append(cols, fmt.Sprintf("v_%s_%s AS %s", id.Name, fi.GoName, fi.Column))
		}
		if len(cols) > 0 {
			t.bodyBuf.WriteString(fmt.Sprintf("SELECT %s;\n", strings.Join(cols, ", ")))
			t.hasEmittedSelect = true
		}
		return
	}
	if len(sl.StructInfo.Fields) > 0 {
		for _, fi := range sl.StructInfo.Fields {
			cols = append(cols, fmt.Sprintf("NULL AS %s", fi.Column))
		}
		t.bodyBuf.WriteString(fmt.Sprintf("SELECT %s FROM DUAL WHERE 1 = 0;\n", strings.Join(cols, ", ")))
	} else {
		t.bodyBuf.WriteString("SELECT NULL AS result FROM DUAL WHERE 1 = 0;\n")
	}
	t.hasEmittedSelect = true
}

func (t *mysqlTranspiler) emitMultiReturnSliceSlot(sl multiReturnSlot, resExpr ast.Expr) {
	if !t.materializeMultiSlices {
		return
	}
	if id, isId := resExpr.(*ast.Ident); isId && id.Name != "nil" && t.materializedSliceVars[id.Name] {
		t.bodyBuf.WriteString(fmt.Sprintf("SELECT * FROM _gp_tmp_%s;\n", id.Name))
		t.bodyBuf.WriteString(fmt.Sprintf("DROP TEMPORARY TABLE IF EXISTS _gp_tmp_%s;\n", id.Name))
		t.hasEmittedSelect = true
		return
	}
	if sl.Kind == multiSlotSliceStruct && sl.StructInfo != nil && len(sl.StructInfo.Fields) > 0 {
		emptyCols := make([]string, 0, len(sl.StructInfo.Fields))
		for _, fi := range sl.StructInfo.Fields {
			emptyCols = append(emptyCols, fmt.Sprintf("NULL AS %s", fi.Column))
		}
		t.bodyBuf.WriteString(fmt.Sprintf("SELECT %s FROM DUAL WHERE 1 = 0;\n", strings.Join(emptyCols, ", ")))
	} else {
		t.bodyBuf.WriteString("SELECT NULL AS result FROM DUAL WHERE 1 = 0;\n")
	}
	t.hasEmittedSelect = true
}

func (t *mysqlTranspiler) emitSingleReturnStmt(s *ast.ReturnStmt) {
	emittedSignalOrQuery := false
	isErrReturn := false
	if len(s.Results) > 0 {
		if id, ok := s.Results[len(s.Results)-1].(*ast.Ident); ok && id.Name == "err" {
			isErrReturn = true
		}
	}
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
				if t.emitSignalErrorCall(call) {
					emittedSignalOrQuery = true
					continue
				}
				if sel.Sel.Name == "New" || sel.Sel.Name == "Errorf" {
					continue
				}
			}
		}
		if idx == 0 && t.analysis != nil && t.analysis.ReturnsResult {
			if id, ok := res.(*ast.Ident); !ok || (id.Name != "res" && id.Name != "nil" && id.Name != "err" && !t.varCtx.SliceVars[id.Name] && !(t.varCtx.ReturnVarNames[id.Name] && t.varCtx.ReturnStruct != nil)) {
				t.scalarRetExpr = t.extractArg(res)
			}
		}
	}
	if t.stmtDepth > 0 && !emittedSignalOrQuery && !isErrReturn && !t.inTxBody {
		if len(t.resFields) > 0 {
			selectCols := make([]string, 0, len(t.resFields))
			for _, field := range t.resFields {
				selectCols = append(selectCols, fmt.Sprintf("v_%s AS %s", field, field))
			}
			t.bodyBuf.WriteString(fmt.Sprintf("SELECT %s;\n", strings.Join(selectCols, ", ")))
		}
		t.needsProcLabel = true
		t.bodyBuf.WriteString("LEAVE proc;\n")
	}
}

func (t *mysqlTranspiler) emitExprStmt(s *ast.ExprStmt) {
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
				t.emitSelectInto(call)
			}
			return
		}
	}
	t.emitSubProcOrSelectIntoCall(call)
}

func (t *mysqlTranspiler) emitHandlers() {
	if len(t.cursorDoneVars) == 1 {
		t.handlersBuf.WriteString(fmt.Sprintf("DECLARE CONTINUE HANDLER FOR NOT FOUND SET %s = TRUE;\n", t.cursorDoneVars[0]))
	} else if len(t.cursorDoneVars) > 1 {
		sets := make([]string, 0, len(t.cursorDoneVars))
		for _, dv := range t.cursorDoneVars {
			sets = append(sets, fmt.Sprintf("SET %s = TRUE;", dv))
		}
		t.handlersBuf.WriteString(fmt.Sprintf("DECLARE CONTINUE HANDLER FOR NOT FOUND BEGIN %s END;\n", strings.Join(sets, " ")))
	} else if t.hasTransaction || t.hasSelectInto {
		t.handlersBuf.WriteString("DECLARE CONTINUE HANDLER FOR NOT FOUND BEGIN END;\n")
	}
	if t.hasTransaction {
		t.handlersBuf.WriteString("DECLARE EXIT HANDLER FOR SQLEXCEPTION BEGIN ROLLBACK AND NO CHAIN; RESIGNAL; END;\n")
	}
}

func (t *mysqlTranspiler) emitTrailingResultSelect() {
	if len(t.resFields) > 0 && !t.emittedResSelect {
		t.emitResFieldsSelect()
		return
	}
	if !t.isMultiReturn && t.analysis != nil && t.analysis.ReturnsResult && !t.hasEmittedSelect && t.scalarRetExpr != "" && t.scalarRetExpr != "NULL" && t.scalarRetExpr != "''" {
		t.bodyBuf.WriteString(fmt.Sprintf("SELECT %s AS result;\n", t.scalarRetExpr))
	}
}

func (t *mysqlTranspiler) assembleOutput() string {
	var finalBuf bytes.Buffer
	beginHeader, endFooter := "BEGIN", "END;"
	if t.needsProcLabel {
		beginHeader, endFooter = "proc: BEGIN", "END proc;"
	}
	finalBuf.WriteString(fmt.Sprintf("CREATE PROCEDURE %s(%s)\n%s\n", t.funcName, strings.Join(t.params, ", "), beginHeader))
	if constDecls := formatMySQLConstDecls(t.proc, t.varSQLTypes, t.usedConstVars); constDecls != "" {
		finalBuf.WriteString(constDecls)
	}
	if t.declsBuf.Len() > 0 {
		finalBuf.WriteString(t.declsBuf.String())
	}
	if t.cursorsBuf.Len() > 0 {
		finalBuf.WriteString(t.cursorsBuf.String())
	}
	if t.handlersBuf.Len() > 0 {
		finalBuf.WriteString(t.handlersBuf.String())
	}
	finalBuf.WriteString(t.bodyBuf.String())
	finalBuf.WriteString(endFooter)
	return finalBuf.String()
}

func formatSQL(sql string) string {
	lines := strings.Split(sql, "\n")
	var formatted []string
	indent := 0

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}

		isBlockEnd := ((trimmed == "END;" || trimmed == "END proc;") && !strings.HasPrefix(line, " ")) ||
			strings.HasPrefix(trimmed, "END IF") ||
			strings.HasPrefix(trimmed, "END WHILE") ||
			strings.HasPrefix(trimmed, "END CASE") ||
			strings.HasPrefix(trimmed, "END LOOP")
		isWhenThen := strings.HasPrefix(trimmed, "WHEN ") && strings.HasSuffix(trimmed, " THEN") && !strings.Contains(trimmed, " THEN ")
		outdentNow := isBlockEnd || trimmed == "ELSE" || isWhenThen || strings.HasPrefix(trimmed, "ELSEIF ")

		currentIndent := indent
		if outdentNow {
			currentIndent--
			if currentIndent < 0 {
				currentIndent = 0
			}
		}

		content := strings.TrimRight(line, " \t\r")
		formatted = append(formatted, strings.Repeat("\t", currentIndent)+content)

		isCaseStart := trimmed == "CASE" || (strings.HasPrefix(trimmed, "CASE ") && !strings.Contains(trimmed, " END"))
		if strings.HasPrefix(trimmed, "BEGIN") || strings.HasPrefix(trimmed, "proc: BEGIN") || strings.HasPrefix(trimmed, "IF ") || strings.HasPrefix(trimmed, "WHILE ") || (strings.Contains(trimmed, ": WHILE ") && strings.HasSuffix(trimmed, " DO")) || strings.HasSuffix(trimmed, " LOOP") || trimmed == "LOOP" || isCaseStart || trimmed == "ELSE" || isWhenThen || strings.HasPrefix(trimmed, "ELSEIF ") {
			indent = currentIndent + 1
		}
		if isBlockEnd {
			indent = currentIndent
		}
	}
	return strings.Join(formatted, "\n")
}
