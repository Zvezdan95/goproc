package parser

import (
	"fmt"
	"go/ast"
	"go/types"
	"strings"
)

var allowedGormDBMethods = map[string]bool{
	"Exec": true, "Raw": true, "Scan": true, "ScanRows": true, "Row": true, "Rows": true,
	"WithContext": true, "Unscoped": true, "Table": true, "Model": true,
	"Select": true, "Omit": true, "Distinct": true, "Where": true, "Or": true, "Not": true,
	"Joins": true, "InnerJoins": true, "Group": true, "Having": true, "Order": true,
	"Limit": true, "Offset": true, "Clauses": true,
	"First": true, "Take": true, "Last": true, "Find": true, "Pluck": true, "Count": true,
	"Create": true, "CreateInBatches": true, "Save": true,
	"Update": true, "Updates": true, "UpdateColumn": true, "UpdateColumns": true, "Delete": true,
}

var allowedGormGenericMethods = map[string]bool{
	"Raw": true, "Exec": true, "Table": true, "Select": true, "Omit": true,
	"MapColumns": true, "Distinct": true, "Where": true, "Or": true, "Not": true,
	"Joins": true, "Preload": true, "Group": true, "Having": true, "Order": true,
	"Limit": true, "Offset": true,
	"First": true, "Take": true, "Last": true, "Find": true, "Scan": true,
	"Row": true, "Rows": true, "Count": true,
	"Create": true, "CreateInBatches": true, "Update": true, "Updates": true,
	"Delete": true, "Set": true,
}

var allowedGormClauseMethods = map[string]bool{
	"Association":     true,
	"AssociationFrom": true,
	"As":              true,
}

var allowedSQLRowMethods = map[string]bool{
	"Scan": true,
	"Err":  true,
}

var allowedSQLRowsMethods = map[string]bool{
	"Next":  true,
	"Scan":  true,
	"Close": true,
	"Err":   true,
}

var allowedPackageFuncs = map[string]map[string]bool{
	"gorm.io/gorm": {
		"G": true, "Expr": true,
	},
	"gorm.io/gorm/clause": {
		"Has": true, "JoinTable": true, "AssignmentColumns": true, "Assignments": true,
	},
	"context": {
		"Background": true, "TODO": true,
	},
	"fmt": {
		"Sprintf": true, "Errorf": true,
	},
	"errors": {
		"New": true, "Is": true,
	},
	"math": {
		"Abs": true, "Floor": true, "Ceil": true, "Round": true, "Pow": true,
	},
}

type forbiddenPkgRule struct {
	exact    map[string]bool
	prefixes []string
	reason   string
}

var forbiddenPkgRules = []forbiddenPkgRule{
	{
		exact:    map[string]bool{"os": true, "io": true, "bufio": true, "path": true},
		prefixes: []string{"io/", "path/", "archive/", "compress/"},
		reason:   "disk/file I/O operations cannot be compiled to SQL",
	},
	{
		exact:    map[string]bool{"net": true},
		prefixes: []string{"net/", "crypto/tls"},
		reason:   "network operations cannot be compiled to SQL",
	},
	{
		exact: map[string]bool{
			"os/exec": true, "syscall": true, "unsafe": true,
			"reflect": true, "runtime": true, "sync": true, "plugin": true,
		},
		prefixes: []string{"sync/"},
		reason:   "system/runtime operation cannot be compiled to SQL",
	},
}

func (e *inlineEngine) classifyCall(ctx *expandCtx, call *ast.CallExpr) (*classifiedCall, error) {
	if cc, handled, err := classifyTypeConvOrBuiltin(ctx, call); handled || err != nil {
		return cc, err
	}

	fnObj, sig, recvExpr, err := resolveCallFunc(ctx, call)
	if err != nil {
		return nil, err
	}

	if cc, handled, err := classifyKnownReceiverMethod(ctx, sig, fnObj); handled || err != nil {
		return cc, err
	}

	pkgPath := ""
	if fnObj.Pkg() != nil {
		pkgPath = fnObj.Pkg().Path()
	}

	if cc, ok := classifyAllowedPackageCall(pkgPath, fnObj.Name()); ok {
		return cc, nil
	}
	if err := checkForbiddenPackageCall(ctx, pkgPath, fnObj.Name()); err != nil {
		return nil, err
	}
	if err := checkFactoryReturnSignature(ctx, fnObj, sig); err != nil {
		return nil, err
	}
	if sig.Recv() != nil && types.IsInterface(sig.Recv().Type()) {
		return e.classifyInterfaceCall(ctx, fnObj, sig.Recv().Type(), recvExpr)
	}
	return e.classifyConcreteFuncCall(ctx, fnObj, sig, pkgPath)
}

