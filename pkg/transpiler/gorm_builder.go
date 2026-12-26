package transpiler

import (
	"bytes"
	"fmt"
	"go/ast"
	"strings"

	"github.com/Zvezdan95/goproc/pkg/parser"
)

type gormQueryKind int

const (
	gormQueryNone gormQueryKind = iota
	gormQueryExec
	gormQuerySelectInto
	gormQuerySelectResult
	gormQueryCursor
	gormQuerySaveUpsert
)

type gormParsedQuery struct {
	Kind                  gormQueryKind
	SQL                   string
	IsMultiline           bool
	IntoVars              []string
	IsSelect              bool
	DestName              string
	ResultCols            []returnColSpec
	AutoIDVar             string
	AutoIDCol             string
	AutoTimeVars          []string
	RowsAffectedVar       string
	IsOnConflictDoNothing bool
	SavePKVar             string
	SavePKZeroLit         string
	SaveInsertSQL         string
	SaveUpdateSQL         string
}

func isGormGenericRootCall(call *ast.CallExpr) (ast.Expr, bool) {
	if call == nil {
		return nil, false
	}
	idx, ok := call.Fun.(*ast.IndexExpr)
	if !ok {
		return nil, false
	}
	sel, ok := idx.X.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "G" {
		return nil, false
	}
	if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "gorm" {
		return idx.Index, true
	}
	return nil, false
}

func isGormTerminalMethod(name string) bool {
	switch name {
	case "First", "Take", "Last", "Find", "Scan", "Pluck", "Count", "Exec", "Rows",
		"Create", "CreateInBatches", "Save", "Update", "Updates", "UpdateColumn", "UpdateColumns", "Delete":
		return true
	}
	return false
}

func isGormChainMethod(name string) bool {
	switch name {
	case "WithContext", "Unscoped", "Exec", "Raw", "Table", "Model",
		"Select", "Omit", "Distinct", "Where", "Or", "Not", "Joins", "InnerJoins",
		"Group", "Having", "Order", "Limit", "Offset", "Clauses",
		"Row", "Rows", "Scan", "First", "Take", "Last", "Find", "Pluck", "Count",
		"Create", "CreateInBatches", "Save", "Update", "Updates", "UpdateColumn", "UpdateColumns", "Delete":
		return true
	}
	return false
}

// collectGormChainSteps walks a GORM call chain outermost -> innermost and returns steps in innermost -> outermost order.
func collectGormChainSteps(expr ast.Expr) (steps []gormChainStep, isGeneric bool, ok bool) {
	if expr == nil {
		return nil, false, false
	}
	if sel, isSel := expr.(*ast.SelectorExpr); isSel && sel.Sel.Name == "Error" {
		expr = sel.X
	}
	outerCall, isCall := expr.(*ast.CallExpr)
	if !isCall {
		return nil, false, false
	}
	var rev []gormChainStep
	for cur := outerCall; cur != nil; {
		if genType, isGen := isGormGenericRootCall(cur); isGen {
			rev = appendGenericDBArgSteps(rev, cur)
			rev = append(rev, gormChainStep{name: "G", call: cur, genericTypeExpr: genType})
			isGeneric = true
			break
		}
		sel, isSel := cur.Fun.(*ast.SelectorExpr)
		if !isSel || !isGormChainMethod(sel.Sel.Name) {
			return nil, false, false
		}
		rev = append(rev, gormChainStep{name: sel.Sel.Name, call: cur})
		nextCall, _ := sel.X.(*ast.CallExpr)
		cur = nextCall
	}
	if len(rev) == 0 {
		return nil, false, false
	}
	steps = make([]gormChainStep, len(rev))
	for i := range rev {
		steps[i] = rev[len(rev)-1-i]
	}
	return steps, isGeneric, true
}

func appendGenericDBArgSteps(rev []gormChainStep, cur *ast.CallExpr) []gormChainStep {
	if len(cur.Args) < 1 {
		return rev
	}
	dbSteps, _, dbOk := collectGormChainSteps(cur.Args[0])
	if !dbOk {
		return rev
	}
	for i := len(dbSteps) - 1; i >= 0; i-- {
		switch dbSteps[i].name {
		case "Unscoped", "Table", "Clauses", "Omit", "Select":
			rev = append(rev, dbSteps[i])
		}
	}
	return rev
}

func isNonTerminalGormBuilderExpr(expr ast.Expr) bool {
	steps, _, ok := collectGormChainSteps(expr)
	if !ok || len(steps) == 0 {
		return false
	}
	last := steps[len(steps)-1]
	if isGormTerminalMethod(last.name) || last.name == "Row" {
		return false
	}
	for _, st := range steps {
		switch st.name {
		case "G", "Table", "Model", "Select", "Omit", "Where", "Or", "Not", "Joins", "InnerJoins",
			"Group", "Having", "Order", "Limit", "Offset", "Distinct", "Clauses", "Unscoped":
			return true
		}
	}
	return false
}

func isGormRowsCallExpr(expr ast.Expr) bool {
	steps, _, ok := collectGormChainSteps(expr)
	return ok && len(steps) > 0 && steps[len(steps)-1].name == "Rows"
}

func isGormDBResultCallExpr(expr ast.Expr) bool {
	if expr == nil {
		return false
	}
	if sel, ok := expr.(*ast.SelectorExpr); ok && sel.Sel.Name == "Error" {
		return false
	}
	steps, isGen, ok := collectGormChainSteps(expr)
	if !ok || len(steps) == 0 || isGen {
		return false
	}
	switch steps[len(steps)-1].name {
	case "First", "Take", "Last", "Find", "Scan", "Pluck", "Count", "Exec",
		"Create", "CreateInBatches", "Save", "Update", "Updates", "UpdateColumn", "UpdateColumns", "Delete":
		return true
	}
	return false
}

// parseGormQueryChains parses raw GORM Exec/Raw calls, .Row().Scan(...) chains,
// Generics gorm.G[T](db) chains, .Rows() cursors, and idiomatic GORM query builder chains
// (including multi-terminal chains like db.Limit(10).Find(&u1).Limit(-1).Find(&u2))
// into one or more dialect-normalized SQL statements.
func parseGormQueryChains(
	proc *parser.Procedure,
	expr ast.Expr,
	lhsDestName string,
	dialect string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(varName string, fi structFieldInfo),
) []*gormParsedQuery {
	steps, isGeneric, ok := collectGormChainSteps(expr)
	if !ok || len(steps) == 0 {
		return nil
	}
	p := &gormChainParser{
		proc:               proc,
		steps:              steps,
		isGeneric:          isGeneric,
		lhsDestName:        lhsDestName,
		dialect:            newSQLDialect(dialect),
		varCtx:             varCtx,
		extractArg:         extractArg,
		declareStructField: declareStructField,
	}
	return p.parse()
}

type gormChainParser struct {
	proc               *parser.Procedure
	steps              []gormChainStep
	isGeneric          bool
	lhsDestName        string
	dialect            sqlDialect
	varCtx             *procVarContext
	extractArg         func(ast.Expr) string
	declareStructField func(varName string, fi structFieldInfo)
	genericStruct      *localStructInfo
}

type terminalSegment struct {
	builderSteps []gormChainStep
	terminal     gormChainStep
	hasRow       bool
}

func (p *gormChainParser) normalizeSQL(q string, isMultiline bool) string {
	q = p.dialect.normalizeSQL(q)
	if isMultiline {
		q = dedentSQL(q)
	} else {
		q = strings.ReplaceAll(q, "\t", " ")
	}
	return strings.TrimSpace(q)
}

