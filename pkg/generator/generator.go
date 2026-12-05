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
	res := b.String()
	if res == "" {
		return "gen"
	}
	return res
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
	primitives := map[string]bool{
		"int": true, "int8": true, "int16": true, "int32": true, "int64": true,
		"uint": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true,
		"float32": true, "float64": true, "string": true, "bool": true,
		"byte": true, "rune": true, "error": true, "any": true,
	}
	switch e := expr.(type) {
	case *ast.Ident:
		if primitives[e.Name] {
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
	sig        string
	results    []string
	ctxParam   string
	hasContext bool
	argNames   []string
	usesPkg    bool
	usesTime   bool
}

func buildFuncSig(fset *token.FileSet, funcType *ast.FuncType, pkgName string) parsedFuncSig {
	var params []string
	var argNames []string
	var ctxParam string
	hasContext := false
	usesPkg := false
	usesTime := false
	pkgPrefix := ""
	if pkgName != "" {
		pkgPrefix = pkgName + "."
	}

	checkTypeRefs := func(typeStr string) {
		if pkgPrefix != "" && strings.Contains(typeStr, pkgPrefix) {
			usesPkg = true
		}
		if strings.Contains(typeStr, "time.") {
			usesTime = true
		}
	}

	anonIdx := 0
	if funcType.Params != nil {
		for _, field := range funcType.Params.List {
			isCtx := isContextTypeExpr(field.Type)
			typeStr := qualifyType(fset, field.Type, pkgName)
			checkTypeRefs(typeStr)
			if isCtx {
				hasContext = true
			}
			if len(field.Names) == 0 {
				var pName string
				if isCtx {
					pName = "ctx"
					if ctxParam == "" {
						ctxParam = pName
					}
				} else {
					pName = fmt.Sprintf("arg%d", anonIdx)
					anonIdx++
					argNames = append(argNames, pName)
				}
				params = append(params, fmt.Sprintf("%s %s", pName, typeStr))
				continue
			}
			for _, name := range field.Names {
				pName := name.Name
				if isCtx {
					if pName != "_" && ctxParam == "" {
						ctxParam = pName
					}
				} else {
					if pName == "_" {
						pName = fmt.Sprintf("arg%d", anonIdx)
						anonIdx++
					}
					argNames = append(argNames, pName)
				}
				params = append(params, fmt.Sprintf("%s %s", pName, typeStr))
			}
		}
	}

	var results []string
	if funcType.Results != nil {
		for _, field := range funcType.Results.List {
			typeStr := qualifyType(fset, field.Type, pkgName)
			checkTypeRefs(typeStr)
			if len(field.Names) > 1 {
				for range field.Names {
					results = append(results, typeStr)
				}
			} else {
				results = append(results, typeStr)
			}
		}
	}

	resStr := ""
	if len(results) == 1 {
		resStr = " " + results[0]
	} else if len(results) > 1 {
		resStr = fmt.Sprintf(" (%s)", strings.Join(results, ", "))
	}

	return parsedFuncSig{
		sig:        fmt.Sprintf("(%s)%s", strings.Join(params, ", "), resStr),
		results:    results,
		ctxParam:   ctxParam,
		hasContext: hasContext,
		argNames:   argNames,
		usesPkg:    usesPkg,
		usesTime:   usesTime,
	}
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
	dialect, err := normalizeDialect(opts.Dialect)
	if err != nil {
		return nil, err
	}
	outPkg := sanitizePkgName(opts.OutPkg)
	includePG := dialect == "both" || dialect == "postgres"
	includeMySQL := dialect == "both" || dialect == "mysql"

	var buf bytes.Buffer
	pkgName := ""
	if pkgPath != "" {
		pkgName = filepath.Base(pkgPath)
	}

	sigs := make([]parsedFuncSig, len(procs))
	usesContext := false
	usesTime := false
	usesPkg := false
	for i, p := range procs {
		fset := p.Proc.Pkg.Fset
		sigs[i] = buildFuncSig(fset, p.Proc.Func.Type, pkgName)
		if sigs[i].hasContext {
			usesContext = true
		}
		if sigs[i].usesTime {
			usesTime = true
		}
		if sigs[i].usesPkg {
			usesPkg = true
		}
	}

	buf.WriteString("// Code generated by gormproc. DO NOT EDIT.\n")
	buf.WriteString(fmt.Sprintf("package %s\n\n", outPkg))

	buf.WriteString("import (\n")
	if usesContext {
		buf.WriteString("\t\"context\"\n")
	}
	buf.WriteString("\t_ \"embed\"\n")
	if usesTime {
		buf.WriteString("\t\"time\"\n")
	}
	buf.WriteString("\t\"gorm.io/gorm\"\n")
	if usesPkg && pkgPath != "" {
		buf.WriteString(fmt.Sprintf("\t\"%s\"\n", pkgPath))
	}
	buf.WriteString(fmt.Sprintf("\tgormproc \"%s\"\n", runtimeModulePath))
	buf.WriteString(")\n\n")

	// Pre-extract signatures to build interface
	buf.WriteString("type Procedures interface {\n")
	for i, p := range procs {
		buf.WriteString(fmt.Sprintf("\t%s%s\n", p.Proc.Name, sigs[i].sig))
	}
	buf.WriteString("}\n\n")

	buf.WriteString("type gormProcedures struct {\n\tdb *gorm.DB\n}\n\n")
	buf.WriteString("func NewProcedures(db *gorm.DB) Procedures {\n\treturn &gormProcedures{db: db}\n}\n\n")

	for i, p := range procs {
		funcName := fmt.Sprintf("%s_%s", strings.ToLower(p.Proc.Name), p.Hash)
		ps := sigs[i]
		results := ps.results

		buf.WriteString(fmt.Sprintf("func (p *gormProcedures) %s%s {\n", p.Proc.Name, ps.sig))

		dbExpr := "p.db"
		if ps.ctxParam != "" {
			dbExpr = fmt.Sprintf("p.db.WithContext(%s)", ps.ctxParam)
		}

		argNames := ps.argNames
		callArgs := strings.Join(argNames, ", ")
		qMarks := make([]string, len(argNames))
		for j := range qMarks {
			qMarks[j] = "?"
		}
		qMarksStr := strings.Join(qMarks, ", ")

		callStmt := ""
		selectStmt := ""
		if len(argNames) > 0 {
			callStmt = fmt.Sprintf("\"CALL %s(%s)\", %s", funcName, qMarksStr, callArgs)
			selectStmt = fmt.Sprintf("\"SELECT * FROM %s(%s)\", %s", funcName, qMarksStr, callArgs)
		} else {
			callStmt = fmt.Sprintf("\"CALL %s()\"", funcName)
			selectStmt = fmt.Sprintf("\"SELECT * FROM %s()\"", funcName)
		}

		if len(results) == 1 && results[0] == "error" {
			buf.WriteString(fmt.Sprintf("\terr := %s.Exec(%s).Error\n", dbExpr, callStmt))
			buf.WriteString("\treturn err\n")
		} else if len(results) == 2 && results[len(results)-1] == "error" {
			resType := results[0]
			buf.WriteString(fmt.Sprintf("\tvar result %s\n", resType))
			if includePG && includeMySQL {
				buf.WriteString("\tif p.db != nil && p.db.Dialector != nil && p.db.Dialector.Name() == \"postgres\" {\n")
				buf.WriteString(fmt.Sprintf("\t\terr := gormproc.Scan(%s.Raw(%s), &result)\n", dbExpr, selectStmt))
				buf.WriteString("\t\treturn result, err\n")
				buf.WriteString("\t}\n")
				buf.WriteString(fmt.Sprintf("\terr := %s.Raw(%s).Scan(&result).Error\n", dbExpr, callStmt))
				buf.WriteString("\treturn result, err\n")
			} else if includePG {
				buf.WriteString(fmt.Sprintf("\terr := gormproc.Scan(%s.Raw(%s), &result)\n", dbExpr, selectStmt))
				buf.WriteString("\treturn result, err\n")
			} else {
				buf.WriteString(fmt.Sprintf("\terr := %s.Raw(%s).Scan(&result).Error\n", dbExpr, callStmt))
				buf.WriteString("\treturn result, err\n")
			}
		} else if len(results) > 2 && results[len(results)-1] == "error" {
			var varNames []string
			for j := 0; j < len(results)-1; j++ {
				vName := fmt.Sprintf("result%d", j+1)
				buf.WriteString(fmt.Sprintf("\tvar %s %s\n", vName, results[j]))
				varNames = append(varNames, vName)
			}
			writePGRows := func(indent string) {
				buf.WriteString(fmt.Sprintf("%srows, err := %s.Raw(%s).Rows()\n", indent, dbExpr, selectStmt))
				buf.WriteString(fmt.Sprintf("%sif err != nil {\n%s\treturn %s, err\n%s}\n", indent, indent, strings.Join(varNames, ", "), indent))
				buf.WriteString(fmt.Sprintf("%sdefer rows.Close()\n", indent))
				buf.WriteString(fmt.Sprintf("%serr = gormproc.ScanRows(rows, &%s)\n", indent, varNames[0]))
				for j := 1; j < len(varNames); j++ {
					buf.WriteString(fmt.Sprintf("%sif rows.NextResultSet() {\n", indent))
					buf.WriteString(fmt.Sprintf("%s\t_ = gormproc.ScanRows(rows, &%s)\n", indent, varNames[j]))
					buf.WriteString(fmt.Sprintf("%s}\n", indent))
				}
				buf.WriteString(fmt.Sprintf("%sreturn %s, err\n", indent, strings.Join(varNames, ", ")))
			}
			writeMySQLRows := func(indent string) {
				buf.WriteString(fmt.Sprintf("%srows, err := %s.Raw(%s).Rows()\n", indent, dbExpr, callStmt))
				buf.WriteString(fmt.Sprintf("%sif err != nil {\n%s\treturn %s, err\n%s}\n", indent, indent, strings.Join(varNames, ", "), indent))
				buf.WriteString(fmt.Sprintf("%sdefer rows.Close()\n", indent))
				buf.WriteString(fmt.Sprintf("%serr = p.db.ScanRows(rows, &%s)\n", indent, varNames[0]))
				for j := 1; j < len(varNames); j++ {
					buf.WriteString(fmt.Sprintf("%sif rows.NextResultSet() {\n", indent))
					buf.WriteString(fmt.Sprintf("%s\t_ = p.db.ScanRows(rows, &%s)\n", indent, varNames[j]))
					buf.WriteString(fmt.Sprintf("%s}\n", indent))
				}
				buf.WriteString(fmt.Sprintf("%sreturn %s, err\n", indent, strings.Join(varNames, ", ")))
			}
			if includePG && includeMySQL {
				buf.WriteString("\tif p.db != nil && p.db.Dialector != nil && p.db.Dialector.Name() == \"postgres\" {\n")
				writePGRows("\t\t")
				buf.WriteString("\t}\n")
				writeMySQLRows("\t")
			} else if includePG {
				writePGRows("\t")
			} else {
				writeMySQLRows("\t")
			}
		} else {
			buf.WriteString(fmt.Sprintf("\terr := %s.Exec(%s).Error\n", dbExpr, callStmt))
			buf.WriteString("\treturn err\n")
		}
		buf.WriteString("}\n\n")
	}

	for _, p := range procs {
		baseName := strings.ToLower(p.Proc.Name)
		fullName := fmt.Sprintf("%s_%s", baseName, p.Hash)
		if includePG {
			buf.WriteString(fmt.Sprintf("//go:embed %s.postgres.sql\n", fullName))
			buf.WriteString(fmt.Sprintf("var sql_%s_pg string\n\n", fullName))
		}
		if includeMySQL {
			buf.WriteString(fmt.Sprintf("//go:embed %s.mysql.sql\n", fullName))
			buf.WriteString(fmt.Sprintf("var sql_%s_my string\n\n", fullName))
		}
	}

	buf.WriteString("var RegisteredProcedures = []gormproc.ProcedureMeta{\n")
	for _, p := range procs {
		baseName := strings.ToLower(p.Proc.Name)
		fullName := fmt.Sprintf("%s_%s", baseName, p.Hash)
		buf.WriteString("\t{\n")
		buf.WriteString(fmt.Sprintf("\t\tBaseName: \"%s\",\n", baseName))
		buf.WriteString(fmt.Sprintf("\t\tHash: \"%s\",\n", p.Hash))
		buf.WriteString(fmt.Sprintf("\t\tFullName: \"%s\",\n", fullName))
		if includePG {
			buf.WriteString(fmt.Sprintf("\t\tPostgresSQL: sql_%s_pg,\n", fullName))
		}
		if includeMySQL {
			buf.WriteString(fmt.Sprintf("\t\tMySQLSQL: sql_%s_my,\n", fullName))
		}
		buf.WriteString("\t},\n")
	}
	buf.WriteString("}\n")

	formatted, err := format.Source(buf.Bytes())
	if err != nil {
		fmt.Printf("Format error:\n%s\n", buf.String())
		return buf.Bytes(), err
	}
	return formatted, nil
}
