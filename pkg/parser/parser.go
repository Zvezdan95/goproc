package parser

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"golang.org/x/tools/go/packages"
)

const packageLoadMode = packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles |
	packages.NeedImports | packages.NeedDeps | packages.NeedTypes |
	packages.NeedTypesSizes | packages.NeedSyntax | packages.NeedTypesInfo

// FuncInfo holds the AST, type object, and package context for a function or method.
type FuncInfo struct {
	Decl *ast.FuncDecl
	Obj  *types.Func
	Pkg  *packages.Package
	Info *types.Info
	Fset *token.FileSet
	File *ast.File
}

// Program indexes all loaded user packages, functions/methods, and named types
// to support recursive cross-function, cross-package, and interface call resolution.
type Program struct {
	Fset        *token.FileSet
	Funcs       map[*types.Func]*FuncInfo
	NamedTypes  []*types.Named
	StructDecls map[*types.Named]*ast.StructType
}

// ConstInfo records a user-defined Go constant referenced by a procedure so
// transpilers can preserve named SQL declarations instead of raw literals.
type ConstInfo struct {
	Name   string
	GoType types.Type
	Value  ast.Expr
}

// Procedure represents a parsed and validated gormproc procedure function.
type Procedure struct {
	Name                  string
	Schema                string
	CustomSQLName         string
	Func                  *ast.FuncDecl
	InlinedFunc           *ast.FuncDecl
	File                  *ast.File
	Type                  *types.Signature
	Obj                   *types.Func
	Pkg                   *packages.Package
	Info                  *types.Info
	Fset                  *token.FileSet
	Program               *Program
	ExternalCallNames     map[*ast.CallExpr]string
	ExternalCallReturnAST map[*ast.CallExpr]ast.Expr
	InlinedVarTypes       map[string]types.Type
	LocalVarTypes         map[string]types.Type
	ModelTableNames       map[*ast.CallExpr]string
	ModelTypes            map[*ast.CallExpr]types.Type
	GenericCallTypes      map[*ast.CallExpr]types.Type
	UsedConsts            []ConstInfo
	ConstValues           map[string]ast.Expr
}

