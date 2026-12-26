package transpiler

import (
	"fmt"
	"go/ast"
	"go/token"
	"strconv"
	"strings"

	"github.com/Zvezdan95/goproc/pkg/parser"
)

type gormChainStep struct {
	name            string
	call            *ast.CallExpr
	genericTypeExpr ast.Expr
}

type gormWhereTerm struct {
	op   string // "AND" or "OR"
	cond string
}

type joinedAssocRecord struct {
	assocName    string
	alias        string
	targetStruct *localStructInfo
	selectedCols []string // if non-empty, only project these columns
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

// substitutePlaceholdersSmart replaces `?` placeholders with full support for slices, subqueries, and clause.Table bindings.
func substitutePlaceholdersSmart(
	query string,
	args []ast.Expr,
	proc *parser.Procedure,
	dialect string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(string, structFieldInfo),
	tableBindings map[string]string,
) string {
	if len(args) == 0 || !strings.Contains(query, "?") {
		return query
	}
	var out strings.Builder
	out.Grow(len(query) + 64)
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
			insideParens := isPlaceholderInsideParens(query, i)
			out.WriteString(formatPlaceholderArg(args[argIdx], insideParens, proc, dialect, varCtx, extractArg, declareStructField, tableBindings))
			argIdx++
			i++
			continue
		}
		out.WriteByte(ch)
		i++
	}
	return out.String()
}

func isPlaceholderInsideParens(query string, pos int) bool {
	var prevNonSpace, nextNonSpace byte
	for k := pos - 1; k >= 0; k-- {
		if !isSQLSpace(query[k]) {
			prevNonSpace = query[k]
			break
		}
	}
	for k := pos + 1; k < len(query); k++ {
		if !isSQLSpace(query[k]) {
			nextNonSpace = query[k]
			break
		}
	}
	return prevNonSpace == '(' && nextNonSpace == ')'
}

func formatPlaceholderArg(
	a ast.Expr,
	insideParens bool,
	proc *parser.Procedure,
	dialect string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(string, structFieldInfo),
	tableBindings map[string]string,
) string {
	if tableBindings != nil {
		if id, ok := a.(*ast.Ident); ok {
			if tbl, exists := tableBindings[id.Name]; exists {
				return tbl
			}
		}
	}
	if subExpr, ok := resolveSubqueryExpr(a, varCtx); ok {
		if subSQL := buildSubquerySQL(proc, subExpr, dialect, varCtx, extractArg, declareStructField); subSQL != "" {
			if insideParens {
				return subSQL
			}
			return "(" + subSQL + ")"
		}
	}
	if comp, ok := isSliceLitExpr(a, varCtx); ok {
		elts := make([]string, 0, len(comp.Elts))
		for _, elt := range comp.Elts {
			elts = append(elts, extractArg(elt))
		}
		if insideParens {
			return strings.Join(elts, ", ")
		}
		return "(" + strings.Join(elts, ", ") + ")"
	}
	return extractArg(a)
}