func (p *gormChainParser) parse() []*gormParsedQuery {
	startIdx := 0
	if p.steps[0].name == "WithContext" && len(p.steps) > 1 {
		startIdx = 1
	}
	rawStart := startIdx
	if p.isGeneric && p.steps[startIdx].name == "G" && startIdx+1 < len(p.steps) &&
		(p.steps[startIdx+1].name == "Raw" || p.steps[startIdx+1].name == "Exec") {
		rawStart = startIdx + 1
	}
	if p.steps[rawStart].name == "Exec" || p.steps[rawStart].name == "Raw" {
		return p.parseRawOrExecChain(p.steps[rawStart:])
	}

	segments := splitTerminalSegments(p.steps)
	if len(segments) == 0 {
		return nil
	}
	p.resolveGenericStruct()

	var results []*gormParsedQuery
	for segIdx, seg := range segments {
		if isGormWriteTerminalMethod(seg.terminal.name) {
			writePQs := buildGormWriteQuery(p.proc, p.isGeneric, p.genericStruct, seg.builderSteps, seg.terminal, p.lhsDestName, p.dialect.name(), p.varCtx, p.extractArg, p.declareStructField)
			results = append(results, writePQs...)
			continue
		}
		if pq := p.parseReadSegment(seg, segIdx == len(segments)-1); pq != nil {
			results = append(results, pq)
		}
	}
	return results
}

func (p *gormChainParser) resolveGenericStruct() {
	if !p.isGeneric || p.steps[0].name != "G" {
		return
	}
	dName := p.dialect.name()
	if genT := p.proc.ResolveGenericCallType(p.steps[0].call); genT != nil {
		p.genericStruct = buildLocalStructInfoFromTypes(p.proc, p.lhsDestName, genT, dName)
	}
	if p.genericStruct == nil && p.steps[0].genericTypeExpr != nil {
		p.genericStruct = buildLocalStructInfoFromAST(p.proc, p.lhsDestName, p.steps[0].genericTypeExpr, dName)
	}
}

func (p *gormChainParser) parseRawOrExecChain(rawSteps []gormChainStep) []*gormParsedQuery {
	rawCall := rawSteps[0].call
	sqlArgIdx := 0
	if p.isGeneric && rawSteps[0].name == "Exec" {
		sqlArgIdx = 1 // Exec(ctx, sql, vals...)
	}
	if len(rawCall.Args) <= sqlArgIdx {
		return nil
	}
	rawSQL, ok := extractSQLStringLit(rawCall.Args[sqlArgIdx], p.proc)
	if !ok {
		return nil
	}
	isMultiline := strings.Contains(rawSQL, "\n")
	query := p.dialect.prepareRawSQL(rawSQL, isMultiline, func(fragment string) string {
		return substitutePlaceholdersSmart(fragment, rawCall.Args[sqlArgIdx+1:], p.proc, p.dialect.name(), p.varCtx, p.extractArg, p.declareStructField, nil)
	})
	last := rawSteps[len(rawSteps)-1]

	if last.name == "Rows" {
		return []*gormParsedQuery{{Kind: gormQueryCursor, SQL: query, IsMultiline: isMultiline, IsSelect: true}}
	}
	if len(rawSteps) >= 3 && rawSteps[len(rawSteps)-2].name == "Row" && last.name == "Scan" {
		outs := make([]string, 0, len(last.call.Args))
		for _, arg := range last.call.Args {
			outs = append(outs, p.extractArg(arg))
		}
		return []*gormParsedQuery{{Kind: gormQuerySelectInto, SQL: query, IsMultiline: isMultiline, IntoVars: outs, IsSelect: true}}
	}

	scanArgIdx := 0
	if p.isGeneric {
		scanArgIdx = 1
	}
	if len(rawSteps) >= 2 && last.name == "Scan" && len(last.call.Args) > scanArgIdx {
		if pq := p.tryParseRawScanInto(query, isMultiline, last.call.Args[scanArgIdx]); pq != nil {
			return []*gormParsedQuery{pq}
		}
	}
	if strings.HasPrefix(strings.ToUpper(query), "SELECT") {
		rawDest := ""
		if len(rawSteps) >= 2 && last.name == "Scan" && len(last.call.Args) > scanArgIdx {
			rawDest = resolveDestIdentName(last.call.Args[scanArgIdx])
		}
		return []*gormParsedQuery{p.buildRawSelectResult(query, isMultiline, rawDest)}
	}
	return []*gormParsedQuery{{Kind: gormQueryExec, SQL: query, IsMultiline: isMultiline, IsSelect: false}}
}

func (p *gormChainParser) tryParseRawScanInto(query string, isMultiline bool, destArg ast.Expr) *gormParsedQuery {
	if !strings.HasPrefix(strings.ToUpper(query), "SELECT") {
		return nil
	}
	destName := resolveDestIdentName(destArg)
	isRetOrSlice := destName == "" || (p.varCtx != nil && (p.varCtx.SliceVars[destName] || p.varCtx.MapDestVars[destName] || (p.varCtx.ReturnVarNames[destName] && p.varCtx.ReturnStruct != nil)))
	if isRetOrSlice {
		return nil
	}
	cols := splitSelectTopLevelColumns(query)
	if destName != "" && p.varCtx != nil && p.varCtx.LocalStructs[destName] != nil {
		ls := p.varCtx.LocalStructs[destName]
		matchedFields, ok := matchColumnsToStructFields(cols, ls)
		if !ok {
			return nil
		}
		if p.varCtx.StructPKKnownNonZero != nil {
			p.varCtx.StructPKKnownNonZero[destName] = true
		}
		outs := make([]string, 0, len(matchedFields))
		for _, fi := range matchedFields {
			p.declareStructField(destName, fi)
			outs = append(outs, "v_"+destName+"_"+fi.GoName)
		}
		return &gormParsedQuery{Kind: gormQuerySelectInto, SQL: query, IsMultiline: isMultiline, IntoVars: outs, IsSelect: true}
	}
	if len(cols) == 1 && strings.TrimSpace(cols[0]) != "*" && !strings.HasSuffix(strings.TrimSpace(cols[0]), ".*") {
		return &gormParsedQuery{Kind: gormQuerySelectInto, SQL: query, IsMultiline: isMultiline, IntoVars: []string{p.extractArg(destArg)}, IsSelect: true}
	}
	return nil
}

func (p *gormChainParser) buildRawSelectResult(query string, isMultiline bool, rawDest string) *gormParsedQuery {
	var rawRetCols []returnColSpec
	if rawDest != "" && p.varCtx != nil && p.varCtx.ReturnVarNames[rawDest] {
		var projStruct *localStructInfo
		if p.varCtx.ReturnStruct != nil {
			projStruct = p.varCtx.ReturnStruct
		} else if p.proc != nil {
			if t, ok := p.proc.LocalVarTypes[rawDest]; ok {
				projStruct = buildLocalStructInfoFromTypes(p.proc, rawDest, t, p.dialect.name())
			} else if t, ok := p.proc.InlinedVarTypes[rawDest]; ok {
				projStruct = buildLocalStructInfoFromTypes(p.proc, rawDest, t, p.dialect.name())
			}
		}
		if cols := splitSelectTopLevelColumns(query); len(cols) > 0 && strings.TrimSpace(cols[0]) != "*" && !strings.HasSuffix(strings.TrimSpace(cols[0]), ".*") {
			rawRetCols = inferSelectColReturnSpecs(cols, projStruct, p.dialect.name())
		}
	}
	return &gormParsedQuery{
		Kind:        gormQuerySelectResult,
		SQL:         query,
		IsMultiline: isMultiline,
		IsSelect:    true,
		DestName:    rawDest,
		ResultCols:  rawRetCols,
	}
}

func splitTerminalSegments(steps []gormChainStep) []terminalSegment {
	var segments []terminalSegment
	var accumBuilder []gormChainStep
	for i := 0; i < len(steps); i++ {
		st := steps[i]
		if st.name == "Row" && i+1 < len(steps) && steps[i+1].name == "Scan" {
			segSteps := append([]gormChainStep(nil), accumBuilder...)
			segments = append(segments, terminalSegment{builderSteps: segSteps, terminal: steps[i+1], hasRow: true})
			i++
			continue
		}
		if isGormTerminalMethod(st.name) && st.name != "Exec" {
			segSteps := append([]gormChainStep(nil), accumBuilder...)
			segments = append(segments, terminalSegment{builderSteps: segSteps, terminal: st})
			continue
		}
		accumBuilder = append(accumBuilder, st)
	}
	return segments
}