// IsValidSQLIdent reports whether s is a valid unquoted SQL identifier ([a-zA-Z_][a-zA-Z0-9_]*).
func IsValidSQLIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isLetterOrUnderscore := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		if i == 0 && !isLetterOrUnderscore {
			return false
		}
		if i > 0 && !isLetterOrUnderscore && !(c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// SQLBaseName returns the lowercased SQL procedure base name (using CustomSQLName if specified, else Name).
func (p *Procedure) SQLBaseName() string {
	if p == nil {
		return ""
	}
	if p.CustomSQLName != "" {
		return strings.ToLower(p.CustomSQLName)
	}
	return strings.ToLower(p.Name)
}

// SQLFullName returns the schema-qualified (if Schema != "") versioned SQL identifier `<schema>.<basename>_<hash>`.
func (p *Procedure) SQLFullName(hash string) string {
	if p == nil {
		return ""
	}
	withHash := fmt.Sprintf("%s_%s", p.SQLBaseName(), hash)
	if p.Schema != "" {
		return p.Schema + "." + withHash
	}
	return withHash
}

// SQLFileBase returns the stable, hash-free disk/embed file stem (`<schema>_<basename>` when Schema != "", else `<basename>`).
func (p *Procedure) SQLFileBase() string {
	if p == nil {
		return ""
	}
	base := p.SQLBaseName()
	if p.Schema != "" {
		return strings.ToLower(p.Schema) + "_" + base
	}
	return base
}

// EffectiveFunc returns the recursively inlined FuncDecl if available, or the raw FuncDecl.
func (p *Procedure) EffectiveFunc() *ast.FuncDecl {
	if p.InlinedFunc != nil {
		return p.InlinedFunc
	}
	return p.Func
}

// ResolveCallName returns an explicit SQL procedure or function name (e.g. "appdb.NotifyOrderEvent")
// if the call targets a sub-procedure or external function annotated with //gorm:proc or //gorm:func, or "" otherwise.
func (p *Procedure) ResolveCallName(call *ast.CallExpr) string {
	if p == nil || p.ExternalCallNames == nil {
		return ""
	}
	return p.ExternalCallNames[call]
}

// ResolveCallReturnType returns the declared Go AST return type for a //gorm:func external call, or nil.
func (p *Procedure) ResolveCallReturnType(call *ast.CallExpr) ast.Expr {
	if p == nil || p.ExternalCallReturnAST == nil {
		return nil
	}
	return p.ExternalCallReturnAST[call]
}

// ResolveModelTableName returns the resolved SQL table name for a tx.Model(...) call, or "".
func (p *Procedure) ResolveModelTableName(call *ast.CallExpr) string {
	if p == nil || p.ModelTableNames == nil {
		return ""
	}
	return p.ModelTableNames[call]
}

// ResolveModelType returns the resolved Go types.Type for a tx.Model(...) call, or nil.
func (p *Procedure) ResolveModelType(call *ast.CallExpr) types.Type {
	if p == nil || p.ModelTypes == nil {
		return nil
	}
	return p.ModelTypes[call]
}

// ResolveGenericCallType returns the resolved Go type argument T for a gorm.G[T](db) call, or nil.
func (p *Procedure) ResolveGenericCallType(call *ast.CallExpr) types.Type {
	if p == nil || p.GenericCallTypes == nil {
		return nil
	}
	return p.GenericCallTypes[call]
}

func isGormprocPkgPath(pkgPath string) bool {
	return pkgPath == "github.com/Zvezdan95/goproc" ||
		strings.HasSuffix(pkgPath, "/gormproc")
}

func isUserIndexablePkg(pkgPath string, rootPaths map[string]bool) bool {
	if rootPaths[pkgPath] {
		return true
	}
	if pkgPath == "" {
		return false
	}
	if isGormprocPkgPath(pkgPath) || strings.HasPrefix(pkgPath, "gorm.io/") || strings.HasPrefix(pkgPath, "golang.org/") {
		return false
	}
	// Standard library packages do not contain a dot in the first path element
	// (unless they are local module names like "goproc-test/..." or "test/...").
	firstElem := pkgPath
	if idx := strings.IndexByte(pkgPath, '/'); idx != -1 {
		firstElem = pkgPath[:idx]
	}
	return strings.Contains(firstElem, ".") || strings.Contains(firstElem, "-") || firstElem == "test" || firstElem == "main"
}

// ParseDir loads the package at the given directory path (and its dependencies)
// and extracts all functions annotated with //gorm:procedure.
func ParseDir(dir string) ([]*Procedure, error) {
	cfg := &packages.Config{
		Mode: packageLoadMode,
		Dir:  dir,
	}
	pkgs, err := packages.Load(cfg, ".")
	if err != nil {
		return nil, fmt.Errorf("failed to load packages: %w", err)
	}
	if packages.PrintErrors(pkgs) > 0 {
		return nil, fmt.Errorf("package load errors found")
	}

	prog := indexProgram(pkgs)
	return extractProcedures(pkgs, prog)
}

// ParseSource parses and type-checks in-memory Go source files (which may represent
// one or multiple relative packages, e.g. "proc.go" and "subpkg/helper.go") using
// go/packages Overlay within the gormproc module context, and returns all //gorm:procedure functions.
func ParseSource(files map[string]string) ([]*Procedure, error) {
	modRoot := findModuleRoot()
	virtualRoot := filepath.Join(modRoot, "_virtual_src_")
	overlay := make(map[string][]byte, len(files))
	for relPath, content := range files {
		overlay[filepath.Join(virtualRoot, relPath)] = []byte(content)
	}

	cfg := &packages.Config{
		Mode:    packageLoadMode,
		Dir:     modRoot,
		Overlay: overlay,
	}
	pkgs, err := packages.Load(cfg, "./_virtual_src_")
	if err != nil {
		return nil, fmt.Errorf("failed to load virtual package: %w", err)
	}
	for _, p := range pkgs {
		if len(p.Errors) > 0 {
			return nil, fmt.Errorf("package error: %v", p.Errors[0])
		}
	}

	prog := indexProgram(pkgs)
	return extractProcedures(pkgs, prog)
}

func indexProgram(pkgs []*packages.Package) *Program {
	rootPaths := make(map[string]bool, len(pkgs))
	for _, p := range pkgs {
		rootPaths[p.PkgPath] = true
	}

	prog := &Program{
		Funcs:       make(map[*types.Func]*FuncInfo),
		StructDecls: make(map[*types.Named]*ast.StructType),
	}
	if len(pkgs) > 0 {
		prog.Fset = pkgs[0].Fset
	}

	seenNamed := make(map[*types.Named]bool)
	packages.Visit(pkgs, nil, func(p *packages.Package) {
		if !isUserIndexablePkg(p.PkgPath, rootPaths) {
			return
		}
		indexPackageNamedTypes(prog, p, seenNamed)
		indexPackageDecls(prog, p)
	})
	return prog
}

func indexPackageNamedTypes(prog *Program, p *packages.Package, seen map[*types.Named]bool) {
	if p.Types == nil || p.Types.Scope() == nil {
		return
	}
	scope := p.Types.Scope()
	for _, name := range scope.Names() {
		tn, ok := scope.Lookup(name).(*types.TypeName)
		if !ok || tn.IsAlias() {
			continue
		}
		named, ok := tn.Type().(*types.Named)
		if !ok || seen[named] {
			continue
		}
		seen[named] = true
		prog.NamedTypes = append(prog.NamedTypes, named)
	}
}

func indexPackageDecls(prog *Program, p *packages.Package) {
	if p.TypesInfo == nil {
		return
	}
	for _, file := range p.Syntax {
		for _, decl := range file.Decls {
			if gd, ok := decl.(*ast.GenDecl); ok && gd.Tok == token.TYPE {
				indexStructDecls(prog, p.TypesInfo, gd)
				continue
			}
			fd, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			fnObj, ok := p.TypesInfo.Defs[fd.Name].(*types.Func)
			if !ok || fnObj == nil {
				continue
			}
			prog.Funcs[fnObj] = &FuncInfo{
				Decl: fd,
				Obj:  fnObj,
				Pkg:  p,
				Info: p.TypesInfo,
				Fset: p.Fset,
				File: file,
			}
		}
	}
}

func indexStructDecls(prog *Program, info *types.Info, gd *ast.GenDecl) {
	for _, spec := range gd.Specs {
		ts, ok := spec.(*ast.TypeSpec)
		if !ok {
			continue
		}
		st, ok := ts.Type.(*ast.StructType)
		if !ok {
			continue
		}
		tn, ok := info.Defs[ts.Name].(*types.TypeName)
		if !ok || tn == nil {
			continue
		}
		if named, ok := tn.Type().(*types.Named); ok {
			prog.StructDecls[named] = st
		}
	}
}

func extractProcedures(pkgs []*packages.Package, prog *Program) ([]*Procedure, error) {
	var procedures []*Procedure
	for _, pkg := range pkgs {
		for _, file := range pkg.Syntax {
			for _, decl := range file.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok {
					continue
				}
				proc, err := buildProcedureFromFunc(pkg, file, fd, prog)
				if err != nil {
					return nil, err
				}
				if proc != nil {
					procedures = append(procedures, proc)
				}
			}
		}
	}
	return procedures, nil
}

