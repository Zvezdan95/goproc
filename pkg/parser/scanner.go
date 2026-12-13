package parser

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
)

func (e *inlineEngine) validateFuncBodyConstructs(ctx *expandCtx, body *ast.BlockStmt) error {
	if body == nil {
		return nil
	}
	allowedFuncLits, allowedCompLits, gormArgVars := collectAllowedBodyConstructs(body)
	markGormArgCompositeLits(body, gormArgVars, allowedCompLits)

	var firstErr error
	ast.Inspect(body, func(n ast.Node) bool {
		if firstErr != nil || n == nil {
			return false
		}
		firstErr = e.checkBodyConstructNode(ctx, n, allowedFuncLits, allowedCompLits)
		return firstErr == nil
	})
	return firstErr
}

func collectAllowedBodyConstructs(body *ast.BlockStmt) (map[*ast.FuncLit]bool, map[*ast.CompositeLit]bool, map[string]bool) {
	allowedFuncLits := make(map[*ast.FuncLit]bool)
	allowedCompLits := make(map[*ast.CompositeLit]bool)
	gormArgVars := make(map[string]bool)

	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		funName := extractCallMethodName(call)
		if funName == "Transaction" && len(call.Args) > 0 {
			if lit, ok := call.Args[0].(*ast.FuncLit); ok {
				allowedFuncLits[lit] = true
			}
		}
		if funName == "Joins" && len(call.Args) >= 2 {
			if lit, ok := call.Args[1].(*ast.FuncLit); ok {
				allowedFuncLits[lit] = true
			}
		}
		if isGormQueryArgMethod(funName) {
			collectGormArgRefs(call.Args, allowedCompLits, gormArgVars)
		}
		return true
	})
	return allowedFuncLits, allowedCompLits, gormArgVars
}

func extractCallMethodName(call *ast.CallExpr) string {
	fun := call.Fun
	switch idx := fun.(type) {
	case *ast.IndexExpr:
		fun = idx.X
	case *ast.IndexListExpr:
		fun = idx.X
	}
	if sel, ok := fun.(*ast.SelectorExpr); ok {
		return sel.Sel.Name
	}
	return ""
}

func collectGormArgRefs(args []ast.Expr, allowedCompLits map[*ast.CompositeLit]bool, gormArgVars map[string]bool) {
	for _, arg := range args {
		ast.Inspect(arg, func(an ast.Node) bool {
			if cl, ok := an.(*ast.CompositeLit); ok {
				allowedCompLits[cl] = true
			}
			if id, ok := an.(*ast.Ident); ok {
				gormArgVars[id.Name] = true
			}
			return true
		})
	}
}

func markGormArgCompositeLits(body *ast.BlockStmt, gormArgVars map[string]bool, allowedCompLits map[*ast.CompositeLit]bool) {
	markExpr := func(expr ast.Expr) {
		ast.Inspect(expr, func(an ast.Node) bool {
			if cl, ok := an.(*ast.CompositeLit); ok {
				allowedCompLits[cl] = true
			}
			return true
		})
	}

	ast.Inspect(body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range node.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && gormArgVars[id.Name] && i < len(node.Rhs) {
					markExpr(node.Rhs[i])
				}
			}
		case *ast.ValueSpec:
			for i, name := range node.Names {
				if gormArgVars[name.Name] && i < len(node.Values) {
					markExpr(node.Values[i])
				}
			}
		}
		return true
	})
}

