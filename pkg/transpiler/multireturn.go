package transpiler

import (
	"fmt"
	"go/ast"
	"go/types"
	"strings"

	"github.com/Zvezdan95/goproc/pkg/parser"
)

type multiSlotKind int

const (
	multiSlotScalar multiSlotKind = iota
	multiSlotStruct
	multiSlotSliceStruct
	multiSlotSliceScalar
)

type multiReturnSlot struct {
	SlotIndex  int
	Kind       multiSlotKind
	SQLType    string
	StructInfo *localStructInfo
}

func analyzeAllNonErrorReturnSlots(proc *parser.Procedure, fn *ast.FuncDecl, dialect string) ([]multiReturnSlot, bool) {
	astResultExprs := collectNonErrorASTResults(fn)
	if proc != nil && proc.Type != nil && proc.Type.Results() != nil {
		return analyzeReturnSlotsFromTypes(proc, astResultExprs, dialect)
	}
	return analyzeReturnSlotsFromAST(proc, astResultExprs, dialect)
}

func collectNonErrorASTResults(fn *ast.FuncDecl) []ast.Expr {
	if fn == nil || fn.Type == nil || fn.Type.Results == nil {
		return nil
	}
	var out []ast.Expr
	for _, field := range fn.Type.Results.List {
		if id, ok := field.Type.(*ast.Ident); ok && id.Name == "error" {
			continue
		}
		count := len(field.Names)
		if count == 0 {
			count = 1
		}
		for i := 0; i < count; i++ {
			out = append(out, field.Type)
		}
	}
	return out
}

func analyzeReturnSlotsFromTypes(proc *parser.Procedure, astResultExprs []ast.Expr, dialect string) ([]multiReturnSlot, bool) {
	d := newSQLDialect(dialect)
	resTuple := proc.Type.Results()
	var slots []multiReturnSlot
	hasSlice := false
	slotIdx := 0

	for i := 0; i < resTuple.Len(); i++ {
		rt := resTuple.At(i).Type()
		if rt.String() == "error" {
			continue
		}
		var astExpr ast.Expr
		if slotIdx < len(astResultExprs) {
			astExpr = astResultExprs[slotIdx]
		}
		slot, isSl := classifyTypedReturnSlot(proc, slotIdx, rt, astExpr, d)
		if isSl {
			hasSlice = true
		}
		slots = append(slots, slot)
		slotIdx++
	}
	return slots, hasSlice
}

func classifyTypedReturnSlot(proc *parser.Procedure, slotIdx int, rt types.Type, astExpr ast.Expr, d sqlDialect) (multiReturnSlot, bool) {
	dName := d.name()
	if sl, isSlice := rt.Underlying().(*types.Slice); isSlice {
		if ls := buildLocalStructInfoFromTypes(proc, fmt.Sprintf("_r%d", slotIdx), sl.Elem(), dName); ls != nil {
			return multiReturnSlot{SlotIndex: slotIdx, Kind: multiSlotSliceStruct, StructInfo: ls}, true
		}
		return multiReturnSlot{
			SlotIndex: slotIdx,
			Kind:      multiSlotSliceScalar,
			SQLType:   d.typeForGoType(sl.Elem(), ""),
		}, true
	}
	if ls := buildLocalStructInfoFromTypes(proc, fmt.Sprintf("_r%d", slotIdx), rt, dName); ls != nil {
		return multiReturnSlot{SlotIndex: slotIdx, Kind: multiSlotStruct, StructInfo: ls}, false
	}
	sqlType := d.typeForGoType(rt, "")
	if astExpr != nil {
		sqlType = resolveSQLParamType(astExpr, dName)
	}
	return multiReturnSlot{SlotIndex: slotIdx, Kind: multiSlotScalar, SQLType: sqlType}, false
}

func analyzeReturnSlotsFromAST(proc *parser.Procedure, astResultExprs []ast.Expr, dialect string) ([]multiReturnSlot, bool) {
	var slots []multiReturnSlot
	hasSlice := false
	for slotIdx, te := range astResultExprs {
		if arr, isArr := te.(*ast.ArrayType); isArr {
			hasSlice = true
			if ls := buildLocalStructInfoFromAST(proc, fmt.Sprintf("_r%d", slotIdx), arr.Elt, dialect); ls != nil {
				slots = append(slots, multiReturnSlot{SlotIndex: slotIdx, Kind: multiSlotSliceStruct, StructInfo: ls})
			} else {
				slots = append(slots, multiReturnSlot{SlotIndex: slotIdx, Kind: multiSlotSliceScalar, SQLType: resolveSQLParamType(arr.Elt, dialect)})
			}
			continue
		}
		if ls := buildLocalStructInfoFromAST(proc, fmt.Sprintf("_r%d", slotIdx), te, dialect); ls != nil {
			slots = append(slots, multiReturnSlot{SlotIndex: slotIdx, Kind: multiSlotStruct, StructInfo: ls})
			continue
		}
		slots = append(slots, multiReturnSlot{SlotIndex: slotIdx, Kind: multiSlotScalar, SQLType: resolveSQLParamType(te, dialect)})
	}
	return slots, hasSlice
}