func buildProcedureFromFunc(pkg *packages.Package, file *ast.File, fd *ast.FuncDecl, prog *Program) (*Procedure, error) {
	hasProc, schema, customName, annErr := ParseGormProcedureComment(fd.Doc)
	if !hasProc {
		return nil, nil
	}
	if annErr != nil {
		return nil, fmt.Errorf("invalid //gorm:procedure on %s: %w", fd.Name.Name, annErr)
	}
	fnObj, ok := pkg.TypesInfo.Defs[fd.Name].(*types.Func)
	if !ok || fnObj == nil {
		return nil, nil
	}
	sig, ok := fnObj.Type().(*types.Signature)
	if !ok {
		return nil, nil
	}
	return &Procedure{
		Name:                  fd.Name.Name,
		Schema:                schema,
		CustomSQLName:         customName,
		Func:                  fd,
		File:                  file,
		Type:                  sig,
		Obj:                   fnObj,
		Pkg:                   pkg,
		Info:                  pkg.TypesInfo,
		Fset:                  pkg.Fset,
		Program:               prog,
		ExternalCallNames:     make(map[*ast.CallExpr]string),
		ExternalCallReturnAST: make(map[*ast.CallExpr]ast.Expr),
		InlinedVarTypes:       make(map[string]types.Type),
		LocalVarTypes:         make(map[string]types.Type),
		ModelTableNames:       make(map[*ast.CallExpr]string),
		ModelTypes:            make(map[*ast.CallExpr]types.Type),
		GenericCallTypes:      make(map[*ast.CallExpr]types.Type),
	}, nil
}