type readSegmentBuilder struct {
	p      *gormChainParser
	seg    terminalSegment
	isLast bool

	destExpr     ast.Expr
	destName     string
	destStruct   *localStructInfo
	modelStruct  *localStructInfo
	effective    *localStructInfo
	isRetOrSlice bool

	tableName     string
	tableAlias    string
	curTableRef   string
	explicitPKCol string
	orderPKCol    string
	whereColQual  string

	selectExpr    string
	distinct      bool
	whereTerms    []gormWhereTerm
	joins         []string
	joinedAssocs  []joinedAssocRecord
	groupBy       string
	havingClauses []string
	orders        []string
	limitExpr     string
	hasLimit      bool
	offsetExpr    string
	lockingClause string
	unscoped      bool
	modelPKCond   string

	intoVars   []string
	isInto     bool
	resultCols []returnColSpec
}

func (p *gormChainParser) parseReadSegment(seg terminalSegment, isLast bool) *gormParsedQuery {
	b := &readSegmentBuilder{p: p, seg: seg, isLast: isLast}
	b.resolveDestination()
	b.resolveTableAndKeys()
	if b.tableName == "" {
		return nil
	}
	for _, st := range seg.builderSteps {
		b.applyBuilderStep(st)
	}
	b.applyTerminalMethod()
	wildcardPrefix, colQual := b.computeColumnQualifiers()
	b.applyPrePopulatedAndInlineConds(colQual)
	b.applyOrdering(wildcardPrefix)
	b.buildProjections(wildcardPrefix, colQual)
	return b.assembleQuery()
}

func (b *readSegmentBuilder) resolveDestination() {
	p := b.p
	last := b.seg.terminal
	if p.isGeneric {
		b.modelStruct = p.genericStruct
	}
	for _, st := range b.seg.builderSteps {
		if st.name == "Model" && len(st.call.Args) > 0 {
			if ms := resolveModelExprStruct(p.proc, st.call, st.call.Args[0], p.varCtx, p.dialect.name()); ms != nil {
				b.modelStruct = ms
			}
		}
	}

	if p.isGeneric {
		b.resolveGenericDest(last)
	} else {
		b.resolveTraditionalDest(last)
	}

	if !p.isGeneric || last.name == "Scan" {
		b.resolveDestMetadata()
	}
	b.effective = b.modelStruct
	if b.effective == nil {
		b.effective = b.destStruct
	}
}

func (b *readSegmentBuilder) resolveGenericDest(last gormChainStep) {
	p := b.p
	switch last.name {
	case "First", "Take", "Last":
		if p.lhsDestName == "" || (p.varCtx != nil && p.varCtx.ReturnVarNames[p.lhsDestName]) {
			b.isRetOrSlice = true
			b.destStruct = p.genericStruct
			return
		}
		b.destName = p.lhsDestName
		if p.varCtx == nil {
			b.destStruct = p.genericStruct
			return
		}
		if ls, ok := p.varCtx.LocalStructs[p.lhsDestName]; ok && ls != nil {
			b.destStruct = ls
		} else if p.genericStruct != nil {
			copied := *p.genericStruct
			copied.VarName = p.lhsDestName
			p.varCtx.LocalStructs[p.lhsDestName] = &copied
			b.destStruct = &copied
		}
	case "Find":
		b.isRetOrSlice = true
		b.destStruct = p.genericStruct
	case "Scan":
		if !b.seg.hasRow && len(last.call.Args) >= 2 {
			b.destExpr = last.call.Args[1]
			b.destName = resolveDestIdentName(b.destExpr)
		}
	case "Rows":
		b.destStruct = p.genericStruct
	}
}

func (b *readSegmentBuilder) resolveTraditionalDest(last gormChainStep) {
	switch last.name {
	case "Scan":
		if !b.seg.hasRow && len(last.call.Args) >= 1 {
			b.destExpr = last.call.Args[0]
			b.destName = resolveDestIdentName(b.destExpr)
		}
	case "First", "Take", "Last", "Find":
		if len(last.call.Args) >= 1 {
			b.destExpr = last.call.Args[0]
			b.destName = resolveDestIdentName(b.destExpr)
		}
	case "Pluck":
		if len(last.call.Args) >= 2 {
			b.destExpr = last.call.Args[1]
			b.destName = resolveDestIdentName(b.destExpr)
		}
	}
}

func (b *readSegmentBuilder) resolveDestMetadata() {
	p := b.p
	if b.destName != "" && p.varCtx != nil {
		if p.varCtx.SliceVars[b.destName] || p.varCtx.MapDestVars[b.destName] || (p.varCtx.ReturnVarNames[b.destName] && p.varCtx.ReturnStruct != nil) {
			b.isRetOrSlice = true
			if p.varCtx.ReturnVarNames[b.destName] && p.varCtx.ReturnStruct != nil {
				b.destStruct = p.varCtx.ReturnStruct
				return
			}
			if p.proc != nil {
				if t, ok := p.proc.LocalVarTypes[b.destName]; ok {
					b.destStruct = buildLocalStructInfoFromTypes(p.proc, b.destName, t, p.dialect.name())
				}
				if b.destStruct == nil {
					if t, ok := p.proc.InlinedVarTypes[b.destName]; ok {
						b.destStruct = buildLocalStructInfoFromTypes(p.proc, b.destName, t, p.dialect.name())
					}
				}
			}
			return
		}
		if ls, ok := p.varCtx.LocalStructs[b.destName]; ok {
			b.destStruct = ls
		}
		return
	}
	if b.destExpr != nil {
		if comp, ok := isStructLitExpr(b.destExpr); ok {
			b.isRetOrSlice = true
			b.destStruct = buildLocalStructInfoFromAST(p.proc, "", comp.Type, p.dialect.name())
		}
	}
}

func (b *readSegmentBuilder) resolveTableAndKeys() {
	p := b.p
	if p.isGeneric && p.genericStruct != nil && p.genericStruct.TableName != "" {
		b.tableName = p.genericStruct.TableName
	}
	hasAnyJoins := false
	for _, st := range b.seg.builderSteps {
		switch st.name {
		case "Table":
			if len(st.call.Args) > 0 {
				if tbl, ok := extractSQLStringLit(st.call.Args[0], p.proc); ok {
					b.tableName = substitutePlaceholdersSmart(tbl, st.call.Args[1:], p.proc, p.dialect.name(), p.varCtx, p.extractArg, p.declareStructField, nil)
				}
			}
		case "Model":
			if len(st.call.Args) > 0 {
				if tbl := p.proc.ResolveModelTableName(st.call); tbl != "" {
					b.tableName = tbl
				} else if tbl := resolveModelExprTableName(p.proc, st.call.Args[0], p.varCtx); tbl != "" {
					b.tableName = tbl
				}
			}
		case "Joins", "InnerJoins":
			hasAnyJoins = true
		}
	}
	if b.tableName == "" && b.effective != nil && b.effective.TableName != "" {
		b.tableName = b.effective.TableName
	}
	if b.tableName == "" && b.destStruct != nil && b.destStruct.TableName != "" {
		b.tableName = b.destStruct.TableName
	}
	if b.tableName == "" {
		return
	}
	baseTable, tableAlias := extractTableBaseAndAlias(b.tableName)
	b.tableAlias = tableAlias
	b.curTableRef = baseTable
	if tableAlias != "" {
		b.curTableRef = tableAlias
	}
	if hasAnyJoins {
		b.whereColQual = b.curTableRef + "."
	}
	b.explicitPKCol, _ = primaryKeyColumn(b.effective, false)
	b.orderPKCol, _ = primaryKeyColumn(b.effective, true)
	if b.explicitPKCol == "" && b.destStruct != nil {
		b.explicitPKCol, _ = primaryKeyColumn(b.destStruct, false)
	}
	if b.orderPKCol == "" && b.destStruct != nil {
		b.orderPKCol, _ = primaryKeyColumn(b.destStruct, true)
	}
}

