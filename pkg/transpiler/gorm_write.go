package transpiler

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"sort"
	"strings"

	"github.com/Zvezdan95/goproc/pkg/parser"
)

type parsedOnConflict struct {
	Present      bool
	DoNothing    bool
	UpdateAll    bool
	OnConstraint string
	Columns      []string
	AssignCols   []string
	AssignExprs  []onConflictAssignment
}

type onConflictAssignment struct {
	Column string
	Expr   string
}

func isTimeStructType(t types.Type) bool {
	if t == nil {
		return false
	}
	for {
		ptr, ok := t.(*types.Pointer)
		if !ok {
			break
		}
		t = ptr.Elem()
	}
	named, ok := t.(*types.Named)
	if !ok || named == nil || named.Obj() == nil || named.Obj().Pkg() == nil {
		return false
	}
	pkgPath := named.Obj().Pkg().Path()
	name := named.Obj().Name()
	return (pkgPath == "time" && name == "Time") || (pkgPath == "database/sql" && name == "NullTime")
}

func isTimeStructAST(expr ast.Expr) bool {
	if expr == nil {
		return false
	}
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkgId, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	return (pkgId.Name == "time" && sel.Sel.Name == "Time") ||
		(pkgId.Name == "sql" && sel.Sel.Name == "NullTime")
}

func isAutoCreateTimeField(fi structFieldInfo) bool {
	return fi.IsTimeField && !fi.IsDeletedAt && (fi.GoName == "CreatedAt" || strings.EqualFold(fi.Column, "created_at"))
}

func isAutoUpdateTimeField(fi structFieldInfo) bool {
	return fi.IsTimeField && !fi.IsDeletedAt && (fi.GoName == "UpdatedAt" || strings.EqualFold(fi.Column, "updated_at"))
}

func isAutoIncrementIntegerSQLType(sqlType string) bool {
	switch strings.ToUpper(strings.TrimSpace(sqlType)) {
	case "BIGINT", "INT", "INTEGER", "SMALLINT", "TINYINT":
		return true
	}
	return false
}

func isGormWriteTerminalMethod(name string) bool {
	switch name {
	case "Create", "CreateInBatches", "Save", "Update", "Updates", "UpdateColumn", "UpdateColumns", "Delete":
		return true
	}
	return false
}

func recordStructFieldInitFromCompLit(varCtx *procVarContext, varName string, ls *localStructInfo, comp *ast.CompositeLit, extractArg func(ast.Expr) string) {
	if varCtx == nil || varName == "" || comp == nil {
		return
	}
	if varCtx.StructFieldInit == nil {
		varCtx.StructFieldInit = make(map[string]map[string]string)
	}
	if varCtx.StructPKKnownNonZero == nil {
		varCtx.StructPKKnownNonZero = make(map[string]bool)
	}
	fieldMap := make(map[string]string)
	var pkGoName string
	if ls != nil {
		_, pkGoName = primaryKeyColumn(ls, false)
	}
	for _, elt := range comp.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		keyId, ok := kv.Key.(*ast.Ident)
		if !ok || isZeroLitExpr(kv.Value) {
			continue
		}
		fieldMap[keyId.Name] = extractArg(kv.Value)
		if pkGoName != "" && keyId.Name == pkGoName {
			varCtx.StructPKKnownNonZero[varName] = true
		}
	}
	varCtx.StructFieldInit[varName] = fieldMap
}

func recordStructFieldAssign(varCtx *procVarContext, varName string, ls *localStructInfo, fieldName string, rhs ast.Expr, extractArg func(ast.Expr) string) {
	if varCtx == nil || varName == "" || fieldName == "" || rhs == nil {
		return
	}
	if varCtx.StructFieldInit == nil {
		varCtx.StructFieldInit = make(map[string]map[string]string)
	}
	if varCtx.StructPKKnownNonZero == nil {
		varCtx.StructPKKnownNonZero = make(map[string]bool)
	}
	if varCtx.StructFieldInit[varName] == nil {
		varCtx.StructFieldInit[varName] = make(map[string]string)
	}
	if isZeroLitExpr(rhs) {
		delete(varCtx.StructFieldInit[varName], fieldName)
		if ls != nil {
			if _, pkGo := primaryKeyColumn(ls, false); pkGo == fieldName {
				delete(varCtx.StructPKKnownNonZero, varName)
			}
		}
		return
	}
	varCtx.StructFieldInit[varName][fieldName] = extractArg(rhs)
	if ls != nil {
		if _, pkGo := primaryKeyColumn(ls, false); pkGo == fieldName {
			varCtx.StructPKKnownNonZero[varName] = true
		}
	}
}

func extractGormExprOrVal(
	expr ast.Expr,
	proc *parser.Procedure,
	dialect string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(string, structFieldInfo),
) string {
	if expr == nil {
		return "NULL"
	}
	unwrapped := unwrapAddrExpr(expr)
	d := newSQLDialect(dialect)

	if sqlStr, args, ok := parseGormExprCallOrLit(unwrapped, proc); ok {
		res := substitutePlaceholdersSmart(sqlStr, args, proc, dialect, varCtx, extractArg, declareStructField, nil)
		return strings.TrimSpace(d.normalizeSQL(res))
	}
	if id, ok := expr.(*ast.Ident); ok && id.Name == "nil" {
		return "NULL"
	}
	return extractArg(expr)
}

func unwrapAddrExpr(expr ast.Expr) ast.Expr {
	if u, ok := expr.(*ast.UnaryExpr); ok && u.Op == token.AND {
		return u.X
	}
	return expr
}

func parseGormExprCallOrLit(unwrapped ast.Expr, proc ...*parser.Procedure) (string, []ast.Expr, bool) {
	if call, ok := unwrapped.(*ast.CallExpr); ok {
		if sel, isSel := call.Fun.(*ast.SelectorExpr); isSel && sel.Sel.Name == "Expr" {
			if pkgId, isPkg := sel.X.(*ast.Ident); isPkg && pkgId.Name == "gorm" && len(call.Args) >= 1 {
				if sqlStr, okLit := extractSQLStringLit(call.Args[0], proc...); okLit {
					return sqlStr, call.Args[1:], true
				}
			}
		}
	}
	comp, ok := unwrapped.(*ast.CompositeLit)
	if !ok || compositeLitTypeName(comp) != "Expr" {
		return "", nil, false
	}
	var sqlStr string
	var vars []ast.Expr
	for _, elt := range comp.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		kId, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		switch kId.Name {
		case "SQL":
			if s, okLit := extractSQLStringLit(kv.Value, proc...); okLit {
				sqlStr = s
			}
		case "Vars":
			if vComp, okSlice := kv.Value.(*ast.CompositeLit); okSlice {
				vars = vComp.Elts
			}
		}
	}
	if sqlStr == "" {
		return "", nil, false
	}
	return sqlStr, vars, true
}

func compositeLitTypeName(comp *ast.CompositeLit) string {
	switch te := comp.Type.(type) {
	case *ast.SelectorExpr:
		return te.Sel.Name
	case *ast.Ident:
		return te.Name
	}
	return ""
}

func collectSelectOmitSets(
	builderSteps []gormChainStep,
	modelStruct *localStructInfo,
	varCtx *procVarContext,
	proc ...*parser.Procedure,
) (restricted bool, selectAll bool, selectSet map[string]bool, omitSet map[string]bool) {
	selectSet = make(map[string]bool)
	omitSet = make(map[string]bool)

	for _, st := range builderSteps {
		switch st.name {
		case "Select":
			restricted = true
			if collectWriteColumnTokens(st.call.Args, selectSet, modelStruct, varCtx, true, proc...) {
				selectAll = true
			}
		case "Omit":
			collectWriteColumnTokens(st.call.Args, omitSet, modelStruct, varCtx, false, proc...)
		}
	}
	return restricted, selectAll, selectSet, omitSet
}