func (e *inlineEngine) checkBodyConstructNode(
	ctx *expandCtx,
	n ast.Node,
	allowedFuncLits map[*ast.FuncLit]bool,
	allowedCompLits map[*ast.CompositeLit]bool,
) error {
	switch node := n.(type) {
	case *ast.GoStmt:
		return fmt.Errorf("goroutines (go stmt) are not allowed in gormproc (call chain: %s)", formatChain(ctx.callChain))
	case *ast.SendStmt:
		return fmt.Errorf("channel send operations are not allowed in gormproc (call chain: %s)", formatChain(ctx.callChain))
	case *ast.UnaryExpr:
		if node.Op == token.ARROW {
			return fmt.Errorf("channel receive operations are not allowed in gormproc (call chain: %s)", formatChain(ctx.callChain))
		}
	case *ast.DeferStmt:
		if !isTypedRowsCloseDefer(ctx.fn.Info, node) {
			return fmt.Errorf("defer statements are not supported in gormproc (call chain: %s)", formatChain(ctx.callChain))
		}
	case *ast.SelectStmt:
		return fmt.Errorf("select statements are not supported in gormproc (call chain: %s)", formatChain(ctx.callChain))
	case *ast.RangeStmt:
		return fmt.Errorf("range loops cannot be transpiled to SQL; use indexed for loops (call chain: %s)", formatChain(ctx.callChain))
	case *ast.FuncLit:
		if !allowedFuncLits[node] {
			return fmt.Errorf("closures / anonymous functions cannot be transpiled to SQL (call chain: %s)", formatChain(ctx.callChain))
		}
	case *ast.CompositeLit:
		if allowedCompLits[node] {
			return nil
		}
		if tv, ok := ctx.fn.Info.Types[node]; ok && tv.Type != nil {
			switch tv.Type.Underlying().(type) {
			case *types.Slice, *types.Map:
				return fmt.Errorf("slice/map literals (%s) cannot be transpiled to SQL (call chain: %s)", tv.Type.String(), formatChain(ctx.callChain))
			}
		}
	}
	return nil
}

func isTypedRowsCloseDefer(info *types.Info, ds *ast.DeferStmt) bool {
	if ds.Call == nil || len(ds.Call.Args) != 0 {
		return false
	}
	sel, ok := ds.Call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Close" {
		return false
	}
	tv, ok := info.Types[sel.X]
	return ok && tv.Type != nil && isSQLRowsType(tv.Type)
}

