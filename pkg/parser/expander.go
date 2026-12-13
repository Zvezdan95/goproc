package parser

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
)

func (e *inlineEngine) expandStmtListWithBounds(ctx *expandCtx, stmts []ast.Stmt, startPos, endPos token.Pos, isRoot bool, allowTail bool) ([]ast.Stmt, error) {
	var out []ast.Stmt
	file, fset := ctxFileAndFset(ctx)
	prevEnd := startPos
	prevIsDecl := false

	for i := 0; i < len(stmts); i++ {
		stmt := stmts[i]
		if prevEnd.IsValid() && stmt.Pos().IsValid() {
			out = append(out, collectCommentsBetween(fset, file, prevEnd, stmt.Pos(), prevIsDecl)...)
		}

		expanded, inlinedErrAssign, err := e.expandStmt(ctx, stmt, isRoot, allowTail && i == len(stmts)-1)
		if err != nil {
			return nil, err
		}

		// Elide redundant `if err != nil { return ..., err }` immediately following an inlined helper error assignment.
		if inlinedErrAssign && i+1 < len(stmts) {
			if nextIf, ok := stmts[i+1].(*ast.IfStmt); ok && nextIf.Init == nil && isBoilerplateErrIf(nextIf) {
				i++
				stmt = stmts[i]
			}
		}

		prevEnd = stmt.End()
		_, prevIsDecl = stmt.(*ast.DeclStmt)
		out = append(out, expanded...)

		if ctx.useRetDone && !isRoot && i < len(stmts)-1 && stmtMaySetRetDone(expanded, ctx.retDoneIdent) {
			return e.wrapRemainingWithRetDone(ctx, out, stmts[i+1:], prevEnd, endPos, allowTail)
		}
	}

	if prevEnd.IsValid() && endPos.IsValid() {
		out = append(out, collectCommentsBetween(fset, file, prevEnd, endPos, prevIsDecl)...)
	}
	return out, nil
}

func (e *inlineEngine) wrapRemainingWithRetDone(
	ctx *expandCtx,
	out []ast.Stmt,
	rest []ast.Stmt,
	prevEnd, endPos token.Pos,
	allowTail bool,
) ([]ast.Stmt, error) {
	restExpanded, err := e.expandStmtListWithBounds(ctx, rest, prevEnd, endPos, false, allowTail)
	if err != nil {
		return nil, err
	}
	if len(restExpanded) > 0 {
		out = append(out, &ast.IfStmt{
			Cond: &ast.UnaryExpr{
				Op: token.NOT,
				X:  &ast.Ident{Name: ctx.retDoneIdent},
			},
			Body: &ast.BlockStmt{List: restExpanded},
		})
	}
	return out, nil
}

func ctxFileAndFset(ctx *expandCtx) (*ast.File, *token.FileSet) {
	if ctx == nil || ctx.fn == nil {
		return nil, nil
	}
	return ctx.fn.File, ctx.fn.Fset
}

func (e *inlineEngine) expandStmt(ctx *expandCtx, stmt ast.Stmt, isRoot bool, isTail bool) ([]ast.Stmt, bool, error) {
	if stmt == nil {
		return nil, false, nil
	}
	switch s := stmt.(type) {
	case *ast.BlockStmt:
		return e.expandBlockStmt(ctx, s, isRoot, isTail)
	case *ast.DeclStmt:
		return e.expandDeclStmt(ctx, s)
	case *ast.ExprStmt:
		return e.expandExprStmt(ctx, s, isRoot)
	case *ast.AssignStmt:
		return e.expandAssignStmt(ctx, s, isRoot)
	case *ast.IncDecStmt:
		return e.expandIncDecStmt(ctx, s)
	case *ast.IfStmt:
		return e.expandIfStmt(ctx, s, isRoot, isTail)
	case *ast.ForStmt:
		return e.expandForStmt(ctx, s, isRoot)
	case *ast.SwitchStmt:
		return e.expandSwitchStmt(ctx, s, isRoot)
	case *ast.BranchStmt:
		return []ast.Stmt{&ast.BranchStmt{Tok: s.Tok, Label: s.Label}}, false, nil
	case *ast.DeferStmt:
		return e.expandDeferStmt(ctx, s)
	case *ast.ReturnStmt:
		return e.expandReturnStmt(ctx, s, isRoot, isTail)
	default:
		return []ast.Stmt{stmt}, false, nil
	}
}

