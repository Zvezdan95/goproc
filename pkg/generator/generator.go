package generator

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/printer"
	"go/token"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/Zvezdan95/goproc/pkg/parser"
)

const runtimeModulePath = "github.com/Zvezdan95/goproc"

// GeneratedProc bundles a parsed procedure with its content hash and transpiled SQL for each dialect.
type GeneratedProc struct {
	Proc     *parser.Procedure
	Hash     string
	PgSQL    string
	MySQLSQL string
}

// GenerateOptions controls generated wrapper package naming and dialect inclusion.
type GenerateOptions struct {
	// OutPkg is the Go package name emitted at the top of the generated file (defaults to "gen").
	OutPkg string
	// Dialect controls which SQL dialects are embedded: "both" (default), "mysql", or "postgres".
	Dialect string
}

var primitiveTypeNames = map[string]bool{
	"int": true, "int8": true, "int16": true, "int32": true, "int64": true,
	"uint": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true,
	"float32": true, "float64": true, "string": true, "bool": true,
	"byte": true, "rune": true, "error": true, "any": true,
}

func sanitizePkgName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == "/" {
		return "gen"
	}
	var b strings.Builder
	for i, r := range name {
		if unicode.IsLetter(r) || r == '_' || (i > 0 && unicode.IsDigit(r)) {
			b.WriteRune(unicode.ToLower(r))
		} else if r == '-' {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "gen"
	}
	return b.String()
}

func normalizeDialect(dialect string) (string, error) {
	d := strings.ToLower(strings.TrimSpace(dialect))
	if d == "" {
		return "both", nil
	}
	switch d {
	case "both", "mysql", "postgres":
		return d, nil
	default:
		return "", fmt.Errorf("unsupported dialect %q (expected both, mysql, or postgres)", dialect)
	}
}

func printType(fset *token.FileSet, node interface{}) string {
	var buf bytes.Buffer
	printer.Fprint(&buf, fset, node)
	return buf.String()
}

func isContextTypeExpr(expr ast.Expr) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == "context" && sel.Sel.Name == "Context"
}

func qualifyType(fset *token.FileSet, expr ast.Expr, pkgName string) string {
	switch e := expr.(type) {
	case *ast.Ident:
		if primitiveTypeNames[e.Name] {
			return e.Name
		}
		return pkgName + "." + e.Name
	case *ast.StarExpr:
		return "*" + qualifyType(fset, e.X, pkgName)
	case *ast.ArrayType:
		return "[]" + qualifyType(fset, e.Elt, pkgName)
	default:
		return printType(fset, e)
	}
}

type parsedFuncSig struct {
	sig          string
	results      []string
	ctxParam     string
	hasContext   bool
	argNames     []string
	inoutIndices []int
	usesPkg      bool
	usesTime     bool
}

func trackTypeImports(typeStr, pkgPrefix string, ps *parsedFuncSig) {
	if pkgPrefix != "" && strings.Contains(typeStr, pkgPrefix) {
		ps.usesPkg = true
	}
	if strings.Contains(typeStr, "time.") {
		ps.usesTime = true
	}
}

func parseFuncParams(fset *token.FileSet, proc *parser.Procedure, pkgName, pkgPrefix string, ps *parsedFuncSig) []string {
	if proc.Func.Type.Params == nil {
		return nil
	}
	var params []string
	anonIdx := 0
	for _, field := range proc.Func.Type.Params.List {
		isCtx := isContextTypeExpr(field.Type)
		typeStr := qualifyType(fset, field.Type, pkgName)
		trackTypeImports(typeStr, pkgPrefix, ps)
		if isCtx {
			ps.hasContext = true
		}
		if len(field.Names) == 0 {
			params = append(params, appendUnnamedParam(isCtx, typeStr, &anonIdx, ps))
			continue
		}
		for _, name := range field.Names {
			params = append(params, appendNamedParam(proc, name.Name, isCtx, typeStr, &anonIdx, ps))
		}
	}
	return params
}