func collectWriteColumnTokens(args []ast.Expr, into map[string]bool, modelStruct *localStructInfo, varCtx *procVarContext, checkStar bool, proc ...*parser.Procedure) bool {
	sawStar := false
	addToken := func(raw string) {
		for _, part := range strings.Split(raw, ",") {
			t := strings.TrimSpace(part)
			if t == "" {
				continue
			}
			into[strings.ToLower(t)] = true
			if modelStruct == nil {
				continue
			}
			if fi, ok := modelStruct.FieldByGo[t]; ok {
				into[strings.ToLower(fi.GoName)] = true
				into[strings.ToLower(fi.Column)] = true
			} else if fi, ok := modelStruct.FieldByCol[strings.ToLower(t)]; ok {
				into[strings.ToLower(fi.GoName)] = true
				into[strings.ToLower(fi.Column)] = true
			}
		}
	}
	for _, a := range args {
		if sComp, isSlice := isSliceLitExpr(a, varCtx); isSlice {
			for _, elt := range sComp.Elts {
				if s, ok := extractSQLStringLit(elt, proc...); ok {
					if checkStar && strings.TrimSpace(s) == "*" {
						sawStar = true
					}
					addToken(s)
				}
			}
			continue
		}
		if s, ok := extractSQLStringLit(a, proc...); ok {
			if checkStar && strings.TrimSpace(s) == "*" {
				sawStar = true
			}
			addToken(s)
		}
	}
	return sawStar
}

func isStructFieldPermittedForWrite(fi structFieldInfo, restricted, selectAll bool, selectSet, omitSet map[string]bool, allowAutoTime bool) bool {
	gKey := strings.ToLower(fi.GoName)
	cKey := strings.ToLower(fi.Column)
	if omitSet[gKey] || omitSet[cKey] {
		return false
	}
	if !restricted || selectAll {
		return true
	}
	if selectSet[gKey] || selectSet[cKey] {
		return true
	}
	return allowAutoTime && (isAutoCreateTimeField(fi) || isAutoUpdateTimeField(fi))
}

func isColumnPermittedForWrite(rawKey, colName string, restricted, selectAll bool, selectSet, omitSet map[string]bool) bool {
	rKey := strings.ToLower(rawKey)
	cKey := strings.ToLower(colName)
	if omitSet[rKey] || omitSet[cKey] {
		return false
	}
	if !restricted || selectAll {
		return true
	}
	return selectSet[rKey] || selectSet[cKey]
}

func resolveWriteColumnName(raw string, ls *localStructInfo) string {
	trimmed := strings.TrimSpace(raw)
	if ls != nil {
		if fi, ok := ls.FieldByGo[trimmed]; ok {
			return fi.Column
		}
		if fi, ok := ls.FieldByCol[strings.ToLower(trimmed)]; ok {
			return fi.Column
		}
	}
	if !strings.ContainsAny(trimmed, " .()") {
		for _, r := range trimmed {
			if r >= 'A' && r <= 'Z' {
				return toSnakeCase(trimmed)
			}
		}
	}
	return trimmed
}

func parseOnConflictClause(
	arg ast.Expr,
	modelStruct *localStructInfo,
	proc *parser.Procedure,
	dialect string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(string, structFieldInfo),
) parsedOnConflict {
	var res parsedOnConflict
	if arg == nil {
		return res
	}
	comp, ok := unwrapAddrExpr(arg).(*ast.CompositeLit)
	if !ok || compositeLitTypeName(comp) != "OnConflict" {
		return res
	}
	res.Present = true

	for _, elt := range comp.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		kId, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		switch kId.Name {
		case "DoNothing":
			if id, ok := kv.Value.(*ast.Ident); ok && id.Name == "true" {
				res.DoNothing = true
			}
		case "UpdateAll":
			if id, ok := kv.Value.(*ast.Ident); ok && id.Name == "true" {
				res.UpdateAll = true
			}
		case "OnConstraint":
			if s, ok := extractSQLStringLit(kv.Value, proc); ok {
				res.OnConstraint = strings.TrimSpace(s)
			}
		case "Columns":
			res.Columns = append(res.Columns, parseOnConflictColumns(kv.Value, modelStruct, proc)...)
		case "DoUpdates":
			parseOnConflictDoUpdates(kv.Value, &res, modelStruct, proc, dialect, varCtx, extractArg, declareStructField)
		}
	}
	return res
}

func parseOnConflictColumns(expr ast.Expr, modelStruct *localStructInfo, proc ...*parser.Procedure) []string {
	cComp, ok := expr.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	var cols []string
	for _, cElt := range cComp.Elts {
		if name := extractClauseColumnName(cElt, proc...); name != "" {
			cols = append(cols, resolveWriteColumnName(name, modelStruct))
		}
	}
	return cols
}

