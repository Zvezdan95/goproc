package parser

import (
	"fmt"
	"go/ast"
	"go/token"
	"strings"
)

var rawForbiddenPkgKinds = map[string]string{
	"os":       "disk/file I/O",
	"io":       "disk/file I/O",
	"ioutil":   "disk/file I/O",
	"bufio":    "disk/file I/O",
	"filepath": "disk/file I/O",
	"http":     "network I/O",
	"net":      "network I/O",
	"exec":     "system/runtime call",
	"syscall":  "system/runtime call",
	"unsafe":   "system/runtime call",
	"reflect":  "system/runtime call",
}

// Validate checks a procedure's AST and its entire transitive call graph (including
// helper functions, struct methods, and interface implementations) against the strict
// subset of SQL-transpilable Go constructs, rejecting untranspilable I/O and factory patterns.
func Validate(proc *Procedure) error {
	if err := validateProcedureSQLIdents(proc); err != nil {
		return err
	}

	var errs []error
	ast.Inspect(proc.Func, func(n ast.Node) bool {
		if err := validateRawASTNode(proc, n); err != nil {
			errs = append(errs, err)
		}
		return true
	})
	if len(errs) > 0 {
		return fmt.Errorf("validation failed for procedure %s: %v", proc.Name, errs)
	}

	if proc.Program == nil {
		return nil
	}
	if _, err := ResolveAndInline(proc); err != nil {
		if strings.Contains(err.Error(), proc.Name) {
			return fmt.Errorf("validation failed: %w", err)
		}
		return fmt.Errorf("validation failed for procedure %s: %w", proc.Name, err)
	}
	return nil
}

func validateProcedureSQLIdents(proc *Procedure) error {
	if proc == nil {
		return nil
	}
	if proc.Schema != "" && !IsValidSQLIdent(proc.Schema) {
		return fmt.Errorf("validation failed for procedure %s: invalid SQL schema identifier %q", proc.Name, proc.Schema)
	}
	if proc.CustomSQLName != "" && !IsValidSQLIdent(proc.CustomSQLName) {
		return fmt.Errorf("validation failed for procedure %s: invalid SQL procedure identifier %q", proc.Name, proc.CustomSQLName)
	}
	return nil
}

func validateRawASTNode(proc *Procedure, n ast.Node) error {
	switch node := n.(type) {
	case *ast.GoStmt:
		return fmt.Errorf("goroutines (go stmt) are not allowed in gormproc")
	case *ast.SendStmt:
		return fmt.Errorf("channel send operations are not allowed in gormproc")
	case *ast.UnaryExpr:
		if node.Op == token.ARROW {
			return fmt.Errorf("channel receive operations are not allowed in gormproc")
		}
	case *ast.CallExpr:
		// Basic AST-level forbidden package check when full type-info is omitted in raw AST tests
		if proc.Program == nil {
			return validateRawASTCall(node)
		}
	case *ast.DeferStmt:
		if !isAllowedRowsCloseDefer(proc, node) {
			return fmt.Errorf("defer statements are not supported in gormproc")
		}
	case *ast.SelectStmt:
		return fmt.Errorf("select statements are not supported in gormproc")
	}
	return nil
}

func validateRawASTCall(call *ast.CallExpr) error {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	pkgId, ok := sel.X.(*ast.Ident)
	if !ok {
		return nil
	}
	kind, forbidden := rawForbiddenPkgKinds[pkgId.Name]
	if !forbidden {
		return nil
	}
	return fmt.Errorf("%s (%s.%s) cannot be transpiled to SQL", kind, pkgId.Name, sel.Sel.Name)
}

func isAllowedRowsCloseDefer(proc *Procedure, ds *ast.DeferStmt) bool {
	if ds == nil || ds.Call == nil || len(ds.Call.Args) != 0 {
		return false
	}
	sel, ok := ds.Call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Close" {
		return false
	}
	if proc != nil && proc.Info != nil {
		tv, ok := proc.Info.Types[sel.X]
		return ok && tv.Type != nil && isSQLRowsType(tv.Type)
	}
	// Raw AST fallback (without type info): only allow defer <ident>.Close() if the function uses .Rows(...)
	if _, ok := sel.X.(*ast.Ident); !ok || proc == nil || proc.Func == nil {
		return false
	}
	return funcContainsRowsCall(proc.Func)
}

func funcContainsRowsCall(fn *ast.FuncDecl) bool {
	found := false
	ast.Inspect(fn, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if s, ok := call.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "Rows" {
			found = true
			return false
		}
		return true
	})
	return found
}