func appendUnnamedParam(isCtx bool, typeStr string, anonIdx *int, ps *parsedFuncSig) string {
	if isCtx {
		if ps.ctxParam == "" {
			ps.ctxParam = "ctx"
		}
		return "ctx " + typeStr
	}
	pName := fmt.Sprintf("arg%d", *anonIdx)
	*anonIdx++
	ps.argNames = append(ps.argNames, pName)
	return fmt.Sprintf("%s %s", pName, typeStr)
}

func appendNamedParam(proc *parser.Procedure, rawName string, isCtx bool, typeStr string, anonIdx *int, ps *parsedFuncSig) string {
	pName := rawName
	if isCtx {
		if pName != "_" && ps.ctxParam == "" {
			ps.ctxParam = pName
		}
		return fmt.Sprintf("%s %s", pName, typeStr)
	}
	if pName == "_" {
		pName = fmt.Sprintf("arg%d", *anonIdx)
		*anonIdx++
	}
	argIdx := len(ps.argNames)
	ps.argNames = append(ps.argNames, pName)
	if rawName != "_" {
		if _, isIO := parser.ClassifyPointerParam(proc, rawName); isIO {
			ps.inoutIndices = append(ps.inoutIndices, argIdx)
		}
	}
	return fmt.Sprintf("%s %s", pName, typeStr)
}

func parseFuncResults(fset *token.FileSet, proc *parser.Procedure, pkgName, pkgPrefix string, ps *parsedFuncSig) []string {
	if proc.Func.Type.Results == nil {
		return nil
	}
	var results []string
	for _, field := range proc.Func.Type.Results.List {
		typeStr := qualifyType(fset, field.Type, pkgName)
		trackTypeImports(typeStr, pkgPrefix, ps)
		count := max(len(field.Names), 1)
		for range count {
			results = append(results, typeStr)
		}
	}
	return results
}

func buildFuncSig(fset *token.FileSet, proc *parser.Procedure, pkgName string) parsedFuncSig {
	pkgPrefix := ""
	if pkgName != "" {
		pkgPrefix = pkgName + "."
	}
	var ps parsedFuncSig
	params := parseFuncParams(fset, proc, pkgName, pkgPrefix, &ps)
	ps.results = parseFuncResults(fset, proc, pkgName, pkgPrefix, &ps)

	resStr := ""
	if len(ps.results) == 1 {
		resStr = " " + ps.results[0]
	} else if len(ps.results) > 1 {
		resStr = fmt.Sprintf(" (%s)", strings.Join(ps.results, ", "))
	}
	ps.sig = fmt.Sprintf("(%s)%s", strings.Join(params, ", "), resStr)
	return ps
}

type procCallExprs struct {
	funcName       string
	dbExpr         string
	callArgs       string
	callStmt       string
	selectStmt     string
	selectJSONStmt string
}

func buildProcCallExprs(funcName string, ps parsedFuncSig) procCallExprs {
	dbExpr := "p.db"
	if ps.ctxParam != "" {
		dbExpr = fmt.Sprintf("p.db.WithContext(%s)", ps.ctxParam)
	}
	callArgs := strings.Join(ps.argNames, ", ")
	if len(ps.argNames) == 0 {
		return procCallExprs{
			funcName:       funcName,
			dbExpr:         dbExpr,
			callStmt:       fmt.Sprintf("\"CALL %s()\"", funcName),
			selectStmt:     fmt.Sprintf("\"SELECT * FROM %s()\"", funcName),
			selectJSONStmt: fmt.Sprintf("\"SELECT %s()\"", funcName),
		}
	}
	qMarks := strings.Repeat("?, ", len(ps.argNames)-1) + "?"
	return procCallExprs{
		funcName:       funcName,
		dbExpr:         dbExpr,
		callArgs:       callArgs,
		callStmt:       fmt.Sprintf("\"CALL %s(%s)\", %s", funcName, qMarks, callArgs),
		selectStmt:     fmt.Sprintf("\"SELECT * FROM %s(%s)\", %s", funcName, qMarks, callArgs),
		selectJSONStmt: fmt.Sprintf("\"SELECT %s(%s)\", %s", funcName, qMarks, callArgs),
	}
}