func extractClauseColumnName(expr ast.Expr, proc ...*parser.Procedure) string {
	colComp, ok := expr.(*ast.CompositeLit)
	if !ok {
		return ""
	}
	for _, cf := range colComp.Elts {
		ckv, ok := cf.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if cid, ok := ckv.Key.(*ast.Ident); ok && cid.Name == "Name" {
			if s, ok := extractSQLStringLit(ckv.Value, proc...); ok {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func parseOnConflictDoUpdates(
	val ast.Expr,
	res *parsedOnConflict,
	modelStruct *localStructInfo,
	proc *parser.Procedure,
	dialect string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(string, structFieldInfo),
) {
	if call, ok := val.(*ast.CallExpr); ok {
		parseOnConflictCallDoUpdates(call, res, modelStruct, proc, dialect, varCtx, extractArg, declareStructField)
		return
	}
	if setComp, ok := val.(*ast.CompositeLit); ok {
		parseOnConflictSetDoUpdates(setComp, res, modelStruct, proc, dialect, varCtx, extractArg, declareStructField)
	}
}

func parseOnConflictCallDoUpdates(
	call *ast.CallExpr,
	res *parsedOnConflict,
	modelStruct *localStructInfo,
	proc *parser.Procedure,
	dialect string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(string, structFieldInfo),
) {
	fnName := ""
	if sel, isSel := call.Fun.(*ast.SelectorExpr); isSel {
		fnName = sel.Sel.Name
	} else if id, isId := call.Fun.(*ast.Ident); isId {
		fnName = id.Name
	}
	if len(call.Args) < 1 {
		return
	}
	if fnName == "AssignmentColumns" {
		sComp, isSlice := isSliceLitExpr(call.Args[0], varCtx)
		if !isSlice {
			return
		}
		for _, se := range sComp.Elts {
			if s, ok := extractSQLStringLit(se, proc); ok && strings.TrimSpace(s) != "" {
				res.AssignCols = append(res.AssignCols, resolveWriteColumnName(s, modelStruct))
			}
		}
		return
	}
	if fnName != "Assignments" {
		return
	}
	mComp, isMap := isMapLitExpr(call.Args[0])
	if !isMap {
		return
	}
	type mapEntry struct {
		col string
		val ast.Expr
	}
	var entries []mapEntry
	for _, me := range mComp.Elts {
		mkv, ok := me.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if kStr, ok := extractSQLStringLit(mkv.Key, proc); ok {
			entries = append(entries, mapEntry{
				col: resolveWriteColumnName(kStr, modelStruct),
				val: mkv.Value,
			})
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].col < entries[j].col })
	for _, e := range entries {
		res.AssignExprs = append(res.AssignExprs, onConflictAssignment{
			Column: e.col,
			Expr:   extractGormExprOrVal(e.val, proc, dialect, varCtx, extractArg, declareStructField),
		})
	}
}

func parseOnConflictSetDoUpdates(
	setComp *ast.CompositeLit,
	res *parsedOnConflict,
	modelStruct *localStructInfo,
	proc *parser.Procedure,
	dialect string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(string, structFieldInfo),
) {
	for _, sElt := range setComp.Elts {
		aComp, ok := sElt.(*ast.CompositeLit)
		if !ok {
			continue
		}
		colName := ""
		var valExpr ast.Expr
		for _, af := range aComp.Elts {
			akv, ok := af.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			akId, ok := akv.Key.(*ast.Ident)
			if !ok {
				continue
			}
			if akId.Name == "Column" {
				if name := extractClauseColumnName(akv.Value, proc); name != "" {
					colName = resolveWriteColumnName(name, modelStruct)
				}
			} else if akId.Name == "Value" {
				valExpr = akv.Value
			}
		}
		if colName != "" && valExpr != nil {
			res.AssignExprs = append(res.AssignExprs, onConflictAssignment{
				Column: colName,
				Expr:   extractGormExprOrVal(valExpr, proc, dialect, varCtx, extractArg, declareStructField),
			})
		}
	}
}

func formatDefaultFieldZeroSQL(fi structFieldInfo, dialect string) string {
	if fi.IsPointer || fi.IsDeletedAt {
		return "NULL"
	}
	zeroVal := defaultZeroValueForSQLType(fi.SQLType)
	if zeroVal == "" {
		return "NULL"
	}
	return newSQLDialect(dialect).zeroLiteral(zeroVal)
}

func formatInsertWithOnConflict(
	tableName string,
	cols []string,
	rowsValues [][]string,
	oc parsedOnConflict,
	modelStruct *localStructInfo,
	dialect string,
) string {
	d := newSQLDialect(dialect)
	if len(cols) == 0 {
		return d.emptyInsertSQL(tableName, oc.Present && oc.DoNothing)
	}

	rowTuples := make([]string, 0, len(rowsValues))
	for _, r := range rowsValues {
		rowTuples = append(rowTuples, "("+strings.Join(r, ", ")+")")
	}

	prefix := d.insertPrefix(oc.Present && oc.DoNothing)
	baseSQL := fmt.Sprintf("%s %s (%s) VALUES %s", prefix, tableName, strings.Join(cols, ", "), strings.Join(rowTuples, ", "))
	if !oc.Present {
		return baseSQL
	}
	if oc.DoNothing {
		return d.onConflictDoNothingSQL(baseSQL, oc)
	}

	updatePairs := collectOnConflictUpdatePairs(oc, cols, modelStruct, d)
	if len(updatePairs) == 0 {
		return d.onConflictFallbackDoNothingSQL(baseSQL, tableName, cols, rowTuples)
	}
	return d.onConflictUpdateSQL(baseSQL, oc, cols, modelStruct, updatePairs)
}

func collectOnConflictUpdatePairs(oc parsedOnConflict, cols []string, modelStruct *localStructInfo, d sqlDialect) []string {
	var updatePairs []string
	if oc.UpdateAll {
		pkCol := ""
		if modelStruct != nil {
			pkCol, _ = primaryKeyColumn(modelStruct, false)
		}
		for _, col := range cols {
			if pkCol != "" && strings.EqualFold(col, pkCol) {
				continue
			}
			if modelStruct != nil {
				if fi, ok := modelStruct.FieldByCol[strings.ToLower(col)]; ok && (fi.IsPrimaryKey || isAutoCreateTimeField(fi)) {
					continue
				}
			}
			updatePairs = append(updatePairs, d.excludedColRef(col))
		}
	}
	for _, col := range oc.AssignCols {
		updatePairs = append(updatePairs, d.excludedColRef(col))
	}
	for _, ae := range oc.AssignExprs {
		updatePairs = append(updatePairs, fmt.Sprintf("%s = %s", ae.Column, ae.Expr))
	}
	return updatePairs
}

func resolveStructFromWriteArg(
	proc *parser.Procedure,
	call *ast.CallExpr,
	arg ast.Expr,
	varCtx *procVarContext,
	dialect string,
) *localStructInfo {
	if call != nil && proc != nil {
		if t := proc.ResolveModelType(call); t != nil {
			if ls := buildLocalStructInfoFromTypes(proc, "", t, dialect); ls != nil {
				return ls
			}
		}
	}
	if arg == nil {
		return nil
	}
	unwrapped := unwrapAddrExpr(arg)
	if id, ok := unwrapped.(*ast.Ident); ok {
		return resolveStructFromWriteIdent(proc, id.Name, varCtx, dialect)
	}
	if comp, ok := unwrapped.(*ast.CompositeLit); ok && comp.Type != nil {
		return buildLocalStructInfoFromAST(proc, "", comp.Type, dialect)
	}
	return nil
}

func resolveStructFromWriteIdent(proc *parser.Procedure, name string, varCtx *procVarContext, dialect string) *localStructInfo {
	if varCtx != nil {
		if ls, exists := varCtx.LocalStructs[name]; exists && ls != nil {
			return ls
		}
		if comp, isSlice := varCtx.LocalSliceLits[name]; isSlice && comp != nil {
			if ls := buildLocalStructInfoFromAST(proc, "", comp.Type, dialect); ls != nil {
				return ls
			}
		}
	}
	if proc == nil {
		return nil
	}
	if t, ok := proc.LocalVarTypes[name]; ok {
		if ls := buildLocalStructInfoFromTypes(proc, name, t, dialect); ls != nil {
			return ls
		}
	}
	if t, ok := proc.InlinedVarTypes[name]; ok {
		if ls := buildLocalStructInfoFromTypes(proc, name, t, dialect); ls != nil {
			return ls
		}
	}
	return nil
}

func buildStructLitFieldMap(comp *ast.CompositeLit) map[string]ast.Expr {
	res := make(map[string]ast.Expr)
	if comp == nil {
		return res
	}
	for _, elt := range comp.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			if kId, ok := kv.Key.(*ast.Ident); ok {
				res[kId.Name] = kv.Value
			}
		}
	}
	return res
}

func buildGormWriteQuery(
	proc *parser.Procedure,
	isGeneric bool,
	genericStruct *localStructInfo,
	builderSteps []gormChainStep,
	terminal gormChainStep,
	lhsDestName string,
	dialect string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(string, structFieldInfo),
) []*gormParsedQuery {
	b := &gormWriteBuilder{
		proc:               proc,
		isGeneric:          isGeneric,
		genericStruct:      genericStruct,
		builderSteps:       builderSteps,
		terminal:           terminal,
		lhsDestName:        lhsDestName,
		dialect:            newSQLDialect(dialect),
		varCtx:             varCtx,
		extractArg:         extractArg,
		declareStructField: declareStructField,
	}
	return b.build()
}

type gormWriteBuilder struct {
	proc               *parser.Procedure
	isGeneric          bool
	genericStruct      *localStructInfo
	builderSteps       []gormChainStep
	terminal           gormChainStep
	lhsDestName        string
	dialect            sqlDialect
	varCtx             *procVarContext
	extractArg         func(ast.Expr) string
	declareStructField func(string, structFieldInfo)

	modelStruct     *localStructInfo
	modelVarName    string
	modelArgExpr    ast.Expr
	targetArg       ast.Expr
	targetStruct    *localStructInfo
	effectiveStruct *localStructInfo
	tableName       string

	explicitPKCol string
	explicitPKGo  string
	restricted    bool
	selectAll     bool
	selectSet     map[string]bool
	omitSet       map[string]bool

	whereTerms   []gormWhereTerm
	unscoped     bool
	onConflict   parsedOnConflict
	genericRAVar string
}

func (b *gormWriteBuilder) build() []*gormParsedQuery {
	b.resolveModelAndTarget()
	b.resolveTableName()
	if b.tableName == "" {
		return nil
	}
	b.explicitPKCol, b.explicitPKGo = primaryKeyColumn(b.effectiveStruct, false)
	b.restricted, b.selectAll, b.selectSet, b.omitSet = collectSelectOmitSets(b.builderSteps, b.effectiveStruct, b.varCtx, b.proc)
	b.applyWriteFilters()

	method := b.terminal.name
	if b.isGeneric && b.lhsDestName != "" && b.lhsDestName != "_" && b.lhsDestName != "err" &&
		(method == "Update" || method == "Updates" || method == "Delete") {
		b.genericRAVar = b.extractArg(&ast.Ident{Name: b.lhsDestName})
	}

	switch method {
	case "Create", "CreateInBatches":
		return b.buildCreate()
	case "Save":
		return b.buildSave()
	case "Update", "UpdateColumn":
		return b.buildUpdate()
	case "Updates", "UpdateColumns":
		return b.buildUpdates()
	case "Delete":
		return b.buildDelete()
	}
	return nil
}

func (b *gormWriteBuilder) resolveModelAndTarget() {
	if b.isGeneric {
		b.modelStruct = b.genericStruct
	}
	for _, st := range b.builderSteps {
		if st.name == "Model" && len(st.call.Args) > 0 {
			b.modelArgExpr = st.call.Args[0]
			b.modelVarName = resolveDestIdentName(b.modelArgExpr)
			if ms := resolveModelExprStruct(b.proc, st.call, b.modelArgExpr, b.varCtx, b.dialect.name()); ms != nil {
				b.modelStruct = ms
			}
		}
	}
	termArgs := b.terminal.call.Args
	switch b.terminal.name {
	case "Create", "CreateInBatches", "Updates", "UpdateColumns":
		if b.isGeneric && len(termArgs) >= 2 {
			b.targetArg = termArgs[1]
		} else if !b.isGeneric && len(termArgs) >= 1 {
			b.targetArg = termArgs[0]
		}
	case "Save", "Delete":
		if !b.isGeneric && len(termArgs) >= 1 {
			b.targetArg = termArgs[0]
		}
	}
	if b.targetArg != nil {
		b.targetStruct = resolveStructFromWriteArg(b.proc, b.terminal.call, b.targetArg, b.varCtx, b.dialect.name())
	}
	b.effectiveStruct = b.modelStruct
	if b.effectiveStruct == nil {
		b.effectiveStruct = b.targetStruct
	}
}

func (b *gormWriteBuilder) resolveTableName() {
	if b.isGeneric && b.genericStruct != nil && b.genericStruct.TableName != "" {
		b.tableName = b.genericStruct.TableName
	}
	for _, st := range b.builderSteps {
		switch st.name {
		case "Table":
			if len(st.call.Args) > 0 {
				if tbl, ok := extractSQLStringLit(st.call.Args[0], b.proc); ok {
					b.tableName = substitutePlaceholdersSmart(tbl, st.call.Args[1:], b.proc, b.dialect.name(), b.varCtx, b.extractArg, b.declareStructField, nil)
				}
			}
		case "Model":
			if len(st.call.Args) > 0 {
				if tbl := b.proc.ResolveModelTableName(st.call); tbl != "" {
					b.tableName = tbl
				} else if tbl := resolveModelExprTableName(b.proc, st.call.Args[0], b.varCtx); tbl != "" {
					b.tableName = tbl
				}
			}
		}
	}
	if b.tableName == "" && b.terminal.call != nil && b.proc != nil {
		if tbl := b.proc.ResolveModelTableName(b.terminal.call); tbl != "" {
			b.tableName = tbl
		}
	}
	if b.tableName == "" && b.effectiveStruct != nil && b.effectiveStruct.TableName != "" {
		b.tableName = b.effectiveStruct.TableName
	}
}

func (b *gormWriteBuilder) applyWriteFilters() {
	dName := b.dialect.name()
	for _, st := range b.builderSteps {
		args := st.call.Args
		switch st.name {
		case "G":
			if len(args) > 1 {
				for _, opt := range args[1:] {
					if oc := parseOnConflictClause(opt, b.effectiveStruct, b.proc, dName, b.varCtx, b.extractArg, b.declareStructField); oc.Present {
						b.onConflict = oc
					}
				}
			}
		case "Unscoped":
			b.unscoped = true
		case "Clauses":
			for _, a := range args {
				if oc := parseOnConflictClause(a, b.effectiveStruct, b.proc, dName, b.varCtx, b.extractArg, b.declareStructField); oc.Present {
					b.onConflict = oc
				}
			}
		case "Where":
			if c := buildConditionSQL("AND", false, args, "", b.explicitPKCol, b.effectiveStruct, b.proc, dName, b.varCtx, b.extractArg, b.declareStructField, nil, false); c != "" {
				b.whereTerms = append(b.whereTerms, gormWhereTerm{op: "AND", cond: c})
			}
		case "Or":
			if c := buildConditionSQL("OR", false, args, "", b.explicitPKCol, b.effectiveStruct, b.proc, dName, b.varCtx, b.extractArg, b.declareStructField, nil, false); c != "" {
				b.whereTerms = append(b.whereTerms, gormWhereTerm{op: "OR", cond: c})
			}
		case "Not":
			if c := buildConditionSQL("AND", true, args, "", b.explicitPKCol, b.effectiveStruct, b.proc, dName, b.varCtx, b.extractArg, b.declareStructField, nil, false); c != "" {
				b.whereTerms = append(b.whereTerms, gormWhereTerm{op: "AND", cond: c})
			}
		}
	}
}

func (b *gormWriteBuilder) finalizeUpdateDeleteWhere(extraPKCond string) string {
	terms := make([]gormWhereTerm, 0, len(b.whereTerms)+3)
	if b.modelArgExpr != nil && b.explicitPKCol != "" {
		if comp, ok := isStructLitExpr(b.modelArgExpr); ok && b.modelStruct != nil {
			if pkC, pkV := extractStructPKValFromCompLit(b.modelStruct, comp, b.extractArg); pkC != "" && pkV != "" {
				terms = append(terms, gormWhereTerm{op: "AND", cond: fmt.Sprintf("%s = %s", pkC, pkV)})
			}
		} else if b.modelVarName != "" && b.varCtx != nil && b.varCtx.LocalStructs[b.modelVarName] != nil {
			ls := b.varCtx.LocalStructs[b.modelVarName]
			hasKnownPK := (b.varCtx.StructPKInit != nil && b.varCtx.StructPKInit[b.modelVarName] != "") ||
				(b.varCtx.StructPKKnownNonZero != nil && b.varCtx.StructPKKnownNonZero[b.modelVarName]) ||
				(len(b.whereTerms) == 0 && extraPKCond == "")
			if hasKnownPK && b.explicitPKGo != "" {
				if pkFi, ok := ls.FieldByGo[b.explicitPKGo]; ok {
					b.declareStructField(b.modelVarName, pkFi)
					terms = append(terms, gormWhereTerm{op: "AND", cond: fmt.Sprintf("%s = v_%s_%s", b.explicitPKCol, b.modelVarName, b.explicitPKGo)})
				}
			}
		}
	}
	if extraPKCond != "" {
		terms = append(terms, gormWhereTerm{op: "AND", cond: extraPKCond})
	}
	terms = append(terms, b.whereTerms...)
	if b.effectiveStruct != nil && b.effectiveStruct.DeletedAtCol != "" && !b.unscoped {
		terms = append(terms, gormWhereTerm{op: "AND", cond: b.effectiveStruct.DeletedAtCol + " IS NULL"})
	}
	return formatWhereTerms(terms)
}

func (b *gormWriteBuilder) isAutoPKField(fi structFieldInfo) bool {
	return (fi.IsPrimaryKey || (b.explicitPKGo != "" && fi.GoName == b.explicitPKGo)) && isAutoIncrementIntegerSQLType(fi.SQLType)
}

func (b *gormWriteBuilder) buildCreate() []*gormParsedQuery {
	if b.targetArg == nil {
		return nil
	}
	unwrappedArg := unwrapAddrExpr(b.targetArg)
	if mComp, isMap := isMapLitExpr(unwrappedArg); isMap {
		return b.buildMapCreate(mComp)
	}
	if sComp, isSlice := isSliceLitExpr(unwrappedArg, b.varCtx); isSlice && b.effectiveStruct != nil {
		return b.buildBatchCreate(sComp)
	}
	if stComp, isLit := isStructLitExpr(unwrappedArg); isLit && b.effectiveStruct != nil {
		return b.buildStructLitCreate(stComp)
	}
	if destVar := resolveDestIdentName(b.targetArg); destVar != "" && b.effectiveStruct != nil {
		return b.buildLocalVarCreate(destVar)
	}
	return nil
}

func (b *gormWriteBuilder) buildMapCreate(mComp *ast.CompositeLit) []*gormParsedQuery {
	entries := b.collectPermittedMapEntries(mComp)
	cols := make([]string, 0, len(entries))
	vals := make([]string, 0, len(entries))
	for _, p := range entries {
		cols = append(cols, p.col)
		vals = append(vals, extractGormExprOrVal(p.val, b.proc, b.dialect.name(), b.varCtx, b.extractArg, b.declareStructField))
	}
	sqlStr := formatInsertWithOnConflict(b.tableName, cols, [][]string{vals}, b.onConflict, b.effectiveStruct, b.dialect.name())
	return []*gormParsedQuery{{Kind: gormQueryExec, SQL: sqlStr}}
}

type writeMapEntry struct {
	rawKey string
	col    string
	val    ast.Expr
}

func (b *gormWriteBuilder) collectPermittedMapEntries(mComp *ast.CompositeLit) []writeMapEntry {
	var entries []writeMapEntry
	for _, elt := range mComp.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		kStr, ok := extractSQLStringLit(kv.Key, b.proc)
		if !ok {
			continue
		}
		col := resolveWriteColumnName(kStr, b.effectiveStruct)
		if isColumnPermittedForWrite(kStr, col, b.restricted, b.selectAll, b.selectSet, b.omitSet) {
			entries = append(entries, writeMapEntry{rawKey: kStr, col: col, val: kv.Value})
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].col < entries[j].col })
	return entries
}