func (e *inlineEngine) expandBlockStmt(ctx *expandCtx, s *ast.BlockStmt, isRoot bool, isTail bool) ([]ast.Stmt, bool, error) {
	list, err := e.expandStmtListWithBounds(ctx, s.List, s.Lbrace, s.Rbrace, isRoot, isTail)
	if err != nil {
		return nil, false, err
	}
	return []ast.Stmt{&ast.BlockStmt{List: list}}, false, nil
}

func (e *inlineEngine) expandDeclStmt(ctx *expandCtx, s *ast.DeclStmt) ([]ast.Stmt, bool, error) {
	gen, ok := s.Decl.(*ast.GenDecl)
	if !ok || gen.Tok != token.VAR {
		return nil, false, nil
	}
	var result []ast.Stmt
	for _, spec := range gen.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		stmts, err := e.expandValueSpec(ctx, gen, vs)
		if err != nil {
			return nil, false, err
		}
		result = append(result, stmts...)
	}
	return result, false, nil
}

func (e *inlineEngine) expandValueSpec(ctx *expandCtx, gen *ast.GenDecl, vs *ast.ValueSpec) ([]ast.Stmt, error) {
	var result []ast.Stmt
	for idx, name := range vs.Names {
		obj := ctx.fn.Info.Defs[name]
		if obj != nil && isElidableVarType(obj.Type()) {
			continue
		}
		targetName := name.Name
		if obj != nil {
			if ren, ok := ctx.localRename[obj]; ok {
				targetName = ren
			}
			if e.inlinedVarTypes != nil {
				e.inlinedVarTypes[targetName] = obj.Type()
			}
		}
		typExpr := resolveVarDeclTypeExpr(name, vs, obj)

		var valExpr ast.Expr
		if idx < len(vs.Values) {
			liftedVal, liftStmts, err := e.rewriteAndLiftExpr(ctx, vs.Values[idx])
			if err != nil {
				return nil, err
			}
			result = append(result, liftStmts...)
			valExpr = liftedVal
		}
		declStmt := makeVarDeclStmt(targetName, typExpr, valExpr)
		attachDeclComments(declStmt, vs, gen)
		result = append(result, declStmt)
	}
	return result, nil
}

func isElidableVarType(t types.Type) bool {
	return isNonErrorInterface(t) || isHelperOrServiceStruct(t) || isContextType(t)
}

func resolveVarDeclTypeExpr(name *ast.Ident, vs *ast.ValueSpec, obj types.Object) ast.Expr {
	var typExpr ast.Expr
	if obj != nil && name.Name != "res" {
		_, isSt := unwrapStructType(obj.Type())
		_, isSl := obj.Type().Underlying().(*types.Slice)
		_, isMap := obj.Type().Underlying().(*types.Map)
		if vs.Type != nil || (!isSt && !isSl && !isMap && !isGormDBType(obj.Type()) && !isGormGenericAPIType(obj.Type()) && !isSQLRowsType(obj.Type())) {
			typExpr = typeToASTExpr(obj.Type())
		}
	}
	if vs.Type == nil {
		return typExpr
	}
	// Preserve gormproc.JSON / gormproc.Decimal / *gormproc.Decimal / *gormproc.JSON / struct / slice types on original declarations
	switch vt := vs.Type.(type) {
	case *ast.SelectorExpr:
		return &ast.SelectorExpr{X: cloneExprBasic(vt.X), Sel: &ast.Ident{Name: vt.Sel.Name}}
	case *ast.StarExpr:
		if sel, ok := vt.X.(*ast.SelectorExpr); ok {
			return &ast.StarExpr{
				X: &ast.SelectorExpr{X: cloneExprBasic(sel.X), Sel: &ast.Ident{Name: sel.Sel.Name}},
			}
		}
		if obj != nil {
			if _, isSt := unwrapStructType(obj.Type()); isSt {
				return cloneExprBasic(vs.Type)
			}
		}
	default:
		if name.Name == "res" {
			return cloneExprBasic(vs.Type)
		}
		if obj != nil {
			if _, isSt := unwrapStructType(obj.Type()); isSt {
				return cloneExprBasic(vs.Type)
			}
			if _, isSl := obj.Type().Underlying().(*types.Slice); isSl {
				return cloneExprBasic(vs.Type)
			}
		}
	}
	return typExpr
}

