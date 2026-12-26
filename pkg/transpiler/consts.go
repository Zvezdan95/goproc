package transpiler

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"strconv"
	"strings"

	"github.com/Zvezdan95/goproc/pkg/parser"
)

func resolveConstASTExpr(proc *parser.Procedure, expr ast.Expr) ast.Expr {
	if proc == nil || proc.ConstValues == nil || expr == nil {
		return expr
	}
	id, ok := expr.(*ast.Ident)
	if !ok {
		return expr
	}
	if val, exists := proc.ConstValues[id.Name]; exists && val != nil {
		return val
	}
	return expr
}

func isProcConst(proc *parser.Procedure, name string) bool {
	if proc == nil || proc.ConstValues == nil {
		return false
	}
	_, ok := proc.ConstValues[name]
	return ok
}

func extractConstIntLit(proc *parser.Procedure, expr ast.Expr) (int64, bool) {
	resolved := resolveConstASTExpr(proc, expr)
	if resolved == nil {
		return 0, false
	}
	sign := int64(1)
	if u, ok := resolved.(*ast.UnaryExpr); ok && (u.Op == token.SUB || u.Op == token.ADD) {
		if u.Op == token.SUB {
			sign = -1
		}
		resolved = u.X
	}
	lit, ok := resolved.(*ast.BasicLit)
	if !ok || lit.Kind != token.INT {
		return 0, false
	}
	v, err := strconv.ParseInt(lit.Value, 0, 64)
	if err != nil {
		return 0, false
	}
	return sign * v, true
}

func extractTypeObj(t types.Type) *types.TypeName {
	switch tt := t.(type) {
	case *types.Named:
		return tt.Obj()
	case *types.Alias:
		return tt.Obj()
	}
	return nil
}

func resolveConstSQLType(ci parser.ConstInfo, dialect string) string {
	isPG := dialect == "postgres"
	if obj := extractTypeObj(ci.GoType); obj != nil && obj.Pkg() != nil {
		pkgPath := obj.Pkg().Path()
		if pkgPath == "github.com/Zvezdan95/goproc" || strings.HasSuffix(pkgPath, "/gormproc") {
			switch obj.Name() {
			case "Decimal":
				if isPG {
					return "NUMERIC"
				}
				return "DECIMAL(65,18)"
			case "JSON":
				if isPG {
					return "JSONB"
				}
				return "JSON"
			}
		}
	}
	if ci.GoType != nil {
		if basic, ok := ci.GoType.Underlying().(*types.Basic); ok {
			return basicConstSQLType(basic, ci.GoType, isPG)
		}
	}
	return inferConstSQLTypeFromValue(ci.Value, isPG)
}

func basicConstSQLType(basic *types.Basic, fullType types.Type, isPG bool) string {
	switch basic.Kind() {
	case types.UntypedBool, types.Bool:
		return "BOOLEAN"
	case types.UntypedInt:
		return "BIGINT"
	case types.UntypedRune:
		if isPG {
			return "INTEGER"
		}
		return "INT"
	case types.UntypedFloat:
		if isPG {
			return "NUMERIC"
		}
		return "DOUBLE"
	case types.UntypedString, types.String:
		return "TEXT"
	default:
		if isPG {
			return goTypeToPostgresSQL(fullType)
		}
		return goTypeToMySQLSQL(fullType, "")
	}
}

func inferConstSQLTypeFromValue(val ast.Expr, isPG bool) string {
	if u, ok := val.(*ast.UnaryExpr); ok {
		val = u.X
	}
	switch e := val.(type) {
	case *ast.Ident:
		if e.Name == "true" || e.Name == "false" {
			return "BOOLEAN"
		}
	case *ast.BasicLit:
		switch e.Kind {
		case token.INT:
			return "BIGINT"
		case token.FLOAT:
			if isPG {
				return "NUMERIC"
			}
			return "DOUBLE"
		case token.STRING:
			return "TEXT"
		}
	}
	return "TEXT"
}

func formatSQLConstLiteral(val ast.Expr, dialect string) string {
	if val == nil {
		return "NULL"
	}
	switch e := val.(type) {
	case *ast.Ident:
		if e.Name == "true" || e.Name == "false" {
			return strings.ToUpper(e.Name)
		}
		return e.Name
	case *ast.UnaryExpr:
		if e.Op == token.SUB {
			return "-" + formatSQLConstLiteral(e.X, dialect)
		}
		return formatSQLConstLiteral(e.X, dialect)
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			return formatSQLConstString(e.Value, dialect)
		}
		return e.Value
	}
	return "NULL"
}

var (
	mysqlConstStringEscaper = strings.NewReplacer(
		"\\", "\\\\",
		"'", "''",
		"\n", "\\n",
		"\r", "\\r",
		"\x00", "\\0",
	)
	postgresConstEscStringEscaper = strings.NewReplacer(
		"\\", "\\\\",
		"'", "''",
		"\n", "\\n",
		"\r", "\\r",
	)
)

func formatSQLConstString(raw, dialect string) string {
	unq, err := strconv.Unquote(raw)
	if err != nil {
		unq = strings.Trim(raw, "`\"")
	}
	if dialect == "mysql" {
		return "'" + mysqlConstStringEscaper.Replace(unq) + "'"
	}
	if strings.ContainsAny(unq, "\n\r") {
		return "E'" + postgresConstEscStringEscaper.Replace(unq) + "'"
	}
	return "'" + strings.ReplaceAll(unq, "'", "''") + "'"
}

func formatMySQLConstDecls(proc *parser.Procedure, varSQLTypes map[string]string, used map[string]bool) string {
	if proc == nil || len(proc.UsedConsts) == 0 || len(used) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, ci := range proc.UsedConsts {
		if !used[ci.Name] {
			continue
		}
		sqlType := varSQLTypes[ci.Name]
		if sqlType == "" {
			sqlType = resolveConstSQLType(ci, "mysql")
		}
		sb.WriteString(fmt.Sprintf("DECLARE v_%s %s DEFAULT %s;\n", ci.Name, sqlType, formatSQLConstLiteral(ci.Value, "mysql")))
	}
	return sb.String()
}

func formatPostgresConstDecls(proc *parser.Procedure, varSQLTypes map[string]string, used map[string]bool) string {
	if proc == nil || len(proc.UsedConsts) == 0 || len(used) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, ci := range proc.UsedConsts {
		if !used[ci.Name] {
			continue
		}
		sqlType := varSQLTypes[ci.Name]
		if sqlType == "" {
			sqlType = resolveConstSQLType(ci, "postgres")
		}
		sb.WriteString(fmt.Sprintf("\tv_%s CONSTANT %s := %s;\n", ci.Name, sqlType, formatSQLConstLiteral(ci.Value, "postgres")))
	}
	return sb.String()
}