func (b *readSegmentBuilder) applyBuilderStep(st gormChainStep) {
	p := b.p
	args := st.call.Args
	dName := p.dialect.name()
	switch st.name {
	case "G", "WithContext", "Table":
	case "Unscoped":
		b.unscoped = true
	case "Model":
		if len(args) > 0 && b.modelStruct != nil {
			if comp, ok := isStructLitExpr(args[0]); ok {
				if pkC, pkV := extractStructPKValFromCompLit(b.modelStruct, comp, p.extractArg); pkC != "" && pkV != "" {
					b.modelPKCond = fmt.Sprintf("%s%s = %s", b.whereColQual, pkC, pkV)
				}
			}
		}
	case "Select":
		if sel, _ := parseSelectStepArgs(args, p.isGeneric, b.effective, p.proc, dName, p.varCtx, p.extractArg, p.declareStructField); sel != "" {
			b.selectExpr = sel
		}
	case "Distinct":
		b.distinct = true
		if len(args) > 0 {
			if sel, _ := parseSelectStepArgs(args, p.isGeneric, b.effective, p.proc, dName, p.varCtx, p.extractArg, p.declareStructField); sel != "" {
				b.selectExpr = sel
			}
		}
	case "Where", "Or", "Not":
		op, negate := "AND", false
		if st.name == "Or" {
			op = "OR"
		} else if st.name == "Not" {
			negate = true
		}
		if c := buildConditionSQL(op, negate, args, b.whereColQual, b.explicitPKCol, b.effective, p.proc, dName, p.varCtx, p.extractArg, p.declareStructField, nil, false); c != "" {
			b.whereTerms = append(b.whereTerms, gormWhereTerm{op: op, cond: c})
		}
	case "Joins", "InnerJoins":
		b.applyJoinStep(st.name, args)
	case "Group":
		if len(args) > 0 {
			if g, ok := extractSQLStringLit(args[0], p.proc); ok {
				b.groupBy = strings.TrimSpace(g)
			}
		}
	case "Having":
		if len(args) > 0 {
			if h, ok := extractSQLStringLit(args[0], p.proc); ok {
				b.havingClauses = append(b.havingClauses, substitutePlaceholdersSmart(h, args[1:], p.proc, dName, p.varCtx, p.extractArg, p.declareStructField, nil))
			}
		}
	case "Order":
		if len(args) > 0 {
			if o, ok := extractSQLStringLit(args[0], p.proc); ok {
				b.orders = append(b.orders, strings.TrimSpace(o))
			}
		}
	case "Limit", "Offset":
		b.applyLimitOffsetStep(st.name, args)
	case "Clauses":
		for _, a := range args {
			if lc := parseLockingClause(a, p.proc); lc != "" {
				b.lockingClause = lc
			} else if ob := parseOrderByClause(a, p.varCtx, p.extractArg, p.proc); ob != "" {
				b.orders = append(b.orders, ob)
			}
		}
	}
}

func (b *readSegmentBuilder) applyLimitOffsetStep(stepName string, args []ast.Expr) {
	if len(args) == 0 {
		return
	}
	if n, ok := extractConstIntLit(b.p.proc, args[0]); ok && n == -1 {
		if stepName == "Limit" {
			b.hasLimit = false
			b.limitExpr = ""
		} else {
			b.offsetExpr = ""
		}
		return
	}
	val := strings.TrimSpace(b.p.extractArg(args[0]))
	if stepName == "Limit" {
		if val == "-1" {
			b.hasLimit = false
			b.limitExpr = ""
		} else {
			b.hasLimit = true
			b.limitExpr = val
		}
		return
	}
	if val == "-1" {
		b.offsetExpr = ""
	} else {
		b.offsetExpr = val
	}
}

func (b *readSegmentBuilder) applyJoinStep(stepName string, args []ast.Expr) {
	if len(args) == 0 {
		return
	}
	if gt := parseGenericJoinTarget(args[0], b.p.proc); gt != nil {
		b.applyGenericsJoin(gt, args)
		return
	}
	if jStr, ok := extractSQLStringLit(args[0], b.p.proc); ok {
		b.applyStringJoin(stepName, jStr, args[1:])
	}
}

func (b *readSegmentBuilder) applyGenericsJoin(gt *parsedGenericJoinTarget, args []ast.Expr) {
	p := b.p
	dName := p.dialect.name()
	var assoc *structAssocInfo
	if b.effective != nil {
		assoc = b.effective.Associations[gt.assocName]
	}
	var targetStruct *localStructInfo
	if assoc != nil {
		targetStruct = assoc.TargetStruct
	}
	var onTerms []gormWhereTerm
	var cbSelects []string
	if len(args) >= 2 {
		if fnLit, ok := args[1].(*ast.FuncLit); ok {
			onTerms, cbSelects = extractJoinCallbackConds(fnLit, gt.alias, b.curTableRef, targetStruct, p.proc, dName, p.varCtx, p.extractArg, p.declareStructField)
		}
	}

	if gt.subqueryExpr != nil {
		subSQL, subCols := buildSubquerySQLWithCols(p.proc, gt.subqueryExpr, dName, p.varCtx, p.extractArg, p.declareStructField)
		joinSQL := fmt.Sprintf("%s JOIN (%s) AS %s", gt.joinType, subSQL, gt.alias)
		if len(onTerms) > 0 {
			joinSQL += " ON " + formatWhereTerms(onTerms)
		}
		b.joins = append(b.joins, joinSQL)
		selCols := cbSelects
		if len(selCols) == 0 {
			selCols = subCols
		}
		b.joinedAssocs = append(b.joinedAssocs, joinedAssocRecord{
			assocName: gt.assocName, alias: gt.alias, targetStruct: targetStruct, selectedCols: selCols,
		})
		return
	}

	targetTable := parser.DefaultGormTableName(gt.assocName)
	fkCol := toSnakeCase(gt.assocName) + "_id"
	refCol := "id"
	isHasOne := false
	if assoc != nil {
		if assoc.TargetTable != "" {
			targetTable = assoc.TargetTable
		}
		if assoc.ForeignKeyCol != "" {
			fkCol = assoc.ForeignKeyCol
		}
		if assoc.ReferencesCol != "" {
			refCol = assoc.ReferencesCol
		}
		isHasOne = assoc.IsHasOne
	}
	fkCond := fmt.Sprintf("%s.%s = %s.%s", b.curTableRef, fkCol, gt.alias, refCol)
	if isHasOne {
		fkCond = fmt.Sprintf("%s.%s = %s.%s", b.curTableRef, refCol, gt.alias, fkCol)
	}
	allOn := []gormWhereTerm{{op: "AND", cond: fkCond}}
	if targetStruct != nil && targetStruct.DeletedAtCol != "" && !b.unscoped {
		allOn = append(allOn, gormWhereTerm{op: "AND", cond: gt.alias + "." + targetStruct.DeletedAtCol + " IS NULL"})
	}
	allOn = append(allOn, onTerms...)
	b.joins = append(b.joins, fmt.Sprintf("%s JOIN %s AS %s ON %s", gt.joinType, targetTable, gt.alias, formatWhereTerms(allOn)))
	b.joinedAssocs = append(b.joinedAssocs, joinedAssocRecord{
		assocName: gt.assocName, alias: gt.alias, targetStruct: targetStruct, selectedCols: cbSelects,
	})
}

func (b *readSegmentBuilder) applyStringJoin(stepName, jStr string, extraArgs []ast.Expr) {
	p := b.p
	dName := p.dialect.name()
	trimmedJ := strings.TrimSpace(jStr)
	isAssocJoin := !strings.ContainsAny(trimmedJ, " \t\n\r()=") && trimmedJ != ""
	if !isAssocJoin || b.effective == nil || b.effective.Associations[trimmedJ] == nil {
		b.joins = append(b.joins, substitutePlaceholdersSmart(jStr, extraArgs, p.proc, dName, p.varCtx, p.extractArg, p.declareStructField, nil))
		return
	}
	assoc := b.effective.Associations[trimmedJ]
	joinType := "LEFT"
	if stepName == "InnerJoins" {
		joinType = "INNER"
	}
	alias := trimmedJ
	targetTable := assoc.TargetTable
	if targetTable == "" {
		targetTable = parser.DefaultGormTableName(trimmedJ)
	}
	fkCond := fmt.Sprintf("%s.%s = %s.%s", b.curTableRef, assoc.ForeignKeyCol, alias, assoc.ReferencesCol)
	if assoc.IsHasOne {
		fkCond = fmt.Sprintf("%s.%s = %s.%s", b.curTableRef, assoc.ReferencesCol, alias, assoc.ForeignKeyCol)
	}
	allOn := []gormWhereTerm{{op: "AND", cond: fkCond}}
	if assoc.TargetStruct != nil && assoc.TargetStruct.DeletedAtCol != "" && !b.unscoped {
		allOn = append(allOn, gormWhereTerm{op: "AND", cond: alias + "." + assoc.TargetStruct.DeletedAtCol + " IS NULL"})
	}
	if len(extraArgs) >= 1 {
		condTerms := extractJoinBuilderCondsFromDBExpr(extraArgs[0], alias+".", assoc.TargetStruct, p.proc, dName, p.varCtx, p.extractArg, p.declareStructField)
		allOn = append(allOn, condTerms...)
	}
	b.joins = append(b.joins, fmt.Sprintf("%s JOIN %s AS %s ON %s", joinType, targetTable, alias, formatWhereTerms(allOn)))
	b.joinedAssocs = append(b.joinedAssocs, joinedAssocRecord{
		assocName: trimmedJ, alias: alias, targetStruct: assoc.TargetStruct,
	})
}