func attachDeclComments(declStmt ast.Stmt, vs *ast.ValueSpec, gen *ast.GenDecl) {
	ds, ok := declStmt.(*ast.DeclStmt)
	if !ok {
		return
	}
	declGen, ok := ds.Decl.(*ast.GenDecl)
	if !ok || len(declGen.Specs) != 1 {
		return
	}
	if declVS, ok := declGen.Specs[0].(*ast.ValueSpec); ok {
		declVS.Comment = vs.Comment
		declVS.Doc = vs.Doc
	}
	if len(gen.Specs) == 1 {
		declGen.Doc = gen.Doc
	}
}

func (e *inlineEngine) expandExprStmt(ctx *expandCtx, s *ast.ExprStmt, isRoot bool) ([]ast.Stmt, bool, error) {
	if call, ok := s.X.(*ast.CallExpr); ok {
		cc, err := e.classifyCall(ctx, call)
		if err != nil {
			return nil, false, err
		}
		switch cc.kind {
		case callKindTxBlock:
			return e.expandTxCall(ctx, call, isRoot)
		case callKindInline:
			inlined, err := e.inlineCall(ctx, call, cc, nil)
			return inlined, false, err
		case callKindSubProc:
			rewrittenCall, liftStmts, err := e.rewriteCallArgs(ctx, call)
			if err != nil {
				return nil, false, err
			}
			e.recordExternalCall(rewrittenCall, cc)
			return append(liftStmts, &ast.ExprStmt{X: rewrittenCall}), false, nil
		}
	}
	rewritten, liftStmts, err := e.rewriteAndLiftExpr(ctx, s.X)
	if err != nil {
		return nil, false, err
	}
	return append(liftStmts, &ast.ExprStmt{X: rewritten}), false, nil
}

func (e *inlineEngine) expandAssignStmt(ctx *expandCtx, s *ast.AssignStmt, isRoot bool) ([]ast.Stmt, bool, error) {
	if isElidableHelperAssign(ctx, s) {
		return nil, false, nil
	}

	if len(s.Rhs) == 1 {
		if call, ok := s.Rhs[0].(*ast.CallExpr); ok {
			stmts, inlinedErr, handled, err := e.expandCallAssignStmt(ctx, s, call, isRoot)
			if err != nil || handled {
				return stmts, inlinedErr, err
			}
		}
	}

	return e.expandStandardAssignStmt(ctx, s, isRoot)
}

func isElidableHelperAssign(ctx *expandCtx, s *ast.AssignStmt) bool {
	if len(s.Lhs) != 1 {
		return false
	}
	id, ok := s.Lhs[0].(*ast.Ident)
	if !ok || id.Name == "_" {
		return false
	}
	obj := lookupIdentObj(ctx.fn.Info, id)
	return obj != nil && isElidableVarType(obj.Type())
}

func (e *inlineEngine) expandCallAssignStmt(ctx *expandCtx, s *ast.AssignStmt, call *ast.CallExpr, isRoot bool) ([]ast.Stmt, bool, bool, error) {
	cc, err := e.classifyCall(ctx, call)
	if err != nil {
		return nil, false, false, err
	}
	switch cc.kind {
	case callKindTxBlock:
		stmts, inlinedErr, err := e.expandTxCall(ctx, call, isRoot)
		return stmts, inlinedErr, true, err
	case callKindInline:
		stmts, hasErr, err := e.expandInlinedAssign(ctx, s, call, cc)
		return stmts, hasErr, true, err
	case callKindSubProc:
		rewCall, liftStmts, err := e.rewriteCallArgs(ctx, call)
		if err != nil {
			return nil, false, false, err
		}
		e.recordExternalCall(rewCall, cc)
		if len(s.Lhs) == 1 {
			if id, ok := s.Lhs[0].(*ast.Ident); ok && (id.Name == "err" || id.Name == "_") {
				return append(liftStmts, &ast.ExprStmt{X: rewCall}), id.Name == "err", true, nil
			}
		}
	}
	return nil, false, false, nil
}