func resolveSubqueryExpr(expr ast.Expr, varCtx *procVarContext) (ast.Expr, bool) {
	if expr == nil {
		return nil, false
	}
	if id, ok := expr.(*ast.Ident); ok && varCtx != nil && varCtx.SubqueryVars != nil {
		if sub, exists := varCtx.SubqueryVars[id.Name]; exists && sub != nil {
			return sub, true
		}
	}
	if isNonTerminalGormBuilderExpr(expr) {
		return expr, true
	}
	return nil, false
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

func extractSQLStringLit(expr ast.Expr, proc ...*parser.Procedure) (string, bool) {
	if len(proc) > 0 && proc[0] != nil {
		expr = resolveConstASTExpr(proc[0], expr)
	}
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

func extractTableBaseAndAlias(tableExpr string) (base string, alias string) {
	trimmed := strings.TrimSpace(tableExpr)
	if trimmed == "" {
		return "", ""
	}
	depth := 0
	var tokens []string
	tokStart := 0
	for i := 0; i < len(trimmed); {
		c := trimmed[i]
		if c == '\'' || c == '"' || c == '`' {
			i = skipQuotedSpan(trimmed, i)
			continue
		}
		if c == '(' {
			depth++
			i++
			continue
		}
		if c == ')' {
			if depth > 0 {
				depth--
			}
			i++
			continue
		}
		if depth == 0 && isSQLSpace(c) {
			if i > tokStart {
				tokens = append(tokens, trimmed[tokStart:i])
			}
			for i < len(trimmed) && isSQLSpace(trimmed[i]) {
				i++
			}
			tokStart = i
			continue
		}
		i++
	}
	if tokStart < len(trimmed) {
		tokens = append(tokens, trimmed[tokStart:])
	}
	switch len(tokens) {
	case 1:
		return tokens[0], ""
	case 2:
		return tokens[0], tokens[1]
	case 3:
		if strings.EqualFold(tokens[1], "AS") {
			return tokens[0], tokens[2]
		}
	}
	return trimmed, ""
}

func parseLockingClause(arg ast.Expr, proc ...*parser.Procedure) string {
	if arg == nil {
		return ""
	}
	comp, ok := unwrapAddrExpr(arg).(*ast.CompositeLit)
	if !ok || compositeLitTypeName(comp) != "Locking" {
		return ""
	}
	var strength, table, options string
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
			if s, ok := extractSQLStringLit(kv.Value, proc...); ok {
				strength = strings.TrimSpace(s)
			}
		case "Options":
			if s, ok := extractSQLStringLit(kv.Value, proc...); ok {
				options = strings.TrimSpace(s)
			}
		case "Table":
			table = extractClauseColumnName(kv.Value, proc...)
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

func parseOrderByClause(arg ast.Expr, varCtx *procVarContext, extractArg func(ast.Expr) string, proc ...*parser.Procedure) string {
	if arg == nil {
		return ""
	}
	comp, ok := unwrapAddrExpr(arg).(*ast.CompositeLit)
	if !ok || compositeLitTypeName(comp) != "OrderBy" {
		return ""
	}
	var exprSQL string
	var cols []string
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
		case "Expression":
			exprSQL = parseOrderByExpressionField(kv.Value, varCtx, extractArg, proc...)
		case "Columns":
			cols = append(cols, parseOrderByColumnsField(kv.Value, proc...)...)
		}
	}
	if exprSQL != "" {
		return exprSQL
	}
	if len(cols) > 0 {
		return strings.Join(cols, ", ")
	}
	return ""
}

func parseOrderByExpressionField(val ast.Expr, varCtx *procVarContext, extractArg func(ast.Expr) string, proc ...*parser.Procedure) string {
	exprComp, ok := unwrapAddrExpr(val).(*ast.CompositeLit)
	if !ok {
		return ""
	}
	var sqlStr string
	var withoutParens bool
	var vars []ast.Expr
	for _, eElt := range exprComp.Elts {
		ekv, ok := eElt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		ekId, ok := ekv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		switch ekId.Name {
		case "SQL":
			if s, ok := extractSQLStringLit(ekv.Value, proc...); ok {
				sqlStr = s
			}
		case "WithoutParentheses":
			if id, ok := ekv.Value.(*ast.Ident); ok && id.Name == "true" {
				withoutParens = true
			}
		case "Vars":
			if vComp, ok := ekv.Value.(*ast.CompositeLit); ok {
				vars = vComp.Elts
			}
		}
	}
	if sqlStr == "" {
		return ""
	}
	argStrs := make([]string, 0, len(vars))
	for _, v := range vars {
		if sComp, isSlice := isSliceLitExpr(v, varCtx); isSlice {
			elts := make([]string, 0, len(sComp.Elts))
			for _, se := range sComp.Elts {
				elts = append(elts, extractArg(se))
			}
			joined := strings.Join(elts, ",")
			if withoutParens {
				argStrs = append(argStrs, joined)
			} else {
				argStrs = append(argStrs, "("+joined+")")
			}
		} else {
			argStrs = append(argStrs, extractArg(v))
		}
	}
	return substitutePlaceholders(sqlStr, argStrs)
}

func parseOrderByColumnsField(val ast.Expr, proc ...*parser.Procedure) []string {
	cComp, ok := val.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	var cols []string
	for _, cElt := range cComp.Elts {
		colComp, ok := cElt.(*ast.CompositeLit)
		if !ok {
			continue
		}
		colName := ""
		desc := false
		for _, cf := range colComp.Elts {
			ckv, ok := cf.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			ckId, ok := ckv.Key.(*ast.Ident)
			if !ok {
				continue
			}
			if ckId.Name == "Column" {
				colName = extractClauseColumnName(ckv.Value, proc...)
			} else if ckId.Name == "Desc" {
				if id, ok := ckv.Value.(*ast.Ident); ok && id.Name == "true" {
					desc = true
				}
			}
		}
		if colName != "" {
			if desc {
				cols = append(cols, colName+" DESC")
			} else {
				cols = append(cols, colName)
			}
		}
	}
	return cols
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
	lastAsIdx, lastSpaceAtDepth0 := scanTopLevelAliasMarkers(expr, upper)
	if lastAsIdx != -1 {
		return strings.Trim(strings.TrimSpace(expr[lastAsIdx+2:]), "`\"'")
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

func scanTopLevelAliasMarkers(expr, upper string) (lastAsIdx int, lastSpaceIdx int) {
	lastAsIdx = -1
	lastSpaceIdx = -1
	depth := 0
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
		if depth == 0 {
			if matchKeywordAt(upper, i, "AS") {
				lastAsIdx = i
			}
			if isSQLSpace(ch) {
				lastSpaceIdx = i
			}
		}
		i++
	}
	return lastAsIdx, lastSpaceIdx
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
	switch before[len(before)-1] {
	case '+', '-', '*', '/', '%', '=', '<', '>', '!', '|', '&', '^', ',', '(':
		return false
	}
	wordStart := len(before)
	for wordStart > 0 && isIdentByte(before[wordStart-1]) {
		wordStart--
	}
	switch strings.ToUpper(before[wordStart:]) {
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
	for _, col := range cols {
		colName := strings.ToLower(extractColumnAliasOrName(col))
		fi, ok := ls.FieldByCol[colName]
		if !ok {
			if len(cols) == len(ls.Fields) {
				return ls.Fields, true
			}
			return nil, false
		}
		matched = append(matched, fi)
	}
	return matched, true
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

func resolveModelExprStruct(proc *parser.Procedure, call *ast.CallExpr, arg ast.Expr, varCtx *procVarContext, dialect string) *localStructInfo {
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
		if varCtx != nil {
			if ls, ok := varCtx.LocalStructs[id.Name]; ok && ls != nil {
				return ls
			}
			if varCtx.ReturnVarNames[id.Name] && varCtx.ReturnStruct != nil {
				return varCtx.ReturnStruct
			}
		}
		if proc != nil && proc.InlinedVarTypes != nil {
			if t, ok := proc.InlinedVarTypes[id.Name]; ok {
				if ls := buildLocalStructInfoFromTypes(proc, id.Name, t, dialect); ls != nil {
					return ls
				}
			}
		}
	}
	if comp, ok := unwrapped.(*ast.CompositeLit); ok && comp.Type != nil {
		return buildLocalStructInfoFromAST(proc, "", comp.Type, dialect)
	}
	return nil
}

func resolveModelExprTableName(proc *parser.Procedure, arg ast.Expr, varCtx *procVarContext) string {
	if arg == nil {
		return ""
	}
	unwrapped := unwrapAddrExpr(arg)
	if id, ok := unwrapped.(*ast.Ident); ok {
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
	if comp, ok := unwrapped.(*ast.CompositeLit); ok {
		if typeName := compositeLitTypeName(comp); typeName != "" {
			if tbl := findASTTableNameMethod(proc, typeName); tbl != "" {
				return tbl
			}
			return parser.DefaultGormTableName(typeName)
		}
	}
	return ""
}

func formatWhereTerms(terms []gormWhereTerm) string {
	if len(terms) == 0 {
		return ""
	}
	whereExpr := ""
	hasTopOr := false
	for idx, wt := range terms {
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
	return whereExpr
}

type conditionBuilder struct {
	op                 string
	negate             bool
	qualPrefix         string
	pkCol              string
	modelStruct        *localStructInfo
	proc               *parser.Procedure
	dialect            sqlDialect
	varCtx             *procVarContext
	extractArg         func(ast.Expr) string
	declareStructField func(string, structFieldInfo)
	tableBindings      map[string]string
	isInline           bool
}

func buildConditionSQL(
	op string,
	negate bool,
	args []ast.Expr,
	qualPrefix string,
	pkCol string,
	modelStruct *localStructInfo,
	proc *parser.Procedure,
	dialect string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(string, structFieldInfo),
	tableBindings map[string]string,
	isInline bool,
) string {
	if len(args) == 0 {
		return ""
	}
	if pkCol == "" {
		pkCol = "id"
	}
	cb := conditionBuilder{
		op:                 op,
		negate:             negate,
		qualPrefix:         qualPrefix,
		pkCol:              pkCol,
		modelStruct:        modelStruct,
		proc:               proc,
		dialect:            newSQLDialect(dialect),
		varCtx:             varCtx,
		extractArg:         extractArg,
		declareStructField: declareStructField,
		tableBindings:      tableBindings,
		isInline:           isInline,
	}
	return cb.build(args)
}

func (cb conditionBuilder) qualifyCol(col string) string {
	if cb.qualPrefix != "" && !strings.Contains(col, ".") {
		return cb.qualPrefix + col
	}
	return col
}

func (cb conditionBuilder) eqCond(col, val string) string {
	if cb.negate {
		return fmt.Sprintf("%s <> %s", col, val)
	}
	return fmt.Sprintf("%s = %s", col, val)
}

func (cb conditionBuilder) inCond(col string, elts []string) string {
	if cb.negate {
		return fmt.Sprintf("%s NOT IN (%s)", col, strings.Join(elts, ", "))
	}
	return fmt.Sprintf("%s IN (%s)", col, strings.Join(elts, ", "))
}

func (cb conditionBuilder) build(args []ast.Expr) string {
	if strLit, ok := extractSQLStringLit(args[0], cb.proc); ok {
		return cb.buildStringCondition(strLit, args)
	}
	if sComp, ok := isSliceLitExpr(args[0], cb.varCtx); ok {
		elts := cb.extractSliceElts(sComp)
		return cb.inCond(cb.qualifyCol(cb.pkCol), elts)
	}
	if mComp, ok := isMapLitExpr(args[0]); ok {
		return cb.buildMapCondition(mComp)
	}
	if stComp, ok := isStructLitExpr(args[0]); ok {
		return cb.buildStructCondition(stComp, args[1:])
	}
	if len(args) > 1 {
		elts := make([]string, 0, len(args))
		for _, a := range args {
			elts = append(elts, cb.extractArg(a))
		}
		return cb.inCond(cb.qualifyCol(cb.pkCol), elts)
	}
	return cb.eqCond(cb.qualifyCol(cb.pkCol), cb.extractArg(args[0]))
}

func (cb conditionBuilder) extractSliceElts(sComp *ast.CompositeLit) []string {
	elts := make([]string, 0, len(sComp.Elts))
	for _, e := range sComp.Elts {
		elts = append(elts, cb.extractArg(e))
	}
	return elts
}

func (cb conditionBuilder) buildStringCondition(strLit string, args []ast.Expr) string {
	if cb.isInline {
		if len(args) > 1 || strings.ContainsAny(strLit, " \t\n\r?=<>()") {
			cond := substitutePlaceholdersSmart(strLit, args[1:], cb.proc, cb.dialect.name(), cb.varCtx, cb.extractArg, cb.declareStructField, cb.tableBindings)
			if cb.negate {
				return "NOT (" + cond + ")"
			}
			return cond
		}
		return cb.eqCond(cb.qualifyCol(cb.pkCol), cb.extractArg(args[0]))
	}
	if countPlaceholdersOutsideQuotes(strLit) == 0 && !strings.ContainsAny(strLit, " \t\n\r=<>!()") && len(args) == 2 {
		col := cb.qualifyCol(resolveWriteColumnName(strLit, cb.modelStruct))
		if sComp, isSlice := isSliceLitExpr(args[1], cb.varCtx); isSlice {
			return cb.inCond(col, cb.extractSliceElts(sComp))
		}
		return cb.eqCond(col, cb.extractArg(args[1]))
	}
	cond := substitutePlaceholdersSmart(strLit, args[1:], cb.proc, cb.dialect.name(), cb.varCtx, cb.extractArg, cb.declareStructField, cb.tableBindings)
	if cb.negate {
		return "NOT (" + cond + ")"
	}
	return cond
}

func (cb conditionBuilder) buildMapCondition(mComp *ast.CompositeLit) string {
	var parts []string
	for _, elt := range mComp.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		kStr, ok := extractSQLStringLit(kv.Key, cb.proc)
		if !ok {
			continue
		}
		col := cb.qualifyCol(resolveWriteColumnName(kStr, cb.modelStruct))
		if sComp, isSlice := isSliceLitExpr(kv.Value, cb.varCtx); isSlice {
			parts = append(parts, cb.inCond(col, cb.extractSliceElts(sComp)))
			continue
		}
		if id, isId := kv.Value.(*ast.Ident); isId && id.Name == "nil" {
			if cb.negate {
				parts = append(parts, fmt.Sprintf("%s IS NOT NULL", col))
			} else {
				parts = append(parts, fmt.Sprintf("%s IS NULL", col))
			}
			continue
		}
		parts = append(parts, cb.eqCond(col, cb.extractArg(kv.Value)))
	}
	return cb.joinParts(parts)
}

func (cb conditionBuilder) buildStructCondition(stComp *ast.CompositeLit, extraFields []ast.Expr) string {
	condStruct := buildLocalStructInfoFromAST(cb.proc, "", stComp.Type, cb.dialect.name())
	if condStruct == nil {
		condStruct = cb.modelStruct
	}
	type kvPair struct {
		key string
		val ast.Expr
	}
	var pairs []kvPair
	valByKeyLower := make(map[string]ast.Expr)
	for _, elt := range stComp.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		keyId, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		pairs = append(pairs, kvPair{key: keyId.Name, val: kv.Value})
		valByKeyLower[strings.ToLower(keyId.Name)] = kv.Value
		colName := resolveWriteColumnName(keyId.Name, condStruct)
		valByKeyLower[strings.ToLower(colName)] = kv.Value
	}

	var parts []string
	if len(extraFields) > 0 {
		for _, fArg := range extraFields {
			fName, ok := extractSQLStringLit(fArg, cb.proc)
			if !ok {
				continue
			}
			colName := resolveWriteColumnName(fName, condStruct)
			valStr := cb.resolveStructCondFieldVal(fName, colName, condStruct, valByKeyLower)
			parts = append(parts, cb.eqCond(cb.qualifyCol(colName), valStr))
		}
	} else {
		for _, kv := range pairs {
			if isZeroLitExpr(kv.val, cb.proc) {
				continue
			}
			col := cb.qualifyCol(resolveWriteColumnName(kv.key, condStruct))
			parts = append(parts, cb.eqCond(col, cb.extractArg(kv.val)))
		}
	}
	return cb.joinParts(parts)
}

func (cb conditionBuilder) resolveStructCondFieldVal(fName, colName string, condStruct *localStructInfo, valByKeyLower map[string]ast.Expr) string {
	if valExpr, exists := valByKeyLower[strings.ToLower(fName)]; exists {
		return cb.extractArg(valExpr)
	}
	if valExpr, exists := valByKeyLower[strings.ToLower(colName)]; exists {
		return cb.extractArg(valExpr)
	}
	sqlType := "BIGINT"
	if condStruct != nil {
		if fi, ok := condStruct.FieldByGo[fName]; ok {
			sqlType = fi.SQLType
		} else if fi, ok := condStruct.FieldByCol[strings.ToLower(colName)]; ok {
			sqlType = fi.SQLType
		}
	}
	valStr := defaultZeroValueForSQLType(sqlType)
	if valStr == "" {
		valStr = "0"
	}
	return cb.dialect.zeroLiteral(valStr)
}

func (cb conditionBuilder) joinParts(parts []string) string {
	joined := strings.Join(parts, " AND ")
	if cb.op == "OR" && len(parts) > 1 {
		return "(" + joined + ")"
	}
	return joined
}

// buildSubquerySQL compiles a non-terminal GORM builder chain (traditional or generic) into a SELECT SQL string.
func buildSubquerySQL(
	proc *parser.Procedure,
	expr ast.Expr,
	dialect string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(string, structFieldInfo),
) string {
	sqlStr, _ := buildSubquerySQLWithCols(proc, expr, dialect, varCtx, extractArg, declareStructField)
	return sqlStr
}

type subqueryBuilder struct {
	proc               *parser.Procedure
	dialect            sqlDialect
	varCtx             *procVarContext
	extractArg         func(ast.Expr) string
	declareStructField func(string, structFieldInfo)
	isGeneric          bool

	tableName     string
	selectExpr    string
	explicitCols  []string
	distinct      bool
	whereTerms    []gormWhereTerm
	joins         []string
	groupBy       string
	havingClauses []string
	orders        []string
	limitExpr     string
	hasLimit      bool
	offsetExpr    string
	unscoped      bool
	modelStruct   *localStructInfo
}

func buildSubquerySQLWithCols(
	proc *parser.Procedure,
	expr ast.Expr,
	dialect string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(string, structFieldInfo),
) (string, []string) {
	steps, isGeneric, ok := collectGormChainSteps(expr)
	if !ok || len(steps) == 0 {
		return "", nil
	}
	sb := &subqueryBuilder{
		proc:               proc,
		dialect:            newSQLDialect(dialect),
		varCtx:             varCtx,
		extractArg:         extractArg,
		declareStructField: declareStructField,
		isGeneric:          isGeneric,
	}
	if isGeneric && steps[0].name == "G" {
		sb.initGenericModel(steps[0])
	}
	for _, st := range steps {
		sb.applyStep(st)
	}
	return sb.assemble()
}

func (b *subqueryBuilder) initGenericModel(step gormChainStep) {
	dName := b.dialect.name()
	if genT := b.proc.ResolveGenericCallType(step.call); genT != nil {
		b.modelStruct = buildLocalStructInfoFromTypes(b.proc, "", genT, dName)
	}
	if b.modelStruct == nil && step.genericTypeExpr != nil {
		b.modelStruct = buildLocalStructInfoFromAST(b.proc, "", step.genericTypeExpr, dName)
	}
	if b.modelStruct != nil && b.modelStruct.TableName != "" {
		b.tableName = b.modelStruct.TableName
	}
}

func (b *subqueryBuilder) applyStep(st gormChainStep) {
	args := st.call.Args
	dName := b.dialect.name()
	switch st.name {
	case "G", "WithContext":
	case "Unscoped":
		b.unscoped = true
	case "Table":
		if len(args) > 0 {
			if tbl, ok := extractSQLStringLit(args[0], b.proc); ok {
				b.tableName = substitutePlaceholdersSmart(tbl, args[1:], b.proc, dName, b.varCtx, b.extractArg, b.declareStructField, nil)
			}
		}
	case "Model":
		b.applyModelStep(st.call, args)
	case "Select":
		if sel, cols := parseSelectStepArgs(args, b.isGeneric, b.modelStruct, b.proc, dName, b.varCtx, b.extractArg, b.declareStructField); sel != "" {
			b.selectExpr = sel
			b.explicitCols = cols
		}
	case "Distinct":
		b.distinct = true
		if len(args) > 0 {
			if sel, cols := parseSelectStepArgs(args, b.isGeneric, b.modelStruct, b.proc, dName, b.varCtx, b.extractArg, b.declareStructField); sel != "" {
				b.selectExpr = sel
				b.explicitCols = cols
			}
		}
	case "Where", "Or", "Not":
		b.applyWhereStep(st.name, args)
	case "Joins":
		if len(args) > 0 {
			if j, ok := extractSQLStringLit(args[0], b.proc); ok {
				b.joins = append(b.joins, substitutePlaceholdersSmart(j, args[1:], b.proc, dName, b.varCtx, b.extractArg, b.declareStructField, nil))
			}
		}
	case "Group":
		if len(args) > 0 {
			if g, ok := extractSQLStringLit(args[0], b.proc); ok {
				b.groupBy = strings.TrimSpace(g)
			}
		}
	case "Having":
		if len(args) > 0 {
			if h, ok := extractSQLStringLit(args[0], b.proc); ok {
				b.havingClauses = append(b.havingClauses, substitutePlaceholdersSmart(h, args[1:], b.proc, dName, b.varCtx, b.extractArg, b.declareStructField, nil))
			}
		}
	case "Order":
		if len(args) > 0 {
			if o, ok := extractSQLStringLit(args[0], b.proc); ok {
				b.orders = append(b.orders, strings.TrimSpace(o))
			}
		}
	case "Limit":
		if len(args) > 0 {
			if n, ok := extractConstIntLit(b.proc, args[0]); ok && n == -1 {
				b.hasLimit = false
				b.limitExpr = ""
			} else if val := strings.TrimSpace(b.extractArg(args[0])); val == "-1" {
				b.hasLimit = false
				b.limitExpr = ""
			} else {
				b.hasLimit = true
				b.limitExpr = val
			}
		}
	case "Offset":
		if len(args) > 0 {
			if n, ok := extractConstIntLit(b.proc, args[0]); ok && n == -1 {
				b.offsetExpr = ""
			} else if val := strings.TrimSpace(b.extractArg(args[0])); val == "-1" {
				b.offsetExpr = ""
			} else {
				b.offsetExpr = val
			}
		}
	}
}

func (b *subqueryBuilder) applyModelStep(call *ast.CallExpr, args []ast.Expr) {
	if len(args) == 0 {
		return
	}
	if ms := resolveModelExprStruct(b.proc, call, args[0], b.varCtx, b.dialect.name()); ms != nil {
		b.modelStruct = ms
		if ms.TableName != "" {
			b.tableName = ms.TableName
		}
		return
	}
	if tbl := b.proc.ResolveModelTableName(call); tbl != "" {
		b.tableName = tbl
	} else if tbl := resolveModelExprTableName(b.proc, args[0], b.varCtx); tbl != "" {
		b.tableName = tbl
	}
}

func (b *subqueryBuilder) applyWhereStep(name string, args []ast.Expr) {
	pkCol, _ := primaryKeyColumn(b.modelStruct, false)
	op, negate := "AND", false
	if name == "Or" {
		op = "OR"
	} else if name == "Not" {
		negate = true
	}
	if c := buildConditionSQL(op, negate, args, "", pkCol, b.modelStruct, b.proc, b.dialect.name(), b.varCtx, b.extractArg, b.declareStructField, nil, false); c != "" {
		b.whereTerms = append(b.whereTerms, gormWhereTerm{op: op, cond: c})
	}
}

func (b *subqueryBuilder) assemble() (string, []string) {
	if b.tableName == "" {
		return "", nil
	}
	if b.modelStruct != nil && b.modelStruct.DeletedAtCol != "" && !b.unscoped {
		b.whereTerms = append(b.whereTerms, gormWhereTerm{op: "AND", cond: b.modelStruct.DeletedAtCol + " IS NULL"})
	}
	selectExpr := b.selectExpr
	if selectExpr == "" {
		if b.modelStruct != nil && len(b.modelStruct.Fields) > 0 {
			cols := make([]string, 0, len(b.modelStruct.Fields))
			for _, fi := range b.modelStruct.Fields {
				cols = append(cols, fi.Column)
			}
			selectExpr = strings.Join(cols, ", ")
		} else {
			selectExpr = "*"
		}
	}

	var sb strings.Builder
	sb.WriteString("SELECT ")
	if b.distinct {
		sb.WriteString("DISTINCT ")
	}
	sb.WriteString(selectExpr)
	sb.WriteString(" FROM ")
	sb.WriteString(b.tableName)
	for _, j := range b.joins {
		sb.WriteString(" ")
		sb.WriteString(strings.TrimSpace(j))
	}
	if len(b.whereTerms) > 0 {
		sb.WriteString(" WHERE ")
		sb.WriteString(formatWhereTerms(b.whereTerms))
	}
	if b.groupBy != "" {
		sb.WriteString(" GROUP BY ")
		sb.WriteString(b.groupBy)
	}
	if len(b.havingClauses) > 0 {
		sb.WriteString(" HAVING ")
		sb.WriteString(strings.Join(b.havingClauses, " AND "))
	}
	if len(b.orders) > 0 {
		sb.WriteString(" ORDER BY ")
		sb.WriteString(strings.Join(b.orders, ", "))
	}
	sb.WriteString(b.dialect.limitOffsetClause(b.hasLimit, b.limitExpr, b.offsetExpr))
	return strings.TrimSpace(b.dialect.normalizeSQL(strings.TrimSpace(sb.String()))), b.explicitCols
}

func parseSelectStepArgs(
	args []ast.Expr,
	isGeneric bool,
	modelStruct *localStructInfo,
	proc *parser.Procedure,
	dialect string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(string, structFieldInfo),
) (string, []string) {
	if len(args) == 0 {
		return "", nil
	}
	if sComp, ok := isSliceLitExpr(args[0], varCtx); ok {
		return parseSelectSliceArg(sComp, isGeneric, modelStruct, proc)
	}
	s0, ok := extractSQLStringLit(args[0], proc)
	if !ok {
		return "", nil
	}
	if countPlaceholdersOutsideQuotes(s0) > 0 {
		return substitutePlaceholdersSmart(s0, args[1:], proc, dialect, varCtx, extractArg, declareStructField, nil), nil
	}
	if len(args) > 1 {
		if joined, parts, okAll := parseMultiStringSelectArgs(s0, args[1:], isGeneric, modelStruct, proc); okAll {
			return joined, parts
		}
	}
	if isGeneric && modelStruct != nil && !strings.ContainsAny(s0, " ,().*") {
		if fi, exists := modelStruct.FieldByGo[s0]; exists {
			s0 = fi.Column
		}
	}
	return s0, splitTopLevelArgs(s0)
}

func parseSelectSliceArg(sComp *ast.CompositeLit, isGeneric bool, modelStruct *localStructInfo, proc *parser.Procedure) (string, []string) {
	var parts []string
	for _, elt := range sComp.Elts {
		s, ok := extractSQLStringLit(elt, proc)
		if !ok {
			continue
		}
		if isGeneric && modelStruct != nil {
			if fi, exists := modelStruct.FieldByGo[s]; exists {
				s = fi.Column
			}
		}
		parts = append(parts, s)
	}
	if len(parts) == 0 {
		return "", nil
	}
	return strings.Join(parts, ", "), parts
}

func parseMultiStringSelectArgs(first string, rest []ast.Expr, isGeneric bool, modelStruct *localStructInfo, proc *parser.Procedure) (string, []string, bool) {
	parts := []string{first}
	for _, a := range rest {
		s, ok := extractSQLStringLit(a, proc)
		if !ok {
			return "", nil, false
		}
		parts = append(parts, s)
	}
	if isGeneric && modelStruct != nil {
		for idx, p := range parts {
			if fi, exists := modelStruct.FieldByGo[p]; exists {
				parts[idx] = fi.Column
			}
		}
	}
	return strings.Join(parts, ", "), parts, true
}

type parsedGenericJoinTarget struct {
	joinType     string // "INNER", "LEFT", "RIGHT", "CROSS"
	assocName    string
	alias        string
	subqueryExpr ast.Expr
}

func parseGenericJoinTarget(expr ast.Expr, proc ...*parser.Procedure) *parsedGenericJoinTarget {
	if expr == nil {
		return nil
	}
	res := &parsedGenericJoinTarget{joinType: "LEFT"}
	if !unwrapGenericJoinTarget(expr, res, proc...) {
		return nil
	}
	if res.alias == "" {
		res.alias = strings.ReplaceAll(res.assocName, ".", "__")
	}
	return res
}

func unwrapGenericJoinTarget(e ast.Expr, res *parsedGenericJoinTarget, proc ...*parser.Procedure) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	switch sel.Sel.Name {
	case "As":
		if len(call.Args) >= 1 {
			if alias, ok := extractSQLStringLit(call.Args[0], proc...); ok {
				res.alias = alias
			}
		}
		return unwrapGenericJoinTarget(sel.X, res, proc...)
	case "Has":
		res.joinType = "INNER"
		if len(call.Args) >= 1 {
			if name, ok := extractSQLStringLit(call.Args[0], proc...); ok {
				res.assocName = name
			}
		}
		return res.assocName != ""
	case "Association":
		if len(call.Args) >= 1 {
			if name, ok := extractSQLStringLit(call.Args[0], proc...); ok {
				res.assocName = name
			}
		}
		if jtSel, ok := sel.X.(*ast.SelectorExpr); ok {
			res.joinType = parseJoinTypeIdent(jtSel.Sel.Name)
		}
		return res.assocName != ""
	case "AssociationFrom":
		if len(call.Args) >= 2 {
			if name, ok := extractSQLStringLit(call.Args[0], proc...); ok {
				res.assocName = name
			}
			res.subqueryExpr = call.Args[1]
		}
		if jtSel, ok := sel.X.(*ast.SelectorExpr); ok {
			res.joinType = parseJoinTypeIdent(jtSel.Sel.Name)
		}
		return res.assocName != ""
	}
	return false
}

func parseJoinTypeIdent(name string) string {
	switch name {
	case "InnerJoin":
		return "INNER"
	case "RightJoin":
		return "RIGHT"
	case "CrossJoin":
		return "CROSS"
	default:
		return "LEFT"
	}
}

func extractJoinBuilderCondsFromDBExpr(
	dbExpr ast.Expr,
	qualPrefix string,
	targetStruct *localStructInfo,
	proc *parser.Procedure,
	dialect string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(string, structFieldInfo),
) []gormWhereTerm {
	steps, _, ok := collectGormChainSteps(dbExpr)
	if !ok {
		return nil
	}
	pkCol, _ := primaryKeyColumn(targetStruct, false)
	var terms []gormWhereTerm
	for _, st := range steps {
		switch st.name {
		case "Where":
			if c := buildConditionSQL("AND", false, st.call.Args, qualPrefix, pkCol, targetStruct, proc, dialect, varCtx, extractArg, declareStructField, nil, false); c != "" {
				terms = append(terms, gormWhereTerm{op: "AND", cond: c})
			}
		case "Or":
			if c := buildConditionSQL("OR", false, st.call.Args, qualPrefix, pkCol, targetStruct, proc, dialect, varCtx, extractArg, declareStructField, nil, false); c != "" {
				terms = append(terms, gormWhereTerm{op: "OR", cond: c})
			}
		case "Not":
			if c := buildConditionSQL("AND", true, st.call.Args, qualPrefix, pkCol, targetStruct, proc, dialect, varCtx, extractArg, declareStructField, nil, false); c != "" {
				terms = append(terms, gormWhereTerm{op: "AND", cond: c})
			}
		}
	}
	return terms
}

func extractJoinCallbackConds(
	fnLit *ast.FuncLit,
	joinAlias string,
	curTable string,
	targetStruct *localStructInfo,
	proc *parser.Procedure,
	dialect string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(string, structFieldInfo),
) ([]gormWhereTerm, []string) {
	if fnLit == nil || fnLit.Body == nil {
		return nil, nil
	}
	tableBindings := extractJoinCallbackTableBindings(fnLit, joinAlias, curTable)
	pkCol, _ := primaryKeyColumn(targetStruct, false)
	var terms []gormWhereTerm
	var selects []string

	for _, stmt := range fnLit.Body.List {
		es, ok := stmt.(*ast.ExprStmt)
		if !ok {
			continue
		}
		steps, _, ok := collectGormChainSteps(es.X)
		if !ok {
			continue
		}
		for _, st := range steps {
			switch st.name {
			case "Where":
				if c := buildConditionSQL("AND", false, st.call.Args, joinAlias+".", pkCol, targetStruct, proc, dialect, varCtx, extractArg, declareStructField, tableBindings, false); c != "" {
					terms = append(terms, gormWhereTerm{op: "AND", cond: c})
				}
			case "Or":
				if c := buildConditionSQL("OR", false, st.call.Args, joinAlias+".", pkCol, targetStruct, proc, dialect, varCtx, extractArg, declareStructField, tableBindings, false); c != "" {
					terms = append(terms, gormWhereTerm{op: "OR", cond: c})
				}
			case "Not":
				if c := buildConditionSQL("AND", true, st.call.Args, joinAlias+".", pkCol, targetStruct, proc, dialect, varCtx, extractArg, declareStructField, tableBindings, false); c != "" {
					terms = append(terms, gormWhereTerm{op: "AND", cond: c})
				}
			case "Select":
				selects = append(selects, extractJoinCallbackSelects(st.call.Args, targetStruct, proc)...)
			}
		}
	}
	return terms, selects
}

func extractJoinCallbackSelects(args []ast.Expr, targetStruct *localStructInfo, proc *parser.Procedure) []string {
	var selects []string
	for _, a := range args {
		s, ok := extractSQLStringLit(a, proc)
		if !ok {
			continue
		}
		if targetStruct != nil {
			if fi, exists := targetStruct.FieldByGo[s]; exists {
				s = fi.Column
			}
		}
		selects = append(selects, s)
	}
	return selects
}

func extractJoinCallbackTableBindings(fnLit *ast.FuncLit, joinAlias, curTable string) map[string]string {
	var paramNames []string
	if fnLit.Type != nil && fnLit.Type.Params != nil {
		for _, f := range fnLit.Type.Params.List {
			for _, n := range f.Names {
				paramNames = append(paramNames, n.Name)
			}
		}
	}
	tableBindings := make(map[string]string)
	if len(paramNames) >= 2 && paramNames[1] != "_" {
		tableBindings[paramNames[1]] = joinAlias
	}
	if len(paramNames) >= 3 && paramNames[2] != "_" {
		tableBindings[paramNames[2]] = curTable
	}
	return tableBindings
}
