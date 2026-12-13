package transpiler

import (
	"go/ast"

	"github.com/Zvezdan95/goproc/pkg/parser"
)

// CallGraphAnalyzer analyzes the AST of a procedure to find transaction blocks,
// parameter names, and local variable declarations to aid in code generation.
type CallGraphAnalyzer struct {
	Proc          *parser.Procedure
	HasTxBlock    bool
	Parameters    []string
	LocalVars     []string
	ReturnsError  bool
	ReturnsResult bool
	ResultType    string
}

// AnalyzeCallGraph inspects a procedure's effective AST to extract its parameters,
// return shape, transaction usage, and locally declared variable names.
func AnalyzeCallGraph(proc *parser.Procedure) (*CallGraphAnalyzer, error) {
	analyzer := &CallGraphAnalyzer{
		Proc: proc,
	}

	fn := proc.EffectiveFunc()
	if fn == nil {
		return analyzer, nil
	}

	// 1. Analyze parameters
	if fn.Type.Params != nil {
		for _, field := range fn.Type.Params.List {
			for _, name := range field.Names {
				analyzer.Parameters = append(analyzer.Parameters, name.Name)
			}
		}
	}

	// 2. Analyze returns
	if fn.Type.Results != nil {
		resList := fn.Type.Results.List
		if len(resList) > 1 {
			analyzer.ReturnsResult = true
		} else if len(resList) == 1 {
			if id, ok := resList[0].Type.(*ast.Ident); ok && id.Name == "error" {
				analyzer.ReturnsError = true
			} else {
				analyzer.ReturnsResult = true
			}
		}
		if len(resList) >= 1 {
			if id, ok := resList[len(resList)-1].Type.(*ast.Ident); ok && id.Name == "error" {
				analyzer.ReturnsError = true
			}
		}
	}

	// 3. Find Transaction blocks and local vars
	ast.Inspect(fn, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CallExpr:
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Transaction" {
				analyzer.HasTxBlock = true
			}
		case *ast.GenDecl:
			analyzer.LocalVars = append(analyzer.LocalVars, collectGenDeclVars(node)...)
		case *ast.AssignStmt:
			analyzer.LocalVars = append(analyzer.LocalVars, collectDefineVars(node)...)
		}
		return true
	})

	return analyzer, nil
}

func collectGenDeclVars(decl *ast.GenDecl) []string {
	if decl.Tok.String() != "var" {
		return nil
	}
	var vars []string
	for _, spec := range decl.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for _, name := range vs.Names {
			vars = append(vars, name.Name)
		}
	}
	return vars
}

func collectDefineVars(assign *ast.AssignStmt) []string {
	if assign.Tok.String() != ":=" {
		return nil
	}
	var vars []string
	for _, lhs := range assign.Lhs {
		id, ok := lhs.(*ast.Ident)
		if !ok || id.Name == "_" || id.Name == "err" || id.Name == "res" || id.Name == "ctx" {
			continue
		}
		vars = append(vars, id.Name)
	}
	return vars
}