func analyzeMultiReturnSlots(proc *parser.Procedure, fn *ast.FuncDecl, dialect string) ([]multiReturnSlot, bool) {
	slots, hasSlice := analyzeAllNonErrorReturnSlots(proc, fn, dialect)
	if len(slots) < 2 {
		return nil, false
	}
	return slots, hasSlice
}

func isErrorCreatingCallExpr(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "gormproc" && sel.Sel.Name == "SignalError" {
		return true
	}
	return sel.Sel.Name == "New" || sel.Sel.Name == "Errorf"
}

func isZeroOrEmptyStructCompLit(expr ast.Expr) bool {
	if isZeroLitExpr(expr) {
		return true
	}
	comp, ok := isStructLitExpr(expr)
	return ok && len(comp.Elts) == 0
}

// isErrorOnlyMultiReturn reports whether ret is an error-propagation return (e.g. `return User{}, Account{}, err`
// inside `if err != nil`, or `return nil, 0, errors.New("bad")`).
func isErrorOnlyMultiReturn(ret *ast.ReturnStmt, numSlots int) bool {
	if ret == nil || len(ret.Results) <= numSlots {
		return false
	}
	errExpr := ret.Results[len(ret.Results)-1]
	if isErrorCreatingCallExpr(errExpr) {
		return true
	}
	id, ok := errExpr.(*ast.Ident)
	if !ok || id.Name != "err" {
		return false
	}
	for i := 0; i < numSlots; i++ {
		if !isZeroOrEmptyStructCompLit(ret.Results[i]) {
			return false
		}
	}
	return true
}

// ensureSingleSelectColumnAlias ensures a 1-column SELECT query (such as Pluck) exposes a clean SQL identifier alias
// so PostgreSQL Mode B can aggregate `jsonb_agg(_gp_q.<alias>)` even on expressions like `COALESCE(...)` or `DISTINCT col`.
func ensureSingleSelectColumnAlias(selectSQL string) (rewrittenSQL string, colAlias string) {
	cols := splitSelectTopLevelColumns(selectSQL)
	if len(cols) != 1 {
		return selectSQL, "_gp_val"
	}
	alias := extractColumnAliasOrName(cols[0])
	if isValidSQLIdentName(alias) && !strings.ContainsAny(strings.TrimSpace(cols[0]), "()+-*/ ") {
		return selectSQL, alias
	}
	upperCol := strings.ToUpper(strings.TrimSpace(cols[0]))
	if strings.Contains(upperCol, " AS ") && isValidSQLIdentName(alias) {
		return selectSQL, alias
	}
	if idxFrom := findTopLevelFrom(selectSQL); idxFrom != -1 {
		prefix := strings.TrimRight(selectSQL[:idxFrom], " \t\r\n")
		suffix := strings.TrimSpace(selectSQL[idxFrom:])
		return prefix + " AS _gp_val " + suffix, "_gp_val"
	}
	return selectSQL, "_gp_val"
}

// shouldMaterializeMySQLMultiReturnSlices decides whether MySQL multi-return slice queries need TEMPORARY TABLE
// materialization to guarantee result sets are emitted in exact return-slot order 0 .. N-1.
// Direct SELECT is used when all slice slots appear at prefix indices 0 .. K-1, there is a single value return,
// and slice queries in the body execute in exact slot order 0, 1, ..., K-1.
func shouldMaterializeMySQLMultiReturnSlices(body *ast.BlockStmt, varCtx *procVarContext) bool {
	if body == nil || varCtx == nil || !varCtx.HasMultiReturnSlice || len(varCtx.MultiReturnSlots) < 2 {
		return false
	}
	sliceSlotCount, okPrefix := countPrefixSliceSlots(varCtx.MultiReturnSlots)
	if !okPrefix {
		return true
	}
	expectedSliceVars, okVars := collectExpectedMultiReturnSliceVars(body, len(varCtx.MultiReturnSlots), sliceSlotCount)
	if !okVars {
		return true
	}

	walker := &sliceDestOrderWalker{varCtx: varCtx}
	walker.walk(body, 0)
	if walker.inConditional || len(walker.executedDests) != len(expectedSliceVars) {
		return true
	}
	for i := range expectedSliceVars {
		if walker.executedDests[i] != expectedSliceVars[i] {
			return true
		}
	}
	return false
}