func (e *inlineEngine) expandInlinedAssign(ctx *expandCtx, s *ast.AssignStmt, call *ast.CallExpr, cc *classifiedCall) ([]ast.Stmt, bool, error) {
	var declStmts []ast.Stmt
	var nonErrTargets []ast.Expr
	hasErrOnLhs := false

	for _, lhs := range s.Lhs {
		if id, ok := lhs.(*ast.Ident); ok {
			if id.Name == "err" {
				hasErrOnLhs = true
				continue
			}
			if id.Name == "_" {
				nonErrTargets = append(nonErrTargets, &ast.Ident{Name: "_"})
				continue
			}
			if s.Tok == token.DEFINE {
				if obj := ctx.fn.Info.Defs[id]; obj != nil {
					tName := renamedIdentName(ctx, obj, id.Name)
					declStmts = append(declStmts, makeVarDeclStmt(tName, typeToASTExpr(obj.Type()), nil))
					nonErrTargets = append(nonErrTargets, &ast.Ident{Name: tName})
					continue
				}
			}
		}
		rewLhs, _, err := e.rewriteAndLiftExpr(ctx, lhs)
		if err != nil {
			return nil, false, err
		}
		nonErrTargets = append(nonErrTargets, rewLhs)
	}

	inlined, err := e.inlineCall(ctx, call, cc, nonErrTargets)
	if err != nil {
		return nil, false, err
	}
	return append(declStmts, inlined...), hasErrOnLhs, nil
}

func (e *inlineEngine) expandStandardAssignStmt(ctx *expandCtx, s *ast.AssignStmt, isRoot bool) ([]ast.Stmt, bool, error) {
	var preStmts []ast.Stmt
	var newLhs []ast.Expr
	tok := s.Tok

	for _, lhs := range s.Lhs {
		if id, ok := lhs.(*ast.Ident); ok && s.Tok == token.DEFINE && id.Name != "_" && id.Name != "err" {
			if obj := ctx.fn.Info.Defs[id]; obj != nil {
				tName := id.Name
				if ren, ok := ctx.localRename[obj]; ok {
					tName = ren
					tok = token.ASSIGN
				}
				if e.inlinedVarTypes != nil {
					e.inlinedVarTypes[tName] = obj.Type()
				}
				if !isRoot {
					preStmts = append(preStmts, makeVarDeclStmt(tName, typeToASTExpr(obj.Type()), nil))
					tok = token.ASSIGN
				}
				newLhs = append(newLhs, &ast.Ident{Name: tName})
				continue
			}
		}
		rewLhs, liftLhs, err := e.rewriteAndLiftExpr(ctx, lhs)
		if err != nil {
			return nil, false, err
		}
		preStmts = append(preStmts, liftLhs...)
		newLhs = append(newLhs, rewLhs)
	}

	var newRhs []ast.Expr
	for _, rhs := range s.Rhs {
		rewRhs, liftRhs, err := e.rewriteAndLiftExpr(ctx, rhs)
		if err != nil {
			return nil, false, err
		}
		preStmts = append(preStmts, liftRhs...)
		newRhs = append(newRhs, rewRhs)
	}

	return append(preStmts, &ast.AssignStmt{Lhs: newLhs, Tok: tok, Rhs: newRhs}), false, nil
}

func renamedIdentName(ctx *expandCtx, obj types.Object, fallback string) string {
	if ren, ok := ctx.localRename[obj]; ok {
		return ren
	}
	return fallback
}