type multiResultVars struct {
	varNames       []string
	ptrNames       []string
	hasSliceResult bool
}

type dialectEmitter interface {
	includePG() bool
	includeMySQL() bool
	writeSingleResult(g *codeGenerator, call procCallExprs)
	writeMultiResult(g *codeGenerator, call procCallExprs, multi multiResultVars)
}

func newDialectEmitter(dialect string) (dialectEmitter, error) {
	norm, err := normalizeDialect(dialect)
	if err != nil {
		return nil, err
	}
	switch norm {
	case "postgres":
		return postgresDialectEmitter{}, nil
	case "mysql":
		return mysqlDialectEmitter{}, nil
	default:
		return bothDialectEmitter{}, nil
	}
}

type bothDialectEmitter struct{}

func (bothDialectEmitter) includePG() bool    { return true }
func (bothDialectEmitter) includeMySQL() bool { return true }

func (bothDialectEmitter) writeSingleResult(g *codeGenerator, call procCallExprs) {
	g.buf.WriteString("\tif p.db != nil && p.db.Dialector != nil && p.db.Dialector.Name() == \"postgres\" {\n")
	g.writeSingleResultPG("\t\t", call)
	g.buf.WriteString("\t}\n")
	g.writeSingleResultMySQL("\t", call)
}

func (bothDialectEmitter) writeMultiResult(g *codeGenerator, call procCallExprs, multi multiResultVars) {
	g.buf.WriteString("\tif p.db != nil && p.db.Dialector != nil && p.db.Dialector.Name() == \"postgres\" {\n")
	g.writeMultiResultPG("\t\t", call, multi)
	g.buf.WriteString("\t}\n")
	g.writeMultiResultMySQL("\t", call, multi)
}

type postgresDialectEmitter struct{}

func (postgresDialectEmitter) includePG() bool    { return true }
func (postgresDialectEmitter) includeMySQL() bool { return false }

func (postgresDialectEmitter) writeSingleResult(g *codeGenerator, call procCallExprs) {
	g.writeSingleResultPG("\t", call)
}

func (postgresDialectEmitter) writeMultiResult(g *codeGenerator, call procCallExprs, multi multiResultVars) {
	g.writeMultiResultPG("\t", call, multi)
}

type mysqlDialectEmitter struct{}

func (mysqlDialectEmitter) includePG() bool    { return false }
func (mysqlDialectEmitter) includeMySQL() bool { return true }

func (mysqlDialectEmitter) writeSingleResult(g *codeGenerator, call procCallExprs) {
	g.writeSingleResultMySQL("\t", call)
}

func (mysqlDialectEmitter) writeMultiResult(g *codeGenerator, call procCallExprs, multi multiResultVars) {
	g.writeMultiResultMySQL("\t", call, multi)
}

type codeGenerator struct {
	buf     bytes.Buffer
	pkgPath string
	pkgName string
	outPkg  string
	dialect dialectEmitter
	procs   []GeneratedProc
	sigs    []parsedFuncSig
}

func newCodeGenerator(pkgPath string, procs []GeneratedProc, opts GenerateOptions) (*codeGenerator, error) {
	emitter, err := newDialectEmitter(opts.Dialect)
	if err != nil {
		return nil, err
	}
	pkgName := ""
	if pkgPath != "" {
		pkgName = filepath.Base(pkgPath)
	}
	sigs := make([]parsedFuncSig, len(procs))
	for i, p := range procs {
		sigs[i] = buildFuncSig(p.Proc.Pkg.Fset, p.Proc, pkgName)
	}
	return &codeGenerator{
		pkgPath: pkgPath,
		pkgName: pkgName,
		outPkg:  sanitizePkgName(opts.OutPkg),
		dialect: emitter,
		procs:   procs,
		sigs:    sigs,
	}, nil
}

