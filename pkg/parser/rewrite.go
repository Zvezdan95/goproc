package parser

import (
	"go/ast"
	"go/token"
	"go/types"
)

type mathSQLSpec struct {
	sqlName string
	argLen  int
}

var mathSQLFuncs = map[string]mathSQLSpec{
	"Abs":   {sqlName: "ABS", argLen: 1},
	"Floor": {sqlName: "FLOOR", argLen: 1},
	"Ceil":  {sqlName: "CEIL", argLen: 1},
	"Round": {sqlName: "ROUND", argLen: 1},
	"Pow":   {sqlName: "POW", argLen: 2},
}

var gormModelMetaMethods = map[string]bool{
	"Model":           true,
	"Create":          true,
	"CreateInBatches": true,
	"Save":            true,
	"Delete":          true,
}

func (e *inlineEngine) rewriteCallArgs(ctx *expandCtx, call *ast.CallExpr) (*ast.CallExpr, []ast.Stmt, error) {
	newFun, liftStmts, err := e.rewriteCallFun(ctx, call.Fun)
	if err != nil {
		return nil, nil, err
	}
	newArgs, argLifts, err := e.rewriteExprList(ctx, call.Args)
	if err != nil {
		return nil, nil, err
	}
	liftStmts = append(liftStmts, argLifts...)

	rewCall := &ast.CallExpr{Fun: newFun, Args: newArgs}
	e.recordCallMetadata(ctx, call, rewCall)
	return rewCall, liftStmts, nil
}

func (e *inlineEngine) rewriteCallFun(ctx *expandCtx, fun ast.Expr) (ast.Expr, []ast.Stmt, error) {
	sel, ok := fun.(*ast.SelectorExpr)
	if !ok {
		return e.rewriteExprSimple(ctx, fun), nil, nil
	}
	if _, innerIsCall := sel.X.(*ast.CallExpr); !innerIsCall {
		return e.rewriteExprSimple(ctx, fun), nil, nil
	}
	rewX, liftX, err := e.rewriteAndLiftExpr(ctx, sel.X)
	if err != nil {
		return nil, nil, err
	}
	return &ast.SelectorExpr{X: rewX, Sel: &ast.Ident{Name: sel.Sel.Name}}, liftX, nil
}

func (e *inlineEngine) recordCallMetadata(ctx *expandCtx, origCall, rewCall *ast.CallExpr) {
	if sel, ok := origCall.Fun.(*ast.SelectorExpr); ok && gormModelMetaMethods[sel.Sel.Name] && len(origCall.Args) >= 1 {
		if tbl := e.resolveModelArgTableName(ctx, origCall.Args[0]); tbl != "" && e.modelTableNames != nil {
			e.modelTableNames[rewCall] = tbl
		}
		if ctx != nil && ctx.fn != nil && ctx.fn.Info != nil && e.modelTypes != nil {
			if tv, ok := ctx.fn.Info.Types[origCall.Args[0]]; ok && tv.Type != nil {
				e.modelTypes[rewCall] = tv.Type
			}
		}
	}
	idxExpr, ok := origCall.Fun.(*ast.IndexExpr)
	if !ok || ctx == nil || ctx.fn == nil || ctx.fn.Info == nil || e.genericCallTypes == nil {
		return
	}
	sel, ok := idxExpr.X.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "G" {
		return
	}
	if inst, ok := ctx.fn.Info.Instances[sel.Sel]; ok && inst.TypeArgs != nil && inst.TypeArgs.Len() > 0 {
		e.genericCallTypes[rewCall] = inst.TypeArgs.At(0)
	} else if tv, ok := ctx.fn.Info.Types[idxExpr.Index]; ok && tv.Type != nil {
		e.genericCallTypes[rewCall] = tv.Type
	}
}

func (e *inlineEngine) rewriteAndLiftExpr(ctx *expandCtx, expr ast.Expr) (ast.Expr, []ast.Stmt, error) {
	if expr == nil {
		return nil, nil, nil
	}
	switch ex := expr.(type) {
	case *ast.BasicLit:
		return &ast.BasicLit{Kind: ex.Kind, Value: ex.Value}, nil, nil
	case *ast.Ident:
		return e.rewriteIdent(ctx, ex), nil, nil
	case *ast.ParenExpr:
		inner, lift, err := e.rewriteAndLiftExpr(ctx, ex.X)
		if err != nil {
			return nil, nil, err
		}
		return &ast.ParenExpr{X: inner}, lift, nil
	case *ast.StarExpr:
		return e.rewriteStarExpr(ctx, ex)
	case *ast.UnaryExpr:
		return e.rewriteUnaryExpr(ctx, ex)
	case *ast.BinaryExpr:
		return e.rewriteBinaryExpr(ctx, ex)
	case *ast.SelectorExpr:
		return e.rewriteSelectorExpr(ctx, ex)
	case *ast.FuncLit:
		return e.rewriteFuncLit(ctx, ex)
	case *ast.CompositeLit:
		return e.rewriteCompositeLit(ctx, ex)
	case *ast.CallExpr:
		return e.rewriteCallExpr(ctx, ex)
	default:
		return cloneExprBasic(expr), nil, nil
	}
}