func (b *readSegmentBuilder) applyTerminalMethod() {
	p := b.p
	last := b.seg.terminal
	switch last.name {
	case "Scan":
		if b.seg.hasRow {
			b.isInto = true
			for _, arg := range last.call.Args {
				b.intoVars = append(b.intoVars, p.extractArg(arg))
			}
		}
	case "First", "Take", "Last":
		if !b.hasLimit {
			b.hasLimit = true
			b.limitExpr = "1"
		}
	case "Pluck":
		if len(last.call.Args) >= 2 {
			if col, ok := extractSQLStringLit(last.call.Args[0], p.proc); ok {
				b.selectExpr = strings.TrimSpace(col)
			}
		}
	case "Count":
		b.applyCountTerminal(last)
	}
}

func (b *readSegmentBuilder) applyCountTerminal(last gormChainStep) {
	p := b.p
	if p.isGeneric {
		col := "*"
		if len(last.call.Args) >= 2 {
			if s, ok := extractSQLStringLit(last.call.Args[1], p.proc); ok && strings.TrimSpace(s) != "" {
				col = strings.TrimSpace(s)
			}
		}
		if b.distinct && col != "*" {
			b.selectExpr = p.dialect.countDistinctExpr(col)
			b.distinct = false
		} else {
			b.selectExpr = fmt.Sprintf("COUNT(%s)", col)
		}
		if p.lhsDestName != "" {
			b.isInto = true
			b.intoVars = []string{p.extractArg(&ast.Ident{Name: p.lhsDestName})}
		}
		return
	}
	if b.distinct && b.selectExpr != "" {
		b.selectExpr = p.dialect.countDistinctExpr(b.selectExpr)
		b.distinct = false
	} else {
		b.selectExpr = "COUNT(*)"
	}
	if len(last.call.Args) >= 1 {
		b.isInto = true
		b.intoVars = []string{p.extractArg(last.call.Args[0])}
	}
}

func (b *readSegmentBuilder) computeColumnQualifiers() (wildcardPrefix, colQual string) {
	trimmedSelInit := strings.TrimSpace(b.selectExpr)
	if strings.HasSuffix(trimmedSelInit, ".*") && !strings.Contains(trimmedSelInit, ",") {
		wildcardPrefix = strings.TrimSuffix(trimmedSelInit, "*")
	}
	colQual = wildcardPrefix
	if colQual == "" && (len(b.joinedAssocs) > 0 || (len(b.joins) > 0 && b.tableAlias != "")) {
		colQual = b.curTableRef + "."
	}
	return wildcardPrefix, colQual
}

func (b *readSegmentBuilder) applyPrePopulatedAndInlineConds(colQual string) {
	p := b.p
	last := b.seg.terminal
	pkPreCond := b.resolvePrePopulatedPKCond(colQual, last)
	if pkPreCond != "" {
		b.whereTerms = append([]gormWhereTerm{{op: "AND", cond: pkPreCond}}, b.whereTerms...)
	}
	if !p.isGeneric && (last.name == "First" || last.name == "Take" || last.name == "Last" || last.name == "Find") && len(last.call.Args) > 1 {
		if c := buildConditionSQL("AND", false, last.call.Args[1:], colQual, b.explicitPKCol, b.effective, p.proc, p.dialect.name(), p.varCtx, p.extractArg, p.declareStructField, nil, true); c != "" {
			b.whereTerms = append(b.whereTerms, gormWhereTerm{op: "AND", cond: c})
		}
	}
	if b.effective != nil && b.effective.DeletedAtCol != "" && !b.unscoped {
		delQual := colQual
		if delQual == "" && len(b.joins) > 0 {
			delQual = b.curTableRef + "."
		}
		b.whereTerms = append(b.whereTerms, gormWhereTerm{op: "AND", cond: delQual + b.effective.DeletedAtCol + " IS NULL"})
	}
}

func (b *readSegmentBuilder) resolvePrePopulatedPKCond(colQual string, last gormChainStep) string {
	if b.modelPKCond != "" {
		return b.modelPKCond
	}
	p := b.p
	if p.isGeneric || (last.name != "First" && last.name != "Take" && last.name != "Last" && last.name != "Find") {
		return ""
	}
	if b.destName != "" && p.varCtx != nil {
		if pkVal, exists := p.varCtx.StructPKInit[b.destName]; exists && pkVal != "" {
			pkC := b.explicitPKCol
			if pkC == "" {
				pkC = "id"
			}
			if b.isLast {
				delete(p.varCtx.StructPKInit, b.destName)
			}
			return fmt.Sprintf("%s%s = %s", colQual, pkC, pkVal)
		}
		return ""
	}
	if b.destExpr != nil && b.destStruct != nil {
		if comp, ok := isStructLitExpr(b.destExpr); ok {
			if pkC, pkV := extractStructPKValFromCompLit(b.destStruct, comp, p.extractArg); pkC != "" && pkV != "" {
				return fmt.Sprintf("%s%s = %s", colQual, pkC, pkV)
			}
		}
	}
	return ""
}

func (b *readSegmentBuilder) applyOrdering(wildcardPrefix string) {
	lastName := b.seg.terminal.name
	if (lastName != "First" && lastName != "Last") || b.orderPKCol == "" {
		return
	}
	if b.groupBy != "" && !groupByContainsCol(b.groupBy, b.orderPKCol) {
		return
	}
	dir := "ASC"
	if lastName == "Last" {
		dir = "DESC"
	}
	ordQual := wildcardPrefix
	if ordQual == "" && (len(b.joinedAssocs) > 0 || (len(b.joins) > 0 && b.tableAlias != "") || (len(b.orders) > 0 && b.tableAlias != "")) {
		ordQual = b.curTableRef + "."
	}
	pkOrderExpr := ordQual + b.orderPKCol + " " + dir
	if len(b.orders) == 0 || !trailingOrderMatchesCol(b.orders[len(b.orders)-1], b.orderPKCol) {
		b.orders = append(b.orders, pkOrderExpr)
	}
}

func (b *readSegmentBuilder) buildProjections(wildcardPrefix, colQual string) {
	lastName := b.seg.terminal.name
	trimmedSelInit := strings.TrimSpace(b.selectExpr)
	if lastName == "Rows" {
		b.isInto = false
		if b.selectExpr == "" {
			if b.effective != nil && len(b.effective.Fields) > 0 {
				cols := make([]string, 0, len(b.effective.Fields))
				for _, fi := range b.effective.Fields {
					cols = append(cols, colQual+fi.Column)
				}
				b.selectExpr = strings.Join(cols, ", ")
			} else {
				b.selectExpr = "*"
			}
		}
		return
	}
	if b.seg.hasRow || lastName == "Count" {
		return
	}
	if b.isRetOrSlice {
		b.buildReturnStructProjections(trimmedSelInit, wildcardPrefix)
		return
	}
	if b.destStruct != nil {
		b.buildLocalStructProjections(trimmedSelInit, wildcardPrefix)
		return
	}
	if b.destExpr != nil {
		b.isInto = true
		b.intoVars = []string{b.p.extractArg(b.destExpr)}
	}
}

