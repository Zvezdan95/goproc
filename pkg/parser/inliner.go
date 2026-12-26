package parser

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"strings"
)

type callKind int

const (
	callKindBuiltinOrSQL callKind = iota
	callKindTxBlock
	callKindSubProc
	callKindInline
)

type classifiedCall struct {
	kind         callKind
	target       *FuncInfo
	concreteRecv types.Type
	extProcName  string
}

type structValInfo struct {
	concreteType types.Type
	fieldExprs   map[string]ast.Expr
	fieldNested  map[string]*structValInfo
}

type expandCtx struct {
	fn             *FuncInfo
	callChain      []string
	callStack      map[*types.Func]bool
	concreteTypes  map[types.Object]types.Type
	varStructInfo  map[types.Object]*structValInfo
	concreteRecv   types.Type
	recvStructInfo *structValInfo
	prefix         string
	paramSub       map[types.Object]ast.Expr
	derefSub       map[types.Object]ast.Expr
	localRename    map[types.Object]string
	lhsTargets     []ast.Expr
	useRetDone     bool
	retDoneIdent   string
}

type inlineEngine struct {
	prog                  *Program
	rootProc              *Procedure
	rootRecvNamed         *types.Named
	counter               int
	externalCallNames     map[*ast.CallExpr]string
	externalCallReturnAST map[*ast.CallExpr]ast.Expr
	inlinedVarTypes       map[string]types.Type
	modelTableNames       map[*ast.CallExpr]string
	modelTypes            map[*ast.CallExpr]types.Type
	genericCallTypes      map[*ast.CallExpr]types.Type
	constNames            map[*types.Const]string
	constUsedSet          map[string]bool
	usedVarNames          map[string]bool
}

func (e *inlineEngine) recordExternalCall(rewCall *ast.CallExpr, cc *classifiedCall) {
	if rewCall == nil || cc == nil {
		return
	}
	if cc.extProcName != "" && e.externalCallNames != nil {
		e.externalCallNames[rewCall] = cc.extProcName
	}
	if e.externalCallReturnAST == nil || cc.target == nil || cc.target.Decl == nil ||
		cc.target.Decl.Type == nil || cc.target.Decl.Type.Results == nil || len(cc.target.Decl.Type.Results.List) == 0 {
		return
	}
	if retAST := cc.target.Decl.Type.Results.List[0].Type; retAST != nil {
		e.externalCallReturnAST[rewCall] = cloneExprBasic(retAST)
	}
}

func (e *inlineEngine) nextPrefix() string {
	e.counter++
	return fmt.Sprintf("inl%d_", e.counter)
}

func (e *inlineEngine) resolveModelArgTableName(ctx *expandCtx, arg ast.Expr) string {
	if ctx == nil || ctx.fn == nil || ctx.fn.Info == nil || arg == nil {
		return ""
	}
	if tv, ok := ctx.fn.Info.Types[arg]; ok && tv.Type != nil {
		return ResolveTypeTableName(e.prog, tv.Type)
	}
	return ""
}

func formatChain(chain []string) string {
	return strings.Join(chain, " -> ")
}