func (e *inlineEngine) rewriteStarExpr(ctx *expandCtx, ex *ast.StarExpr) (ast.Expr, []ast.Stmt, error) {
	if id, ok := ex.X.(*ast.Ident); ok {
		if obj := ctx.fn.Info.Uses[id]; obj != nil {
			if derefTarget, ok := ctx.derefSub[obj]; ok {
				return cloneExprBasic(derefTarget), nil, nil
			}
		}
	}
	inner, lift, err := e.rewriteAndLiftExpr(ctx, ex.X)
	if err != nil {
		return nil, nil, err
	}
	return &ast.StarExpr{X: inner}, lift, nil
}

func (e *inlineEngine) rewriteUnaryExpr(ctx *expandCtx, ex *ast.UnaryExpr) (ast.Expr, []ast.Stmt, error) {
	if ex.Op == token.AND {
		if star, ok := ex.X.(*ast.StarExpr); ok {
			return e.rewriteAndLiftExpr(ctx, star.X)
		}
	}
	inner, lift, err := e.rewriteAndLiftExpr(ctx, ex.X)
	if err != nil {
		return nil, nil, err
	}
	return &ast.UnaryExpr{Op: ex.Op, X: inner}, lift, nil
}

func (e *inlineEngine) rewriteBinaryExpr(ctx *expandCtx, ex *ast.BinaryExpr) (ast.Expr, []ast.Stmt, error) {
	left, liftL, err := e.rewriteAndLiftExpr(ctx, ex.X)
	if err != nil {
		return nil, nil, err
	}
	right, liftR, err := e.rewriteAndLiftExpr(ctx, ex.Y)
	if err != nil {
		return nil, nil, err
	}
	return &ast.BinaryExpr{X: left, Op: ex.Op, Y: right}, append(liftL, liftR...), nil
}

func (e *inlineEngine) rewriteSelectorExpr(ctx *expandCtx, ex *ast.SelectorExpr) (ast.Expr, []ast.Stmt, error) {
	// Check if X is callee's receiver or a helper struct with a bound field expression
	if si, err := e.extractStructValInfo(ctx, ex.X); err == nil && si != nil && si.fieldExprs != nil {
		if bound, ok := si.fieldExprs[ex.Sel.Name]; ok {
			return cloneExprBasic(bound), nil, nil
		}
	}
	// Check if selector resolves to a package-level Go const (e.g. pkg.ConstVal)
	if obj, ok := ctx.fn.Info.Uses[ex.Sel].(*types.Const); ok {
		if constName := e.registerConst(ctx, obj); constName != "" {
			return &ast.Ident{Name: constName}, nil, nil
		}
		if lit := constToASTExpr(obj); lit != nil {
			return lit, nil, nil
		}
	}
	innerX, liftX, err := e.rewriteAndLiftExpr(ctx, ex.X)
	if err != nil {
		return nil, nil, err
	}
	return &ast.SelectorExpr{X: innerX, Sel: &ast.Ident{Name: ex.Sel.Name}}, liftX, nil
}

func (e *inlineEngine) rewriteFuncLit(ctx *expandCtx, ex *ast.FuncLit) (ast.Expr, []ast.Stmt, error) {
	if ex.Body == nil {
		return ex, nil, nil
	}
	var newBodyStmts []ast.Stmt
	for _, st := range ex.Body.List {
		expStmts, _, err := e.expandStmt(ctx, st, true, false)
		if err != nil {
			return nil, nil, err
		}
		newBodyStmts = append(newBodyStmts, expStmts...)
	}
	newLit := *ex
	newLit.Body = &ast.BlockStmt{List: newBodyStmts}
	return &newLit, nil, nil
}

func (e *inlineEngine) rewriteCompositeLit(ctx *expandCtx, ex *ast.CompositeLit) (ast.Expr, []ast.Stmt, error) {
	var liftAll []ast.Stmt
	var newElts []ast.Expr
	for _, elt := range ex.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			val, liftV, err := e.rewriteAndLiftExpr(ctx, kv.Value)
			if err != nil {
				return nil, nil, err
			}
			liftAll = append(liftAll, liftV...)
			newElts = append(newElts, &ast.KeyValueExpr{Key: cloneExprBasic(kv.Key), Value: val})
			continue
		}
		val, liftV, err := e.rewriteAndLiftExpr(ctx, elt)
		if err != nil {
			return nil, nil, err
		}
		liftAll = append(liftAll, liftV...)
		newElts = append(newElts, val)
	}
	return &ast.CompositeLit{Type: cloneExprBasic(ex.Type), Elts: newElts}, liftAll, nil
}