func classifyTypeConvOrBuiltin(ctx *expandCtx, call *ast.CallExpr) (*classifiedCall, bool, error) {
	tv, ok := ctx.fn.Info.Types[call.Fun]
	if !ok {
		return nil, false, nil
	}
	if tv.IsType() {
		return &classifiedCall{kind: callKindBuiltinOrSQL}, true, nil
	}
	if !tv.IsBuiltin() {
		return nil, false, nil
	}
	id, ok := call.Fun.(*ast.Ident)
	if !ok {
		return nil, false, nil
	}
	switch id.Name {
	case "len":
		return &classifiedCall{kind: callKindBuiltinOrSQL}, true, nil
	case "new":
		return nil, true, fmt.Errorf("factory/heap allocation 'new(...)' cannot be transpiled to SQL (call chain: %s)", formatChain(ctx.callChain))
	default:
		return nil, true, fmt.Errorf("builtin '%s' cannot be transpiled to SQL (call chain: %s)", id.Name, formatChain(ctx.callChain))
	}
}

func resolveCallFunc(ctx *expandCtx, call *ast.CallExpr) (*types.Func, *types.Signature, ast.Expr, error) {
	info := ctx.fn.Info
	callFun := call.Fun
	switch idx := callFun.(type) {
	case *ast.IndexExpr:
		callFun = idx.X
	case *ast.IndexListExpr:
		callFun = idx.X
	}

	var targetObj types.Object
	var recvExpr ast.Expr
	switch fun := callFun.(type) {
	case *ast.Ident:
		targetObj = info.Uses[fun]
	case *ast.SelectorExpr:
		if sel, ok := info.Selections[fun]; ok {
			targetObj = sel.Obj()
			recvExpr = fun.X
		} else {
			targetObj = info.Uses[fun.Sel]
		}
	default:
		return nil, nil, nil, fmt.Errorf("dynamic function call expression cannot be transpiled to SQL (call chain: %s)", formatChain(ctx.callChain))
	}

	if targetObj == nil {
		return nil, nil, nil, fmt.Errorf("unresolved call expression in procedure (call chain: %s)", formatChain(ctx.callChain))
	}
	fnObj, isFunc := targetObj.(*types.Func)
	if !isFunc {
		return nil, nil, nil, fmt.Errorf("factory/strategy pattern detected: dynamic function/closure call '%s' cannot be transpiled to SQL (call chain: %s)", targetObj.Name(), formatChain(ctx.callChain))
	}
	sig, ok := fnObj.Type().(*types.Signature)
	if !ok {
		return nil, nil, nil, fmt.Errorf("invalid function signature on '%s' (call chain: %s)", fnObj.Name(), formatChain(ctx.callChain))
	}
	return fnObj, sig, recvExpr, nil
}