func (b *gormWriteBuilder) buildBatchCreate(sComp *ast.CompositeLit) []*gormParsedQuery {
	if len(sComp.Elts) == 0 {
		return nil
	}
	if _, isMapElem := isMapLitExpr(sComp.Elts[0]); isMapElem {
		return b.buildBatchMapCreate(sComp)
	}
	return b.buildBatchStructCreate(sComp)
}

func (b *gormWriteBuilder) buildBatchMapCreate(sComp *ast.CompositeLit) []*gormParsedQuery {
	var colSet []string
	seenCol := make(map[string]bool)
	for _, elt := range sComp.Elts {
		mc, ok := isMapLitExpr(elt)
		if !ok {
			continue
		}
		for _, p := range b.collectPermittedMapEntries(mc) {
			if !seenCol[p.col] {
				seenCol[p.col] = true
				colSet = append(colSet, p.col)
			}
		}
	}
	sort.Strings(colSet)

	var rowsVals [][]string
	for _, elt := range sComp.Elts {
		mc, ok := isMapLitExpr(elt)
		if !ok {
			continue
		}
		valByCol := make(map[string]string)
		for _, kvElt := range mc.Elts {
			kv, ok := kvElt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			if kStr, ok := extractSQLStringLit(kv.Key, b.proc); ok {
				col := resolveWriteColumnName(kStr, b.effectiveStruct)
				valByCol[col] = extractGormExprOrVal(kv.Value, b.proc, b.dialect.name(), b.varCtx, b.extractArg, b.declareStructField)
			}
		}
		row := make([]string, len(colSet))
		for idx, col := range colSet {
			if v, exists := valByCol[col]; exists {
				row[idx] = v
			} else {
				row[idx] = "NULL"
			}
		}
		rowsVals = append(rowsVals, row)
	}
	sqlStr := formatInsertWithOnConflict(b.tableName, colSet, rowsVals, b.onConflict, b.effectiveStruct, b.dialect.name())
	return []*gormParsedQuery{{Kind: gormQueryExec, SQL: sqlStr}}
}