func (b *readSegmentBuilder) buildReturnStructProjections(trimmedSelInit, wildcardPrefix string) {
	b.isInto = false
	projStruct := b.destStruct
	if projStruct == nil {
		projStruct = b.effective
	}
	if trimmedSelInit != "" && trimmedSelInit != "*" && wildcardPrefix == "" {
		explicitCols := splitTopLevelArgs(b.selectExpr)
		b.resultCols = inferSelectColReturnSpecs(explicitCols, projStruct, b.p.dialect.name())
		return
	}
	if projStruct == nil || len(projStruct.Fields) == 0 {
		if trimmedSelInit == "" {
			b.selectExpr = "*"
		}
		return
	}
	var cols []string
	projQual := wildcardPrefix
	if projQual == "" && len(b.joins) > 0 {
		projQual = b.curTableRef + "."
	}
	for _, fi := range projStruct.Fields {
		cols = append(cols, projQual+fi.Column)
		b.resultCols = append(b.resultCols, returnColSpec{name: fi.Column, sqlType: fi.SQLType})
	}
	for _, ja := range b.joinedAssocs {
		if len(ja.selectedCols) > 0 {
			for _, sc := range ja.selectedCols {
				cols = append(cols, fmt.Sprintf("%s.%s AS %s__%s", ja.alias, sc, ja.alias, sc))
				scType := "TEXT"
				if ja.targetStruct != nil {
					if tfi, ok := ja.targetStruct.FieldByCol[strings.ToLower(sc)]; ok {
						scType = tfi.SQLType
					}
				}
				b.resultCols = append(b.resultCols, returnColSpec{name: ja.alias + "__" + sc, sqlType: scType})
			}
		} else if ja.targetStruct != nil {
			for _, tfi := range ja.targetStruct.Fields {
				cols = append(cols, fmt.Sprintf("%s.%s AS %s__%s", ja.alias, tfi.Column, ja.alias, tfi.Column))
				b.resultCols = append(b.resultCols, returnColSpec{name: ja.alias + "__" + tfi.Column, sqlType: tfi.SQLType})
			}
		}
	}
	b.selectExpr = strings.Join(cols, ", ")
}

func (b *readSegmentBuilder) buildLocalStructProjections(trimmedSelInit, wildcardPrefix string) {
	p := b.p
	b.isInto = true
	if p.varCtx != nil && p.varCtx.StructPKKnownNonZero != nil && b.destStruct.VarName != "" {
		p.varCtx.StructPKKnownNonZero[b.destStruct.VarName] = true
	}
	if trimmedSelInit == "" || trimmedSelInit == "*" || wildcardPrefix != "" {
		var cols []string
		projQual := wildcardPrefix
		if projQual == "" && len(b.joins) > 0 {
			projQual = b.curTableRef + "."
		}
		for _, fi := range b.destStruct.Fields {
			cols = append(cols, projQual+fi.Column)
			p.declareStructField(b.destStruct.VarName, fi)
			b.intoVars = append(b.intoVars, "v_"+b.destStruct.VarName+"_"+fi.GoName)
		}
		for _, ja := range b.joinedAssocs {
			if ja.targetStruct == nil {
				continue
			}
			if len(ja.selectedCols) > 0 {
				for _, sc := range ja.selectedCols {
					if tfi, ok := ja.targetStruct.FieldByCol[strings.ToLower(sc)]; ok {
						cols = append(cols, fmt.Sprintf("%s.%s AS %s__%s", ja.alias, tfi.Column, ja.alias, tfi.Column))
						p.declareStructField(b.destStruct.VarName+"_"+ja.assocName, tfi)
						b.intoVars = append(b.intoVars, "v_"+b.destStruct.VarName+"_"+ja.assocName+"_"+tfi.GoName)
					}
				}
			} else {
				for _, tfi := range ja.targetStruct.Fields {
					cols = append(cols, fmt.Sprintf("%s.%s AS %s__%s", ja.alias, tfi.Column, ja.alias, tfi.Column))
					p.declareStructField(b.destStruct.VarName+"_"+ja.assocName, tfi)
					b.intoVars = append(b.intoVars, "v_"+b.destStruct.VarName+"_"+ja.assocName+"_"+tfi.GoName)
				}
			}
		}
		b.selectExpr = strings.Join(cols, ", ")
		return
	}
	cols := splitTopLevelArgs(b.selectExpr)
	if matchedFields, ok := matchColumnsToStructFields(cols, b.destStruct); ok {
		for _, fi := range matchedFields {
			p.declareStructField(b.destStruct.VarName, fi)
			b.intoVars = append(b.intoVars, "v_"+b.destStruct.VarName+"_"+fi.GoName)
		}
		return
	}
	fallbackCols := make([]string, 0, len(b.destStruct.Fields))
	for _, fi := range b.destStruct.Fields {
		fallbackCols = append(fallbackCols, fi.Column)
		p.declareStructField(b.destStruct.VarName, fi)
		b.intoVars = append(b.intoVars, "v_"+b.destStruct.VarName+"_"+fi.GoName)
	}
	b.selectExpr = strings.Join(fallbackCols, ", ")
}

func (b *readSegmentBuilder) assembleQuery() *gormParsedQuery {
	p := b.p
	selectExpr := b.selectExpr
	if selectExpr == "" {
		selectExpr = "*"
	}
	whereSQL := formatWhereTerms(b.whereTerms)
	whereSplitTerms := splitTopLevelBoolTerms(whereSQL)

	singleLineSQL := b.buildSingleLineQuery(selectExpr, whereSQL)
	isMultiline := b.shouldFormatMultiline(singleLineSQL, whereSplitTerms)

	rawSQL := singleLineSQL
	if isMultiline {
		rawSQL = b.buildMultilineQuery(selectExpr, whereSplitTerms)
	}
	finalSQL := p.normalizeSQL(rawSQL, false)
	finalDest := b.destName
	if finalDest == "" && p.isGeneric {
		finalDest = p.lhsDestName
	}
	if b.seg.terminal.name == "Rows" {
		return &gormParsedQuery{Kind: gormQueryCursor, SQL: finalSQL, IsMultiline: isMultiline, IsSelect: true, DestName: finalDest}
	}
	if b.isInto {
		return &gormParsedQuery{Kind: gormQuerySelectInto, SQL: finalSQL, IntoVars: b.intoVars, IsMultiline: isMultiline, IsSelect: true, DestName: finalDest}
	}
	return &gormParsedQuery{Kind: gormQuerySelectResult, SQL: finalSQL, IsMultiline: isMultiline, IsSelect: true, DestName: finalDest, ResultCols: b.resultCols}
}

func (b *readSegmentBuilder) shouldFormatMultiline(singleLineSQL string, whereSplitTerms []sqlBoolTerm) bool {
	if len(b.joins) > 0 || len(whereSplitTerms) > 1 || b.groupBy != "" || len(b.havingClauses) > 0 {
		return true
	}
	totalLen := len(singleLineSQL)
	if b.isInto && len(b.intoVars) > 0 {
		totalLen += len(" INTO ") + len(strings.Join(b.intoVars, ", "))
	}
	return totalLen > maxSingleLineBuilderSQLLen
}