func extractTransactionBody(expr ast.Expr) *ast.BlockStmt {
	call, ok := expr.(*ast.CallExpr)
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

// scanInterfaceAndHelperDecls detects conditional/polymorphic interface assignments (inline factory pattern)
// and records concrete types for static helper struct / interface bindings.
func (e *inlineEngine) scanInterfaceAndHelperDecls(ctx *expandCtx, block *ast.BlockStmt, branchDepth int) error {
	if block == nil {
		return nil
	}
	assignedIfaces := make(map[types.Object]bool)

	for _, st := range block.List {
		// Also check err := s.db.Transaction(...) assignments
		if assign, ok := st.(*ast.AssignStmt); ok && len(assign.Rhs) == 1 {
			if txBody := extractTransactionBody(assign.Rhs[0]); txBody != nil {
				if err := e.scanStmtDecls(ctx, txBody, branchDepth, assignedIfaces); err != nil {
					return err
				}
				continue
			}
		}
		if err := e.scanStmtDecls(ctx, st, branchDepth, assignedIfaces); err != nil {
			return err
		}
	}
	return nil
}

func (e *inlineEngine) scanStmtDecls(ctx *expandCtx, stmt ast.Stmt, depth int, assignedIfaces map[types.Object]bool) error {
	if stmt == nil {
		return nil
	}
	switch s := stmt.(type) {
	case *ast.BlockStmt:
		return e.scanStmtList(ctx, s.List, depth, assignedIfaces)
	case *ast.DeclStmt:
		if gen, ok := s.Decl.(*ast.GenDecl); ok && gen.Tok == token.VAR {
			return e.scanVarDeclSpecs(ctx, gen, depth, assignedIfaces)
		}
	case *ast.AssignStmt:
		return e.scanAssignStmtDecls(ctx, s, depth, assignedIfaces)
	case *ast.IfStmt:
		return e.scanIfStmtDecls(ctx, s, depth, assignedIfaces)
	case *ast.SwitchStmt:
		return e.scanStmtDecls(ctx, s.Body, depth+1, assignedIfaces)
	case *ast.CaseClause:
		return e.scanStmtList(ctx, s.Body, depth+1, assignedIfaces)
	case *ast.ForStmt:
		return e.scanStmtDecls(ctx, s.Body, depth+1, assignedIfaces)
	case *ast.ExprStmt:
		if txBody := extractTransactionBody(s.X); txBody != nil {
			return e.scanStmtDecls(ctx, txBody, depth, assignedIfaces)
		}
	case *ast.ReturnStmt:
		for _, r := range s.Results {
			if txBody := extractTransactionBody(r); txBody != nil {
				if err := e.scanStmtDecls(ctx, txBody, depth, assignedIfaces); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (e *inlineEngine) scanStmtList(ctx *expandCtx, list []ast.Stmt, depth int, assignedIfaces map[types.Object]bool) error {
	for _, sub := range list {
		if err := e.scanStmtDecls(ctx, sub, depth, assignedIfaces); err != nil {
			return err
		}
	}
	return nil
}

func (e *inlineEngine) scanIfStmtDecls(ctx *expandCtx, s *ast.IfStmt, depth int, assignedIfaces map[types.Object]bool) error {
	if s.Init != nil {
		if err := e.scanStmtDecls(ctx, s.Init, depth+1, assignedIfaces); err != nil {
			return err
		}
	}
	if err := e.scanStmtDecls(ctx, s.Body, depth+1, assignedIfaces); err != nil {
		return err
	}
	if s.Else != nil {
		return e.scanStmtDecls(ctx, s.Else, depth+1, assignedIfaces)
	}
	return nil
}

func (e *inlineEngine) scanVarDeclSpecs(ctx *expandCtx, gen *ast.GenDecl, depth int, assignedIfaces map[types.Object]bool) error {
	for _, spec := range gen.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for i, name := range vs.Names {
			obj := ctx.fn.Info.Defs[name]
			if obj == nil {
				continue
			}
			var rhs ast.Expr
			if i < len(vs.Values) {
				rhs = vs.Values[i]
			}
			if isNonErrorInterface(obj.Type()) && rhs != nil {
				if err := e.bindInterfaceDecl(ctx, obj, name.Name, rhs, depth, assignedIfaces); err != nil {
					return err
				}
			} else if isHelperOrServiceStruct(obj.Type()) {
				if err := e.bindHelperStructDecl(ctx, obj, rhs); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (e *inlineEngine) bindInterfaceDecl(ctx *expandCtx, obj types.Object, name string, rhs ast.Expr, depth int, assignedIfaces map[types.Object]bool) error {
	if depth > 0 {
		return fmt.Errorf("factory/strategy pattern detected on interface variable '%s' (call chain: %s): conditional runtime selection of interface implementations cannot be transpiled to SQL", name, formatChain(ctx.callChain))
	}
	assignedIfaces[obj] = true
	si, err := e.extractStructValInfo(ctx, rhs)
	if err != nil {
		return err
	}
	if si != nil && si.concreteType != nil {
		ctx.concreteTypes[obj] = si.concreteType
		ctx.varStructInfo[obj] = si
	}
	return nil
}

func (e *inlineEngine) bindHelperStructDecl(ctx *expandCtx, obj types.Object, rhs ast.Expr) error {
	ctx.concreteTypes[obj] = obj.Type()
	if rhs == nil {
		return nil
	}
	si, err := e.extractStructValInfo(ctx, rhs)
	if err != nil {
		return err
	}
	if si != nil {
		if si.concreteType == nil {
			si.concreteType = obj.Type()
		}
		ctx.varStructInfo[obj] = si
	}
	return nil
}

func (e *inlineEngine) scanAssignStmtDecls(ctx *expandCtx, s *ast.AssignStmt, depth int, assignedIfaces map[types.Object]bool) error {
	for i, lhs := range s.Lhs {
		id, ok := lhs.(*ast.Ident)
		if !ok || id.Name == "_" {
			continue
		}
		obj := lookupIdentObj(ctx.fn.Info, id)
		if obj == nil {
			continue
		}
		rhs := assignRHSAt(s.Rhs, i)
		if isNonErrorInterface(obj.Type()) {
			if err := e.bindInterfaceAssign(ctx, obj, id.Name, rhs, depth, assignedIfaces); err != nil {
				return err
			}
		} else if isHelperOrServiceStruct(obj.Type()) && rhs != nil {
			if err := e.bindHelperStructAssign(ctx, obj, rhs); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *inlineEngine) bindInterfaceAssign(ctx *expandCtx, obj types.Object, name string, rhs ast.Expr, depth int, assignedIfaces map[types.Object]bool) error {
	if depth > 0 || assignedIfaces[obj] {
		return fmt.Errorf("factory/strategy pattern detected on interface variable '%s' (call chain: %s): dynamic or conditional selection of interface implementations cannot be transpiled to SQL", name, formatChain(ctx.callChain))
	}
	assignedIfaces[obj] = true
	if rhs == nil {
		return nil
	}
	si, err := e.extractStructValInfo(ctx, rhs)
	if err != nil {
		return err
	}
	if si == nil || si.concreteType == nil {
		return fmt.Errorf("factory/strategy pattern detected on interface variable '%s' (call chain: %s): cannot statically resolve concrete implementation", name, formatChain(ctx.callChain))
	}
	ctx.concreteTypes[obj] = si.concreteType
	ctx.varStructInfo[obj] = si
	return nil
}

func (e *inlineEngine) bindHelperStructAssign(ctx *expandCtx, obj types.Object, rhs ast.Expr) error {
	si, err := e.extractStructValInfo(ctx, rhs)
	if err != nil {
		return err
	}
	if si != nil && si.concreteType != nil {
		ctx.concreteTypes[obj] = si.concreteType
		ctx.varStructInfo[obj] = si
		return nil
	}
	ctx.concreteTypes[obj] = obj.Type()
	if si != nil {
		si.concreteType = obj.Type()
		ctx.varStructInfo[obj] = si
	}
	return nil
}

func lookupIdentObj(info *types.Info, id *ast.Ident) types.Object {
	if obj := info.Defs[id]; obj != nil {
		return obj
	}
	return info.Uses[id]
}

func assignRHSAt(rhsList []ast.Expr, idx int) ast.Expr {
	if idx < len(rhsList) {
		return rhsList[idx]
	}
	if len(rhsList) == 1 {
		return rhsList[0]
	}
	return nil
}

func (e *inlineEngine) extractStructValInfo(ctx *expandCtx, expr ast.Expr) (*structValInfo, error) {
	if expr == nil {
		return nil, nil
	}
	switch ex := expr.(type) {
	case *ast.ParenExpr:
		return e.extractStructValInfo(ctx, ex.X)
	case *ast.UnaryExpr:
		return e.extractAddrStructInfo(ctx, ex)
	case *ast.CompositeLit:
		return e.extractCompositeLitStructInfo(ctx, ex)
	case *ast.Ident:
		return e.extractIdentStructInfo(ctx, ex), nil
	case *ast.SelectorExpr:
		return e.extractSelectorStructInfo(ctx, ex)
	case *ast.CallExpr:
		// If RHS is a function/method call, classifyCall will catch factory patterns
		if _, err := e.classifyCall(ctx, ex); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func (e *inlineEngine) extractAddrStructInfo(ctx *expandCtx, ex *ast.UnaryExpr) (*structValInfo, error) {
	if ex.Op != token.AND {
		return nil, nil
	}
	si, err := e.extractStructValInfo(ctx, ex.X)
	if err != nil || si == nil || si.concreteType == nil {
		return si, err
	}
	copied := *si
	copied.concreteType = types.NewPointer(si.concreteType)
	return &copied, nil
}

func (e *inlineEngine) extractCompositeLitStructInfo(ctx *expandCtx, ex *ast.CompositeLit) (*structValInfo, error) {
	tv, ok := ctx.fn.Info.Types[ex]
	if !ok || tv.Type == nil {
		return nil, nil
	}
	si := &structValInfo{
		concreteType: tv.Type,
		fieldExprs:   make(map[string]ast.Expr),
		fieldNested:  make(map[string]*structValInfo),
	}
	for _, elt := range ex.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		kId, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		si.fieldExprs[kId.Name] = e.rewriteExprSimple(ctx, kv.Value)
		nested, err := e.extractStructValInfo(ctx, kv.Value)
		if err != nil {
			return nil, err
		}
		if nested != nil {
			si.fieldNested[kId.Name] = nested
		}
	}
	return si, nil
}

func (e *inlineEngine) extractIdentStructInfo(ctx *expandCtx, ex *ast.Ident) *structValInfo {
	obj := ctx.fn.Info.Uses[ex]
	if obj == nil {
		return nil
	}
	if isReceiverObj(ctx.fn, obj) && ctx.recvStructInfo != nil {
		return ctx.recvStructInfo
	}
	if si, ok := ctx.varStructInfo[obj]; ok {
		return si
	}
	if ct, ok := ctx.concreteTypes[obj]; ok {
		return &structValInfo{concreteType: ct}
	}
	if !isNonErrorInterface(obj.Type()) {
		return &structValInfo{concreteType: obj.Type()}
	}
	return nil
}

func (e *inlineEngine) extractSelectorStructInfo(ctx *expandCtx, ex *ast.SelectorExpr) (*structValInfo, error) {
	baseInfo, err := e.extractStructValInfo(ctx, ex.X)
	if err != nil || baseInfo == nil {
		return nil, err
	}
	if baseInfo.fieldNested != nil {
		if nested, ok := baseInfo.fieldNested[ex.Sel.Name]; ok {
			return nested, nil
		}
	}
	if baseInfo.concreteType != nil {
		fObj, _, _ := types.LookupFieldOrMethod(baseInfo.concreteType, true, e.rootProc.Obj.Pkg(), ex.Sel.Name)
		if fVar, ok := fObj.(*types.Var); ok && !isNonErrorInterface(fVar.Type()) {
			return &structValInfo{concreteType: fVar.Type()}, nil
		}
	}
	return nil, nil
}

func isReceiverObj(fn *FuncInfo, obj types.Object) bool {
	if fn.Decl.Recv == nil || len(fn.Decl.Recv.List) == 0 || len(fn.Decl.Recv.List[0].Names) == 0 {
		return false
	}
	return fn.Info.Defs[fn.Decl.Recv.List[0].Names[0]] == obj
}

func (e *inlineEngine) resolveExprConcreteType(ctx *expandCtx, expr ast.Expr) types.Type {
	if expr == nil {
		return nil
	}
	if si, err := e.extractStructValInfo(ctx, expr); err == nil && si != nil && si.concreteType != nil {
		return si.concreteType
	}
	switch ex := expr.(type) {
	case *ast.ParenExpr:
		return e.resolveExprConcreteType(ctx, ex.X)
	case *ast.UnaryExpr:
		if ex.Op == token.AND {
			if inner := e.resolveExprConcreteType(ctx, ex.X); inner != nil {
				return types.NewPointer(inner)
			}
		}
	case *ast.CompositeLit:
		if tv, ok := ctx.fn.Info.Types[ex]; ok && tv.Type != nil {
			return tv.Type
		}
	case *ast.Ident:
		return resolveIdentConcreteType(ctx, ex)
	case *ast.SelectorExpr:
		return e.resolveSelectorConcreteType(ctx, ex)
	}
	return nil
}

func resolveIdentConcreteType(ctx *expandCtx, ex *ast.Ident) types.Type {
	obj := ctx.fn.Info.Uses[ex]
	if obj == nil {
		return nil
	}
	if isReceiverObj(ctx.fn, obj) && ctx.concreteRecv != nil {
		return ctx.concreteRecv
	}
	if ct, ok := ctx.concreteTypes[obj]; ok {
		return ct
	}
	if !isNonErrorInterface(obj.Type()) {
		return obj.Type()
	}
	return nil
}

func (e *inlineEngine) resolveSelectorConcreteType(ctx *expandCtx, ex *ast.SelectorExpr) types.Type {
	if baseType := e.resolveExprConcreteType(ctx, ex.X); baseType != nil {
		fObj, _, _ := types.LookupFieldOrMethod(baseType, true, e.rootProc.Obj.Pkg(), ex.Sel.Name)
		if fVar, ok := fObj.(*types.Var); ok && !isNonErrorInterface(fVar.Type()) {
			return fVar.Type()
		}
	}
	if sel, ok := ctx.fn.Info.Selections[ex]; ok && !isNonErrorInterface(sel.Type()) {
		return sel.Type()
	}
	return nil
}

func (e *inlineEngine) findInterfaceImplementations(ifaceType types.Type) []*types.Named {
	iface, ok := ifaceType.Underlying().(*types.Interface)
	if !ok {
		return nil
	}
	var matches []*types.Named
	for _, named := range e.prog.NamedTypes {
		if _, isIface := named.Underlying().(*types.Interface); isIface {
			continue
		}
		if types.Implements(named, iface) || types.Implements(types.NewPointer(named), iface) {
			matches = append(matches, named)
		}
	}
	return matches
}
