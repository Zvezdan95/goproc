package transpiler

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/token"
	"strconv"
	"strings"

	"github.com/Zvezdan95/goproc/pkg/parser"
)

func ToPostgres(proc *parser.Procedure, hash string) (string, error) {
	fn, err := parser.ResolveAndInline(proc)
	if err != nil {
		return "", err
	}
	if fn == nil {
		fn = proc.Func
	}

	var bodyBuf bytes.Buffer
	var varDecls bytes.Buffer
	cursorQueries := make(map[string]string)
	cursorSeq := 0
	funcName := fmt.Sprintf("%s_%s", strings.ToLower(proc.Name), hash)

	analysis, _ := AnalyzeCallGraph(proc)
	localVarMap := make(map[string]bool)
	paramMap := make(map[string]bool)
	if analysis != nil {
		for _, v := range analysis.LocalVars {
			localVarMap[v] = true
		}
		for _, p := range analysis.Parameters {
			paramMap[p] = true
		}
	}

	// Extract parameters
	var params []string
	varSQLTypes := make(map[string]string)
	if fn.Type.Params != nil {
		for _, field := range fn.Type.Params.List {
			_, isPtrParam := field.Type.(*ast.StarExpr)
			for _, name := range field.Names {
				if name.Name != "ctx" {
					sqlType := resolveSQLParamType(field.Type, "postgres")
					varSQLTypes[name.Name] = sqlType
					if isPtrParam && (strings.HasPrefix(name.Name, "o_") || strings.HasPrefix(name.Name, "out_") || strings.HasPrefix(name.Name, "io_") || strings.HasPrefix(name.Name, "inout_") || isPtrParamAssigned(fn.Body, name.Name)) {
						params = append(params, fmt.Sprintf("INOUT p_%s %s", name.Name, sqlType))
					} else {
						params = append(params, fmt.Sprintf("p_%s %s", name.Name, sqlType))
					}
				}
			}
		}
	}

	varCtx := collectProcVarContext(proc, fn, analysis, "postgres")
	for varName, ls := range varCtx.LocalStructs {
		for _, fi := range ls.Fields {
			varSQLTypes[varName+"_"+fi.GoName] = fi.SQLType
		}
	}

	declaredVars := make(map[string]bool)
	declareStructField := func(varName string, fi structFieldInfo) {
		flatName := varName + "_" + fi.GoName
		if declaredVars[flatName] {
			return
		}
		declaredVars[flatName] = true
		localVarMap[flatName] = true
		varSQLTypes[flatName] = fi.SQLType
		def := ""
		if !fi.IsPointer {
			if zeroVal := defaultZeroValueForSQLType(fi.SQLType); zeroVal != "" {
				def = " := " + zeroVal
			}
		}
		varDecls.WriteString(fmt.Sprintf("\t%s %s%s;\n", "v_"+flatName, fi.SQLType, def))
	}

	var extractArg func(expr ast.Expr) string
	extractArg = func(expr ast.Expr) string {
		if expr == nil {
			return "''"
		}
		switch e := expr.(type) {
		case *ast.Ident:
			if e.Name == "nil" || e.Name == "err" {
				return "NULL"
			}
			if e.Name == "true" {
				return "TRUE"
			}
			if e.Name == "false" {
				return "FALSE"
			}
			if e.Name == "_" {
				return "''"
			}
			if localVarMap[e.Name] {
				return "v_" + e.Name
			}
			if paramMap[e.Name] {
				return "p_" + e.Name
			}
			if strings.HasPrefix(e.Name, "cConst_") || strings.HasPrefix(e.Name, "eError_") {
				return e.Name
			}
			if e.Name == "i" || e.Name == "m_i" || e.Name == "m_i2" || e.Name == "val" || e.Name == "absAmt" || e.Name == "fee" || e.Name == "mappedType" || e.Name == "amtNeg" || e.Name == "extAmount1" || e.Name == "extAmount2" || strings.HasPrefix(e.Name, "p_ext") {
				return "v_" + e.Name
			}
			if strings.HasPrefix(e.Name, "i_") || strings.HasPrefix(e.Name, "io_") {
				return "p_" + e.Name
			}
			if strings.HasPrefix(e.Name, "m_") {
				return "v_" + e.Name
			}
			return "v_" + e.Name
		case *ast.BasicLit:
			if e.Kind == token.STRING {
				if unq, err := strconv.Unquote(e.Value); err == nil {
					return "'" + strings.ReplaceAll(unq, "'", "''") + "'"
				}
			}
			if strings.HasPrefix(e.Value, "`") {
				raw := strings.Trim(e.Value, "`")
				return "'" + strings.ReplaceAll(raw, "'", "''") + "'"
			}
			if strings.HasPrefix(e.Value, "\"") {
				raw := strings.Trim(e.Value, "\"")
				return "'" + strings.ReplaceAll(raw, "'", "''") + "'"
			}
			return e.Value
		case *ast.UnaryExpr:
			if e.Op == token.SUB {
				return "-" + extractArg(e.X)
			}
			if e.Op == token.NOT {
				return "NOT " + extractArg(e.X)
			}
			if e.Op == token.AND {
				return extractArg(e.X)
			}
			return extractArg(e.X)
		case *ast.StarExpr:
			return extractArg(e.X)
		case *ast.BinaryExpr:
			op := e.Op.String()
			if op == "==" {
				op = "="
			}
			if op == "&&" {
				op = "AND"
			}
			if op == "||" {
				op = "OR"
			}
			x := extractArg(e.X)
			y := extractArg(e.Y)
			if y == "NULL" {
				if op == "=" {
					return x + " IS NULL"
				}
				if op == "!=" {
					return x + " IS NOT NULL"
				}
			}
			if x == "NULL" {
				if op == "=" {
					return y + " IS NULL"
				}
				if op == "!=" {
					return y + " IS NOT NULL"
				}
			}
			return x + " " + op + " " + y
		case *ast.ParenExpr:
			return "(" + extractArg(e.X) + ")"
		case *ast.SelectorExpr:
			if xId, ok := e.X.(*ast.Ident); ok {
				if varCtx.GormResultVars[xId.Name] {
					if e.Sel.Name == "RowsAffected" {
						flat := xId.Name + "_RowsAffected"
						if !declaredVars[flat] {
							declaredVars[flat] = true
							localVarMap[flat] = true
							varSQLTypes[flat] = "BIGINT"
							varDecls.WriteString(fmt.Sprintf("\tv_%s BIGINT := 0;\n", flat))
						}
						return "v_" + flat
					}
					if e.Sel.Name == "Error" {
						return "NULL"
					}
				}
				if ls, ok := varCtx.LocalStructs[xId.Name]; ok {
					if fi, ok := ls.FieldByGo[e.Sel.Name]; ok {
						declareStructField(xId.Name, fi)
					}
					return "v_" + xId.Name + "_" + e.Sel.Name
				}
				if varCtx.ReturnVarNames[xId.Name] {
					return "v_" + e.Sel.Name
				}
			}
			// Handle nested struct field selector (e.g. u.Company.Name -> v_u_Company_Name)
			if innerSel, ok := e.X.(*ast.SelectorExpr); ok {
				if rootId, ok := innerSel.X.(*ast.Ident); ok {
					if ls, ok := varCtx.LocalStructs[rootId.Name]; ok {
						if assoc, ok := ls.Associations[innerSel.Sel.Name]; ok && assoc.TargetStruct != nil {
							if fi, ok := assoc.TargetStruct.FieldByGo[e.Sel.Name]; ok {
								declareStructField(rootId.Name+"_"+innerSel.Sel.Name, fi)
							}
						}
						return "v_" + rootId.Name + "_" + innerSel.Sel.Name + "_" + e.Sel.Name
					}
				}
			}
			return "v_" + e.Sel.Name
		case *ast.CallExpr:
			// 1. Go type cast
			castTypes := map[string]bool{
				"int": true, "int8": true, "int16": true, "int32": true, "int64": true,
				"uint": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true,
				"float32": true, "float64": true, "byte": true, "rune": true, "string": true,
			}
			if funId, ok := e.Fun.(*ast.Ident); ok {
				if castTypes[funId.Name] && len(e.Args) == 1 {
					return extractArg(e.Args[0])
				}
				if funId.Name == "len" && len(e.Args) == 1 {
					return "LENGTH(" + extractArg(e.Args[0]) + ")"
				}
			}

			// 2. fmt.Sprintf formatting & errors.Is(<result>.Error / err, gorm.ErrRecordNotFound | sql.ErrNoRows)
			if targetName, isBareErr, ok := isErrorsIsNotFoundCall(e); ok {
				if isBareErr || varCtx.GormResultVars[targetName] {
					flat := targetName + "_RowsAffected"
					if !declaredVars[flat] {
						declaredVars[flat] = true
						localVarMap[flat] = true
						varSQLTypes[flat] = "BIGINT"
						varDecls.WriteString(fmt.Sprintf("\tv_%s BIGINT := 0;\n", flat))
					}
					return fmt.Sprintf("v_%s = 0", flat)
				}
			}
			if sel, ok := e.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Sprintf" {
				if len(e.Args) >= 1 {
					if lit, ok := e.Args[0].(*ast.BasicLit); ok {
						format := strings.Trim(lit.Value, "\"")
						var strArgs []string
						for i := 1; i < len(e.Args); i++ {
							strArgs = append(strArgs, extractArg(e.Args[i]))
						}
						return formatToConcat(format, strArgs, "postgres")
					}
				}
			}

			// 3. gormproc polyfills & math functions
			callFun := e.Fun
			if idxExpr, ok := callFun.(*ast.IndexExpr); ok {
				callFun = idxExpr.X
			} else if idxListExpr, ok := callFun.(*ast.IndexListExpr); ok {
				callFun = idxListExpr.X
			}
			if sel, ok := callFun.(*ast.SelectorExpr); ok {
				if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "math" {
					var argStrs []string
					for _, arg := range e.Args {
						argStrs = append(argStrs, extractArg(arg))
					}
					switch sel.Sel.Name {
					case "Abs":
						return "ABS(" + strings.Join(argStrs, ", ") + ")"
					case "Floor":
						return "FLOOR(" + strings.Join(argStrs, ", ") + ")"
					case "Ceil":
						return "CEIL(" + strings.Join(argStrs, ", ") + ")"
					case "Round":
						return "ROUND(" + strings.Join(argStrs, ", ") + ")"
					case "Pow":
						return "POW(" + strings.Join(argStrs, ", ") + ")"
					}
				}
				if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "gormproc" {
					joinArgs := func() string {
						var argStrs []string
						for _, arg := range e.Args {
							argStrs = append(argStrs, extractArg(arg))
						}
						return strings.Join(argStrs, ", ")
					}
					isJSONTextExpr := func(arg ast.Expr, val string) bool {
						expr := arg
						for {
							if p, ok := expr.(*ast.ParenExpr); ok {
								expr = p.X
								continue
							}
							break
						}
						if ce, ok := expr.(*ast.CallExpr); ok {
							cf := ce.Fun
							if idxExpr, ok := cf.(*ast.IndexExpr); ok {
								cf = idxExpr.X
							} else if idxListExpr, ok := cf.(*ast.IndexListExpr); ok {
								cf = idxListExpr.X
							}
							if sel, ok := cf.(*ast.SelectorExpr); ok {
								if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "gormproc" {
									switch sel.Sel.Name {
									case "JSONObject", "JSONArray", "JSONSet", "JSONInsert", "JSONReplace", "JSONRemove",
										"JSONArrayAppend", "JSONMergePreserve", "JSONExtract", "JSONKeys":
										return true
									}
								}
							}
						}
						trimmed := strings.TrimSpace(val)
						if strings.HasSuffix(trimmed, "::jsonb)::text") {
							return true
						}
						if strings.HasSuffix(trimmed, "::text") {
							return strings.HasPrefix(trimmed, "jsonb_build_object(") ||
								strings.HasPrefix(trimmed, "jsonb_build_array(") ||
								strings.HasPrefix(trimmed, "jsonb_set(") ||
								strings.HasPrefix(trimmed, "jsonb_path_query_first(")
						}
						return false
					}
					isSingleSQLStringLit := func(s string) bool {
						if len(s) < 2 || s[0] != '\'' || s[len(s)-1] != '\'' {
							return false
						}
						for i := 1; i < len(s)-1; i++ {
							if s[i] == '\'' {
								if i+1 < len(s)-1 && s[i+1] == '\'' {
									i++
									continue
								}
								return false
							}
						}
						return true
					}
					isStringLitExpr := func(arg ast.Expr, trimmed string) bool {
						if isSingleSQLStringLit(trimmed) {
							return true
						}
						expr := arg
						for {
							if p, ok := expr.(*ast.ParenExpr); ok {
								expr = p.X
								continue
							}
							break
						}
						if lit, ok := expr.(*ast.BasicLit); ok && lit.Kind == token.STRING {
							return true
						}
						return false
					}
					isNonNullLitExpr := func(arg ast.Expr) bool {
						expr := arg
						for {
							if p, ok := expr.(*ast.ParenExpr); ok {
								expr = p.X
								continue
							}
							break
						}
						if lit, ok := expr.(*ast.BasicLit); ok && lit.Kind != token.STRING {
							return true
						}
						if u, ok := expr.(*ast.UnaryExpr); ok && (u.Op == token.SUB || u.Op == token.ADD) {
							if lit, ok := u.X.(*ast.BasicLit); ok && lit.Kind != token.STRING {
								return true
							}
						}
						if id, ok := expr.(*ast.Ident); ok && (id.Name == "true" || id.Name == "false") {
							return true
						}
						return false
					}
					pgToJsonb := func(arg ast.Expr) string {
						trimmed := strings.TrimSpace(extractArg(arg))
						if strings.EqualFold(strings.Trim(trimmed, "()"), "NULL") {
							return "'null'::jsonb"
						}
						if isJSONTextExpr(arg, trimmed) {
							return "COALESCE((" + trimmed + ")::jsonb, 'null'::jsonb)"
						}
						if isStringLitExpr(arg, trimmed) {
							return "to_jsonb((" + trimmed + ")::text)"
						}
						if isNonNullLitExpr(arg) {
							return "to_jsonb(" + trimmed + ")"
						}
						return "COALESCE(to_jsonb(" + trimmed + "), 'null'::jsonb)"
					}
					switch sel.Sel.Name {
					case "JSONExtractFloat64", "JSONExtractString":
						return "(" + extractArg(e.Args[0]) + " ->> " + extractArg(e.Args[1]) + ")"
					case "JSONLength":
						return "jsonb_array_length((" + extractArg(e.Args[0]) + ")::jsonb)"
					case "LastInsertID":
						return "LASTVAL()"
					case "RowCount":
						return "ROW_COUNT()"
					case "JSONOverlaps":
						return "((" + extractArg(e.Args[0]) + ")::jsonb ?| array[" + extractArg(e.Args[1]) + "])"
					case "Decimal", "JSON":
						if len(e.Args) == 1 {
							return extractArg(e.Args[0])
						}
						return "''"
					case "Now":
						return "CURRENT_TIMESTAMP::TEXT"
					case "JSONArrayAppend":
						if len(e.Args) >= 3 {
							return "((" + extractArg(e.Args[0]) + ")::jsonb || jsonb_build_array(" + pgToJsonb(e.Args[2]) + "))::text"
						}
						return "''"
					case "JSONMergePreserve":
						return "((" + extractArg(e.Args[0]) + ")::jsonb || (" + extractArg(e.Args[1]) + ")::jsonb)::text"
					// 1. JSON Built-in Functions
					case "JSONObject":
						var argStrs []string
						for i, arg := range e.Args {
							val := extractArg(arg)
							if i%2 == 1 && isJSONTextExpr(arg, val) {
								argStrs = append(argStrs, "("+strings.TrimSpace(val)+")::jsonb")
							} else {
								argStrs = append(argStrs, val)
							}
						}
						return "jsonb_build_object(" + strings.Join(argStrs, ", ") + ")::text"
					case "JSONArray":
						var argStrs []string
						for _, arg := range e.Args {
							val := extractArg(arg)
							if isJSONTextExpr(arg, val) {
								argStrs = append(argStrs, "("+strings.TrimSpace(val)+")::jsonb")
							} else {
								argStrs = append(argStrs, val)
							}
						}
						return "jsonb_build_array(" + strings.Join(argStrs, ", ") + ")::text"
					case "JSONSet", "JSONInsert":
						if len(e.Args) >= 3 {
							expr := fmt.Sprintf("(%s)::jsonb", extractArg(e.Args[0]))
							for i := 1; i+1 < len(e.Args); i += 2 {
								expr = fmt.Sprintf("jsonb_set(%s, string_to_array(trim(leading '$.' from %s), '.'), %s, true)", expr, extractArg(e.Args[i]), pgToJsonb(e.Args[i+1]))
							}
							return expr + "::text"
						}
						return "jsonb_set(" + joinArgs() + ")::text"
					case "JSONReplace":
						if len(e.Args) >= 3 {
							expr := fmt.Sprintf("(%s)::jsonb", extractArg(e.Args[0]))
							for i := 1; i+1 < len(e.Args); i += 2 {
								expr = fmt.Sprintf("jsonb_set(%s, string_to_array(trim(leading '$.' from %s), '.'), %s, false)", expr, extractArg(e.Args[i]), pgToJsonb(e.Args[i+1]))
							}
							return expr + "::text"
						}
						return "jsonb_set(" + joinArgs() + ", false)::text"
					case "JSONRemove":
						if len(e.Args) >= 2 {
							expr := fmt.Sprintf("(%s)::jsonb", extractArg(e.Args[0]))
							for i := 1; i < len(e.Args); i++ {
								expr = fmt.Sprintf("(%s #- string_to_array(trim(leading '$.' from %s), '.'))", expr, extractArg(e.Args[i]))
							}
							return expr + "::text"
						}
						return extractArg(e.Args[0])
					case "JSONContains":
						if len(e.Args) >= 3 {
							return fmt.Sprintf("(jsonb_path_query_first((%s)::jsonb, (%s)::jsonpath) @> (%s)::jsonb)", extractArg(e.Args[0]), extractArg(e.Args[2]), extractArg(e.Args[1]))
						}
						if len(e.Args) >= 2 {
							return fmt.Sprintf("((%s)::jsonb @> (%s)::jsonb)", extractArg(e.Args[0]), extractArg(e.Args[1]))
						}
						return "FALSE"
					case "JSONContainsPath":
						if len(e.Args) >= 3 {
							if len(e.Args) == 3 {
								return fmt.Sprintf("jsonb_path_exists((%s)::jsonb, (%s)::jsonpath)", extractArg(e.Args[0]), extractArg(e.Args[2]))
							}
							mode := strings.Trim(extractArg(e.Args[1]), "'\"`")
							joinOp := " OR "
							if strings.EqualFold(mode, "all") {
								joinOp = " AND "
							}
							var parts []string
							for i := 2; i < len(e.Args); i++ {
								parts = append(parts, fmt.Sprintf("jsonb_path_exists((%s)::jsonb, (%s)::jsonpath)", extractArg(e.Args[0]), extractArg(e.Args[i])))
							}
							return "(" + strings.Join(parts, joinOp) + ")"
						}
						return "FALSE"
					case "JSONKeys":
						if len(e.Args) >= 2 {
							return fmt.Sprintf("(SELECT COALESCE(jsonb_agg(k), '[]'::jsonb)::text FROM jsonb_object_keys(jsonb_path_query_first((%s)::jsonb, (%s)::jsonpath)) AS k)", extractArg(e.Args[0]), extractArg(e.Args[1]))
						}
						if len(e.Args) >= 1 {
							return fmt.Sprintf("(SELECT COALESCE(jsonb_agg(k), '[]'::jsonb)::text FROM jsonb_object_keys((%s)::jsonb) AS k)", extractArg(e.Args[0]))
						}
						return "'[]'"
					case "JSONQuote":
						if len(e.Args) >= 1 {
							trimmed := strings.TrimSpace(extractArg(e.Args[0]))
							if strings.EqualFold(strings.Trim(trimmed, "()"), "NULL") {
								return "to_jsonb(NULL::text)::text"
							}
							if isStringLitExpr(e.Args[0], trimmed) {
								return "to_jsonb((" + trimmed + ")::text)::text"
							}
							return "to_jsonb(" + trimmed + ")::text"
						}
						return "''"
					case "JSONUnquote":
						return "((" + extractArg(e.Args[0]) + ")::jsonb #>> '{}')"
					case "JSONExtract":
						if len(e.Args) >= 2 {
							return fmt.Sprintf("jsonb_path_query_first((%s)::jsonb, (%s)::jsonpath)::text", extractArg(e.Args[0]), extractArg(e.Args[1]))
						}
						return "''"
					case "JSONType":
						return "UPPER(jsonb_typeof((" + extractArg(e.Args[0]) + ")::jsonb))"
					case "JSONValid":
						return "((" + extractArg(e.Args[0]) + ") IS JSON)"
					case "JSONSearch":
						return "JSON_SEARCH(" + joinArgs() + ")"
					// 2. Conditional & Null-Handling Built-in Functions
					case "If":
						if len(e.Args) >= 3 {
							return fmt.Sprintf("(CASE WHEN %s THEN %s ELSE %s END)", extractArg(e.Args[0]), extractArg(e.Args[1]), extractArg(e.Args[2]))
						}
						return "NULL"
					case "IfNullString":
						if len(e.Args) >= 2 {
							return fmt.Sprintf("COALESCE((%s)::text, %s)", extractArg(e.Args[0]), extractArg(e.Args[1]))
						}
						return "COALESCE(" + joinArgs() + ")"
					case "IfNull", "Coalesce":
						return "COALESCE(" + joinArgs() + ")"
					case "NullIf":
						return "NULLIF(" + joinArgs() + ")"
					case "Greatest":
						return "GREATEST(" + joinArgs() + ")"
					case "Least":
						return "LEAST(" + joinArgs() + ")"
					// 3. Math & Bitwise Built-in Functions
					case "Abs":
						return "ABS(" + joinArgs() + ")"
					case "Round":
						return "ROUND(" + joinArgs() + ")"
					case "Floor":
						return "FLOOR(" + joinArgs() + ")"
					case "Ceil":
						return "CEIL(" + joinArgs() + ")"
					case "Pow":
						return "POW(" + joinArgs() + ")"
					case "Mod":
						return "MOD(" + joinArgs() + ")"
					case "BitCount":
						return "bit_count((" + extractArg(e.Args[0]) + ")::bit(64))"
					case "Rand":
						return "RANDOM()"
					// 4. String Built-in Functions
					case "Concat":
						return "CONCAT(" + joinArgs() + ")"
					case "ConcatWS":
						return "CONCAT_WS(" + joinArgs() + ")"
					case "Lower":
						return "LOWER(" + joinArgs() + ")"
					case "Upper":
						return "UPPER(" + joinArgs() + ")"
					case "Trim":
						return "TRIM(" + joinArgs() + ")"
					case "LTrim":
						return "LTRIM(" + joinArgs() + ")"
					case "RTrim":
						return "RTRIM(" + joinArgs() + ")"
					case "TrimTrailing":
						if len(e.Args) >= 2 {
							return "TRIM(TRAILING " + extractArg(e.Args[1]) + " FROM " + extractArg(e.Args[0]) + ")"
						}
						return "TRIM(" + joinArgs() + ")"
					case "TrimLeading":
						if len(e.Args) >= 2 {
							return "TRIM(LEADING " + extractArg(e.Args[1]) + " FROM " + extractArg(e.Args[0]) + ")"
						}
						return "TRIM(" + joinArgs() + ")"
					case "Replace":
						return "REPLACE(" + joinArgs() + ")"
					case "Substring":
						return "SUBSTRING(" + joinArgs() + ")"
					case "SubstringIndex":
						if len(e.Args) >= 3 {
							return fmt.Sprintf("split_part(%s, %s, %s)", extractArg(e.Args[0]), extractArg(e.Args[1]), extractArg(e.Args[2]))
						}
						return "split_part(" + joinArgs() + ")"
					case "Left":
						return "LEFT(" + joinArgs() + ")"
					case "Right":
						return "RIGHT(" + joinArgs() + ")"
					case "LPad":
						return "LPAD(" + joinArgs() + ")"
					case "RPad":
						return "RPAD(" + joinArgs() + ")"
					case "CharLength":
						return "CHAR_LENGTH(" + joinArgs() + ")"
					case "ByteLength":
						return "OCTET_LENGTH(" + joinArgs() + ")"
					case "FindInSet":
						if len(e.Args) >= 2 {
							return fmt.Sprintf("COALESCE(array_position(string_to_array(%s, ','), %s), 0)", extractArg(e.Args[1]), extractArg(e.Args[0]))
						}
						return "0"
					case "Format":
						if len(e.Args) >= 2 {
							return fmt.Sprintf("ROUND((%s)::numeric, %s)::text", extractArg(e.Args[0]), extractArg(e.Args[1]))
						}
						return "''"
					case "Locate":
						if len(e.Args) >= 2 {
							return fmt.Sprintf("POSITION(%s IN %s)", extractArg(e.Args[0]), extractArg(e.Args[1]))
						}
						return "0"
					// 5. Date/Time, Crypto & Session Built-in Functions
					case "DateFormat":
						if len(e.Args) >= 2 {
							pgFmt := mysqlDateFormatToPostgres(extractArg(e.Args[1]))
							return fmt.Sprintf("to_char((%s)::timestamp, %s)", extractArg(e.Args[0]), pgFmt)
						}
						return "to_char(" + joinArgs() + ")"
					case "DateAdd":
						if len(e.Args) >= 3 {
							ivExpr := formatPostgresIntervalExpr(extractArg(e.Args[1]), extractArg(e.Args[2]))
							return fmt.Sprintf("((%s)::timestamp + %s)::text", extractArg(e.Args[0]), ivExpr)
						}
						return "''"
					case "DateSub":
						if len(e.Args) >= 3 {
							ivExpr := formatPostgresIntervalExpr(extractArg(e.Args[1]), extractArg(e.Args[2]))
							return fmt.Sprintf("((%s)::timestamp - %s)::text", extractArg(e.Args[0]), ivExpr)
						}
						return "''"
					case "DateDiff":
						if len(e.Args) >= 2 {
							return fmt.Sprintf("((%s)::date - (%s)::date)", extractArg(e.Args[0]), extractArg(e.Args[1]))
						}
						return "0"
					case "TimestampDiff":
						if len(e.Args) >= 3 {
							unit := strings.ToUpper(strings.Trim(extractArg(e.Args[0]), "'\"`"))
							dt1 := extractArg(e.Args[1])
							dt2 := extractArg(e.Args[2])
							switch unit {
							case "MICROSECOND", "MICROSECONDS":
								return fmt.Sprintf("(EXTRACT(EPOCH FROM ((%s)::timestamp - (%s)::timestamp)) * 1000000)::bigint", dt2, dt1)
							case "MINUTE", "MINUTES":
								return fmt.Sprintf("(EXTRACT(EPOCH FROM ((%s)::timestamp - (%s)::timestamp)) / 60)::bigint", dt2, dt1)
							case "HOUR", "HOURS":
								return fmt.Sprintf("(EXTRACT(EPOCH FROM ((%s)::timestamp - (%s)::timestamp)) / 3600)::bigint", dt2, dt1)
							case "DAY", "DAYS":
								return fmt.Sprintf("(EXTRACT(EPOCH FROM ((%s)::timestamp - (%s)::timestamp)) / 86400)::bigint", dt2, dt1)
							default:
								return fmt.Sprintf("EXTRACT(EPOCH FROM ((%s)::timestamp - (%s)::timestamp))::bigint", dt2, dt1)
							}
						}
						return "0"
					case "UnixTimestamp":
						if len(e.Args) >= 1 {
							return fmt.Sprintf("EXTRACT(EPOCH FROM (%s)::timestamp)::bigint", extractArg(e.Args[0]))
						}
						return "EXTRACT(EPOCH FROM CURRENT_TIMESTAMP)::bigint"
					case "FromUnixTime":
						if len(e.Args) >= 1 {
							return fmt.Sprintf("to_timestamp(%s)::text", extractArg(e.Args[0]))
						}
						return "''"
					case "CurDate":
						return "CURRENT_DATE::text"
					case "UTCDate":
						return "(CURRENT_TIMESTAMP AT TIME ZONE 'UTC')::date::text"
					case "UTCTimestamp":
						return "(CURRENT_TIMESTAMP AT TIME ZONE 'UTC')::text"
					case "UUID":
						return "gen_random_uuid()::text"
					case "MD5":
						return "MD5(" + joinArgs() + ")"
					case "SHA2":
						if len(e.Args) >= 2 {
							bitsStr := strings.TrimSpace(extractArg(e.Args[1]))
							fn := "sha256"
							switch bitsStr {
							case "224":
								fn = "sha224"
							case "384":
								fn = "sha384"
							case "512":
								fn = "sha512"
							}
							return fmt.Sprintf("encode(%s((%s)::bytea), 'hex')", fn, extractArg(e.Args[0]))
						}
						return "encode(sha256((" + extractArg(e.Args[0]) + ")::bytea), 'hex')"
					}
				} else if ext := proc.ResolveCallName(e); ext != "" {
					var argStrs []string
					for _, arg := range e.Args {
						if id, ok := arg.(*ast.Ident); ok && id.Name == "ctx" {
							continue
						}
						argStrs = append(argStrs, extractArg(arg))
					}
					if strings.EqualFold(ext, "IFNULL") && len(argStrs) >= 2 {
						if strings.HasPrefix(argStrs[1], "'") {
							return fmt.Sprintf("COALESCE((%s)::text, %s)", argStrs[0], argStrs[1])
						}
						return fmt.Sprintf("COALESCE(%s)", strings.Join(argStrs, ", "))
					}
					return fmt.Sprintf("%s(%s)", ext, strings.Join(argStrs, ", "))
				} else if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name != "fmt" {
					var argStrs []string
					for _, arg := range e.Args {
						if id, ok := arg.(*ast.Ident); ok && id.Name == "ctx" {
							continue
						}
						argStrs = append(argStrs, extractArg(arg))
					}
					if pkgId.Name == "s" || pkgId.Name == "b" {
						return fmt.Sprintf("%s(%s)", strings.ToLower(sel.Sel.Name), strings.Join(argStrs, ", "))
					}
					return fmt.Sprintf("%s.%s(%s)", pkgId.Name, sel.Sel.Name, strings.Join(argStrs, ", "))
				}
			}

			if funId, ok := e.Fun.(*ast.Ident); ok && !castTypes[funId.Name] && funId.Name != "len" {
				var argStrs []string
				for _, arg := range e.Args {
					if id, ok := arg.(*ast.Ident); ok && id.Name == "ctx" {
						continue
					}
					argStrs = append(argStrs, extractArg(arg))
				}
				if ext := proc.ResolveCallName(e); ext != "" {
					return fmt.Sprintf("%s(%s)", ext, strings.Join(argStrs, ", "))
				}
				return fmt.Sprintf("%s(%s)", funId.Name, strings.Join(argStrs, ", "))
			}
		}
		return "''"
	}

	varComments := make(map[string]string)
	returnFieldTypes := extractReturnStructFieldTypes(proc)
	topLevelInitedVars := make(map[string]bool)
	resVarTypes := make(map[string]string)
	declareVar := func(name string, typeNode ast.Expr, valExpr ast.Expr) {
		if declaredVars[name] || name == "res" || name == "err" || name == "_" || name == "tx" || name == "ctx" ||
			isGormDBTypeExpr(typeNode) || isContextTypeExpr(typeNode) || isContextCallExpr(valExpr) || isSQLRowsTypeExpr(typeNode) ||
			varCtx.isNonScalarVar(name) {
			return
		}
		declaredVars[name] = true
		localVarMap[name] = true

		typ, isPtr := resolveSQLVarTypeWithProc(proc, typeNode, valExpr, name, "postgres", varSQLTypes)
		if retTyp, ok := returnFieldTypes[name]; ok {
			typ = retTyp
		}
		varSQLTypes[name] = typ
		resVarTypes[name] = typ

		isAddr := false
		if u, ok := valExpr.(*ast.UnaryExpr); ok && u.Op == token.AND {
			isAddr = true
		}

		def := ""
		if !isPtr && !isAddr {
			if valExpr != nil {
				if _, ok := valExpr.(*ast.BasicLit); ok {
					def = " := " + extractArg(valExpr)
				} else if id, ok := valExpr.(*ast.Ident); ok && (id.Name == "true" || id.Name == "false") {
					def = " := " + strings.ToUpper(id.Name)
				}
			}
			if def == "" {
				if zeroVal := defaultZeroValueForSQLType(typ); zeroVal != "" {
					def = " := " + zeroVal
				}
			}
		}
		varDecls.WriteString(fmt.Sprintf("\t%s %s%s;%s\n", "v_"+name, typ, def, varComments[name]))
	}

	var resFields []string
	resFieldSet := make(map[string]bool)
	hasResFieldAssignments := false
	if fn.Body != nil {
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if hasResFieldAssignments {
				return false
			}
			switch node := n.(type) {
			case *ast.AssignStmt:
				for _, l := range node.Lhs {
					if sel, ok := l.(*ast.SelectorExpr); ok {
						if xId, ok := sel.X.(*ast.Ident); ok && (xId.Name == "res" || (varCtx.ReturnVarNames[xId.Name] && varCtx.ReturnStruct != nil)) {
							hasResFieldAssignments = true
							return false
						}
					} else if id, ok := l.(*ast.Ident); ok && (id.Name == "res" || (varCtx.ReturnVarNames[id.Name] && varCtx.ReturnStruct != nil)) && len(node.Rhs) > 0 {
						if _, ok := node.Rhs[0].(*ast.CompositeLit); ok {
							hasResFieldAssignments = true
							return false
						}
					}
				}
			case *ast.ReturnStmt:
				for _, r := range node.Results {
					if _, ok := r.(*ast.CompositeLit); ok {
						hasResFieldAssignments = true
						return false
					}
				}
			}
			return true
		})
	}
	hasEmittedSelect := false
	emittedResSelect := false
	emitResFieldsSelect := func() {
		if len(resFields) == 0 || emittedResSelect {
			return
		}
		var selectCols []string
		for _, field := range resFields {
			selectCols = append(selectCols, fmt.Sprintf("v_%s AS %s", field, field))
		}
		bodyBuf.WriteString(fmt.Sprintf("RETURN QUERY SELECT %s;\n", strings.Join(selectCols, ", ")))
		emittedResSelect = true
		hasEmittedSelect = true
	}
	overwrittenQueries := findOverwrittenReturnQueries(fn.Body, varCtx)
	var emittedReturnQueryCols []returnColSpec

	emitQueryWithOpts := func(expr ast.Expr, lhsDestName string, resultVarName string) bool {
		pqs := parseGormQueryChains(proc, expr, lhsDestName, "postgres", varCtx, extractArg, declareStructField)
		if len(pqs) == 0 {
			return false
		}
		raVar := ""
		if resultVarName != "" && varCtx.GormResultNeedsRowsAffected[resultVarName] {
			flat := resultVarName + "_RowsAffected"
			if !declaredVars[flat] {
				declaredVars[flat] = true
				localVarMap[flat] = true
				varSQLTypes[flat] = "BIGINT"
				varDecls.WriteString(fmt.Sprintf("\tv_%s BIGINT := 0;\n", flat))
			}
			raVar = "v_" + flat
		} else if resultVarName == "" && varCtx.NeedsLastQueryRowsAffected {
			flat := "err_RowsAffected"
			if !declaredVars[flat] {
				declaredVars[flat] = true
				localVarMap[flat] = true
				varSQLTypes[flat] = "BIGINT"
				varDecls.WriteString(fmt.Sprintf("\tv_%s BIGINT := 0;\n", flat))
			}
			raVar = "v_" + flat
		}
		for idx, pq := range pqs {
			curRA := ""
			if idx == len(pqs)-1 && pq.Kind != gormQueryCursor {
				curRA = raVar
			}
			switch pq.Kind {
			case gormQueryCursor:
				if lhsDestName != "" {
					cursorQueries[lhsDestName] = pq.SQL
				}
			case gormQuerySelectInto:
				emitPostgresSelectIntoQuery(&bodyBuf, pq.SQL, pq.IntoVars, pq.IsMultiline, curRA)
			case gormQuerySelectResult:
				trimmedQuery := strings.TrimSpace(pq.SQL)
				isNonReturnedResult := len(resFields) > 0 || hasResFieldAssignments ||
					overwrittenQueries[expr] ||
					(analysis != nil && !analysis.ReturnsResult) ||
					(analysis != nil && analysis.ReturnsResult && varCtx.ReturnStruct == nil && pq.DestName != "" && !varCtx.ReturnVarNames[pq.DestName]) ||
					(analysis != nil && analysis.ReturnsResult && varCtx.ReturnStruct != nil && pq.DestName != "" && !varCtx.ReturnVarNames[pq.DestName])
				if isNonReturnedResult {
					if len(resFields) > 0 && !emittedResSelect {
						emitResFieldsSelect()
					}
					if strings.HasPrefix(strings.ToUpper(trimmedQuery), "SELECT") {
						rest := strings.TrimSpace(trimmedQuery[len("SELECT"):])
						bodyBuf.WriteString("PERFORM " + rest + ";\n")
					} else {
						bodyBuf.WriteString(trimmedQuery + ";\n")
					}
				} else {
					bodyBuf.WriteString("RETURN QUERY " + trimmedQuery + ";\n")
					hasEmittedSelect = true
					if len(pq.ResultCols) > 0 {
						emittedReturnQueryCols = pq.ResultCols
					}
				}
				if curRA != "" {
					bodyBuf.WriteString(fmt.Sprintf("GET DIAGNOSTICS %s = ROW_COUNT;\n", curRA))
				}
			case gormQueryExec:
				bodyBuf.WriteString(pq.SQL + ";\n")
				if curRA != "" {
					bodyBuf.WriteString(fmt.Sprintf("GET DIAGNOSTICS %s = ROW_COUNT;\n", curRA))
				}
			}
		}
		return true
	}
	emitQuery := func(expr ast.Expr) bool {
		return emitQueryWithOpts(expr, "", "")
	}

	// Emit procedure doc comments (excluding //gorm:... directives) at the top of BEGIN
	if proc.Func != nil && proc.Func.Doc != nil {
		var docLines []string
		for _, c := range proc.Func.Doc.List {
			docLines = append(docLines, c.Text)
		}
		if sqlComments := formatSQLCommentLines(strings.Join(docLines, "\n")); sqlComments != "" {
			bodyBuf.WriteString(sqlComments)
		}
	}

	// Pre-collect variable declarations and their comments from function body
	if fn.Body != nil {
		for _, topStmt := range fn.Body.List {
			if ds, ok := topStmt.(*ast.DeclStmt); ok {
				if gen, ok := ds.Decl.(*ast.GenDecl); ok && gen.Tok == token.VAR {
					for _, spec := range gen.Specs {
						if vs, ok := spec.(*ast.ValueSpec); ok {
							for _, n := range vs.Names {
								topLevelInitedVars[n.Name] = true
							}
						}
					}
				}
			}
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if gen, ok := n.(*ast.GenDecl); ok && gen.Tok == token.VAR {
				for _, spec := range gen.Specs {
					if vSpec, ok := spec.(*ast.ValueSpec); ok {
						cg := vSpec.Comment
						if cg == nil {
							cg = vSpec.Doc
						}
						if cg == nil && len(gen.Specs) == 1 {
							cg = gen.Doc
						}
						commentStr := formatInlineVarComment(cg)
						var val ast.Expr
						if len(vSpec.Values) > 0 {
							val = vSpec.Values[0]
						}
						for _, name := range vSpec.Names {
							if commentStr != "" && varComments[name.Name] == "" {
								varComments[name.Name] = commentStr
							}
							declareVar(name.Name, vSpec.Type, val)
						}
					}
				}
			} else if assign, ok := n.(*ast.AssignStmt); ok && assign.Tok == token.DEFINE {
				for i, lhs := range assign.Lhs {
					if id, ok := lhs.(*ast.Ident); ok {
						var rhs ast.Expr
						if i < len(assign.Rhs) {
							rhs = assign.Rhs[i]
						}
						declareVar(id.Name, nil, rhs)
					}
				}
			}
			return true
		})
	}

	var loopStack []loopContext
	loopSeq := 0
	inSwitchDepth := 0
	stmtDepth := 0
	inTxBody := false
	scalarRetExpr := ""

	var walkStmt func(stmt ast.Stmt)

	emitTxClosure := func(expr ast.Expr) bool {
		if sel, ok := expr.(*ast.SelectorExpr); ok && sel.Sel.Name == "Error" {
			expr = sel.X
		}
		call, ok := expr.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return false
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Transaction" {
			return false
		}
		lit, ok := call.Args[0].(*ast.FuncLit)
		if !ok || lit.Body == nil {
			return false
		}
		prevInTx := inTxBody
		inTxBody = true
		for idx, st := range lit.Body.List {
			if idx == len(lit.Body.List)-1 {
				if ret, ok := st.(*ast.ReturnStmt); ok {
					if len(ret.Results) == 0 {
						continue
					}
					if len(ret.Results) == 1 {
						if id, ok := ret.Results[0].(*ast.Ident); ok && (id.Name == "nil" || id.Name == "err") {
							continue
						}
					}
				}
			}
			walkStmt(st)
		}
		inTxBody = prevInTx
		return true
	}

	walkStmt = func(stmt ast.Stmt) {
		switch s := stmt.(type) {
		case *ast.BlockStmt:
			for _, bs := range s.List {
				walkStmt(bs)
			}
		case *ast.IncDecStmt:
			op := "+"
			if s.Tok == token.DEC {
				op = "-"
			}
			target := extractArg(s.X)
			bodyBuf.WriteString(fmt.Sprintf("%s := %s %s 1;\n", target, target, op))
		case *ast.DeferStmt:
			// defer rows.Close() is handled automatically by PostgreSQL FOR ... IN SELECT LOOP
			return
		case *ast.DeclStmt:
			if gen, ok := s.Decl.(*ast.GenDecl); ok {
				for _, spec := range gen.Specs {
					if vSpec, ok := spec.(*ast.ValueSpec); ok {
						for idx, name := range vSpec.Names {
							var val ast.Expr
							if idx < len(vSpec.Values) {
								val = vSpec.Values[idx]
							} else if len(vSpec.Values) > 0 {
								val = vSpec.Values[0]
							}
							if name.Name == "ctx" || isContextTypeExpr(vSpec.Type) || isContextCallExpr(val) {
								continue
							}
							if val != nil && isNonTerminalGormBuilderExpr(val) {
								varCtx.SubqueryVars[name.Name] = val
								continue
							}
							if val != nil && isGormDBResultCallExpr(val) {
								emitQueryWithOpts(val, "", name.Name)
								continue
							}
							if val != nil && isGormRowsCallExpr(val) {
								emitQueryWithOpts(val, name.Name, "")
								continue
							}
							declareVar(name.Name, vSpec.Type, val)
							if ls := varCtx.LocalStructs[name.Name]; ls != nil {
								if val != nil {
									litExpr := val
									if u, ok := litExpr.(*ast.UnaryExpr); ok && u.Op == token.AND {
										litExpr = u.X
									}
									if comp, ok := litExpr.(*ast.CompositeLit); ok {
										recordStructPKInitFromCompLit(varCtx, name.Name, ls, comp, extractArg)
										for _, elt := range comp.Elts {
											if kv, ok := elt.(*ast.KeyValueExpr); ok {
												if keyId, ok := kv.Key.(*ast.Ident); ok {
													if fi, ok := ls.FieldByGo[keyId.Name]; ok {
														declareStructField(name.Name, fi)
														bodyBuf.WriteString(fmt.Sprintf("v_%s_%s := %s;\n", name.Name, keyId.Name, extractArg(kv.Value)))
													} else if assoc, ok := ls.Associations[keyId.Name]; ok && assoc.TargetStruct != nil {
														if subComp, ok := isStructLitExpr(kv.Value); ok {
															for _, sElt := range subComp.Elts {
																if skv, ok := sElt.(*ast.KeyValueExpr); ok {
																	if skId, ok := skv.Key.(*ast.Ident); ok {
																		if sfi, ok := assoc.TargetStruct.FieldByGo[skId.Name]; ok {
																			declareStructField(name.Name+"_"+keyId.Name, sfi)
																			bodyBuf.WriteString(fmt.Sprintf("v_%s_%s_%s := %s;\n", name.Name, keyId.Name, skId.Name, extractArg(skv.Value)))
																		}
																	}
																}
															}
														}
													} else {
														bodyBuf.WriteString(fmt.Sprintf("v_%s_%s := %s;\n", name.Name, keyId.Name, extractArg(kv.Value)))
													}
												}
											}
										}
									}
								}
								continue
							}
							if varCtx.isNonScalarVar(name.Name) {
								continue
							}
							if name.Name != "_" && name.Name != "res" && name.Name != "err" && name.Name != "tx" && !isGormDBTypeExpr(vSpec.Type) && val != nil {
								if isNonLiteralVarInit(val) || len(loopStack) > 0 || !topLevelInitedVars[name.Name] {
									bodyBuf.WriteString(fmt.Sprintf("v_%s := %s;\n", name.Name, extractArg(val)))
								}
							}
						}
					}
				}
			}
		case *ast.AssignStmt:
			if len(s.Rhs) == 1 && emitTxClosure(s.Rhs[0]) {
				return
			}
			if len(s.Lhs) > 0 && len(s.Rhs) == 1 {
				if id, ok := s.Lhs[0].(*ast.Ident); ok {
					if id.Name == "ctx" && isContextCallExpr(s.Rhs[0]) {
						return
					}
					if _, isMap := isMapLitExpr(s.Rhs[0]); isMap && varCtx.MapDestVars[id.Name] {
						return
					}
					if comp, isSlice := isSliceLitExpr(s.Rhs[0], nil); isSlice {
						varCtx.LocalSliceLits[id.Name] = comp
						return
					}
					if isNonTerminalGormBuilderExpr(s.Rhs[0]) {
						varCtx.SubqueryVars[id.Name] = s.Rhs[0]
						return
					}
					if isGormRowsCallExpr(s.Rhs[0]) {
						emitQueryWithOpts(s.Rhs[0], id.Name, "")
						return
					}
					if isGormDBResultCallExpr(s.Rhs[0]) {
						emitQueryWithOpts(s.Rhs[0], "", id.Name)
						return
					}
					if _, isGen, okChain := collectGormChainSteps(s.Rhs[0]); okChain && isGen {
						if emitQueryWithOpts(s.Rhs[0], id.Name, "") {
							return
						}
					}
				}
			}
			if len(s.Lhs) > 0 {
				if id, ok := s.Lhs[0].(*ast.Ident); ok && (id.Name == "_" || id.Name == "err") {
					if len(s.Rhs) > 0 {
						if emitQuery(s.Rhs[0]) {
							return
						}
						if call, ok := s.Rhs[0].(*ast.CallExpr); ok {
							if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
								if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "gormproc" && sel.Sel.Name == "SelectInto" {
									emitPostgresSelectInto(&bodyBuf, call, extractArg)
									return
								}
								args := []string{}
								for _, arg := range call.Args {
									if idArg, ok := arg.(*ast.Ident); ok && idArg.Name == "ctx" {
										continue
									}
									args = append(args, extractArg(arg))
								}
								subName := resolveSubProcCallName(proc, call, sel.Sel.Name)
								bodyBuf.WriteString(formatCallStmt(subName, args))
								return
							} else if fnId, ok := call.Fun.(*ast.Ident); ok {
								args := []string{}
								for _, arg := range call.Args {
									if idArg, ok := arg.(*ast.Ident); ok && idArg.Name == "ctx" {
										continue
									}
									args = append(args, extractArg(arg))
								}
								subName := resolveSubProcCallName(proc, call, fnId.Name)
								bodyBuf.WriteString(formatCallStmt(subName, args))
								return
							}
						}
					}
					// Blank identifier (_ = val) or err assignment: ignore in SQL
					return
				}
			}

			var lhs string
			if len(s.Lhs) > 0 {
				lhsExpr := s.Lhs[0]
				if star, ok := lhsExpr.(*ast.StarExpr); ok {
					lhsExpr = star.X
				}
				if id, ok := lhsExpr.(*ast.Ident); ok {
					if ls := varCtx.LocalStructs[id.Name]; ls != nil && len(s.Rhs) > 0 {
						rhsExpr := s.Rhs[0]
						if u, ok := rhsExpr.(*ast.UnaryExpr); ok && u.Op == token.AND {
							rhsExpr = u.X
						}
						if comp, ok := rhsExpr.(*ast.CompositeLit); ok {
							recordStructPKInitFromCompLit(varCtx, id.Name, ls, comp, extractArg)
							for _, elt := range comp.Elts {
								if kv, ok := elt.(*ast.KeyValueExpr); ok {
									if keyId, ok := kv.Key.(*ast.Ident); ok {
										if fi, ok := ls.FieldByGo[keyId.Name]; ok {
											declareStructField(id.Name, fi)
											bodyBuf.WriteString(fmt.Sprintf("v_%s_%s := %s;\n", id.Name, keyId.Name, extractArg(kv.Value)))
										} else if assoc, ok := ls.Associations[keyId.Name]; ok && assoc.TargetStruct != nil {
											if subComp, ok := isStructLitExpr(kv.Value); ok {
												for _, sElt := range subComp.Elts {
													if skv, ok := sElt.(*ast.KeyValueExpr); ok {
														if skId, ok := skv.Key.(*ast.Ident); ok {
															if sfi, ok := assoc.TargetStruct.FieldByGo[skId.Name]; ok {
																declareStructField(id.Name+"_"+keyId.Name, sfi)
																bodyBuf.WriteString(fmt.Sprintf("v_%s_%s_%s := %s;\n", id.Name, keyId.Name, skId.Name, extractArg(skv.Value)))
															}
														}
													}
												}
											}
										} else {
											bodyBuf.WriteString(fmt.Sprintf("v_%s_%s := %s;\n", id.Name, keyId.Name, extractArg(kv.Value)))
										}
									}
								}
							}
							return
						}
					}
					if (id.Name == "res" || (varCtx.ReturnVarNames[id.Name] && varCtx.ReturnStruct != nil)) && len(s.Rhs) > 0 {
						if comp, ok := s.Rhs[0].(*ast.CompositeLit); ok {
							for _, elt := range comp.Elts {
								if kv, ok := elt.(*ast.KeyValueExpr); ok {
									if keyId, ok := kv.Key.(*ast.Ident); ok {
										fieldName := keyId.Name
										if !resFieldSet[fieldName] {
											resFieldSet[fieldName] = true
											resFields = append(resFields, fieldName)
										}
										if !declaredVars[fieldName] {
											declareVar(fieldName, nil, kv.Value)
										}
										val := extractArg(kv.Value)
										bodyBuf.WriteString(fmt.Sprintf("v_%s := %s;\n", fieldName, val))
									}
								}
							}
							return
						}
					}
					if s.Tok == token.DEFINE {
						localVarMap[id.Name] = true
					}
					if paramMap[id.Name] || (!localVarMap[id.Name] && (strings.HasPrefix(id.Name, "io_") || strings.HasPrefix(id.Name, "o_") || strings.HasPrefix(id.Name, "i_"))) {
						lhs = "p_" + id.Name
					} else {
						lhs = "v_" + id.Name
					}
				} else if sel, ok := lhsExpr.(*ast.SelectorExpr); ok {
					fieldName := sel.Sel.Name
					if xId, ok := sel.X.(*ast.Ident); ok {
						if ls := varCtx.LocalStructs[xId.Name]; ls != nil {
							if fi, ok := ls.FieldByGo[fieldName]; ok {
								declareStructField(xId.Name, fi)
							}
							if _, pkGo := primaryKeyColumn(ls, false); pkGo == fieldName && len(s.Rhs) > 0 {
								if isZeroLitExpr(s.Rhs[0]) {
									delete(varCtx.StructPKInit, xId.Name)
								} else {
									varCtx.StructPKInit[xId.Name] = extractArg(s.Rhs[0])
								}
							}
							lhs = "v_" + xId.Name + "_" + fieldName
						} else {
							lhs = "v_" + fieldName
							// Track struct result assignments (e.g. res.RoundID = ...)
							if xId.Name == "res" || (varCtx.ReturnVarNames[xId.Name] && varCtx.ReturnStruct != nil) {
								if !resFieldSet[fieldName] {
									resFieldSet[fieldName] = true
									resFields = append(resFields, fieldName)
								}
								if !declaredVars[fieldName] {
									var rhs ast.Expr
									if len(s.Rhs) > 0 {
										rhs = s.Rhs[0]
									}
									declareVar(fieldName, nil, rhs)
								}
							}
						}
					} else {
						lhs = "v_" + fieldName
					}
				}
			}

			// Intercept gormproc calls
			if len(s.Rhs) > 0 {
				if call, ok := s.Rhs[0].(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
						if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "gormproc" {
							if sel.Sel.Name == "JSONExtractString" {
								arg1 := extractArg(call.Args[0])
								arg2 := extractArg(call.Args[1])
								bodyBuf.WriteString(fmt.Sprintf("%s := %s ->> %s;\n", lhs, arg1, arg2))
								return
							} else if sel.Sel.Name == "JSONLength" {
								arg1 := extractArg(call.Args[0])
								bodyBuf.WriteString(fmt.Sprintf("%s := jsonb_array_length((%s)::jsonb);\n", lhs, arg1))
								return
							} else if sel.Sel.Name == "RowCount" {
								bodyBuf.WriteString(fmt.Sprintf("GET DIAGNOSTICS %s = ROW_COUNT;\n", lhs))
								return
							}
						}
					}
				}

				// Normal or compound assignment
				val := extractArg(s.Rhs[0])
				switch s.Tok {
				case token.ADD_ASSIGN:
					bodyBuf.WriteString(fmt.Sprintf("%s := %s + (%s);\n", lhs, lhs, val))
				case token.SUB_ASSIGN:
					bodyBuf.WriteString(fmt.Sprintf("%s := %s - (%s);\n", lhs, lhs, val))
				case token.MUL_ASSIGN:
					bodyBuf.WriteString(fmt.Sprintf("%s := %s * (%s);\n", lhs, lhs, val))
				case token.QUO_ASSIGN:
					bodyBuf.WriteString(fmt.Sprintf("%s := %s / (%s);\n", lhs, lhs, val))
				default:
					bodyBuf.WriteString(fmt.Sprintf("%s := %s;\n", lhs, val))
				}
			}
		case *ast.ForStmt:
			// Check for SQL cursor loop: `for rows.Next() { rows.Scan(...); ... }`
			if rowsVar := extractRowsNextVar(s.Cond); rowsVar != "" {
				if cursorSQL, ok := cursorQueries[rowsVar]; ok && s.Body != nil {
					cursorSeq++
					recVar := fmt.Sprintf("v_rec_%s", rowsVar)
					loopLabel := fmt.Sprintf("cur_%s_loop", rowsVar)
					if cursorSeq > 1 {
						recVar = fmt.Sprintf("v_rec_%s_%d", rowsVar, cursorSeq)
						loopLabel = fmt.Sprintf("cur_%s_%d_loop", rowsVar, cursorSeq)
					}
					varDecls.WriteString(fmt.Sprintf("\t%s RECORD;\n", recVar))

					var scanVars []string
					scanStmtIdx := -1
					for idx, bs := range s.Body.List {
						if vars, matched := extractRowsScanStmt(bs, rowsVar, cursorSQL, varCtx, extractArg, declareStructField); matched {
							scanVars = vars
							scanStmtIdx = idx
							break
						}
					}

					cols := splitSelectTopLevelColumns(cursorSQL)
					needsLabel := hasLoopBranchStmt(s.Body)
					stmtDepth++
					if needsLabel {
						loopStack = append(loopStack, loopContext{label: loopLabel})
						bodyBuf.WriteString(fmt.Sprintf("<<%s>>\nFOR %s IN %s LOOP\n", loopLabel, recVar, cursorSQL))
					} else {
						bodyBuf.WriteString(fmt.Sprintf("FOR %s IN %s LOOP\n", recVar, cursorSQL))
					}
					for i, sv := range scanVars {
						if i < len(cols) {
							colAlias := extractColumnAliasOrName(cols[i])
							if colAlias != "" {
								bodyBuf.WriteString(fmt.Sprintf("%s := %s.%s;\n", sv, recVar, colAlias))
							}
						}
					}
					for idx, bs := range s.Body.List {
						if idx == scanStmtIdx {
							continue
						}
						walkStmt(bs)
					}
					if needsLabel {
						loopStack = loopStack[:len(loopStack)-1]
						bodyBuf.WriteString(fmt.Sprintf("END LOOP %s;\n", loopLabel))
					} else {
						bodyBuf.WriteString("END LOOP;\n")
					}
					stmtDepth--
					return
				}
			}

			if initAssign, ok := s.Init.(*ast.AssignStmt); ok {
				if id, ok := initAssign.Lhs[0].(*ast.Ident); ok {
					loopVar := "v_" + id.Name
					val := extractArg(initAssign.Rhs[0])
					bodyBuf.WriteString(fmt.Sprintf("%s := %s;\n", loopVar, val))
				}
			}

			postSQL := ""
			if postInc, ok := s.Post.(*ast.IncDecStmt); ok {
				if id, ok := postInc.X.(*ast.Ident); ok {
					if op := postInc.Tok.String()[:1]; op == "+" || op == "-" {
						postSQL = fmt.Sprintf("v_%s := v_%s %s 1;\n", id.Name, id.Name, op)
					}
				}
			} else if postAssign, ok := s.Post.(*ast.AssignStmt); ok && len(postAssign.Lhs) > 0 && len(postAssign.Rhs) > 0 {
				target := extractArg(postAssign.Lhs[0])
				val := extractArg(postAssign.Rhs[0])
				switch postAssign.Tok {
				case token.ADD_ASSIGN:
					postSQL = fmt.Sprintf("%s := %s + (%s);\n", target, target, val)
				case token.SUB_ASSIGN:
					postSQL = fmt.Sprintf("%s := %s - (%s);\n", target, target, val)
				default:
					postSQL = fmt.Sprintf("%s := %s;\n", target, val)
				}
			}

			needsLabel := hasLoopBranchStmt(s.Body)
			stmtDepth++
			if needsLabel {
				loopSeq++
				label := fmt.Sprintf("loop_%d", loopSeq)
				loopStack = append(loopStack, loopContext{label: label, postSQL: postSQL})
				bodyBuf.WriteString(fmt.Sprintf("<<%s>>\nWHILE %s LOOP\n", label, extractArg(s.Cond)))
				walkStmt(s.Body)
				loopStack = loopStack[:len(loopStack)-1]
				bodyBuf.WriteString(postSQL)
				bodyBuf.WriteString(fmt.Sprintf("END LOOP %s;\n", label))
			} else {
				bodyBuf.WriteString("WHILE " + extractArg(s.Cond) + " LOOP\n")
				walkStmt(s.Body)
				bodyBuf.WriteString(postSQL)
				bodyBuf.WriteString("END LOOP;\n")
			}
			stmtDepth--
		case *ast.BranchStmt:
			if s.Tok == token.CONTINUE && len(loopStack) > 0 {
				top := loopStack[len(loopStack)-1]
				if top.postSQL != "" {
					bodyBuf.WriteString(top.postSQL)
				}
				bodyBuf.WriteString(fmt.Sprintf("CONTINUE %s;\n", top.label))
			} else if s.Tok == token.BREAK && (inSwitchDepth == 0 || s.Label != nil) && len(loopStack) > 0 {
				top := loopStack[len(loopStack)-1]
				bodyBuf.WriteString(fmt.Sprintf("EXIT %s;\n", top.label))
			}
		case *ast.SwitchStmt:
			inSwitchDepth++
			stmtDepth++
			tag := extractArg(s.Tag)
			bodyBuf.WriteString(fmt.Sprintf("CASE %s\n", tag))
			walkStmt(s.Body)
			bodyBuf.WriteString("END CASE;\n")
			stmtDepth--
			inSwitchDepth--
		case *ast.CaseClause:
			if len(s.List) > 0 {
				var conds []string
				for _, expr := range s.List {
					conds = append(conds, extractArg(expr))
				}
				bodyBuf.WriteString(fmt.Sprintf("WHEN %s THEN\n", strings.Join(conds, ", ")))
			} else {
				bodyBuf.WriteString("ELSE\n")
			}
			for _, stmt := range s.Body {
				walkStmt(stmt)
			}
		case *ast.IfStmt:
			handledInit := false
			if s.Init != nil {
				if assign, ok := s.Init.(*ast.AssignStmt); ok {
					if len(assign.Rhs) > 0 {
						if emitTxClosure(assign.Rhs[0]) {
							handledInit = true
						} else if emitQuery(assign.Rhs[0]) {
							handledInit = true
						} else if call, ok := assign.Rhs[0].(*ast.CallExpr); ok {
							if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
								if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "gormproc" && sel.Sel.Name == "SelectInto" {
									if emitPostgresSelectInto(&bodyBuf, call, extractArg) {
										handledInit = true
									}
								} else {
									args := []string{}
									for _, arg := range call.Args {
										if id, ok := arg.(*ast.Ident); ok && id.Name == "ctx" {
											continue
										}
										args = append(args, extractArg(arg))
									}
									subName := resolveSubProcCallName(proc, call, sel.Sel.Name)
									bodyBuf.WriteString(formatCallStmt(subName, args))
									handledInit = true
								}
							} else if id, ok := call.Fun.(*ast.Ident); ok {
								args := []string{}
								for _, arg := range call.Args {
									if id, ok := arg.(*ast.Ident); ok && id.Name == "ctx" {
										continue
									}
									args = append(args, extractArg(arg))
								}
								subName := resolveSubProcCallName(proc, call, id.Name)
								bodyBuf.WriteString(formatCallStmt(subName, args))
								handledInit = true
							}
						}
					}
				}
			}

			// If init handled a query/subprocedure (or standalone err check) and condition is standard error check, omit empty IF block
			if (handledInit || s.Init == nil) && isErrCheck(s.Cond) && isBoilerplateErrorReturn(s.Body) && s.Else == nil {
				return
			}

			cond := cleanErrCondition(s.Cond)
			if id, ok := cond.(*ast.Ident); ok && strings.EqualFold(id.Name, "TRUE") {
				walkStmt(s.Body)
				return
			}

			bodyBuf.WriteString("IF " + extractArg(cond))
			bodyBuf.WriteString(" THEN\n")
			stmtDepth++
			walkStmt(s.Body)

			if s.Else != nil {
				bodyBuf.WriteString("ELSE\n")
				walkStmt(s.Else)
			}
			stmtDepth--
			bodyBuf.WriteString("END IF;\n")

		case *ast.ReturnStmt:
			if len(s.Results) == 1 && emitTxClosure(s.Results[0]) {
				return
			}
			emittedSignalOrQuery := false
			isErrReturn := false
			if len(s.Results) > 0 {
				if id, ok := s.Results[len(s.Results)-1].(*ast.Ident); ok && id.Name == "err" {
					isErrReturn = true
				}
			}
			for idx, res := range s.Results {
				if emitQuery(res) {
					emittedSignalOrQuery = true
					continue
				}
				if comp, ok := res.(*ast.CompositeLit); ok {
					for _, elt := range comp.Elts {
						if kv, ok := elt.(*ast.KeyValueExpr); ok {
							if keyId, ok := kv.Key.(*ast.Ident); ok {
								fieldName := keyId.Name
								if !resFieldSet[fieldName] {
									resFieldSet[fieldName] = true
									resFields = append(resFields, fieldName)
								}
								if !declaredVars[fieldName] {
									declareVar(fieldName, nil, kv.Value)
								}
								val := extractArg(kv.Value)
								bodyBuf.WriteString(fmt.Sprintf("v_%s := %s;\n", fieldName, val))
							}
						}
					}
					continue
				}
				if call, ok := res.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
						if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "gormproc" && sel.Sel.Name == "SignalError" && len(call.Args) >= 2 {
							if lit, ok := call.Args[1].(*ast.BasicLit); ok {
								msg := strings.Trim(lit.Value, "\"'`")
								bodyBuf.WriteString(fmt.Sprintf("RAISE EXCEPTION '%s' USING ERRCODE = '45000';\n", strings.ReplaceAll(msg, "'", "''")))
							} else {
								bodyBuf.WriteString(fmt.Sprintf("RAISE EXCEPTION '%%', %s USING ERRCODE = '45000';\n", extractArg(call.Args[1])))
							}
							emittedSignalOrQuery = true
							continue
						}
						if sel.Sel.Name == "New" || sel.Sel.Name == "Errorf" {
							if len(call.Args) > 0 {
								if lit, ok := call.Args[0].(*ast.BasicLit); ok {
									msg := strings.Trim(lit.Value, "\"'`")
									bodyBuf.WriteString(fmt.Sprintf("RAISE EXCEPTION '%s';\n", strings.ReplaceAll(msg, "'", "''")))
									emittedSignalOrQuery = true
								}
							}
							continue
						}
					}
				}
				if idx == 0 && analysis != nil && analysis.ReturnsResult {
					if id, ok := res.(*ast.Ident); !ok || (id.Name != "res" && id.Name != "nil" && id.Name != "err" && !varCtx.SliceVars[id.Name] && !(varCtx.ReturnVarNames[id.Name] && varCtx.ReturnStruct != nil)) {
						scalarRetExpr = extractArg(res)
					}
				}
			}
			if stmtDepth > 0 && !emittedSignalOrQuery && !isErrReturn && !inTxBody {
				if len(resFields) > 0 {
					var selectCols []string
					for _, field := range resFields {
						selectCols = append(selectCols, fmt.Sprintf("v_%s AS %s", field, field))
					}
					bodyBuf.WriteString(fmt.Sprintf("RETURN QUERY SELECT %s;\n", strings.Join(selectCols, ", ")))
					hasEmittedSelect = true
				}
				bodyBuf.WriteString("RETURN;\n")
			}
		case *ast.ExprStmt:
			if emitTxClosure(s.X) {
				return
			}
			if emitQuery(s.X) {
				return
			}
			if call, ok := s.X.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "__gormproc_comment__" {
					if len(call.Args) == 1 {
						if lit, ok := call.Args[0].(*ast.BasicLit); ok {
							if text, err := strconv.Unquote(lit.Value); err == nil {
								bodyBuf.WriteString(formatSQLCommentLines(text))
							}
						}
					}
					return
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
					if xId, ok := sel.X.(*ast.Ident); ok && varCtx.CursorVars[xId.Name] && sel.Sel.Name == "Close" {
						return
					}
					if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "gormproc" {
						if sel.Sel.Name == "SelectInto" {
							emitPostgresSelectInto(&bodyBuf, call, extractArg)
						}
					} else {
						args := []string{}
						for _, arg := range call.Args {
							if id, ok := arg.(*ast.Ident); ok && id.Name == "ctx" {
								continue
							}
							args = append(args, extractArg(arg))
						}
						subName := resolveSubProcCallName(proc, call, sel.Sel.Name)
						bodyBuf.WriteString(formatCallStmt(subName, args))
					}
				} else if id, ok := call.Fun.(*ast.Ident); ok {
					args := []string{}
					for _, arg := range call.Args {
						if id, ok := arg.(*ast.Ident); ok && id.Name == "ctx" {
							continue
						}
						args = append(args, extractArg(arg))
					}
					subName := resolveSubProcCallName(proc, call, id.Name)
					bodyBuf.WriteString(formatCallStmt(subName, args))
				}
			}
		}
	}

	if fn.Body != nil {
		for _, stmt := range fn.Body.List {
			walkStmt(stmt)
		}
	}

	// If struct fields were assigned (e.g. res.RoundID = ...) and the struct result RETURN QUERY SELECT hasn't been emitted yet,
	// emit the result projection RETURN QUERY SELECT statement so PostgreSQL returns the row cleanly.
	if len(resFields) > 0 && !emittedResSelect {
		emitResFieldsSelect()
	} else if analysis != nil && analysis.ReturnsResult && !hasEmittedSelect && scalarRetExpr != "" && scalarRetExpr != "NULL" && scalarRetExpr != "''" {
		bodyBuf.WriteString(fmt.Sprintf("RETURN QUERY SELECT %s AS result;\n", scalarRetExpr))
		hasEmittedSelect = true
	}

	var finalBuf bytes.Buffer
	retCols := extractPostgresReturnColumns(proc, resFields, resVarTypes)
	if len(emittedReturnQueryCols) > 0 && len(resFields) == 0 {
		retCols = emittedReturnQueryCols
	}
	if (analysis != nil && analysis.ReturnsResult) && (len(retCols) > 0 || hasEmittedSelect) {
		var fnParams []string
		for _, p := range params {
			fnParams = append(fnParams, strings.TrimPrefix(p, "INOUT "))
		}
		if len(retCols) > 0 {
			var colSpecs []string
			for _, rc := range retCols {
				colSpecs = append(colSpecs, fmt.Sprintf("%s %s", rc.name, rc.sqlType))
			}
			finalBuf.WriteString(fmt.Sprintf("CREATE OR REPLACE FUNCTION\n%s(%s)\nRETURNS TABLE(%s)\nLANGUAGE plpgsql AS $$\n#variable_conflict use_column\n", funcName, strings.Join(fnParams, ", "), strings.Join(colSpecs, ", ")))
		} else {
			finalBuf.WriteString(fmt.Sprintf("CREATE OR REPLACE FUNCTION\n%s(%s)\nRETURNS SETOF RECORD\nLANGUAGE plpgsql AS $$\n#variable_conflict use_column\n", funcName, strings.Join(fnParams, ", ")))
		}
	} else {
		finalBuf.WriteString(fmt.Sprintf("CREATE OR REPLACE PROCEDURE\n%s(%s)\nLANGUAGE plpgsql AS $$\n#variable_conflict use_variable\n", funcName, strings.Join(params, ", ")))
	}
	if varDecls.Len() > 0 {
		finalBuf.WriteString("DECLARE\n")
		finalBuf.WriteString(varDecls.String())
	}
	finalBuf.WriteString("BEGIN\n")
	finalBuf.WriteString(bodyBuf.String())
	finalBuf.WriteString("END;\n$$;")

	return formatSQL(finalBuf.String()), nil
}