func (b *gormWriteBuilder) buildBatchStructCreate(sComp *ast.CompositeLit) []*gormParsedQuery {
	var elemMaps []map[string]ast.Expr
	anyNonZeroAutoPK := false
	for _, elt := range sComp.Elts {
		stComp, ok := unwrapAddrExpr(elt).(*ast.CompositeLit)
		if !ok {
			continue
		}
		fm := buildStructLitFieldMap(stComp)
		if b.explicitPKGo != "" {
			if pkExpr, exists := fm[b.explicitPKGo]; exists && !isZeroLitExpr(pkExpr, b.proc) {
				anyNonZeroAutoPK = true
			}
		}
		elemMaps = append(elemMaps, fm)
	}
	if len(elemMaps) == 0 {
		return nil
	}

	insertFields := b.selectBatchInsertFields(anyNonZeroAutoPK)
	cols := make([]string, len(insertFields))
	for i, fi := range insertFields {
		cols[i] = fi.Column
	}

	allRows := make([][]string, 0, len(elemMaps))
	for _, fm := range elemMaps {
		allRows = append(allRows, b.buildBatchStructRow(insertFields, fm))
	}

	batchSize := b.resolveBatchSize(len(allRows))
	var outQueries []*gormParsedQuery
	for start := 0; start < len(allRows); start += batchSize {
		end := start + batchSize
		if end > len(allRows) {
			end = len(allRows)
		}
		sqlStr := formatInsertWithOnConflict(b.tableName, cols, allRows[start:end], b.onConflict, b.effectiveStruct, b.dialect.name())
		outQueries = append(outQueries, &gormParsedQuery{Kind: gormQueryExec, SQL: sqlStr})
	}
	return outQueries
}

func (b *gormWriteBuilder) selectBatchInsertFields(anyNonZeroAutoPK bool) []structFieldInfo {
	var insertFields []structFieldInfo
	var deferredAutoPK *structFieldInfo
	for _, fi := range b.effectiveStruct.Fields {
		if !isStructFieldPermittedForWrite(fi, b.restricted, b.selectAll, b.selectSet, b.omitSet, true) {
			continue
		}
		if b.isAutoPKField(fi) {
			if anyNonZeroAutoPK {
				copied := fi
				deferredAutoPK = &copied
			}
			continue
		}
		insertFields = append(insertFields, fi)
	}
	if deferredAutoPK != nil {
		insertFields = append(insertFields, *deferredAutoPK)
	}
	return insertFields
}

func (b *gormWriteBuilder) buildBatchStructRow(fields []structFieldInfo, fm map[string]ast.Expr) []string {
	nowExpr := b.dialect.nowExpr()
	row := make([]string, len(fields))
	for i, fi := range fields {
		if valExpr, exists := fm[fi.GoName]; exists && !isZeroLitExpr(valExpr, b.proc) {
			row[i] = b.extractArg(valExpr)
		} else if isAutoCreateTimeField(fi) || isAutoUpdateTimeField(fi) {
			row[i] = nowExpr
		} else if b.isAutoPKField(fi) {
			row[i] = b.dialect.autoPKDefaultExpr()
		} else if valExpr, exists := fm[fi.GoName]; exists {
			row[i] = b.extractArg(valExpr)
		} else {
			row[i] = formatDefaultFieldZeroSQL(fi, b.dialect.name())
		}
	}
	return row
}

func (b *gormWriteBuilder) resolveBatchSize(totalRows int) int {
	if b.terminal.name != "CreateInBatches" {
		return totalRows
	}
	bsIdx := 1
	if b.isGeneric {
		bsIdx = 2
	}
	if len(b.terminal.call.Args) > bsIdx {
		if n, ok := extractConstIntLit(b.proc, b.terminal.call.Args[bsIdx]); ok && n > 0 && int(n) < totalRows {
			return int(n)
		}
	}
	return totalRows
}

