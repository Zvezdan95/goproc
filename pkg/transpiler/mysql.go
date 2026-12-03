package transpiler

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/token"
	"strconv"
	"strings"

	"github.com/user/gormproc/pkg/parser"
)

func ToMySQL(proc *parser.Procedure, hash string) (string, error) {
	fn, err := parser.ResolveAndInline(proc)
	if err != nil {
		return "", err
	}
	if fn == nil {
		fn = proc.Func
	}

	var bodyBuf bytes.Buffer
	var declsBuf bytes.Buffer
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
					sqlType := resolveSQLParamType(field.Type, "mysql")
					varSQLTypes[name.Name] = sqlType
					dir := "IN"
					if isPtrParam {
						if strings.HasPrefix(name.Name, "o_") || strings.HasPrefix(name.Name, "out_") {
							dir = "OUT"
						} else if strings.HasPrefix(name.Name, "io_") || strings.HasPrefix(name.Name, "inout_") || isPtrParamAssigned(fn.Body, name.Name) {
							dir = "INOUT"
						}
					}
					params = append(params, fmt.Sprintf("%s p_%s %s", dir, name.Name, sqlType))
				}
			}
		}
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
				return "1"
			}
			if e.Name == "false" {
				return "0"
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
			if e.Name == "i" || e.Name == "m_i" || e.Name == "m_i2" || e.Name == "val" || e.Name == "absAmt" || e.Name == "fee" || e.Name == "jpCont" || e.Name == "mappedType" || e.Name == "amtNeg" || e.Name == "extAmount1" || e.Name == "extAmount2" || strings.HasPrefix(e.Name, "p_ext") {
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
			if strings.HasPrefix(e.Value, "`") {
				return "\"" + strings.Trim(e.Value, "`") + "\""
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
		case *ast.CallExpr:
			// 1. Check for Go type cast: e.g. uint64(x), uint32(x), float64(x)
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
					return "CHAR_LENGTH(" + extractArg(e.Args[0]) + ")"
				}
			}

			// 2. fmt.Sprintf formatting
			if sel, ok := e.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Sprintf" {
				if len(e.Args) >= 1 {
					if lit, ok := e.Args[0].(*ast.BasicLit); ok {
						format := strings.Trim(lit.Value, "\"")
						var strArgs []string
						for i := 1; i < len(e.Args); i++ {
							strArgs = append(strArgs, extractArg(e.Args[i]))
						}
						return formatToConcat(format, strArgs)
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
					switch sel.Sel.Name {
					case "JSONExtractFloat64", "JSONExtractString":
						return "JSON_UNQUOTE(JSON_EXTRACT(" + extractArg(e.Args[0]) + ", " + extractArg(e.Args[1]) + "))"
					case "JSONLength":
						path := "\"$\""
						if len(e.Args) > 1 {
							path = extractArg(e.Args[1])
						}
						return "JSON_LENGTH(" + extractArg(e.Args[0]) + ", " + path + ")"
					case "LastInsertID":
						return "LAST_INSERT_ID()"
					case "RowCount":
						return "ROW_COUNT()"
					case "CasinogameFeeCurrent":
						return "pokermem.CasinogameFeeCurrent(" + extractArg(e.Args[0]) + ")"
					case "CasinogameCalcJackpotContribution":
						return "casinodb.Casinogame_calcJackpotContribution(" + extractArg(e.Args[0]) + ", " + extractArg(e.Args[1]) + ")"
					case "JSONOverlaps":
						return "JSON_OVERLAPS(" + extractArg(e.Args[0]) + ", " + extractArg(e.Args[1]) + ")"
					case "GlobHasBits":
						return "pokermem.GlobHasBits(" + extractArg(e.Args[0]) + ", " + extractArg(e.Args[1]) + ")"
					case "FromJsonString":
						return "pokermem.FromJson_string(" + extractArg(e.Args[0]) + ", " + extractArg(e.Args[1]) + ")"
					case "FromJsonStringOptional":
						return "pokermem.FromJson_string_optional(" + extractArg(e.Args[0]) + ", " + extractArg(e.Args[1]) + ")"
					case "FromJsonInt64Optional":
						return "pokermem.FromJson_int64_optional(" + extractArg(e.Args[0]) + ", " + extractArg(e.Args[1]) + ")"
					case "FromJsonArray":
						return "pokermem.FromJson_array(" + extractArg(e.Args[0]) + ", " + extractArg(e.Args[1]) + ")"
					case "FromJsonObject":
						return "pokermem.FromJson_object(" + extractArg(e.Args[0]) + ", " + extractArg(e.Args[1]) + ")"
					case "FromJsonInt64":
						return "pokermem.FromJson_int64(" + extractArg(e.Args[0]) + ", " + extractArg(e.Args[1]) + ")"
					case "FromJsonUint64":
						return "pokermem.FromJson_uint64(" + extractArg(e.Args[0]) + ", " + extractArg(e.Args[1]) + ")"
					case "FromJsonUint64Optional":
						return "pokermem.FromJson_uint64_optional(" + extractArg(e.Args[0]) + ", " + extractArg(e.Args[1]) + ")"
					case "Decimal", "JSON":
						if len(e.Args) == 1 {
							return extractArg(e.Args[0])
						}
						return "''"
					case "Now":
						return "NOW(3)"
					case "JSONArrayAppend":
						return "JSON_ARRAY_APPEND(" + extractArg(e.Args[0]) + ", " + extractArg(e.Args[1]) + ", " + extractArg(e.Args[2]) + ")"
					case "JSONMergePreserve":
						return "JSON_MERGE_PRESERVE(" + extractArg(e.Args[0]) + ", " + extractArg(e.Args[1]) + ")"
					// 1. JSON Built-in Functions
					case "JSONObject":
						return "JSON_OBJECT(" + joinArgs() + ")"
					case "JSONArray":
						return "JSON_ARRAY(" + joinArgs() + ")"
					case "JSONSet":
						return "JSON_SET(" + joinArgs() + ")"
					case "JSONInsert":
						return "JSON_INSERT(" + joinArgs() + ")"
					case "JSONReplace":
						return "JSON_REPLACE(" + joinArgs() + ")"
					case "JSONRemove":
						return "JSON_REMOVE(" + joinArgs() + ")"
					case "JSONContains":
						return "JSON_CONTAINS(" + joinArgs() + ")"
					case "JSONContainsPath":
						return "JSON_CONTAINS_PATH(" + joinArgs() + ")"
					case "JSONKeys":
						return "JSON_KEYS(" + joinArgs() + ")"
					case "JSONQuote":
						return "JSON_QUOTE(" + joinArgs() + ")"
					case "JSONUnquote":
						return "JSON_UNQUOTE(" + joinArgs() + ")"
					case "JSONExtract":
						return "JSON_EXTRACT(" + joinArgs() + ")"
					case "JSONType":
						return "JSON_TYPE(" + joinArgs() + ")"
					case "JSONValid":
						return "JSON_VALID(" + joinArgs() + ")"
					case "JSONSearch":
						return "JSON_SEARCH(" + joinArgs() + ")"
					// 2. Conditional & Null-Handling Built-in Functions
					case "If":
						return "IF(" + joinArgs() + ")"
					case "IfNull", "IfNullString":
						return "IFNULL(" + joinArgs() + ")"
					case "Coalesce":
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
						return "BIT_COUNT(" + joinArgs() + ")"
					case "Rand":
						return "RAND()"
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
						return "SUBSTRING_INDEX(" + joinArgs() + ")"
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
						return "LENGTH(" + joinArgs() + ")"
					case "FindInSet":
						return "FIND_IN_SET(" + joinArgs() + ")"
					case "Format":
						return "FORMAT(" + joinArgs() + ")"
					case "Locate":
						return "LOCATE(" + joinArgs() + ")"
					// 5. Date/Time, Crypto & Session Built-in Functions
					case "DateFormat":
						return "DATE_FORMAT(" + joinArgs() + ")"
					case "DateAdd":
						if len(e.Args) >= 3 {
							unit := strings.Trim(extractArg(e.Args[2]), "\"'`")
							return fmt.Sprintf("DATE_ADD(%s, INTERVAL %s %s)", extractArg(e.Args[0]), extractArg(e.Args[1]), strings.ToUpper(unit))
						}
						return "DATE_ADD(" + joinArgs() + ")"
					case "DateSub":
						if len(e.Args) >= 3 {
							unit := strings.Trim(extractArg(e.Args[2]), "\"'`")
							return fmt.Sprintf("DATE_SUB(%s, INTERVAL %s %s)", extractArg(e.Args[0]), extractArg(e.Args[1]), strings.ToUpper(unit))
						}
						return "DATE_SUB(" + joinArgs() + ")"
					case "DateDiff":
						return "DATEDIFF(" + joinArgs() + ")"
					case "TimestampDiff":
						if len(e.Args) >= 3 {
							unit := strings.Trim(extractArg(e.Args[0]), "\"'`")
							return fmt.Sprintf("TIMESTAMPDIFF(%s, %s, %s)", strings.ToUpper(unit), extractArg(e.Args[1]), extractArg(e.Args[2]))
						}
						return "TIMESTAMPDIFF(" + joinArgs() + ")"
					case "UnixTimestamp":
						return "UNIX_TIMESTAMP(" + joinArgs() + ")"
					case "FromUnixTime":
						return "FROM_UNIXTIME(" + joinArgs() + ")"
					case "CurDate":
						return "CURDATE()"
					case "UTCDate":
						return "UTC_DATE()"
					case "UTCTimestamp":
						return "UTC_TIMESTAMP()"
					case "UUID":
						return "UUID()"
					case "MD5":
						return "MD5(" + joinArgs() + ")"
					case "SHA2":
						return "SHA2(" + joinArgs() + ")"
					}
				} else if ext := proc.ResolveCallName(e); ext != "" {
					var argStrs []string
					for _, arg := range e.Args {
						if id, ok := arg.(*ast.Ident); ok && id.Name == "ctx" {
							continue
						}
						argStrs = append(argStrs, extractArg(arg))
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
	returnFieldTypes := extractReturnStructFieldTypes(proc, "mysql")
	declaredVars := make(map[string]bool)
	topLevelInitedVars := make(map[string]bool)
	declareVar := func(name string, typeNode ast.Expr, valExpr ast.Expr) {
		if declaredVars[name] || name == "res" || name == "err" || name == "_" || name == "tx" || isGormDBTypeExpr(typeNode) {
			return
		}
		declaredVars[name] = true
		localVarMap[name] = true

		typ := resolveSQLVarType(typeNode, valExpr, name, "mysql", varSQLTypes)
		if retTyp, ok := returnFieldTypes[name]; ok {
			typ = retTyp
		}
		varSQLTypes[name] = typ

		_, isPtr := typeNode.(*ast.StarExpr)
		isAddr := false
		if u, ok := valExpr.(*ast.UnaryExpr); ok && u.Op == token.AND {
			isAddr = true
		}

		def := ""
		if !isPtr && !isAddr && strings.ToUpper(typ) != "JSON" {
			if valExpr != nil {
				if _, ok := valExpr.(*ast.BasicLit); ok {
					def = " DEFAULT " + extractArg(valExpr)
				} else if id, ok := valExpr.(*ast.Ident); ok && (id.Name == "true" || id.Name == "false") {
					def = " DEFAULT " + strings.ToUpper(id.Name)
				}
			}
			if def == "" {
				if zeroVal := defaultZeroValueForSQLType(typ); zeroVal != "" {
					def = " DEFAULT " + zeroVal
				}
			}
		}
		declsBuf.WriteString(fmt.Sprintf("DECLARE v_%s %s%s;%s\n", name, typ, def, varComments[name]))
	}

	var resFields []string
	resFieldSet := make(map[string]bool)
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
		bodyBuf.WriteString(fmt.Sprintf("SELECT %s;\n", strings.Join(selectCols, ", ")))
		emittedResSelect = true
	}
	emitQuery := func(expr ast.Expr) bool {
		if sel, ok := expr.(*ast.SelectorExpr); ok && sel.Sel.Name == "Error" {
			expr = sel.X
		}

		call, ok := expr.(*ast.CallExpr)
		if !ok {
			return false
		}

		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Scan" {
			if innerCall, ok := sel.X.(*ast.CallExpr); ok {
				call = innerCall
			}
		}

		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Exec" || sel.Sel.Name == "Raw") {
			if len(call.Args) > 0 {
				if lit, ok := call.Args[0].(*ast.BasicLit); ok {
					rawQuery := strings.Trim(lit.Value, "`\"")
					isMultiline := strings.Contains(rawQuery, "\n")
					query := normalizeQueryForMySQL(rawQuery)
					if isMultiline {
						query = dedentSQL(query)
					}
					for i := 1; i < len(call.Args); i++ {
						query = strings.Replace(query, "?", extractArg(call.Args[i]), 1)
					}
					queryUpper := strings.ToUpper(strings.TrimSpace(query))
					if strings.HasPrefix(queryUpper, "SELECT") {
						if len(resFields) > 0 && !emittedResSelect {
							emitResFieldsSelect()
						}
						hasEmittedSelect = true
					}
					bodyBuf.WriteString(query + ";\n")
					return true
				}
			}
		}
		return false
	}

	hasSelectInto := false
	emitSelectInto := func(call *ast.CallExpr) bool {
		if len(call.Args) < 2 {
			return false
		}
		queryLit, ok := call.Args[1].(*ast.BasicLit)
		if !ok {
			return false
		}
		rawQuery := strings.Trim(queryLit.Value, "`\"")
		isMultiline := strings.Contains(rawQuery, "\n")
		query := normalizeQueryForMySQL(rawQuery)
		if isMultiline {
			query = dedentSQL(query)
		} else {
			query = strings.ReplaceAll(query, "\t", " ")
		}

		numQs := strings.Count(query, "?")
		if 2+numQs > len(call.Args) {
			return false
		}
		inArgs := call.Args[2 : 2+numQs]
		outArgs := call.Args[2+numQs:]

		for _, inArg := range inArgs {
			query = strings.Replace(query, "?", extractArg(inArg), 1)
		}

		var outs []string
		for _, outArg := range outArgs {
			outs = append(outs, extractArg(outArg))
		}

		idxFrom := findTopLevelFrom(query)
		if idxFrom == -1 {
			selectPart := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(query), ";"))
			if isMultiline {
				bodyBuf.WriteString(fmt.Sprintf("%s\nINTO %s;\n", selectPart, strings.Join(outs, ", ")))
			} else {
				bodyBuf.WriteString(fmt.Sprintf("%s INTO %s;\n", selectPart, strings.Join(outs, ", ")))
			}
			hasSelectInto = true
			return true
		}
		selectPart := strings.TrimSpace(query[:idxFrom])
		fromPart := strings.TrimSpace(query[idxFrom:])

		if isMultiline {
			bodyBuf.WriteString(fmt.Sprintf("%s\nINTO %s\n%s;\n", selectPart, strings.Join(outs, ", "), fromPart))
		} else {
			bodyBuf.WriteString(fmt.Sprintf("%s INTO %s %s;\n", selectPart, strings.Join(outs, ", "), fromPart))
		}
		hasSelectInto = true
		return true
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
	hasTransaction := false
	needsProcLabel := false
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
		hasTransaction = true
		bodyBuf.WriteString("SET TRANSACTION ISOLATION LEVEL READ COMMITTED;\n")
		bodyBuf.WriteString("START TRANSACTION;\n")
		prevInTx := inTxBody
		inTxBody = true
		for idx, st := range lit.Body.List {
			// Skip trailing `return nil` or `return err` at the end of the Transaction closure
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
		bodyBuf.WriteString("COMMIT AND NO CHAIN;\n")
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
			bodyBuf.WriteString(fmt.Sprintf("SET %s = %s %s 1;\n", target, target, op))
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
							declareVar(name.Name, vSpec.Type, val)
							if name.Name != "_" && name.Name != "res" && name.Name != "err" && name.Name != "tx" && !isGormDBTypeExpr(vSpec.Type) && val != nil {
								if isNonLiteralVarInit(val) || len(loopStack) > 0 || !topLevelInitedVars[name.Name] || strings.EqualFold(varSQLTypes[name.Name], "JSON") {
									bodyBuf.WriteString(fmt.Sprintf("SET v_%s = %s;\n", name.Name, extractArg(val)))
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
			if len(s.Lhs) > 0 {
				if id, ok := s.Lhs[0].(*ast.Ident); ok && (id.Name == "_" || id.Name == "err") {
					if len(s.Rhs) > 0 {
						if emitQuery(s.Rhs[0]) {
							return
						}
						if call, ok := s.Rhs[0].(*ast.CallExpr); ok {
							if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
								if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "gormproc" && sel.Sel.Name == "SelectInto" {
									emitSelectInto(call)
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
					if id.Name == "res" && len(s.Rhs) > 0 {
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
										bodyBuf.WriteString(fmt.Sprintf("SET v_%s = %s;\n", fieldName, val))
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
					lhs = "v_" + fieldName
					// Track struct result assignments (e.g. res.RoundID = ...)
					if xId, ok := sel.X.(*ast.Ident); ok && xId.Name == "res" {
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
			}

			// Intercept gormproc calls
			if len(s.Rhs) > 0 {
				if call, ok := s.Rhs[0].(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
						if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "gormproc" {
							if sel.Sel.Name == "JSONExtractString" {
								arg1 := extractArg(call.Args[0])
								arg2 := extractArg(call.Args[1])
								bodyBuf.WriteString(fmt.Sprintf("SET %s = JSON_UNQUOTE(JSON_EXTRACT(%s, %s));\n", lhs, arg1, arg2))
								return
							} else if sel.Sel.Name == "JSONLength" {
								arg1 := extractArg(call.Args[0])
								arg2 := extractArg(call.Args[1])
								bodyBuf.WriteString(fmt.Sprintf("SET %s = JSON_LENGTH(%s, %s);\n", lhs, arg1, arg2))
								return
							} else if sel.Sel.Name == "FromJsonString" {
								arg1 := extractArg(call.Args[0])
								arg2 := extractArg(call.Args[1])
								bodyBuf.WriteString(fmt.Sprintf("SET %s = pokermem.FromJson_string(%s, %s);\n", lhs, arg1, arg2))
								return
							} else if sel.Sel.Name == "FromJsonStringOptional" {
								arg1 := extractArg(call.Args[0])
								arg2 := extractArg(call.Args[1])
								bodyBuf.WriteString(fmt.Sprintf("SET %s = pokermem.FromJson_string_optional(%s, %s);\n", lhs, arg1, arg2))
								return
							} else if sel.Sel.Name == "FromJsonArray" {
								arg1 := extractArg(call.Args[0])
								arg2 := extractArg(call.Args[1])
								bodyBuf.WriteString(fmt.Sprintf("SET %s = pokermem.FromJson_array(%s, %s);\n", lhs, arg1, arg2))
								return
							} else if sel.Sel.Name == "FromJsonObject" {
								arg1 := extractArg(call.Args[0])
								arg2 := extractArg(call.Args[1])
								bodyBuf.WriteString(fmt.Sprintf("SET %s = pokermem.FromJson_object(%s, %s);\n", lhs, arg1, arg2))
								return
							} else if sel.Sel.Name == "FromJsonInt64" {
								arg1 := extractArg(call.Args[0])
								arg2 := extractArg(call.Args[1])
								bodyBuf.WriteString(fmt.Sprintf("SET %s = pokermem.FromJson_int64(%s, %s);\n", lhs, arg1, arg2))
								return
							} else if sel.Sel.Name == "FromJsonInt64Optional" {
								arg1 := extractArg(call.Args[0])
								arg2 := extractArg(call.Args[1])
								bodyBuf.WriteString(fmt.Sprintf("SET %s = pokermem.FromJson_int64_optional(%s, %s);\n", lhs, arg1, arg2))
								return
							} else if sel.Sel.Name == "FromJsonUint64" {
								arg1 := extractArg(call.Args[0])
								arg2 := extractArg(call.Args[1])
								bodyBuf.WriteString(fmt.Sprintf("SET %s = pokermem.FromJson_uint64(%s, %s);\n", lhs, arg1, arg2))
								return
							} else if sel.Sel.Name == "FromJsonUint64Optional" {
								arg1 := extractArg(call.Args[0])
								arg2 := extractArg(call.Args[1])
								bodyBuf.WriteString(fmt.Sprintf("SET %s = pokermem.FromJson_uint64_optional(%s, %s);\n", lhs, arg1, arg2))
								return
							} else if sel.Sel.Name == "FromJsonDecimalOptionalNullable" {
								out1 := "v_" + s.Lhs[0].(*ast.Ident).Name
								out2 := "v_" + s.Lhs[1].(*ast.Ident).Name
								arg1 := extractArg(call.Args[0])
								arg2 := extractArg(call.Args[1])
								bodyBuf.WriteString(fmt.Sprintf("CALL pokermem.FromJson_decimal_optional_nullable(%s, %s, %s, %s);\n", arg1, arg2, out1, out2))
								return
							}
						}
					}
				}

				// Normal or compound assignment
				val := extractArg(s.Rhs[0])
				switch s.Tok {
				case token.ADD_ASSIGN:
					bodyBuf.WriteString(fmt.Sprintf("SET %s = %s + (%s);\n", lhs, lhs, val))
				case token.SUB_ASSIGN:
					bodyBuf.WriteString(fmt.Sprintf("SET %s = %s - (%s);\n", lhs, lhs, val))
				case token.MUL_ASSIGN:
					bodyBuf.WriteString(fmt.Sprintf("SET %s = %s * (%s);\n", lhs, lhs, val))
				case token.QUO_ASSIGN:
					bodyBuf.WriteString(fmt.Sprintf("SET %s = %s / (%s);\n", lhs, lhs, val))
				default:
					bodyBuf.WriteString(fmt.Sprintf("SET %s = %s;\n", lhs, val))
				}
			}
		case *ast.ForStmt:
			if initAssign, ok := s.Init.(*ast.AssignStmt); ok {
				if id, ok := initAssign.Lhs[0].(*ast.Ident); ok {
					loopVar := "v_" + id.Name
					val := extractArg(initAssign.Rhs[0])
					bodyBuf.WriteString(fmt.Sprintf("SET %s = %s;\n", loopVar, val))
				}
			}

			postSQL := ""
			if postInc, ok := s.Post.(*ast.IncDecStmt); ok {
				if id, ok := postInc.X.(*ast.Ident); ok {
					if op := postInc.Tok.String()[:1]; op == "+" || op == "-" {
						postSQL = fmt.Sprintf("SET v_%s = v_%s %s 1;\n", id.Name, id.Name, op)
					}
				}
			} else if postAssign, ok := s.Post.(*ast.AssignStmt); ok && len(postAssign.Lhs) > 0 && len(postAssign.Rhs) > 0 {
				target := extractArg(postAssign.Lhs[0])
				val := extractArg(postAssign.Rhs[0])
				switch postAssign.Tok {
				case token.ADD_ASSIGN:
					postSQL = fmt.Sprintf("SET %s = %s + (%s);\n", target, target, val)
				case token.SUB_ASSIGN:
					postSQL = fmt.Sprintf("SET %s = %s - (%s);\n", target, target, val)
				default:
					postSQL = fmt.Sprintf("SET %s = %s;\n", target, val)
				}
			}

			needsLabel := hasLoopBranchStmt(s.Body)
			stmtDepth++
			if needsLabel {
				loopSeq++
				label := fmt.Sprintf("loop_%d", loopSeq)
				loopStack = append(loopStack, loopContext{label: label, postSQL: postSQL})
				bodyBuf.WriteString(fmt.Sprintf("%s: WHILE %s DO\n", label, extractArg(s.Cond)))
				walkStmt(s.Body)
				loopStack = loopStack[:len(loopStack)-1]
				bodyBuf.WriteString(postSQL)
				bodyBuf.WriteString(fmt.Sprintf("END WHILE %s;\n", label))
			} else {
				bodyBuf.WriteString("WHILE " + extractArg(s.Cond) + " DO\n")
				walkStmt(s.Body)
				bodyBuf.WriteString(postSQL)
				bodyBuf.WriteString("END WHILE;\n")
			}
			stmtDepth--
		case *ast.BranchStmt:
			if s.Tok == token.CONTINUE && len(loopStack) > 0 {
				top := loopStack[len(loopStack)-1]
				if top.postSQL != "" {
					bodyBuf.WriteString(top.postSQL)
				}
				bodyBuf.WriteString(fmt.Sprintf("ITERATE %s;\n", top.label))
			} else if s.Tok == token.BREAK && (inSwitchDepth == 0 || s.Label != nil) && len(loopStack) > 0 {
				top := loopStack[len(loopStack)-1]
				bodyBuf.WriteString(fmt.Sprintf("LEAVE %s;\n", top.label))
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
									if emitSelectInto(call) {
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

			// If init handled a query/subprocedure and condition is standard error check, omit empty IF block
			if handledInit && isErrCheck(s.Cond) && isBoilerplateErrorReturn(s.Body) && s.Else == nil {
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
								bodyBuf.WriteString(fmt.Sprintf("SET v_%s = %s;\n", fieldName, val))
							}
						}
					}
					continue
				}
				if call, ok := res.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
						if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "gormproc" && sel.Sel.Name == "SignalError" && len(call.Args) >= 2 {
							errnoExpr := extractArg(call.Args[0])
							msgExpr := extractArg(call.Args[1])
							bodyBuf.WriteString(fmt.Sprintf("SIGNAL SQLSTATE '45000' SET\n\tMYSQL_ERRNO = %s,\n\tMESSAGE_TEXT = %s;\n", errnoExpr, msgExpr))
							emittedSignalOrQuery = true
							continue
						}
						if sel.Sel.Name == "New" || sel.Sel.Name == "Errorf" {
							if len(call.Args) > 0 {
								if lit, ok := call.Args[0].(*ast.BasicLit); ok {
									bodyBuf.WriteString(fmt.Sprintf("SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = %s;\n", lit.Value))
									emittedSignalOrQuery = true
								}
							}
							continue
						}
					}
				}
				if idx == 0 && analysis != nil && analysis.ReturnsResult {
					if id, ok := res.(*ast.Ident); !ok || (id.Name != "res" && id.Name != "nil" && id.Name != "err") {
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
					bodyBuf.WriteString(fmt.Sprintf("SELECT %s;\n", strings.Join(selectCols, ", ")))
				}
				needsProcLabel = true
				bodyBuf.WriteString("LEAVE proc;\n")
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
					if pkgId, ok := sel.X.(*ast.Ident); ok && pkgId.Name == "gormproc" {
						if sel.Sel.Name == "SelectInto" {
							emitSelectInto(call)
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

	if hasTransaction || hasSelectInto {
		declsBuf.WriteString("DECLARE CONTINUE HANDLER FOR NOT FOUND BEGIN END;\n")
	}
	if hasTransaction {
		declsBuf.WriteString("DECLARE EXIT HANDLER FOR SQLEXCEPTION BEGIN ROLLBACK AND NO CHAIN; RESIGNAL; END;\n")
	}

	// If struct fields were assigned (e.g. res.RoundID = ...) and the struct result SELECT hasn't been emitted yet,
	// emit the result projection SELECT statement so GORM Raw().Scan() receives the row.
	if len(resFields) > 0 && !emittedResSelect {
		emitResFieldsSelect()
	} else if analysis != nil && analysis.ReturnsResult && !hasEmittedSelect && scalarRetExpr != "" && scalarRetExpr != "NULL" && scalarRetExpr != "''" {
		bodyBuf.WriteString(fmt.Sprintf("SELECT %s AS result;\n", scalarRetExpr))
	}

	var finalBuf bytes.Buffer
	beginHeader := "BEGIN"
	endFooter := "END;"
	if needsProcLabel {
		beginHeader = "proc: BEGIN"
		endFooter = "END proc;"
	}
	finalBuf.WriteString(fmt.Sprintf("CREATE PROCEDURE %s(%s)\n%s\n", funcName, strings.Join(params, ", "), beginHeader))
	if declsBuf.Len() > 0 {
		finalBuf.WriteString(declsBuf.String())
	}
	finalBuf.WriteString(bodyBuf.String())
	finalBuf.WriteString(endFooter)

	return formatSQL(finalBuf.String()), nil
}

func formatSQL(sql string) string {
	lines := strings.Split(sql, "\n")
	var formatted []string
	indent := 0

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}

		isBlockEnd := ((trimmed == "END;" || trimmed == "END proc;") && !strings.HasPrefix(line, " ")) ||
			strings.HasPrefix(trimmed, "END IF") ||
			strings.HasPrefix(trimmed, "END WHILE") ||
			strings.HasPrefix(trimmed, "END CASE") ||
			strings.HasPrefix(trimmed, "END LOOP")
		isWhenThen := strings.HasPrefix(trimmed, "WHEN ") && strings.HasSuffix(trimmed, " THEN") && !strings.Contains(trimmed, " THEN ")

		outdentNow := isBlockEnd || trimmed == "ELSE" || isWhenThen || strings.HasPrefix(trimmed, "ELSEIF ")

		currentIndent := indent
		if outdentNow {
			currentIndent--
			if currentIndent < 0 {
				currentIndent = 0
			}
		}

		content := strings.TrimRight(line, " \t\r")
		formatted = append(formatted, strings.Repeat("\t", currentIndent)+content)

		if strings.HasPrefix(trimmed, "BEGIN") || strings.HasPrefix(trimmed, "proc: BEGIN") || strings.HasPrefix(trimmed, "IF ") || strings.HasPrefix(trimmed, "WHILE ") || (strings.Contains(trimmed, ": WHILE ") && strings.HasSuffix(trimmed, " DO")) || strings.HasPrefix(trimmed, "CASE ") || trimmed == "ELSE" || isWhenThen || strings.HasPrefix(trimmed, "ELSEIF ") {
			indent = currentIndent + 1
		}
		if isBlockEnd {
			indent = currentIndent
		}
	}
	return strings.Join(formatted, "\n")
}