func (e *inlineEngine) expandIncDecStmt(ctx *expandCtx, s *ast.IncDecStmt) ([]ast.Stmt, bool, error) {
	rewX, lift, err := e.rewriteAndLiftExpr(ctx, s.X)
	if err != nil {
		return nil, false, err
	}
	return append(lift, &ast.IncDecStmt{X: rewX, Tok: s.Tok}), false, nil
}

func (e *inlineEngine) expandIfStmt(ctx *expandCtx, s *ast.IfStmt, isRoot bool, isTail bool) ([]ast.Stmt, bool, error) {
	var preStmts []ast.Stmt
	var newInit ast.Stmt

	if s.Init != nil {
		initPre, initStmt, earlyStmts, earlyDone, err := e.expandIfInit(ctx, s, isRoot, isTail)
		if err != nil {
			return nil, false, err
		}
		if earlyDone {
			return earlyStmts, false, nil
		}
		preStmts = append(preStmts, initPre...)
		newInit = initStmt
	}

	rewCond, liftCond, err := e.rewriteAndLiftExpr(ctx, s.Cond)
	if err != nil {
		return nil, false, err
	}
	preStmts = append(preStmts, liftCond...)

	newBody, err := e.expandStmtListWithBounds(ctx, s.Body.List, s.Body.Lbrace, s.Body.Rbrace, isRoot, false)
	if err != nil {
		return nil, false, err
	}

	var newElse ast.Stmt
	if s.Else != nil {
		elseExpanded, _, err := e.expandStmt(ctx, s.Else, isRoot, false)
		if err != nil {
			return nil, false, err
		}
		if len(elseExpanded) == 1 {
			newElse = elseExpanded[0]
		} else if len(elseExpanded) > 1 {
			newElse = &ast.BlockStmt{List: elseExpanded}
		}
	}

	return append(preStmts, &ast.IfStmt{
		Init: newInit,
		Cond: rewCond,
		Body: &ast.BlockStmt{List: newBody},
		Else: newElse,
	}), false, nil
}

func (e *inlineEngine) expandIfInit(ctx *expandCtx, s *ast.IfStmt, isRoot bool, isTail bool) (preStmts []ast.Stmt, newInit ast.Stmt, earlyStmts []ast.Stmt, earlyDone bool, err error) {
	if initAssign, ok := s.Init.(*ast.AssignStmt); ok && len(initAssign.Rhs) == 1 {
		if call, ok := initAssign.Rhs[0].(*ast.CallExpr); ok {
			cc, clsErr := e.classifyCall(ctx, call)
			if clsErr != nil {
				return nil, nil, nil, false, clsErr
			}
			if cc.kind == callKindInline {
				return e.expandIfInlineInit(ctx, s, initAssign, isRoot, isTail)
			}
			if cc.kind == callKindSubProc {
				rewCall, liftArgs, rewErr := e.rewriteCallArgs(ctx, call)
				if rewErr != nil {
					return nil, nil, nil, false, rewErr
				}
				e.recordExternalCall(rewCall, cc)
				subInit := &ast.AssignStmt{
					Lhs: []ast.Expr{&ast.Ident{Name: "err"}},
					Tok: token.DEFINE,
					Rhs: []ast.Expr{rewCall},
				}
				return liftArgs, subInit, nil, false, nil
			}
		}
	}

	initExpanded, _, err := e.expandStmt(ctx, s.Init, isRoot, false)
	if err != nil {
		return nil, nil, nil, false, err
	}
	pre, last := splitLeadingAndLast(initExpanded)
	return pre, last, nil, false, nil
}

func (e *inlineEngine) expandIfInlineInit(ctx *expandCtx, s *ast.IfStmt, initAssign *ast.AssignStmt, isRoot bool, isTail bool) ([]ast.Stmt, ast.Stmt, []ast.Stmt, bool, error) {
	initExpanded, _, err := e.expandStmt(ctx, initAssign, isRoot, false)
	if err != nil {
		return nil, nil, nil, false, err
	}
	if isBoilerplateErrIf(s) {
		return nil, nil, initExpanded, true, nil
	}
	if s.Else != nil {
		tmpIf := *s
		tmpIf.Else = nil
		if isBoilerplateErrIf(&tmpIf) {
			elseStmts, _, err := e.expandStmt(ctx, s.Else, isRoot, isTail)
			if err != nil {
				return nil, nil, nil, false, err
			}
			return nil, nil, append(initExpanded, elseStmts...), true, nil
		}
	}
	return initExpanded, nil, nil, false, nil
}