func (b *gormWriteBuilder) buildStructLitCreate(stComp *ast.CompositeLit) []*gormParsedQuery {
	fm := buildStructLitFieldMap(stComp)
	nowExpr := b.dialect.nowExpr()
	var cols, vals []string
	var deferredPKCol, deferredPKVal string
	for _, fi := range b.effectiveStruct.Fields {
		if !isStructFieldPermittedForWrite(fi, b.restricted, b.selectAll, b.selectSet, b.omitSet, true) {
			continue
		}
		if b.isAutoPKField(fi) {
			if valExpr, exists := fm[fi.GoName]; exists && !isZeroLitExpr(valExpr, b.proc) {
				deferredPKCol = fi.Column
				deferredPKVal = b.extractArg(valExpr)
			}
			continue
		}
		cols = append(cols, fi.Column)
		vals = append(vals, b.structLitInsertVal(fi, fm, nowExpr))
	}
	if deferredPKCol != "" {
		cols = append(cols, deferredPKCol)
		vals = append(vals, deferredPKVal)
	}
	sqlStr := formatInsertWithOnConflict(b.tableName, cols, [][]string{vals}, b.onConflict, b.effectiveStruct, b.dialect.name())
	return []*gormParsedQuery{{Kind: gormQueryExec, SQL: sqlStr}}
}

func (b *gormWriteBuilder) structLitInsertVal(fi structFieldInfo, fm map[string]ast.Expr, nowExpr string) string {
	if valExpr, exists := fm[fi.GoName]; exists && !isZeroLitExpr(valExpr, b.proc) {
		return b.extractArg(valExpr)
	}
	if isAutoCreateTimeField(fi) || isAutoUpdateTimeField(fi) {
		return nowExpr
	}
	if valExpr, exists := fm[fi.GoName]; exists {
		return b.extractArg(valExpr)
	}
	return formatDefaultFieldZeroSQL(fi, b.dialect.name())
}

func (b *gormWriteBuilder) buildLocalVarCreate(destVar string) []*gormParsedQuery {
	b.registerLocalStructVar(destVar)
	initedFields, hasExplicitPK := b.localStructInitState(destVar)
	nowExpr := b.dialect.nowExpr()

	var cols, vals []string
	var autoIDVar, autoIDCol string
	var autoTimeVars []string
	var deferredPKCol, deferredPKVal string

	for _, fi := range b.effectiveStruct.Fields {
		if !isStructFieldPermittedForWrite(fi, b.restricted, b.selectAll, b.selectSet, b.omitSet, true) {
			continue
		}
		if b.isAutoPKField(fi) {
			b.declareStructField(destVar, fi)
			if hasExplicitPK {
				deferredPKCol = fi.Column
				deferredPKVal = fmt.Sprintf("v_%s_%s", destVar, fi.GoName)
			} else {
				autoIDVar = fmt.Sprintf("v_%s_%s", destVar, fi.GoName)
				autoIDCol = fi.Column
			}
			continue
		}
		cols = append(cols, fi.Column)
		if isAutoCreateTimeField(fi) || isAutoUpdateTimeField(fi) {
			if initedFields != nil && initedFields[fi.GoName] != "" {
				b.declareStructField(destVar, fi)
				vals = append(vals, fmt.Sprintf("v_%s_%s", destVar, fi.GoName))
			} else {
				if b.varCtx != nil && b.varCtx.ReferencedStructFields[destVar+"_"+fi.GoName] {
					b.declareStructField(destVar, fi)
				}
				vals = append(vals, nowExpr)
				autoTimeVars = append(autoTimeVars, fmt.Sprintf("v_%s_%s", destVar, fi.GoName))
			}
			continue
		}
		if fi.IsDeletedAt && (initedFields == nil || initedFields[fi.GoName] == "") {
			vals = append(vals, "NULL")
			continue
		}
		b.declareStructField(destVar, fi)
		vals = append(vals, fmt.Sprintf("v_%s_%s", destVar, fi.GoName))
	}
	if deferredPKCol != "" {
		cols = append(cols, deferredPKCol)
		vals = append(vals, deferredPKVal)
	}
	b.markStructPKAfterCreate(destVar, !(b.onConflict.Present && b.onConflict.DoNothing))

	sqlStr := formatInsertWithOnConflict(b.tableName, cols, [][]string{vals}, b.onConflict, b.effectiveStruct, b.dialect.name())
	return []*gormParsedQuery{{
		Kind:                  gormQueryExec,
		SQL:                   sqlStr,
		AutoIDVar:             autoIDVar,
		AutoIDCol:             autoIDCol,
		AutoTimeVars:          autoTimeVars,
		IsOnConflictDoNothing: b.onConflict.Present && b.onConflict.DoNothing,
	}}
}

func (b *gormWriteBuilder) registerLocalStructVar(destVar string) {
	if b.varCtx != nil && b.varCtx.LocalStructs[destVar] == nil {
		copied := *b.effectiveStruct
		copied.VarName = destVar
		b.varCtx.LocalStructs[destVar] = &copied
	}
}

func (b *gormWriteBuilder) localStructInitState(destVar string) (map[string]string, bool) {
	if b.varCtx == nil {
		return nil, false
	}
	var initedFields map[string]string
	if b.varCtx.StructFieldInit != nil {
		initedFields = b.varCtx.StructFieldInit[destVar]
	}
	hasExplicitPK := (b.varCtx.StructPKInit != nil && b.varCtx.StructPKInit[destVar] != "") ||
		(b.varCtx.StructPKKnownNonZero != nil && b.varCtx.StructPKKnownNonZero[destVar])
	return initedFields, hasExplicitPK
}

func (b *gormWriteBuilder) markStructPKAfterCreate(destVar string, setNonZero bool) {
	if b.varCtx == nil {
		return
	}
	if setNonZero {
		if b.varCtx.StructPKKnownNonZero == nil {
			b.varCtx.StructPKKnownNonZero = make(map[string]bool)
		}
		b.varCtx.StructPKKnownNonZero[destVar] = true
	}
	delete(b.varCtx.StructPKInit, destVar)
}

func (b *gormWriteBuilder) buildSave() []*gormParsedQuery {
	if b.targetArg == nil || b.effectiveStruct == nil {
		return nil
	}
	unwrappedArg := unwrapAddrExpr(b.targetArg)
	if stComp, isLit := isStructLitExpr(unwrappedArg); isLit {
		return b.buildStructLitSave(stComp)
	}
	if destVar := resolveDestIdentName(b.targetArg); destVar != "" && b.explicitPKCol != "" && b.explicitPKGo != "" {
		return b.buildLocalVarSave(destVar)
	}
	return nil
}