func (b *readSegmentBuilder) buildSingleLineQuery(selectExpr, whereSQL string) string {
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
	if whereSQL != "" {
		sb.WriteString(" WHERE ")
		sb.WriteString(whereSQL)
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
	sb.WriteString(b.p.dialect.limitOffsetClause(b.hasLimit, b.limitExpr, b.offsetExpr))
	if b.lockingClause != "" {
		sb.WriteString(" ")
		sb.WriteString(b.lockingClause)
	}
	return sb.String()
}

func (b *readSegmentBuilder) buildMultilineQuery(selectExpr string, whereSplitTerms []sqlBoolTerm) string {
	var sb strings.Builder
	sb.WriteString("SELECT ")
	if b.distinct {
		sb.WriteString("DISTINCT ")
	}
	sb.WriteString(selectExpr)
	sb.WriteString("\n    FROM ")
	sb.WriteString(b.tableName)
	for _, j := range b.joins {
		sb.WriteString("\n    ")
		sb.WriteString(strings.TrimSpace(j))
	}
	if len(whereSplitTerms) > 0 {
		sb.WriteString(formatMultilineClauseTerms("WHERE", whereSplitTerms))
	}
	if b.groupBy != "" {
		sb.WriteString("\n    GROUP BY ")
		sb.WriteString(b.groupBy)
	}
	if len(b.havingClauses) > 0 {
		havingTerms := splitTopLevelBoolTerms(strings.Join(b.havingClauses, " AND "))
		sb.WriteString(formatMultilineClauseTerms("HAVING", havingTerms))
	}
	if len(b.orders) > 0 {
		sb.WriteString("\n    ORDER BY ")
		sb.WriteString(strings.Join(b.orders, ", "))
	}
	if limitOffset := strings.TrimSpace(b.p.dialect.limitOffsetClause(b.hasLimit, b.limitExpr, b.offsetExpr)); limitOffset != "" {
		sb.WriteString("\n    ")
		sb.WriteString(limitOffset)
	}
	if b.lockingClause != "" {
		sb.WriteString("\n    ")
		sb.WriteString(b.lockingClause)
	}
	return sb.String()
}

func groupByContainsCol(groupBy string, col string) bool {
	if groupBy == "" || col == "" {
		return false
	}
	for _, part := range splitTopLevelArgs(groupBy) {
		p := strings.TrimSpace(part)
		if dot := strings.LastIndexByte(p, '.'); dot != -1 && !strings.ContainsAny(p[dot+1:], "() ") {
			p = p[dot+1:]
		}
		p = strings.Trim(p, "`\"")
		if strings.EqualFold(p, col) {
			return true
		}
	}
	return false
}

func isValidSQLIdentName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 0 && !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_') {
			return false
		}
		if !isIdentByte(c) {
			return false
		}
	}
	return true
}

func inferSelectColReturnSpecs(cols []string, projStruct *localStructInfo, dialect string) []returnColSpec {
	d := newSQLDialect(dialect)
	var specs []returnColSpec
	seenNames := make(map[string]int)
	for i, c := range cols {
		trimmed := strings.TrimSpace(c)
		alias := extractColumnAliasOrName(trimmed)
		if !isValidSQLIdentName(alias) {
			alias = fmt.Sprintf("col_%d", i+1)
		}
		lowerAlias := strings.ToLower(alias)
		sqlType := inferSelectColSQLType(trimmed, lowerAlias, projStruct, d)
		if cnt := seenNames[lowerAlias]; cnt > 0 {
			seenNames[lowerAlias] = cnt + 1
			alias = fmt.Sprintf("%s_%d", alias, cnt+1)
		} else {
			seenNames[lowerAlias] = 1
		}
		specs = append(specs, returnColSpec{name: alias, sqlType: sqlType})
	}
	return specs
}

func inferSelectColSQLType(trimmed, lowerAlias string, projStruct *localStructInfo, d sqlDialect) string {
	if projStruct != nil {
		if fi, ok := projStruct.FieldByCol[lowerAlias]; ok {
			return fi.SQLType
		}
	}
	upperExpr := strings.ToUpper(trimmed)
	switch {
	case strings.HasPrefix(upperExpr, "COUNT("):
		return "BIGINT"
	case strings.HasPrefix(upperExpr, "SUM("), strings.HasPrefix(upperExpr, "AVG("):
		return d.sumAvgSQLType()
	case strings.HasPrefix(upperExpr, "COALESCE("):
		if open := strings.IndexByte(trimmed, '('); open != -1 {
			if closeIdx := findMatchingParen(trimmed, open); closeIdx != -1 && projStruct != nil {
				cArgs := splitTopLevelArgs(trimmed[open+1 : closeIdx])
				if len(cArgs) > 0 {
					firstCol := strings.ToLower(extractColumnAliasOrName(cArgs[0]))
					if fi, ok := projStruct.FieldByCol[firstCol]; ok {
						return fi.SQLType
					}
				}
			}
		}
	}
	return "TEXT"
}

// findOverwrittenReturnQueries inspects blocks in body and identifies query expressions writing
// into a returned slice variable (e.g. `db.Find(&users)`) that are unconditionally overwritten
// by a subsequent query writing into the same returned slice variable before any return in the same block.
func findOverwrittenReturnQueries(body *ast.BlockStmt, varCtx *procVarContext) map[ast.Expr]bool {
	overwritten := make(map[ast.Expr]bool)
	if body == nil || varCtx == nil {
		return overwritten
	}
	walkBlockForOverwrittenReturnQueries(body, varCtx, overwritten)
	return overwritten
}

func walkBlockForOverwrittenReturnQueries(blk *ast.BlockStmt, varCtx *procVarContext, overwritten map[ast.Expr]bool) {
	if blk == nil {
		return
	}
	pending := make(map[string]ast.Expr)
	recordWrite := func(stmt ast.Stmt) {
		if expr, dest := extractReturnSliceWrite(stmt, varCtx); expr != nil {
			if prev, exists := pending[dest]; exists {
				overwritten[prev] = true
			}
			pending[dest] = expr
		}
	}
	for _, stmt := range blk.List {
		switch st := stmt.(type) {
		case *ast.ReturnStmt:
			clear(pending)
		case *ast.BlockStmt:
			walkBlockForOverwrittenReturnQueries(st, varCtx, overwritten)
		case *ast.IfStmt:
			recordWrite(st)
			walkBlockForOverwrittenReturnQueries(st.Body, varCtx, overwritten)
			if eb, ok := st.Else.(*ast.BlockStmt); ok {
				walkBlockForOverwrittenReturnQueries(eb, varCtx, overwritten)
			}
		case *ast.ForStmt:
			walkBlockForOverwrittenReturnQueries(st.Body, varCtx, overwritten)
		case *ast.SwitchStmt:
			for _, cc := range st.Body.List {
				if clauseStmt, ok := cc.(*ast.CaseClause); ok {
					walkBlockForOverwrittenReturnQueries(&ast.BlockStmt{List: clauseStmt.Body}, varCtx, overwritten)
				}
			}
		default:
			recordWrite(st)
			if txBody := extractTxBodyBlock(st); txBody != nil {
				walkBlockForOverwrittenReturnQueries(txBody, varCtx, overwritten)
			}
		}
	}
}

func extractTxBodyBlock(stmt ast.Stmt) *ast.BlockStmt {
	es, ok := stmt.(*ast.ExprStmt)
	if !ok {
		return nil
	}
	call, ok := es.X.(*ast.CallExpr)
	if !ok || len(call.Args) == 0 {
		return nil
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Transaction" {
		return nil
	}
	lit, ok := call.Args[0].(*ast.FuncLit)
	if !ok {
		return nil
	}
	return lit.Body
}

func extractReturnSliceWrite(stmt ast.Stmt, varCtx *procVarContext) (ast.Expr, string) {
	switch s := stmt.(type) {
	case *ast.ExprStmt:
		return extractReturnSliceWriteFromExpr(s.X, "", varCtx)
	case *ast.AssignStmt:
		return extractReturnSliceWriteFromAssign(s, varCtx)
	case *ast.IfStmt:
		if as, ok := s.Init.(*ast.AssignStmt); ok {
			return extractReturnSliceWriteFromAssign(as, varCtx)
		}
	}
	return nil, ""
}

func extractReturnSliceWriteFromAssign(as *ast.AssignStmt, varCtx *procVarContext) (ast.Expr, string) {
	if as == nil || len(as.Rhs) != 1 {
		return nil, ""
	}
	lhsName := ""
	if len(as.Lhs) > 0 {
		if id, ok := as.Lhs[0].(*ast.Ident); ok && id.Name != "_" && id.Name != "err" {
			lhsName = id.Name
		}
	}
	return extractReturnSliceWriteFromExpr(as.Rhs[0], lhsName, varCtx)
}

func extractReturnSliceWriteFromExpr(e ast.Expr, lhsName string, varCtx *procVarContext) (ast.Expr, string) {
	steps, isGen, ok := collectGormChainSteps(e)
	if !ok || len(steps) == 0 {
		return nil, ""
	}
	last := steps[len(steps)-1]
	var target string
	switch last.name {
	case "Find":
		if isGen {
			target = lhsName
		} else if len(last.call.Args) >= 1 {
			target = resolveDestIdentName(last.call.Args[0])
		}
	case "Scan":
		if isGen && len(last.call.Args) >= 2 {
			target = resolveDestIdentName(last.call.Args[1])
		} else if !isGen && len(last.call.Args) >= 1 {
			target = resolveDestIdentName(last.call.Args[0])
		}
	case "Pluck":
		if !isGen && len(last.call.Args) >= 2 {
			target = resolveDestIdentName(last.call.Args[1])
		}
	}
	if target != "" && varCtx.ReturnVarNames[target] && varCtx.SliceVars[target] {
		return e, target
	}
	return nil, ""
}