func (e *inlineEngine) rewriteCallExpr(ctx *expandCtx, ex *ast.CallExpr) (ast.Expr, []ast.Stmt, error) {
	cc, err := e.classifyCall(ctx, ex)
	if err != nil {
		return nil, nil, err
	}
	if cc.kind == callKindInline {
		return e.liftInlinedCallExpr(ctx, ex, cc)
	}
	if sqlCall, lift, matched, err := e.tryNormalizeMathCall(ctx, ex); matched || err != nil {
		return sqlCall, lift, err
	}
	rewCall, lift, err := e.rewriteCallArgs(ctx, ex)
	if err != nil {
		return nil, nil, err
	}
	if cc.kind == callKindSubProc {
		e.recordExternalCall(rewCall, cc)
	}
	return rewCall, lift, nil
}

func (e *inlineEngine) liftInlinedCallExpr(ctx *expandCtx, ex *ast.CallExpr, cc *classifiedCall) (ast.Expr, []ast.Stmt, error) {
	sig := cc.target.Obj.Type().(*types.Signature)
	var retType types.Type
	if sig.Results() != nil && sig.Results().Len() > 0 {
		retType = sig.Results().At(0).Type()
	}
	tmpVar := e.nextPrefix() + "expr"
	decl := makeVarDeclStmt(tmpVar, typeToASTExpr(retType), nil)
	inlined, err := e.inlineCall(ctx, ex, cc, []ast.Expr{&ast.Ident{Name: tmpVar}})
	if err != nil {
		return nil, nil, err
	}
	return &ast.Ident{Name: tmpVar}, append([]ast.Stmt{decl}, inlined...), nil
}

func (e *inlineEngine) tryNormalizeMathCall(ctx *expandCtx, ex *ast.CallExpr) (ast.Expr, []ast.Stmt, bool, error) {
	sel, ok := ex.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil, nil, false, nil
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok || id.Name != "math" {
		return nil, nil, false, nil
	}
	spec, ok := mathSQLFuncs[sel.Sel.Name]
	if !ok || len(ex.Args) != spec.argLen {
		return nil, nil, false, nil
	}
	newArgs, liftAll, err := e.rewriteExprList(ctx, ex.Args)
	if err != nil {
		return nil, nil, true, err
	}
	return &ast.CallExpr{Fun: &ast.Ident{Name: spec.sqlName}, Args: newArgs}, liftAll, true, nil
}

func (e *inlineEngine) rewriteIdent(ctx *expandCtx, id *ast.Ident) ast.Expr {
	if id == nil {
		return nil
	}
	obj := lookupIdentObj(ctx.fn.Info, id)
	if obj == nil {
		return &ast.Ident{Name: id.Name}
	}
	if sub, ok := ctx.paramSub[obj]; ok {
		return cloneExprBasic(sub)
	}
	if c, ok := obj.(*types.Const); ok {
		if constName := e.registerConst(ctx, c); constName != "" {
			return &ast.Ident{Name: constName}
		}
		if id.Name != "true" && id.Name != "false" {
			if lit := constToASTExpr(c); lit != nil {
				return lit
			}
		}
	}
	if ren, ok := ctx.localRename[obj]; ok {
		return &ast.Ident{Name: ren}
	}
	return &ast.Ident{Name: id.Name}
}

func (e *inlineEngine) rewriteExprSimple(ctx *expandCtx, expr ast.Expr) ast.Expr {
	if expr == nil {
		return nil
	}
	switch ex := expr.(type) {
	case *ast.Ident:
		return e.rewriteIdent(ctx, ex)
	case *ast.SelectorExpr:
		return &ast.SelectorExpr{
			X:   e.rewriteExprSimple(ctx, ex.X),
			Sel: &ast.Ident{Name: ex.Sel.Name},
		}
	case *ast.IndexExpr:
		return &ast.IndexExpr{
			X:     e.rewriteExprSimple(ctx, ex.X),
			Index: cloneExprBasic(ex.Index),
		}
	case *ast.IndexListExpr:
		return &ast.IndexListExpr{
			X:       e.rewriteExprSimple(ctx, ex.X),
			Indices: cloneExprSlice(ex.Indices),
		}
	default:
		return cloneExprBasic(expr)
	}
}