func splitLeadingAndLast(stmts []ast.Stmt) ([]ast.Stmt, ast.Stmt) {
	if len(stmts) == 0 {
		return nil, nil
	}
	if len(stmts) == 1 {
		return nil, stmts[0]
	}
	return stmts[:len(stmts)-1], stmts[len(stmts)-1]
}

func (e *inlineEngine) expandForStmt(ctx *expandCtx, s *ast.ForStmt, isRoot bool) ([]ast.Stmt, bool, error) {
	var preStmts []ast.Stmt
	var newInit ast.Stmt
	if s.Init != nil {
		initExp, _, err := e.expandStmt(ctx, s.Init, isRoot, false)
		if err != nil {
			return nil, false, err
		}
		pre, last := splitLeadingAndLast(initExp)
		preStmts = append(preStmts, pre...)
		newInit = last
	}

	rewCond, liftCond, err := e.rewriteAndLiftExpr(ctx, s.Cond)
	if err != nil {
		return nil, false, err
	}
	preStmts = append(preStmts, liftCond...)

	var newPost ast.Stmt
	if s.Post != nil {
		postExp, _, err := e.expandStmt(ctx, s.Post, isRoot, false)
		if err != nil {
			return nil, false, err
		}
		if len(postExp) > 0 {
			newPost = postExp[len(postExp)-1]
		}
	}

	bodyList, err := e.expandStmtListWithBounds(ctx, s.Body.List, s.Body.Lbrace, s.Body.Rbrace, isRoot, false)
	if err != nil {
		return nil, false, err
	}
	// If liftCond generated statements, also re-evaluate them at end of loop body
	for _, lc := range liftCond {
		if _, isDecl := lc.(*ast.DeclStmt); !isDecl {
			bodyList = append(bodyList, lc)
		}
	}

	return append(preStmts, &ast.ForStmt{
		Init: newInit,
		Cond: rewCond,
		Post: newPost,
		Body: &ast.BlockStmt{List: bodyList},
	}), false, nil
}

func (e *inlineEngine) expandSwitchStmt(ctx *expandCtx, s *ast.SwitchStmt, isRoot bool) ([]ast.Stmt, bool, error) {
	var preStmts []ast.Stmt
	var rewTag ast.Expr
	if s.Tag != nil {
		var liftTag []ast.Stmt
		var err error
		rewTag, liftTag, err = e.rewriteAndLiftExpr(ctx, s.Tag)
		if err != nil {
			return nil, false, err
		}
		preStmts = append(preStmts, liftTag...)
	}

	var newCases []ast.Stmt
	file, fset := ctxFileAndFset(ctx)
	prevCaseEnd := s.Body.Lbrace

	for _, c := range s.Body.List {
		cc, ok := c.(*ast.CaseClause)
		if !ok {
			continue
		}
		newCases = append(newCases, collectCommentsBetween(fset, file, prevCaseEnd, cc.Pos(), false)...)
		newList, liftCases, err := e.rewriteExprList(ctx, cc.List)
		if err != nil {
			return nil, false, err
		}
		preStmts = append(preStmts, liftCases...)

		caseBody, err := e.expandStmtListWithBounds(ctx, cc.Body, cc.Colon, cc.End(), isRoot, false)
		if err != nil {
			return nil, false, err
		}
		prevCaseEnd = cc.End()
		newCases = append(newCases, &ast.CaseClause{List: newList, Body: caseBody})
	}

	return append(preStmts, &ast.SwitchStmt{
		Tag:  rewTag,
		Body: &ast.BlockStmt{List: newCases},
	}), false, nil
}