func (b *gormWriteBuilder) buildStructLitSave(stComp *ast.CompositeLit) []*gormParsedQuery {
	fm := buildStructLitFieldMap(stComp)
	nowExpr := b.dialect.nowExpr()
	pkVal := ""
	if b.explicitPKGo != "" {
		if pkExpr, exists := fm[b.explicitPKGo]; exists && !isZeroLitExpr(pkExpr) {
			pkVal = b.extractArg(pkExpr)
		}
	}
	if pkVal == "" {
		var cols, vals []string
		for _, fi := range b.effectiveStruct.Fields {
			if !isStructFieldPermittedForWrite(fi, b.restricted, b.selectAll, b.selectSet, b.omitSet, true) {
				continue
			}
			if b.isAutoPKField(fi) {
				continue
			}
			cols = append(cols, fi.Column)
			vals = append(vals, b.structLitInsertVal(fi, fm, nowExpr))
		}
		sqlStr := formatInsertWithOnConflict(b.tableName, cols, [][]string{vals}, b.onConflict, b.effectiveStruct, b.dialect.name())
		return []*gormParsedQuery{{Kind: gormQueryExec, SQL: sqlStr}}
	}

	var sets []string
	for _, fi := range b.effectiveStruct.Fields {
		if fi.IsPrimaryKey || fi.GoName == b.explicitPKGo {
			continue
		}
		if !isStructFieldPermittedForWrite(fi, b.restricted, b.selectAll, b.selectSet, b.omitSet, true) {
			continue
		}
		if isAutoUpdateTimeField(fi) {
			sets = append(sets, fmt.Sprintf("%s = %s", fi.Column, nowExpr))
			continue
		}
		if isAutoCreateTimeField(fi) {
			if valExpr, exists := fm[fi.GoName]; exists && !isZeroLitExpr(valExpr) {
				sets = append(sets, fmt.Sprintf("%s = %s", fi.Column, b.extractArg(valExpr)))
			}
			continue
		}
		if valExpr, exists := fm[fi.GoName]; exists {
			sets = append(sets, fmt.Sprintf("%s = %s", fi.Column, b.extractArg(valExpr)))
		} else {
			sets = append(sets, fmt.Sprintf("%s = %s", fi.Column, formatDefaultFieldZeroSQL(fi, b.dialect.name())))
		}
	}
	whereStr := b.finalizeUpdateDeleteWhere(fmt.Sprintf("%s = %s", b.explicitPKCol, pkVal))
	sqlStr := fmt.Sprintf("UPDATE %s SET %s WHERE %s", b.tableName, strings.Join(sets, ", "), whereStr)
	return []*gormParsedQuery{{Kind: gormQueryExec, SQL: sqlStr}}
}

func (b *gormWriteBuilder) buildLocalVarSave(destVar string) []*gormParsedQuery {
	b.registerLocalStructVar(destVar)
	pkFi := b.effectiveStruct.FieldByGo[b.explicitPKGo]
	b.declareStructField(destVar, pkFi)
	pkVar := fmt.Sprintf("v_%s_%s", destVar, b.explicitPKGo)
	isAutoPK := isAutoIncrementIntegerSQLType(pkFi.SQLType)
	zeroLit := "0"
	if !isAutoPK {
		zeroLit = "''"
	}

	initedFields, _ := b.localStructInitState(destVar)
	nowExpr := b.dialect.nowExpr()

	var insCols, insVals, updSets, autoTimeVars []string
	for _, fi := range b.effectiveStruct.Fields {
		if fi.IsPrimaryKey || fi.GoName == b.explicitPKGo {
			if !isAutoPK {
				insCols = append(insCols, fi.Column)
				insVals = append(insVals, pkVar)
			}
			continue
		}
		if !isStructFieldPermittedForWrite(fi, b.restricted, b.selectAll, b.selectSet, b.omitSet, true) {
			continue
		}
		insCols = append(insCols, fi.Column)
		if isAutoUpdateTimeField(fi) {
			if b.varCtx != nil && b.varCtx.ReferencedStructFields[destVar+"_"+fi.GoName] {
				b.declareStructField(destVar, fi)
			}
			insVals = append(insVals, nowExpr)
			updSets = append(updSets, fmt.Sprintf("%s = %s", fi.Column, nowExpr))
			autoTimeVars = append(autoTimeVars, fmt.Sprintf("v_%s_%s", destVar, fi.GoName))
			continue
		}
		if isAutoCreateTimeField(fi) {
			if initedFields != nil && initedFields[fi.GoName] != "" {
				b.declareStructField(destVar, fi)
				vRef := fmt.Sprintf("v_%s_%s", destVar, fi.GoName)
				insVals = append(insVals, vRef)
				updSets = append(updSets, fmt.Sprintf("%s = %s", fi.Column, vRef))
			} else {
				if b.varCtx != nil && b.varCtx.ReferencedStructFields[destVar+"_"+fi.GoName] {
					b.declareStructField(destVar, fi)
				}
				insVals = append(insVals, nowExpr)
				autoTimeVars = append(autoTimeVars, fmt.Sprintf("v_%s_%s", destVar, fi.GoName))
			}
			continue
		}
		if fi.IsDeletedAt && (initedFields == nil || initedFields[fi.GoName] == "") {
			insVals = append(insVals, "NULL")
			updSets = append(updSets, fmt.Sprintf("%s = NULL", fi.Column))
			continue
		}
		b.declareStructField(destVar, fi)
		vRef := fmt.Sprintf("v_%s_%s", destVar, fi.GoName)
		insVals = append(insVals, vRef)
		updSets = append(updSets, fmt.Sprintf("%s = %s", fi.Column, vRef))
	}

	insertSQL := formatInsertWithOnConflict(b.tableName, insCols, [][]string{insVals}, b.onConflict, b.effectiveStruct, b.dialect.name())
	whereStr := b.finalizeUpdateDeleteWhere(fmt.Sprintf("%s = %s", b.explicitPKCol, pkVar))
	updateSQL := fmt.Sprintf("UPDATE %s SET %s WHERE %s", b.tableName, strings.Join(updSets, ", "), whereStr)

	autoIDVar, autoIDCol := "", ""
	if isAutoPK {
		autoIDVar = pkVar
		autoIDCol = b.explicitPKCol
	}
	b.markStructPKAfterCreate(destVar, true)

	return []*gormParsedQuery{{
		Kind:                  gormQuerySaveUpsert,
		SavePKVar:             pkVar,
		SavePKZeroLit:         zeroLit,
		SaveInsertSQL:         insertSQL,
		SaveUpdateSQL:         updateSQL,
		AutoIDVar:             autoIDVar,
		AutoIDCol:             autoIDCol,
		AutoTimeVars:          autoTimeVars,
		IsOnConflictDoNothing: b.onConflict.Present && b.onConflict.DoNothing,
	}}
}

func (b *gormWriteBuilder) buildUpdate() []*gormParsedQuery {
	colArgIdx, valArgIdx := 0, 1
	if b.isGeneric {
		colArgIdx, valArgIdx = 1, 2
	}
	termArgs := b.terminal.call.Args
	if len(termArgs) <= valArgIdx {
		return nil
	}
	rawCol, ok := extractSQLStringLit(termArgs[colArgIdx], b.proc)
	if !ok {
		return nil
	}
	colName := resolveWriteColumnName(rawCol, b.effectiveStruct)
	valSQL := extractGormExprOrVal(termArgs[valArgIdx], b.proc, b.dialect.name(), b.varCtx, b.extractArg, b.declareStructField)
	sets := []string{fmt.Sprintf("%s = %s", colName, valSQL)}

	// Update auto-sets updated_at; UpdateColumn skips hooks & auto updated_at.
	if b.terminal.name == "Update" {
		assigned := map[string]bool{strings.ToLower(colName): true}
		sets = b.appendAutoUpdatedAt(sets, assigned)
	}
	return b.finishUpdateQuery(sets, "")
}

func (b *gormWriteBuilder) buildUpdates() []*gormParsedQuery {
	if b.targetArg == nil {
		return nil
	}
	unwrappedArg := unwrapAddrExpr(b.targetArg)
	var sets []string
	assignedCols := make(map[string]bool)
	extraPKCond := ""

	if mComp, isMap := isMapLitExpr(unwrappedArg); isMap {
		sets = b.buildUpdatesFromMap(mComp, assignedCols)
	} else if stComp, isLit := isStructLitExpr(unwrappedArg); isLit {
		sets, extraPKCond = b.buildUpdatesFromStructLit(stComp, assignedCols)
	} else if patchVar := resolveDestIdentName(b.targetArg); patchVar != "" && b.effectiveStruct != nil {
		sets = b.buildUpdatesFromVar(patchVar, assignedCols)
	}

	if b.terminal.name != "UpdateColumns" {
		sets = b.appendAutoUpdatedAt(sets, assignedCols)
	}
	if len(sets) == 0 {
		return nil
	}
	return b.finishUpdateQuery(sets, extraPKCond)
}