func trailingOrderMatchesCol(orderExpr string, col string) bool {
	parts := splitTopLevelArgs(orderExpr)
	if len(parts) == 0 {
		return false
	}
	fields := strings.Fields(strings.TrimSpace(parts[len(parts)-1]))
	if len(fields) == 0 {
		return false
	}
	colPart := strings.Trim(fields[0], "`\"")
	if dot := strings.LastIndexByte(colPart, '.'); dot != -1 {
		colPart = colPart[dot+1:]
	}
	return strings.EqualFold(colPart, col)
}

// extractRowsNextVar checks if a ForStmt condition is `<rowsVar>.Next()` and returns `rowsVar`.
func extractRowsNextVar(cond ast.Expr) string {
	call, ok := cond.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return ""
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Next" {
		return ""
	}
	if id, ok := sel.X.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// extractRowsScanStmt checks if stmt is `<rowsVar>.Scan(...)`, `if err := <rowsVar>.Scan(...); ...`,
// or `db.ScanRows(<rowsVar>, &dest)`, returning the scanned target expressions and whether the stmt should be skipped from loop body emission.
func extractRowsScanStmt(
	stmt ast.Stmt,
	rowsVar string,
	cursorSQL string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(string, structFieldInfo),
) ([]string, bool) {
	switch s := stmt.(type) {
	case *ast.ExprStmt:
		return extractRowsScanCall(s.X, rowsVar, cursorSQL, varCtx, extractArg, declareStructField)
	case *ast.AssignStmt:
		if len(s.Rhs) == 1 {
			return extractRowsScanCall(s.Rhs[0], rowsVar, cursorSQL, varCtx, extractArg, declareStructField)
		}
	case *ast.IfStmt:
		if as, ok := s.Init.(*ast.AssignStmt); ok && len(as.Rhs) == 1 {
			return extractRowsScanCall(as.Rhs[0], rowsVar, cursorSQL, varCtx, extractArg, declareStructField)
		}
	}
	return nil, false
}

func extractRowsScanCall(
	expr ast.Expr,
	rowsVar string,
	cursorSQL string,
	varCtx *procVarContext,
	extractArg func(ast.Expr) string,
	declareStructField func(string, structFieldInfo),
) ([]string, bool) {
	if sel, ok := expr.(*ast.SelectorExpr); ok && sel.Sel.Name == "Error" {
		expr = sel.X
	}
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return nil, false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil, false
	}
	if xId, ok := sel.X.(*ast.Ident); ok && xId.Name == rowsVar && sel.Sel.Name == "Scan" {
		vars := make([]string, 0, len(call.Args))
		for _, a := range call.Args {
			vars = append(vars, extractArg(a))
		}
		return vars, true
	}
	if sel.Sel.Name == "ScanRows" && len(call.Args) >= 2 {
		arg0Id, ok := call.Args[0].(*ast.Ident)
		if !ok || arg0Id.Name != rowsVar {
			return nil, false
		}
		destName := resolveDestIdentName(call.Args[1])
		if destName == "" || varCtx == nil || varCtx.LocalStructs[destName] == nil {
			return nil, false
		}
		ls := varCtx.LocalStructs[destName]
		fields, matched := matchColumnsToStructFields(splitSelectTopLevelColumns(cursorSQL), ls)
		if !matched {
			fields = ls.Fields
		}
		vars := make([]string, 0, len(fields))
		for _, fi := range fields {
			declareStructField(destName, fi)
			vars = append(vars, "v_"+destName+"_"+fi.GoName)
		}
		return vars, true
	}
	return nil, false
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
	fromIndent := extractFromLineIndent(query, idxFrom)
	selectPart := strings.TrimSpace(query[:idxFrom])
	fromPart := strings.TrimSpace(query[idxFrom:])
	if isMultiline {
		bodyBuf.WriteString(fmt.Sprintf("%s\n%sINTO %s\n%s%s;\n", selectPart, fromIndent, strings.Join(outs, ", "), fromIndent, fromPart))
	} else {
		bodyBuf.WriteString(fmt.Sprintf("%s INTO %s %s;\n", selectPart, strings.Join(outs, ", "), fromPart))
	}
}

// emitPostgresSelectIntoQuery emits a PL/pgSQL SELECT ... INTO wrapped in a sub-block that
// preserves target variables' prior values when 0 rows are returned (matching Go and MySQL semantics).
func emitPostgresSelectIntoQuery(bodyBuf *bytes.Buffer, query string, outs []string, isMultiline bool, rowsAffectedVar ...string) {
	raVar := ""
	if len(rowsAffectedVar) > 0 {
		raVar = rowsAffectedVar[0]
	}
	selectPart, fromPart, fromIndent := splitSelectAndFromParts(query)
	if len(outs) == 0 {
		emitPostgresBareSelect(bodyBuf, selectPart, fromPart, fromIndent, isMultiline, raVar)
		return
	}
	selectStmt := formatPostgresSelectIntoStmt(selectPart, fromPart, fromIndent, outs, isMultiline)
	bodyBuf.WriteString("DECLARE\n")
	for i, outVar := range outs {
		bodyBuf.WriteString(fmt.Sprintf("\t_prev_%d %s%%TYPE := %s;\n", i, outVar, outVar))
	}
	bodyBuf.WriteString("BEGIN\n")
	for _, line := range strings.Split(selectStmt, "\n") {
		bodyBuf.WriteString("\t" + line + "\n")
	}
	if raVar != "" {
		bodyBuf.WriteString(fmt.Sprintf("\tGET DIAGNOSTICS %s = ROW_COUNT;\n", raVar))
	}
	bodyBuf.WriteString("\tIF NOT FOUND THEN\n")
	for i, outVar := range outs {
		bodyBuf.WriteString(fmt.Sprintf("\t\t%s := _prev_%d;\n", outVar, i))
	}
	bodyBuf.WriteString("\tEND IF;\n")
	bodyBuf.WriteString("END;\n")
}

func splitSelectAndFromParts(query string) (string, string, string) {
	idxFrom := findTopLevelFrom(query)
	if idxFrom == -1 {
		return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(query), ";")), "", ""
	}
	fromIndent := extractFromLineIndent(query, idxFrom)
	selectPart := strings.TrimSpace(query[:idxFrom])
	fromPart := strings.TrimSpace(query[idxFrom:])
	if strings.EqualFold(strings.TrimSuffix(fromPart, ";"), "FROM dual") {
		fromPart = ""
	}
	return selectPart, fromPart, fromIndent
}

func emitPostgresBareSelect(bodyBuf *bytes.Buffer, selectPart, fromPart, fromIndent string, isMultiline bool, raVar string) {
	if fromPart == "" {
		bodyBuf.WriteString(fmt.Sprintf("%s;\n", selectPart))
	} else if isMultiline {
		bodyBuf.WriteString(fmt.Sprintf("%s\n%s%s;\n", selectPart, fromIndent, fromPart))
	} else {
		bodyBuf.WriteString(fmt.Sprintf("%s %s;\n", selectPart, fromPart))
	}
	if raVar != "" {
		bodyBuf.WriteString(fmt.Sprintf("GET DIAGNOSTICS %s = ROW_COUNT;\n", raVar))
	}
}

func formatPostgresSelectIntoStmt(selectPart, fromPart, fromIndent string, outs []string, isMultiline bool) string {
	joinedOuts := strings.Join(outs, ", ")
	if fromPart == "" {
		if isMultiline {
			return fmt.Sprintf("%s\n%sINTO %s;", selectPart, fromIndent, joinedOuts)
		}
		return fmt.Sprintf("%s INTO %s;", selectPart, joinedOuts)
	}
	if isMultiline {
		return fmt.Sprintf("%s\n%sINTO %s\n%s%s;", selectPart, fromIndent, joinedOuts, fromIndent, fromPart)
	}
	return fmt.Sprintf("%s INTO %s %s;", selectPart, joinedOuts, fromPart)
}