func (e *inlineEngine) rewriteExprList(ctx *expandCtx, exprs []ast.Expr) ([]ast.Expr, []ast.Stmt, error) {
	var liftAll []ast.Stmt
	var out []ast.Expr
	for _, ex := range exprs {
		rew, lift, err := e.rewriteAndLiftExpr(ctx, ex)
		if err != nil {
			return nil, nil, err
		}
		liftAll = append(liftAll, lift...)
		out = append(out, rew)
	}
	return out, liftAll, nil
}

func (e *inlineEngine) expandDeferStmt(ctx *expandCtx, s *ast.DeferStmt) ([]ast.Stmt, bool, error) {
	if s.Call == nil {
		return nil, false, nil
	}
	rewCall, liftStmts, err := e.rewriteCallArgs(ctx, s.Call)
	if err != nil {
		return nil, false, err
	}
	return append(liftStmts, &ast.DeferStmt{Call: rewCall}), false, nil
}

func (e *inlineEngine) expandReturnStmt(ctx *expandCtx, s *ast.ReturnStmt, isRoot bool, isTail bool) ([]ast.Stmt, bool, error) {
	if len(s.Results) == 1 {
		if call, ok := s.Results[0].(*ast.CallExpr); ok {
			stmts, handled, err := e.expandReturnCall(ctx, call, isRoot, isTail)
			if err != nil || handled {
				return stmts, false, err
			}
		}
	}

	if isRoot {
		newRes, preStmts, err := e.rewriteExprList(ctx, s.Results)
		if err != nil {
			return nil, false, err
		}
		return append(preStmts, &ast.ReturnStmt{Results: newRes}), false, nil
	}

	return e.expandInlinedReturnStmt(ctx, s, isTail)
}

func (e *inlineEngine) expandReturnCall(ctx *expandCtx, call *ast.CallExpr, isRoot bool, isTail bool) ([]ast.Stmt, bool, error) {
	cc, err := e.classifyCall(ctx, call)
	if err != nil {
		return nil, false, err
	}
	if cc.kind == callKindTxBlock {
		stmts, _, err := e.expandTxCall(ctx, call, isRoot)
		return stmts, true, err
	}
	if cc.kind != callKindInline {
		return nil, false, nil
	}
	if isRoot {
		sig := ctx.fn.Obj.Type().(*types.Signature)
		if sig.Results() != nil && sig.Results().Len() == 1 && isErrorType(sig.Results().At(0).Type()) {
			inlined, err := e.inlineCall(ctx, call, cc, nil)
			if err != nil {
				return nil, false, err
			}
			return append(inlined, &ast.ReturnStmt{Results: []ast.Expr{&ast.Ident{Name: "nil"}}}), true, nil
		}
		return nil, false, nil
	}
	inlined, err := e.inlineCall(ctx, call, cc, ctx.lhsTargets)
	if err != nil {
		return nil, false, err
	}
	if ctx.useRetDone && !isTail {
		inlined = append(inlined, makeRetDoneAssign(ctx.retDoneIdent))
	}
	return inlined, true, nil
}

func (e *inlineEngine) expandInlinedReturnStmt(ctx *expandCtx, s *ast.ReturnStmt, isTail bool) ([]ast.Stmt, bool, error) {
	if errRet, handled, err := e.expandInlinedErrorReturn(ctx, s); handled || err != nil {
		return errRet, false, err
	}

	var retStmts []ast.Stmt
	valResults, errResultExpr := splitTrailingErrorResult(ctx, s.Results)

	for idx, vr := range valResults {
		rewVr, liftVr, err := e.rewriteAndLiftExpr(ctx, vr)
		if err != nil {
			return nil, false, err
		}
		retStmts = append(retStmts, liftVr...)
		if idx < len(ctx.lhsTargets) {
			target := ctx.lhsTargets[idx]
			if tId, ok := target.(*ast.Ident); ok && tId.Name == "_" {
				continue
			}
			retStmts = append(retStmts, &ast.AssignStmt{
				Lhs: []ast.Expr{target},
				Tok: token.ASSIGN,
				Rhs: []ast.Expr{rewVr},
			})
		}
	}

	// Emit non-nil trailing error expression (e.g. `return tx.Exec(...).Error`) as a statement
	if errResultExpr != nil {
		if id, isIdent := errResultExpr.(*ast.Ident); !isIdent || id.Name != "nil" {
			errExpanded, _, err := e.expandStmt(ctx, &ast.ExprStmt{X: errResultExpr}, false, false)
			if err != nil {
				return nil, false, err
			}
			retStmts = append(retStmts, errExpanded...)
		}
	}

	if ctx.useRetDone && !isTail {
		retStmts = append(retStmts, makeRetDoneAssign(ctx.retDoneIdent))
	}
	return retStmts, false, nil
}