// ResolveAndInline validates the full transitive call graph of proc (including interface
// implementations, factory pattern rejection, and forbidden I/O rejection) and returns
// a new *ast.FuncDecl with all helper functions and unmarked struct/interface methods
// hygienically inlined into flat SQL-ready Go AST statements.
func ResolveAndInline(proc *Procedure) (*ast.FuncDecl, error) {
	if proc == nil || proc.Func == nil {
		return nil, nil
	}
	if proc.InlinedFunc != nil {
		return proc.InlinedFunc, nil
	}
	if proc.Program == nil || proc.Info == nil || proc.Obj == nil {
		return proc.Func, nil
	}

	initProcedureMaps(proc)
	collectProcedureLocalVarTypes(proc)

	var rootRecvNamed *types.Named
	var rootConcreteRecv types.Type
	if proc.Type != nil && proc.Type.Recv() != nil {
		rootConcreteRecv = proc.Type.Recv().Type()
		rootRecvNamed = unwrapNamed(rootConcreteRecv)
	}

	eng := &inlineEngine{
		prog:                  proc.Program,
		rootProc:              proc,
		rootRecvNamed:         rootRecvNamed,
		externalCallNames:     proc.ExternalCallNames,
		externalCallReturnAST: proc.ExternalCallReturnAST,
		inlinedVarTypes:       proc.InlinedVarTypes,
		modelTableNames:       proc.ModelTableNames,
		modelTypes:            proc.ModelTypes,
		genericCallTypes:      proc.GenericCallTypes,
		constNames:            make(map[*types.Const]string),
		constUsedSet:          make(map[string]bool),
		usedVarNames:          collectRootUsedVarNames(proc),
	}

	ctx := &expandCtx{
		fn:            resolveRootFuncInfo(proc),
		callChain:     []string{proc.Name},
		callStack:     map[*types.Func]bool{proc.Obj: true},
		concreteTypes: make(map[types.Object]types.Type),
		varStructInfo: make(map[types.Object]*structValInfo),
		concreteRecv:  rootConcreteRecv,
		paramSub:      make(map[types.Object]ast.Expr),
		derefSub:      make(map[types.Object]ast.Expr),
		localRename:   make(map[types.Object]string),
	}

	if err := eng.validateFuncBodyConstructs(ctx, proc.Func.Body); err != nil {
		return nil, err
	}
	if err := eng.scanInterfaceAndHelperDecls(ctx, proc.Func.Body, 0); err != nil {
		return nil, err
	}

	newStmts, err := eng.expandStmtListWithBounds(ctx, proc.Func.Body.List, proc.Func.Body.Lbrace, proc.Func.Body.Rbrace, true, true)
	if err != nil {
		return nil, err
	}

	clonedDecl := *proc.Func
	clonedDecl.Body = &ast.BlockStmt{
		Lbrace: proc.Func.Body.Lbrace,
		List:   newStmts,
		Rbrace: proc.Func.Body.Rbrace,
	}
	proc.InlinedFunc = &clonedDecl
	return proc.InlinedFunc, nil
}

func initProcedureMaps(proc *Procedure) {
	if proc.ExternalCallNames == nil {
		proc.ExternalCallNames = make(map[*ast.CallExpr]string)
	}
	if proc.ExternalCallReturnAST == nil {
		proc.ExternalCallReturnAST = make(map[*ast.CallExpr]ast.Expr)
	}
	if proc.InlinedVarTypes == nil {
		proc.InlinedVarTypes = make(map[string]types.Type)
	}
	if proc.LocalVarTypes == nil {
		proc.LocalVarTypes = make(map[string]types.Type)
	}
	if proc.ModelTableNames == nil {
		proc.ModelTableNames = make(map[*ast.CallExpr]string)
	}
	if proc.ModelTypes == nil {
		proc.ModelTypes = make(map[*ast.CallExpr]types.Type)
	}
	if proc.GenericCallTypes == nil {
		proc.GenericCallTypes = make(map[*ast.CallExpr]types.Type)
	}
	if proc.ConstValues == nil {
		proc.ConstValues = make(map[string]ast.Expr)
	}
}

func collectProcedureLocalVarTypes(proc *Procedure) {
	if proc.Func.Body == nil || proc.Info == nil {
		return
	}
	ast.Inspect(proc.Func.Body, func(n ast.Node) bool {
		if _, isFuncLit := n.(*ast.FuncLit); isFuncLit {
			return true
		}
		if id, ok := n.(*ast.Ident); ok && id.Name != "_" {
			if obj, exists := proc.Info.Defs[id]; exists && obj != nil && obj.Type() != nil {
				if _, isConst := obj.(*types.Const); !isConst {
					proc.LocalVarTypes[id.Name] = obj.Type()
				}
			}
		}
		return true
	})
}

func collectRootUsedVarNames(proc *Procedure) map[string]bool {
	used := make(map[string]bool)
	if proc == nil || proc.Func == nil {
		return used
	}
	if proc.Func.Type != nil && proc.Func.Type.Params != nil {
		for _, f := range proc.Func.Type.Params.List {
			for _, name := range f.Names {
				used[strings.ToLower(name.Name)] = true
			}
		}
	}
	for name := range proc.LocalVarTypes {
		used[strings.ToLower(name)] = true
	}
	return used
}

var reservedConstNames = map[string]bool{
	"res": true, "err": true, "tx": true, "ctx": true, "_": true,
	"true": true, "false": true, "nil": true, "iota": true,
}