func classifyKnownReceiverMethod(ctx *expandCtx, sig *types.Signature, fnObj *types.Func) (*classifiedCall, bool, error) {
	if sig.Recv() == nil {
		return nil, false, nil
	}
	recvType := sig.Recv().Type()
	name := fnObj.Name()

	if isGormDBType(recvType) {
		if name == "Transaction" {
			return &classifiedCall{kind: callKindTxBlock}, true, nil
		}
		if allowedGormDBMethods[name] {
			return &classifiedCall{kind: callKindBuiltinOrSQL}, true, nil
		}
		return nil, true, fmt.Errorf("unsupported *gorm.DB method '%s' in SQL procedure (call chain: %s); use GORM query builder methods, tx.Exec, tx.Raw, or gormproc.SelectInto", name, formatChain(ctx.callChain))
	}
	if isGormGenericAPIType(recvType) {
		if allowedGormGenericMethods[name] {
			return &classifiedCall{kind: callKindBuiltinOrSQL}, true, nil
		}
		return nil, true, fmt.Errorf("unsupported GORM generics API method '%s' in SQL procedure (call chain: %s)", name, formatChain(ctx.callChain))
	}
	if isGormClauseType(recvType) && allowedGormClauseMethods[name] {
		return &classifiedCall{kind: callKindBuiltinOrSQL}, true, nil
	}
	if isSQLRowType(recvType) {
		if allowedSQLRowMethods[name] {
			return &classifiedCall{kind: callKindBuiltinOrSQL}, true, nil
		}
		return nil, true, fmt.Errorf("unsupported *sql.Row method '%s' in SQL procedure (call chain: %s)", name, formatChain(ctx.callChain))
	}
	if isSQLRowsType(recvType) {
		if allowedSQLRowsMethods[name] {
			return &classifiedCall{kind: callKindBuiltinOrSQL}, true, nil
		}
		return nil, true, fmt.Errorf("unsupported *sql.Rows method '%s' in SQL procedure (call chain: %s)", name, formatChain(ctx.callChain))
	}
	return nil, false, nil
}

func classifyAllowedPackageCall(pkgPath, fnName string) (*classifiedCall, bool) {
	if isGormprocPkgPath(pkgPath) {
		return &classifiedCall{kind: callKindBuiltinOrSQL}, true
	}
	if funcs, ok := allowedPackageFuncs[pkgPath]; ok && funcs[fnName] {
		return &classifiedCall{kind: callKindBuiltinOrSQL}, true
	}
	return nil, false
}

func checkForbiddenPackageCall(ctx *expandCtx, pkgPath, fnName string) error {
	if pkgPath == "time" && fnName == "Sleep" {
		return fmt.Errorf("cannot transpile call to %s.%s (call chain: %s): system/runtime operation cannot be compiled to SQL", pkgPath, fnName, formatChain(ctx.callChain))
	}
	for _, rule := range forbiddenPkgRules {
		if matchesForbiddenPkg(pkgPath, rule) {
			return fmt.Errorf("cannot transpile call to %s.%s (call chain: %s): %s", pkgPath, fnName, formatChain(ctx.callChain), rule.reason)
		}
	}
	return nil
}

func matchesForbiddenPkg(pkgPath string, rule forbiddenPkgRule) bool {
	if rule.exact[pkgPath] {
		return true
	}
	for _, prefix := range rule.prefixes {
		if strings.HasPrefix(pkgPath, prefix) {
			return true
		}
	}
	return false
}

func checkFactoryReturnSignature(ctx *expandCtx, fnObj *types.Func, sig *types.Signature) error {
	if sig.Results() == nil {
		return nil
	}
	for i := 0; i < sig.Results().Len(); i++ {
		rt := sig.Results().At(i).Type()
		if isErrorType(rt) {
			continue
		}
		if _, isIface := rt.Underlying().(*types.Interface); isIface {
			return fmt.Errorf("factory pattern detected in call to %s (call chain: %s): returning interface type '%s' cannot be transpiled to SQL", fnObj.Name(), formatChain(ctx.callChain), rt.String())
		}
		if _, isSig := rt.Underlying().(*types.Signature); isSig {
			return fmt.Errorf("factory pattern detected in call to %s (call chain: %s): returning function/closure '%s' cannot be transpiled to SQL", fnObj.Name(), formatChain(ctx.callChain), rt.String())
		}
		if isFactoryStructReturn(rt) {
			return fmt.Errorf("factory pattern detected in call to %s (call chain: %s): constructing/returning struct instance '%s' cannot be transpiled to SQL", fnObj.Name(), formatChain(ctx.callChain), rt.String())
		}
	}
	return nil
}