func countPrefixSliceSlots(slots []multiReturnSlot) (int, bool) {
	seenNonSlice := false
	sliceSlotCount := 0
	for _, sl := range slots {
		isSl := sl.Kind == multiSlotSliceStruct || sl.Kind == multiSlotSliceScalar
		if isSl {
			if seenNonSlice {
				return 0, false
			}
			sliceSlotCount++
		} else {
			seenNonSlice = true
		}
	}
	return sliceSlotCount, true
}

func collectExpectedMultiReturnSliceVars(body *ast.BlockStmt, totalSlots, sliceSlotCount int) ([]string, bool) {
	var valueReturns []*ast.ReturnStmt
	ast.Inspect(body, func(n ast.Node) bool {
		if _, isLit := n.(*ast.FuncLit); isLit {
			return false
		}
		if ret, ok := n.(*ast.ReturnStmt); ok && len(ret.Results) >= totalSlots && !isErrorOnlyMultiReturn(ret, totalSlots) {
			valueReturns = append(valueReturns, ret)
		}
		return true
	})
	if len(valueReturns) != 1 {
		return nil, false
	}
	valRet := valueReturns[0]
	expected := make([]string, sliceSlotCount)
	for i := 0; i < sliceSlotCount; i++ {
		id, ok := valRet.Results[i].(*ast.Ident)
		if !ok || id.Name == "nil" {
			return nil, false
		}
		expected[i] = id.Name
	}
	return expected, true
}

type sliceDestOrderWalker struct {
	varCtx        *procVarContext
	executedDests []string
	inConditional bool
}

func (w *sliceDestOrderWalker) walk(n ast.Node, condDepth int) {
	if n == nil {
		return
	}
	switch st := n.(type) {
	case *ast.BlockStmt:
		for _, sub := range st.List {
			w.walk(sub, condDepth)
		}
	case *ast.ExprStmt:
		if w.walkTxClosureIfMatched(st.X, condDepth) {
			return
		}
		w.checkExpr(st.X, "", condDepth)
	case *ast.AssignStmt:
		if len(st.Rhs) != 1 {
			return
		}
		if w.walkTxClosureIfMatched(st.Rhs[0], condDepth) {
			return
		}
		lhsName := ""
		if len(st.Lhs) > 0 {
			if id, ok := st.Lhs[0].(*ast.Ident); ok {
				lhsName = id.Name
			}
		}
		w.checkExpr(st.Rhs[0], lhsName, condDepth)
	case *ast.IfStmt:
		if st.Init != nil {
			w.walk(st.Init, condDepth)
		}
		if !isBoilerplateErrorReturn(st.Body) {
			w.walk(st.Body, condDepth+1)
		}
		if st.Else != nil {
			w.walk(st.Else, condDepth+1)
		}
	case *ast.ForStmt:
		w.walk(st.Body, condDepth+1)
	case *ast.SwitchStmt:
		for _, c := range st.Body.List {
			if cc, ok := c.(*ast.CaseClause); ok {
				for _, sub := range cc.Body {
					w.walk(sub, condDepth+1)
				}
			}
		}
	case *ast.ReturnStmt:
		if len(st.Results) == 1 {
			w.walkTxClosureIfMatched(st.Results[0], condDepth)
		}
	}
}

func (w *sliceDestOrderWalker) walkTxClosureIfMatched(expr ast.Expr, condDepth int) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok || len(call.Args) == 0 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Transaction" {
		return false
	}
	lit, ok := call.Args[0].(*ast.FuncLit)
	if !ok {
		return false
	}
	w.walk(lit.Body, condDepth)
	return true
}

func (w *sliceDestOrderWalker) checkExpr(e ast.Expr, lhsName string, condDepth int) {
	steps, isGen, ok := collectGormChainSteps(e)
	if !ok || len(steps) == 0 {
		return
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
	case "Pluck":
		if !isGen && len(last.call.Args) >= 2 {
			target = resolveDestIdentName(last.call.Args[1])
		}
	case "Scan":
		if isGen && len(last.call.Args) >= 2 {
			target = resolveDestIdentName(last.call.Args[1])
		} else if !isGen && len(last.call.Args) >= 1 {
			target = resolveDestIdentName(last.call.Args[0])
		}
	}
	if target != "" && w.varCtx.SliceVars[target] {
		if condDepth > 0 {
			w.inConditional = true
		}
		w.executedDests = append(w.executedDests, target)
	}
}