func (e *inlineEngine) registerConst(ctx *expandCtx, c *types.Const) string {
	if c == nil || c.Pkg() == nil {
		return ""
	}
	if c.Name() == "true" || c.Name() == "false" || c.Name() == "iota" {
		return ""
	}
	if existing, ok := e.constNames[c]; ok {
		return existing
	}
	lit := constToASTExpr(c)
	if lit == nil {
		return ""
	}
	preferred := c.Name()
	if ctx != nil {
		if ren, ok := ctx.localRename[c]; ok && ren != "" {
			preferred = ren
		}
	}
	finalName := e.allocateConstName(c, preferred)
	e.constNames[c] = finalName
	e.constUsedSet[strings.ToLower(finalName)] = true
	e.rootProc.UsedConsts = append(e.rootProc.UsedConsts, ConstInfo{
		Name:   finalName,
		GoType: c.Type(),
		Value:  lit,
	})
	e.rootProc.ConstValues[finalName] = lit
	return finalName
}

func (e *inlineEngine) allocateConstName(c *types.Const, preferred string) string {
	isTaken := func(name string) bool {
		lower := strings.ToLower(name)
		return !IsValidSQLIdent(name) || reservedConstNames[lower] || e.constUsedSet[lower] || e.usedVarNames[lower]
	}
	if !isTaken(preferred) {
		return preferred
	}
	if c.Pkg() != nil && c.Pkg().Name() != "" && (e.rootProc.Pkg == nil || c.Pkg() != e.rootProc.Pkg.Types) {
		pkgQualified := c.Pkg().Name() + "_" + c.Name()
		if !isTaken(pkgQualified) {
			return pkgQualified
		}
	}
	candidate := preferred + "_const"
	if !isTaken(candidate) {
		return candidate
	}
	for i := 2; ; i++ {
		numbered := fmt.Sprintf("%s_const%d", preferred, i)
		if !isTaken(numbered) {
			return numbered
		}
	}
}

func resolveRootFuncInfo(proc *Procedure) *FuncInfo {
	if info, ok := proc.Program.Funcs[proc.Obj]; ok {
		return info
	}
	return &FuncInfo{
		Decl: proc.Func,
		Obj:  proc.Obj,
		Pkg:  proc.Pkg,
		Info: proc.Info,
		Fset: proc.Fset,
		File: proc.File,
	}
}

// inlineCall expands a classified callKindInline call into flat statements in the caller's coordinate space.
func (e *inlineEngine) inlineCall(callerCtx *expandCtx, call *ast.CallExpr, cc *classifiedCall, lhsTargets []ast.Expr) ([]ast.Stmt, error) {
	callee := cc.target
	prefix := e.nextPrefix()
	calleeCtx := e.newCalleeCtx(callerCtx, call, cc, prefix, lhsTargets)

	paramVars := collectCalleeParamVars(callee)
	preStmts, err := e.bindCallParams(callerCtx, calleeCtx, call, paramVars)
	if err != nil {
		return nil, err
	}
	registerCalleeLocals(calleeCtx, prefix)

	if err := e.validateFuncBodyConstructs(calleeCtx, callee.Decl.Body); err != nil {
		return nil, err
	}
	if err := e.scanInterfaceAndHelperDecls(calleeCtx, callee.Decl.Body, 0); err != nil {
		return nil, err
	}

	if hasNonTailValueReturn(callee.Decl.Body.List) {
		calleeCtx.useRetDone = true
		calleeCtx.retDoneIdent = prefix + "ret_done"
		preStmts = append(preStmts, makeVarDeclStmt(calleeCtx.retDoneIdent, &ast.Ident{Name: "bool"}, &ast.Ident{Name: "false"}))
	}

	bodyStmts, err := e.expandStmtListWithBounds(calleeCtx, callee.Decl.Body.List, callee.Decl.Body.Lbrace, callee.Decl.Body.Rbrace, false, true)
	if err != nil {
		return nil, err
	}
	return append(preStmts, bodyStmts...), nil
}

func (e *inlineEngine) newCalleeCtx(callerCtx *expandCtx, call *ast.CallExpr, cc *classifiedCall, prefix string, lhsTargets []ast.Expr) *expandCtx {
	callee := cc.target
	newStack := make(map[*types.Func]bool, len(callerCtx.callStack)+1)
	for k, v := range callerCtx.callStack {
		newStack[k] = v
	}
	newStack[callee.Obj] = true

	var recvStructInfo *structValInfo
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
		if si, err := e.extractStructValInfo(callerCtx, sel.X); err == nil && si != nil {
			recvStructInfo = si
		}
	}

	chain := make([]string, len(callerCtx.callChain)+1)
	copy(chain, callerCtx.callChain)
	chain[len(callerCtx.callChain)] = callee.Obj.Name()

	return &expandCtx{
		fn:             callee,
		callChain:      chain,
		callStack:      newStack,
		concreteTypes:  make(map[types.Object]types.Type),
		varStructInfo:  make(map[types.Object]*structValInfo),
		concreteRecv:   cc.concreteRecv,
		recvStructInfo: recvStructInfo,
		prefix:         prefix,
		paramSub:       make(map[types.Object]ast.Expr),
		derefSub:       make(map[types.Object]ast.Expr),
		localRename:    make(map[types.Object]string),
		lhsTargets:     lhsTargets,
	}
}