func (g *codeGenerator) generate() ([]byte, error) {
	g.writeImports()
	g.writeInterface()
	g.writeConstructor()
	for i, p := range g.procs {
		g.writeProcMethod(p, g.sigs[i])
	}
	g.writeEmbedsAndRegistry()

	formatted, err := format.Source(g.buf.Bytes())
	if err != nil {
		fmt.Printf("Format error:\n%s\n", g.buf.String())
		return g.buf.Bytes(), err
	}
	return formatted, nil
}

func (g *codeGenerator) writeImports() {
	var usesContext, usesTime, usesPkg bool
	for _, s := range g.sigs {
		usesContext = usesContext || s.hasContext
		usesTime = usesTime || s.usesTime
		usesPkg = usesPkg || s.usesPkg
	}

	g.buf.WriteString("// Code generated by gormproc. DO NOT EDIT.\n")
	fmt.Fprintf(&g.buf, "package %s\n\n", g.outPkg)
	g.buf.WriteString("import (\n")
	if usesContext {
		g.buf.WriteString("\t\"context\"\n")
	}
	g.buf.WriteString("\t_ \"embed\"\n")
	if usesTime {
		g.buf.WriteString("\t\"time\"\n")
	}
	g.buf.WriteString("\t\"gorm.io/gorm\"\n")
	if usesPkg && g.pkgPath != "" {
		fmt.Fprintf(&g.buf, "\t\"%s\"\n", g.pkgPath)
	}
	fmt.Fprintf(&g.buf, "\tgormproc \"%s\"\n", runtimeModulePath)
	g.buf.WriteString(")\n\n")
}

func (g *codeGenerator) writeInterface() {
	g.buf.WriteString("type Procedures interface {\n")
	for i, p := range g.procs {
		fmt.Fprintf(&g.buf, "\t%s%s\n", p.Proc.Name, g.sigs[i].sig)
	}
	g.buf.WriteString("}\n\n")
}

func (g *codeGenerator) writeConstructor() {
	g.buf.WriteString("type gormProcedures struct {\n\tdb *gorm.DB\n}\n\n")
	g.buf.WriteString("func NewProcedures(db *gorm.DB) Procedures {\n\treturn &gormProcedures{db: db}\n}\n\n")
}

func (g *codeGenerator) writeProcMethod(p GeneratedProc, ps parsedFuncSig) {
	call := buildProcCallExprs(p.Proc.SQLFullName(p.Hash), ps)
	fmt.Fprintf(&g.buf, "func (p *gormProcedures) %s%s {\n", p.Proc.Name, ps.sig)

	switch {
	case len(ps.inoutIndices) > 0:
		g.writeInOutCall(call, ps)
	case len(ps.results) == 1 && ps.results[0] == "error":
		g.writeExecCall(call)
	case len(ps.results) == 2 && ps.results[len(ps.results)-1] == "error":
		g.writeSingleResult(call, ps.results[0])
	case len(ps.results) > 2 && ps.results[len(ps.results)-1] == "error":
		g.writeMultiResult(call, ps.results)
	default:
		g.writeExecCall(call)
	}
	g.buf.WriteString("}\n\n")
}

func (g *codeGenerator) writeExecCall(call procCallExprs) {
	fmt.Fprintf(&g.buf, "\terr := %s.Exec(%s).Error\n", call.dbExpr, call.callStmt)
	g.buf.WriteString("\treturn err\n")
}