func (e *inlineEngine) expandInlinedErrorReturn(ctx *expandCtx, s *ast.ReturnStmt) ([]ast.Stmt, bool, error) {
	if len(s.Results) == 0 {
		return nil, false, nil
	}
	last := s.Results[len(s.Results)-1]
	if id, ok := last.(*ast.Ident); ok && id.Name == "err" {
		return []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{&ast.Ident{Name: "err"}}}}, true, nil
	}
	call, ok := last.(*ast.CallExpr)
	if !ok {
		return nil, false, nil
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || (sel.Sel.Name != "New" && sel.Sel.Name != "Errorf") {
		return nil, false, nil
	}
	rewCall, liftStmts, err := e.rewriteCallArgs(ctx, call)
	if err != nil {
		return nil, true, err
	}
	return append(liftStmts, &ast.ReturnStmt{Results: []ast.Expr{rewCall}}), true, nil
}

func splitTrailingErrorResult(ctx *expandCtx, results []ast.Expr) ([]ast.Expr, ast.Expr) {
	if len(results) == 0 {
		return results, nil
	}
	sig := ctx.fn.Obj.Type().(*types.Signature)
	if sig.Results() != nil && sig.Results().Len() > 0 && isErrorType(sig.Results().At(sig.Results().Len()-1).Type()) {
		return results[:len(results)-1], results[len(results)-1]
	}
	return results, nil
}

func makeRetDoneAssign(retDoneIdent string) ast.Stmt {
	return &ast.AssignStmt{
		Lhs: []ast.Expr{&ast.Ident{Name: retDoneIdent}},
		Tok: token.ASSIGN,
		Rhs: []ast.Expr{&ast.Ident{Name: "true"}},
	}
}

func (e *inlineEngine) expandTxCall(ctx *expandCtx, call *ast.CallExpr, isRoot bool) ([]ast.Stmt, bool, error) {
	if len(call.Args) == 0 {
		return nil, false, nil
	}
	lit, ok := call.Args[0].(*ast.FuncLit)
	if !ok || lit.Body == nil {
		return nil, false, fmt.Errorf("db.Transaction expects a function literal (call chain: %s)", formatChain(ctx.callChain))
	}
	if err := e.validateFuncBodyConstructs(ctx, lit.Body); err != nil {
		return nil, false, err
	}

	innerList, err := e.expandStmtListWithBounds(ctx, lit.Body.List, lit.Body.Lbrace, lit.Body.Rbrace, true, true)
	if err != nil {
		return nil, false, err
	}

	if isRoot {
		newLit := *lit
		newLit.Body = &ast.BlockStmt{List: innerList}
		newCall := *call
		newCall.Args = []ast.Expr{&newLit}
		return []ast.Stmt{&ast.ExprStmt{X: &newCall}}, false, nil
	}

	// If Transaction was inside an inlined helper, unwrap its body directly (filtering trailing `return nil`)
	var unwrapped []ast.Stmt
	for idx, st := range innerList {
		if idx == len(innerList)-1 && isReturnNilStmt(st) {
			continue
		}
		unwrapped = append(unwrapped, st)
	}
	return unwrapped, false, nil
}

func isReturnNilStmt(st ast.Stmt) bool {
	ret, ok := st.(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return false
	}
	id, ok := ret.Results[0].(*ast.Ident)
	return ok && id.Name == "nil"
}