func (e *inlineEngine) classifyInterfaceCall(ctx *expandCtx, fnObj *types.Func, ifaceType types.Type, recvExpr ast.Expr) (*classifiedCall, error) {
	concreteRecv, err := e.resolveInterfaceConcreteRecv(ctx, fnObj.Name(), ifaceType, recvExpr)
	if err != nil {
		return nil, err
	}

	mObj, _, _ := types.LookupFieldOrMethod(concreteRecv, true, e.rootProc.Obj.Pkg(), fnObj.Name())
	concreteFn, ok := mObj.(*types.Func)
	if !ok || concreteFn == nil {
		return nil, fmt.Errorf("cannot resolve method %s on concrete type '%s' (call chain: %s)", fnObj.Name(), concreteRecv.String(), formatChain(ctx.callChain))
	}

	targetInfo, exists := e.prog.Funcs[concreteFn]
	if !exists || targetInfo.Decl == nil || targetInfo.Decl.Body == nil {
		return nil, fmt.Errorf("cannot transpile method %s on '%s' (call chain: %s): implementation source unavailable for SQL compilation", concreteFn.Name(), concreteRecv.String(), formatChain(ctx.callChain))
	}
	if ctx.callStack[concreteFn] {
		return nil, fmt.Errorf("recursive call cycle detected (%s -> %s): recursive functions cannot be inlined into SQL", formatChain(ctx.callChain), concreteFn.Name())
	}
	return &classifiedCall{
		kind:         callKindInline,
		target:       targetInfo,
		concreteRecv: concreteRecv,
	}, nil
}

func (e *inlineEngine) resolveInterfaceConcreteRecv(ctx *expandCtx, methodName string, ifaceType types.Type, recvExpr ast.Expr) (types.Type, error) {
	if concreteRecv := e.resolveExprConcreteType(ctx, recvExpr); concreteRecv != nil {
		return concreteRecv, nil
	}
	impls := e.findInterfaceImplementations(ifaceType)
	if len(impls) == 0 {
		return nil, fmt.Errorf("cannot transpile interface call %s on '%s' (call chain: %s): no concrete implementation found", methodName, ifaceType.String(), formatChain(ctx.callChain))
	}
	if len(impls) > 1 {
		names := make([]string, len(impls))
		for i, im := range impls {
			names[i] = im.Obj().Name()
		}
		return nil, fmt.Errorf("factory/polymorphic dispatch detected on interface '%s' method %s (call chain: %s): multiple implementations (%s) cannot be compiled to static SQL", ifaceType.String(), methodName, formatChain(ctx.callChain), strings.Join(names, ", "))
	}
	return types.NewPointer(impls[0]), nil
}

func (e *inlineEngine) classifyConcreteFuncCall(ctx *expandCtx, fnObj *types.Func, sig *types.Signature, pkgPath string) (*classifiedCall, error) {
	targetInfo, exists := e.prog.Funcs[fnObj]
	if !exists || targetInfo.Decl == nil {
		return nil, fmt.Errorf("cannot transpile call to %s.%s (call chain: %s): function has no SQL mapping and cannot be inlined", pkgPath, fnObj.Name(), formatChain(ctx.callChain))
	}

	extName := ExtractExternalProcName(targetInfo.Decl.Doc)
	if HasGormProcedureComment(targetInfo.Decl.Doc) || extName != "" {
		return &classifiedCall{kind: callKindSubProc, target: targetInfo, extProcName: extName}, nil
	}
	if sig.Recv() != nil && embedsBaseService(sig.Recv().Type()) {
		if unwrapNamed(sig.Recv().Type()) != e.rootRecvNamed && !bodyContainsGormSQL(targetInfo.Decl.Body) {
			return &classifiedCall{kind: callKindSubProc, target: targetInfo, extProcName: extName}, nil
		}
	}
	if targetInfo.Decl.Body == nil {
		return nil, fmt.Errorf("cannot transpile call to %s (call chain: %s): function has no body", fnObj.Name(), formatChain(ctx.callChain))
	}
	if ctx.callStack[fnObj] {
		return nil, fmt.Errorf("recursive call cycle detected (%s -> %s): recursive functions cannot be inlined into SQL", formatChain(ctx.callChain), fnObj.Name())
	}

	var concreteRecv types.Type
	if sig.Recv() != nil {
		concreteRecv = sig.Recv().Type()
	}
	return &classifiedCall{
		kind:         callKindInline,
		target:       targetInfo,
		concreteRecv: concreteRecv,
	}, nil
}