func (g *codeGenerator) writeInOutCall(call procCallExprs, ps parsedFuncSig) {
	idxStrs := make([]string, len(ps.inoutIndices))
	for k, idxVal := range ps.inoutIndices {
		idxStrs[k] = fmt.Sprintf("%d", idxVal)
	}
	argsExpr := fmt.Sprintf("[]any{%s}", call.callArgs)
	idxExpr := fmt.Sprintf("[]int{%s}", strings.Join(idxStrs, ", "))
	results := ps.results

	if len(results) == 1 && results[0] == "error" {
		fmt.Fprintf(&g.buf, "\terr := gormproc.CallInOut(%s, \"%s\", %s, %s)\n", call.dbExpr, call.funcName, argsExpr, idxExpr)
		g.buf.WriteString("\treturn err\n")
		return
	}
	if len(results) == 2 && results[len(results)-1] == "error" {
		fmt.Fprintf(&g.buf, "\tvar result %s\n", results[0])
		fmt.Fprintf(&g.buf, "\terr := gormproc.CallInOut(%s, \"%s\", %s, %s, &result)\n", call.dbExpr, call.funcName, argsExpr, idxExpr)
		g.buf.WriteString("\treturn result, err\n")
		return
	}
	if len(results) > 2 && results[len(results)-1] == "error" {
		var varNames, ptrNames []string
		for j := 0; j < len(results)-1; j++ {
			vName := fmt.Sprintf("result%d", j+1)
			fmt.Fprintf(&g.buf, "\tvar %s %s\n", vName, results[j])
			varNames = append(varNames, vName)
			ptrNames = append(ptrNames, "&"+vName)
		}
		fmt.Fprintf(&g.buf, "\terr := gormproc.CallInOut(%s, \"%s\", %s, %s, %s)\n", call.dbExpr, call.funcName, argsExpr, idxExpr, strings.Join(ptrNames, ", "))
		fmt.Fprintf(&g.buf, "\treturn %s, err\n", strings.Join(varNames, ", "))
		return
	}
	fmt.Fprintf(&g.buf, "\t_ = gormproc.CallInOut(%s, \"%s\", %s, %s)\n", call.dbExpr, call.funcName, argsExpr, idxExpr)
}

func (g *codeGenerator) writeSingleResult(call procCallExprs, resType string) {
	fmt.Fprintf(&g.buf, "\tvar result %s\n", resType)
	g.dialect.writeSingleResult(g, call)
}

func (g *codeGenerator) writeSingleResultPG(indent string, call procCallExprs) {
	fmt.Fprintf(&g.buf, "%serr := gormproc.Scan(%s.Raw(%s), &result)\n", indent, call.dbExpr, call.selectStmt)
	fmt.Fprintf(&g.buf, "%sreturn result, err\n", indent)
}

func (g *codeGenerator) writeSingleResultMySQL(indent string, call procCallExprs) {
	fmt.Fprintf(&g.buf, "%serr := %s.Raw(%s).Scan(&result).Error\n", indent, call.dbExpr, call.callStmt)
	fmt.Fprintf(&g.buf, "%sreturn result, err\n", indent)
}

func (g *codeGenerator) writeMultiResult(call procCallExprs, results []string) {
	var multi multiResultVars
	for j := 0; j < len(results)-1; j++ {
		vName := fmt.Sprintf("result%d", j+1)
		fmt.Fprintf(&g.buf, "\tvar %s %s\n", vName, results[j])
		multi.varNames = append(multi.varNames, vName)
		multi.ptrNames = append(multi.ptrNames, "&"+vName)
		if strings.HasPrefix(results[j], "[]") {
			multi.hasSliceResult = true
		}
	}
	g.dialect.writeMultiResult(g, call, multi)
}

func (g *codeGenerator) writeMultiResultPG(indent string, call procCallExprs, multi multiResultVars) {
	ptrs := strings.Join(multi.ptrNames, ", ")
	if multi.hasSliceResult {
		fmt.Fprintf(&g.buf, "%serr := gormproc.ScanMultiJSON(%s.Raw(%s), %s)\n", indent, call.dbExpr, call.selectJSONStmt, ptrs)
	} else {
		fmt.Fprintf(&g.buf, "%serr := gormproc.ScanMultiRow(%s.Raw(%s), %s)\n", indent, call.dbExpr, call.selectStmt, ptrs)
	}
	fmt.Fprintf(&g.buf, "%sreturn %s, err\n", indent, strings.Join(multi.varNames, ", "))
}