func findModuleRoot() string {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		wd, _ := os.Getwd()
		return wd
	}
	dir := filepath.Dir(thisFile)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	wd, _ := os.Getwd()
	return wd
}

// ParseGormProcedureComment parses //gorm:procedure [<schema>.<Name> | <schema>. | <Name>].
func ParseGormProcedureComment(doc *ast.CommentGroup) (hasProc bool, schema string, customName string, err error) {
	if doc == nil {
		return false, "", "", nil
	}
	for _, comment := range doc.List {
		text := strings.TrimSpace(comment.Text)
		if text == "//gorm:procedure" {
			return true, "", "", nil
		}
		if !strings.HasPrefix(text, "//gorm:procedure ") && !strings.HasPrefix(text, "//gorm:procedure\t") {
			continue
		}
		return parseProcedureTarget(strings.TrimSpace(text[len("//gorm:procedure"):]))
	}
	return false, "", "", nil
}

func parseProcedureTarget(rest string) (bool, string, string, error) {
	if rest == "" {
		return true, "", "", nil
	}
	target := strings.Fields(rest)[0]
	if dot := strings.IndexByte(target, '.'); dot != -1 {
		sch := target[:dot]
		name := target[dot+1:]
		if strings.Contains(name, ".") || !IsValidSQLIdent(sch) || (name != "" && !IsValidSQLIdent(name)) {
			return true, "", "", fmt.Errorf("invalid procedure target %q (expected <schema>.<Name> or <schema>.)", target)
		}
		return true, sch, name, nil
	}
	if !IsValidSQLIdent(target) {
		return true, "", "", fmt.Errorf("invalid procedure name %q", target)
	}
	return true, "", target, nil
}

// HasGormProcedureComment reports whether doc contains //gorm:procedure.
func HasGormProcedureComment(doc *ast.CommentGroup) bool {
	ok, _, _, _ := ParseGormProcedureComment(doc)
	return ok
}

func unwrapParenAST(expr ast.Expr) ast.Expr {
	for {
		p, ok := expr.(*ast.ParenExpr)
		if !ok {
			return expr
		}
		expr = p.X
	}
}

func isDerefIdent(expr ast.Expr, identName string) bool {
	star, ok := unwrapParenAST(expr).(*ast.StarExpr)
	if !ok {
		return false
	}
	id, ok := unwrapParenAST(star.X).(*ast.Ident)
	return ok && id.Name == identName
}

func isPointerParamTargetIdent(expr ast.Expr, paramName string) bool {
	expr = unwrapParenAST(expr)
	if u, ok := expr.(*ast.UnaryExpr); ok && u.Op == token.AND {
		if st, ok := unwrapParenAST(u.X).(*ast.StarExpr); ok {
			expr = unwrapParenAST(st.X)
		}
	}
	id, ok := expr.(*ast.Ident)
	return ok && id.Name == paramName
}

func countPlaceholdersInStringLit(expr ast.Expr) (int, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return 0, false
	}
	s, err := strconv.Unquote(lit.Value)
	if err != nil {
		s = strings.Trim(lit.Value, "`\"")
	}
	count := 0
	for i := 0; i < len(s); {
		ch := s[i]
		if ch == '\'' || ch == '"' || ch == '`' {
			i = skipQuotedSegment(s, i, ch)
			continue
		}
		if ch == '?' {
			count++
		}
		i++
	}
	return count, true
}

func skipQuotedSegment(s string, start int, quote byte) int {
	for i := start + 1; i < len(s); i++ {
		if s[i] == quote {
			return i + 1
		}
	}
	return len(s)
}