func (b *gormWriteBuilder) buildUpdatesFromMap(mComp *ast.CompositeLit, assignedCols map[string]bool) []string {
	entries := b.collectPermittedMapEntries(mComp)
	sets := make([]string, 0, len(entries))
	for _, e := range entries {
		valSQL := extractGormExprOrVal(e.val, b.proc, b.dialect.name(), b.varCtx, b.extractArg, b.declareStructField)
		sets = append(sets, fmt.Sprintf("%s = %s", e.col, valSQL))
		assignedCols[strings.ToLower(e.col)] = true
	}
	return sets
}

func (b *gormWriteBuilder) buildUpdatesFromStructLit(stComp *ast.CompositeLit, assignedCols map[string]bool) ([]string, string) {
	patchStruct := b.targetStruct
	if patchStruct == nil {
		patchStruct = b.effectiveStruct
	}
	if patchStruct == nil {
		return nil, ""
	}
	fm := buildStructLitFieldMap(stComp)
	var sets []string
	extraPKCond := ""
	for _, fi := range patchStruct.Fields {
		if fi.IsPrimaryKey || (b.explicitPKGo != "" && fi.GoName == b.explicitPKGo) {
			if valExpr, exists := fm[fi.GoName]; exists && !isZeroLitExpr(valExpr, b.proc) && b.modelArgExpr == nil {
				extraPKCond = fmt.Sprintf("%s = %s", fi.Column, b.extractArg(valExpr))
			}
			continue
		}
		if !isStructFieldPermittedForWrite(fi, b.restricted, b.selectAll, b.selectSet, b.omitSet, false) {
			continue
		}
		valExpr, present := fm[fi.GoName]
		isSelectedExplicitly := b.restricted && (b.selectAll || b.selectSet[strings.ToLower(fi.GoName)] || b.selectSet[strings.ToLower(fi.Column)])
		if isSelectedExplicitly {
			if present {
				sets = append(sets, fmt.Sprintf("%s = %s", fi.Column, b.extractArg(valExpr)))
			} else {
				sets = append(sets, fmt.Sprintf("%s = %s", fi.Column, formatDefaultFieldZeroSQL(fi, b.dialect.name())))
			}
			assignedCols[strings.ToLower(fi.Column)] = true
		} else if present && !isZeroLitExpr(valExpr, b.proc) {
			sets = append(sets, fmt.Sprintf("%s = %s", fi.Column, b.extractArg(valExpr)))
			assignedCols[strings.ToLower(fi.Column)] = true
		}
	}
	return sets, extraPKCond
}

func (b *gormWriteBuilder) buildUpdatesFromVar(patchVar string, assignedCols map[string]bool) []string {
	var inited map[string]string
	if b.varCtx != nil && b.varCtx.StructFieldInit != nil {
		inited = b.varCtx.StructFieldInit[patchVar]
	}
	var sets []string
	for _, fi := range b.effectiveStruct.Fields {
		if fi.IsPrimaryKey || (b.explicitPKGo != "" && fi.GoName == b.explicitPKGo) || isAutoCreateTimeField(fi) || fi.IsDeletedAt {
			continue
		}
		if !isStructFieldPermittedForWrite(fi, b.restricted, b.selectAll, b.selectSet, b.omitSet, false) {
			continue
		}
		isSelectedExplicitly := b.restricted && (b.selectAll || b.selectSet[strings.ToLower(fi.GoName)] || b.selectSet[strings.ToLower(fi.Column)])
		if !isSelectedExplicitly && len(inited) > 0 && inited[fi.GoName] == "" {
			continue
		}
		b.declareStructField(patchVar, fi)
		sets = append(sets, fmt.Sprintf("%s = v_%s_%s", fi.Column, patchVar, fi.GoName))
		assignedCols[strings.ToLower(fi.Column)] = true
	}
	return sets
}

func (b *gormWriteBuilder) appendAutoUpdatedAt(sets []string, assignedCols map[string]bool) []string {
	if b.effectiveStruct == nil {
		return sets
	}
	for _, fi := range b.effectiveStruct.Fields {
		if isAutoUpdateTimeField(fi) && !assignedCols[strings.ToLower(fi.Column)] {
			if !b.omitSet[strings.ToLower(fi.GoName)] && !b.omitSet[strings.ToLower(fi.Column)] {
				sets = append(sets, fmt.Sprintf("%s = %s", fi.Column, b.dialect.nowExpr()))
			}
			break
		}
	}
	return sets
}

func (b *gormWriteBuilder) finishUpdateQuery(sets []string, extraPKCond string) []*gormParsedQuery {
	whereStr := b.finalizeUpdateDeleteWhere(extraPKCond)
	sqlStr := fmt.Sprintf("UPDATE %s SET %s", b.tableName, strings.Join(sets, ", "))
	if whereStr != "" {
		sqlStr += " WHERE " + whereStr
	}
	return []*gormParsedQuery{{
		Kind:            gormQueryExec,
		SQL:             sqlStr,
		RowsAffectedVar: b.genericRAVar,
	}}
}

func (b *gormWriteBuilder) buildDelete() []*gormParsedQuery {
	extraPKCond := ""
	termArgs := b.terminal.call.Args
	if !b.isGeneric && b.targetArg != nil {
		extraPKCond = b.extractDeletePKCond(termArgs)
		if len(termArgs) > 1 {
			if c := buildConditionSQL("AND", false, termArgs[1:], "", b.explicitPKCol, b.effectiveStruct, b.proc, b.dialect.name(), b.varCtx, b.extractArg, b.declareStructField, nil, true); c != "" {
				b.whereTerms = append(b.whereTerms, gormWhereTerm{op: "AND", cond: c})
			}
		}
	}

	whereStr := b.finalizeUpdateDeleteWhere(extraPKCond)
	var sqlStr string
	if b.effectiveStruct != nil && b.effectiveStruct.DeletedAtCol != "" && !b.unscoped {
		sqlStr = fmt.Sprintf("UPDATE %s SET %s = %s", b.tableName, b.effectiveStruct.DeletedAtCol, b.dialect.nowExpr())
	} else {
		sqlStr = fmt.Sprintf("DELETE FROM %s", b.tableName)
	}
	if whereStr != "" {
		sqlStr += " WHERE " + whereStr
	}
	return []*gormParsedQuery{{
		Kind:            gormQueryExec,
		SQL:             sqlStr,
		RowsAffectedVar: b.genericRAVar,
	}}
}

func (b *gormWriteBuilder) extractDeletePKCond(termArgs []ast.Expr) string {
	if b.effectiveStruct == nil {
		return ""
	}
	if comp, isLit := isStructLitExpr(b.targetArg); isLit {
		if pkC, pkV := extractStructPKValFromCompLit(b.effectiveStruct, comp, b.extractArg); pkC != "" && pkV != "" {
			return fmt.Sprintf("%s = %s", pkC, pkV)
		}
		return ""
	}
	delVar := resolveDestIdentName(b.targetArg)
	if delVar == "" || b.explicitPKCol == "" || b.explicitPKGo == "" {
		return ""
	}
	hasInlineConds := len(termArgs) > 1
	hasKnownPK := b.varCtx != nil && ((b.varCtx.StructPKInit != nil && b.varCtx.StructPKInit[delVar] != "") ||
		(b.varCtx.StructPKKnownNonZero != nil && b.varCtx.StructPKKnownNonZero[delVar]))
	if !hasKnownPK && (hasInlineConds || len(b.whereTerms) > 0 || b.modelArgExpr != nil) {
		return ""
	}
	b.registerLocalStructVar(delVar)
	if pkFi, ok := b.effectiveStruct.FieldByGo[b.explicitPKGo]; ok {
		b.declareStructField(delVar, pkFi)
		return fmt.Sprintf("%s = v_%s_%s", b.explicitPKCol, delVar, b.explicitPKGo)
	}
	return ""
}