func (g *codeGenerator) writeMultiResultMySQL(indent string, call procCallExprs, multi multiResultVars) {
	retList := strings.Join(multi.varNames, ", ")
	fmt.Fprintf(&g.buf, "%srows, err := %s.Raw(%s).Rows()\n", indent, call.dbExpr, call.callStmt)
	fmt.Fprintf(&g.buf, "%sif err != nil {\n%s\treturn %s, err\n%s}\n", indent, indent, retList, indent)
	fmt.Fprintf(&g.buf, "%sdefer rows.Close()\n", indent)
	fmt.Fprintf(&g.buf, "%sif err = gormproc.ScanRows(rows, &%s); err != nil {\n%s\treturn %s, err\n%s}\n", indent, multi.varNames[0], indent, retList, indent)
	for j := 1; j < len(multi.varNames); j++ {
		fmt.Fprintf(&g.buf, "%sif rows.NextResultSet() {\n", indent)
		fmt.Fprintf(&g.buf, "%s\tif err = gormproc.ScanRows(rows, &%s); err != nil {\n%s\t\treturn %s, err\n%s\t}\n", indent, multi.varNames[j], indent, retList, indent)
		fmt.Fprintf(&g.buf, "%s}\n", indent)
	}
	fmt.Fprintf(&g.buf, "%sreturn %s, err\n", indent, retList)
}

func (g *codeGenerator) writeEmbedsAndRegistry() {
	includePG := g.dialect.includePG()
	includeMySQL := g.dialect.includeMySQL()

	for _, p := range g.procs {
		fileBase := p.Proc.SQLFileBase(p.Hash)
		if includePG {
			fmt.Fprintf(&g.buf, "//go:embed %s.postgres.sql\n", fileBase)
			fmt.Fprintf(&g.buf, "var sql_%s_pg string\n\n", fileBase)
		}
		if includeMySQL {
			fmt.Fprintf(&g.buf, "//go:embed %s.mysql.sql\n", fileBase)
			fmt.Fprintf(&g.buf, "var sql_%s_my string\n\n", fileBase)
		}
	}

	g.buf.WriteString("var RegisteredProcedures = []gormproc.ProcedureMeta{\n")
	for _, p := range g.procs {
		fileBase := p.Proc.SQLFileBase(p.Hash)
		g.buf.WriteString("\t{\n")
		if p.Proc.Schema != "" {
			fmt.Fprintf(&g.buf, "\t\tSchema: \"%s\",\n", p.Proc.Schema)
		}
		fmt.Fprintf(&g.buf, "\t\tBaseName: \"%s\",\n", p.Proc.SQLBaseName())
		fmt.Fprintf(&g.buf, "\t\tHash: \"%s\",\n", p.Hash)
		fmt.Fprintf(&g.buf, "\t\tFullName: \"%s\",\n", p.Proc.SQLFullName(p.Hash))
		if includePG {
			fmt.Fprintf(&g.buf, "\t\tPostgresSQL: sql_%s_pg,\n", fileBase)
		}
		if includeMySQL {
			fmt.Fprintf(&g.buf, "\t\tMySQLSQL: sql_%s_my,\n", fileBase)
		}
		g.buf.WriteString("\t},\n")
	}
	g.buf.WriteString("}\n")
}

// GenerateCode writes the gen/procedures.go file contents using default options
// (package gen, both mysql and postgres dialects).
func GenerateCode(pkgPath string, procs []GeneratedProc) ([]byte, error) {
	return GenerateCodeWithOptions(pkgPath, procs, GenerateOptions{
		OutPkg:  "gen",
		Dialect: "both",
	})
}

// GenerateCodeWithOptions writes the generated Go wrapper file contents using the provided options.
func GenerateCodeWithOptions(pkgPath string, procs []GeneratedProc, opts GenerateOptions) ([]byte, error) {
	gen, err := newCodeGenerator(pkgPath, procs, opts)
	if err != nil {
		return nil, err
	}
	return gen.generate()
}