// ClassifyPointerParam classifies a top-level pointer parameter on proc as ("IN", false), ("OUT", true), or ("INOUT", true).
// Read-only nullable pointer parameters (e.g. defaultNote *string) remain ("IN", false), preserving full backward compatibility.
func ClassifyPointerParam(proc *Procedure, paramName string) (dir string, isOutOrInOut bool) {
	if proc == nil || paramName == "" || paramName == "ctx" {
		return "IN", false
	}
	if proc.InlinedFunc == nil && proc.Program != nil {
		_, _ = ResolveAndInline(proc)
	}
	fn := proc.EffectiveFunc()
	paramStar := findPointerParamType(fn, paramName)
	if paramStar == nil || isExcludedPointerParamType(paramStar) {
		return "IN", false
	}
	if strings.HasPrefix(paramName, "o_") || strings.HasPrefix(paramName, "out_") {
		return "OUT", true
	}
	if strings.HasPrefix(paramName, "io_") || strings.HasPrefix(paramName, "inout_") {
		return "INOUT", true
	}
	if fn.Body != nil && isPointerParamMutated(proc, fn.Body, paramName) {
		return "INOUT", true
	}
	return "IN", false
}

func findPointerParamType(fn *ast.FuncDecl, paramName string) *ast.StarExpr {
	if fn == nil || fn.Type == nil || fn.Type.Params == nil {
		return nil
	}
	for _, field := range fn.Type.Params.List {
		st, isPtr := field.Type.(*ast.StarExpr)
		if !isPtr {
			continue
		}
		for _, name := range field.Names {
			if name.Name == paramName {
				return st
			}
		}
	}
	return nil
}

func isExcludedPointerParamType(star *ast.StarExpr) bool {
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkgId, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	return (pkgId.Name == "gorm" && sel.Sel.Name == "DB") ||
		(pkgId.Name == "sql" && (sel.Sel.Name == "Rows" || sel.Sel.Name == "Row"))
}

func isPointerParamMutated(proc *Procedure, body *ast.BlockStmt, paramName string) bool {
	mutated := false
	ast.Inspect(body, func(n ast.Node) bool {
		if mutated || n == nil {
			return false
		}
		switch node := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range node.Lhs {
				if isDerefIdent(lhs, paramName) {
					mutated = true
					return false
				}
			}
		case *ast.IncDecStmt:
			if isDerefIdent(node.X, paramName) {
				mutated = true
				return false
			}
		case *ast.CallExpr:
			if callMutatesPointerParam(proc, node, paramName) {
				mutated = true
				return false
			}
		}
		return true
	})
	return mutated
}

func callMutatesPointerParam(proc *Procedure, call *ast.CallExpr, paramName string) bool {
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
		if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "gormproc" && sel.Sel.Name == "SelectInto" {
			return selectIntoMutatesParam(call, paramName)
		}
		if gormDestCallMutatesParam(sel.Sel.Name, call.Args, paramName) {
			return true
		}
	}
	// External //gorm:proc sub-procedure call (void external stored procedure, i.e., no return type AST)
	if proc.ResolveCallName(call) != "" && proc.ResolveCallReturnType(call) == nil {
		for _, a := range call.Args {
			if isPointerParamTargetIdent(a, paramName) {
				return true
			}
		}
	}
	return false
}

func selectIntoMutatesParam(call *ast.CallExpr, paramName string) bool {
	if len(call.Args) < 3 {
		return false
	}
	startOut := 2
	if numQs, okLit := countPlaceholdersInStringLit(call.Args[1]); okLit && 2+numQs <= len(call.Args) {
		startOut = 2 + numQs
	}
	for _, outArg := range call.Args[startOut:] {
		if isPointerParamTargetIdent(outArg, paramName) {
			return true
		}
	}
	return false
}

func gormDestCallMutatesParam(method string, args []ast.Expr, paramName string) bool {
	switch method {
	case "Count":
		return len(args) == 1 && isPointerParamTargetIdent(args[0], paramName)
	case "Pluck":
		return len(args) >= 2 && isPointerParamTargetIdent(args[1], paramName)
	case "Scan":
		for _, a := range args {
			if isPointerParamTargetIdent(a, paramName) {
				return true
			}
		}
	}
	return false
}

// ExtractExternalProcName extracts an optional SQL procedure or function name from //gorm:proc <name> or //gorm:func <name>.
func ExtractExternalProcName(doc *ast.CommentGroup) string {
	if doc == nil {
		return ""
	}
	for _, comment := range doc.List {
		text := strings.TrimSpace(comment.Text)
		if strings.HasPrefix(text, "//gorm:proc ") {
			return strings.TrimSpace(strings.TrimPrefix(text, "//gorm:proc "))
		}
		if strings.HasPrefix(text, "//gorm:func ") {
			return strings.TrimSpace(strings.TrimPrefix(text, "//gorm:func "))
		}
	}
	return ""
}