func collectCalleeParamVars(callee *FuncInfo) []*types.Var {
	if callee.Decl.Type.Params == nil {
		return nil
	}
	var paramVars []*types.Var
	for _, field := range callee.Decl.Type.Params.List {
		for _, name := range field.Names {
			if v, ok := callee.Info.Defs[name].(*types.Var); ok {
				paramVars = append(paramVars, v)
			}
		}
	}
	return paramVars
}

func (e *inlineEngine) bindCallParams(callerCtx, calleeCtx *expandCtx, call *ast.CallExpr, paramVars []*types.Var) ([]ast.Stmt, error) {
	var preStmts []ast.Stmt
	for idx, pVar := range paramVars {
		if idx >= len(call.Args) {
			break
		}
		stmts, err := e.bindSingleParam(callerCtx, calleeCtx, pVar, call.Args[idx])
		if err != nil {
			return nil, err
		}
		preStmts = append(preStmts, stmts...)
	}
	return preStmts, nil
}

func (e *inlineEngine) bindSingleParam(callerCtx, calleeCtx *expandCtx, pVar *types.Var, rawArg ast.Expr) ([]ast.Stmt, error) {
	if isNonErrorInterface(pVar.Type()) || isHelperOrServiceStruct(pVar.Type()) {
		if si, err := e.extractStructValInfo(callerCtx, rawArg); err == nil && si != nil {
			calleeCtx.varStructInfo[pVar] = si
			if si.concreteType != nil {
				calleeCtx.concreteTypes[pVar] = si.concreteType
			}
		} else if ct := e.resolveExprConcreteType(callerCtx, rawArg); ct != nil {
			calleeCtx.concreteTypes[pVar] = ct
		}
		return nil, nil
	}

	rewrittenArg, preStmts, err := e.rewriteAndLiftExpr(callerCtx, rawArg)
	if err != nil {
		return nil, err
	}

	if isContextType(pVar.Type()) || isGormDBType(pVar.Type()) {
		calleeCtx.paramSub[pVar] = rewrittenArg
		return preStmts, nil
	}

	if _, isPtr := pVar.Type().(*types.Pointer); isPtr {
		if unary, ok := rewrittenArg.(*ast.UnaryExpr); ok && unary.Op == token.AND {
			calleeCtx.derefSub[pVar] = unary.X
		} else {
			calleeCtx.derefSub[pVar] = &ast.StarExpr{X: rewrittenArg}
		}
		calleeCtx.paramSub[pVar] = rewrittenArg
		return preStmts, nil
	}

	if !isParamMutatedInBody(calleeCtx.fn.Info, pVar, calleeCtx.fn.Decl.Body) && isSimpleImmutableArg(rewrittenArg) {
		calleeCtx.paramSub[pVar] = rewrittenArg
		return preStmts, nil
	}

	tmpName := calleeCtx.prefix + pVar.Name()
	calleeCtx.localRename[pVar] = tmpName
	preStmts = append(preStmts,
		makeVarDeclStmt(tmpName, typeToASTExpr(pVar.Type()), nil),
		&ast.AssignStmt{
			Lhs: []ast.Expr{&ast.Ident{Name: tmpName}},
			Tok: token.ASSIGN,
			Rhs: []ast.Expr{rewrittenArg},
		},
	)
	return preStmts, nil
}

func registerCalleeLocals(calleeCtx *expandCtx, prefix string) {
	info := calleeCtx.fn.Info
	registerIdent := func(id *ast.Ident) {
		if id.Name == "_" || id.Name == "err" {
			return
		}
		obj := info.Defs[id]
		if obj == nil || isNonErrorInterface(obj.Type()) || isHelperOrServiceStruct(obj.Type()) {
			return
		}
		calleeCtx.localRename[obj] = prefix + id.Name
	}

	ast.Inspect(calleeCtx.fn.Decl.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.ValueSpec:
			for _, name := range node.Names {
				registerIdent(name)
			}
		case *ast.AssignStmt:
			if node.Tok == token.DEFINE {
				for _, lhs := range node.Lhs {
					if id, ok := lhs.(*ast.Ident); ok {
						registerIdent(id)
					}
				}
			}
		}
		return true
	})
}
