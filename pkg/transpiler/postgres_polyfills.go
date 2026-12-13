package transpiler

import (
	"fmt"
	"go/ast"
	"go/token"
	"strings"
	"sync"
)

type pgASTPolyfillMapper func(rawArgs []ast.Expr, extract func(ast.Expr) string) string

var (
	pgPolyfillsOnce   sync.Once
	pgPolyfillsMap    map[string]polyfillMapper
	pgASTPolyfillsMap map[string]pgASTPolyfillMapper
)

func evalPostgresPolyfill(name string, rawArgs []ast.Expr, extract func(ast.Expr) string) (string, bool) {
	pgPolyfillsOnce.Do(initPostgresPolyfills)
	if astFn, ok := pgASTPolyfillsMap[name]; ok {
		return astFn(rawArgs, extract), true
	}
	fn, ok := pgPolyfillsMap[name]
	if !ok {
		return "", false
	}
	args := make([]string, len(rawArgs))
	for i, arg := range rawArgs {
		args[i] = extract(arg)
	}
	return fn(args), true
}

func initPostgresPolyfills() {
	m := make(map[string]polyfillMapper, 64)
	am := make(map[string]pgASTPolyfillMapper, 8)
	registerPGJSONPolyfills(m, am)
	registerPGConditionalAndMathPolyfills(m)
	registerPGStringPolyfills(m)
	registerPGDateAndCryptoPolyfills(m)
	pgPolyfillsMap = m
	pgASTPolyfillsMap = am
}

func registerPGJSONPolyfills(m map[string]polyfillMapper, am map[string]pgASTPolyfillMapper) {
	am["JSONArrayAppend"] = pgMapJSONArrayAppend
	am["JSONObject"] = pgMapJSONObject
	am["JSONArray"] = pgMapJSONArray
	am["JSONSet"] = pgMapJSONSetOrInsert
	am["JSONInsert"] = pgMapJSONSetOrInsert
	am["JSONReplace"] = pgMapJSONReplace
	am["JSONQuote"] = pgMapJSONQuote

	m["JSONExtractFloat64"] = func(args []string) string {
		return "(" + args[0] + " ->> " + args[1] + ")"
	}
	m["JSONExtractString"] = m["JSONExtractFloat64"]
	m["JSONLength"] = func(args []string) string {
		return "jsonb_array_length((" + args[0] + ")::jsonb)"
	}
	m["JSONOverlaps"] = func(args []string) string {
		return "((" + args[0] + ")::jsonb ?| array[" + args[1] + "])"
	}
	m["Decimal"] = func(args []string) string {
		if len(args) == 1 {
			return args[0]
		}
		return "''"
	}
	m["JSON"] = m["Decimal"]
	m["JSONMergePreserve"] = func(args []string) string {
		return "((" + args[0] + ")::jsonb || (" + args[1] + ")::jsonb)::text"
	}
	m["JSONRemove"] = func(args []string) string {
		if len(args) < 2 {
			return args[0]
		}
		expr := fmt.Sprintf("(%s)::jsonb", args[0])
		for i := 1; i < len(args); i++ {
			expr = fmt.Sprintf("(%s #- string_to_array(trim(leading '$.' from %s), '.'))", expr, args[i])
		}
		return expr + "::text"
	}
	m["JSONContains"] = func(args []string) string {
		if len(args) >= 3 {
			return fmt.Sprintf("(jsonb_path_query_first((%s)::jsonb, (%s)::jsonpath) @> (%s)::jsonb)", args[0], args[2], args[1])
		}
		if len(args) >= 2 {
			return fmt.Sprintf("((%s)::jsonb @> (%s)::jsonb)", args[0], args[1])
		}
		return "FALSE"
	}
	m["JSONContainsPath"] = pgMapJSONContainsPath
	m["JSONKeys"] = func(args []string) string {
		if len(args) >= 2 {
			return fmt.Sprintf("(SELECT COALESCE(jsonb_agg(k), '[]'::jsonb)::text FROM jsonb_object_keys(jsonb_path_query_first((%s)::jsonb, (%s)::jsonpath)) AS k)", args[0], args[1])
		}
		if len(args) >= 1 {
			return fmt.Sprintf("(SELECT COALESCE(jsonb_agg(k), '[]'::jsonb)::text FROM jsonb_object_keys((%s)::jsonb) AS k)", args[0])
		}
		return "'[]'"
	}
	m["JSONUnquote"] = func(args []string) string {
		return "((" + args[0] + ")::jsonb #>> '{}')"
	}
	m["JSONExtract"] = func(args []string) string {
		if len(args) >= 2 {
			return fmt.Sprintf("jsonb_path_query_first((%s)::jsonb, (%s)::jsonpath)::text", args[0], args[1])
		}
		return "''"
	}
	m["JSONType"] = func(args []string) string {
		return "UPPER(jsonb_typeof((" + args[0] + ")::jsonb))"
	}
	m["JSONValid"] = func(args []string) string {
		return "((" + args[0] + ") IS JSON)"
	}
	m["JSONSearch"] = directSQLCall("JSON_SEARCH")
}

func pgMapJSONContainsPath(args []string) string {
	if len(args) < 3 {
		return "FALSE"
	}
	if len(args) == 3 {
		return fmt.Sprintf("jsonb_path_exists((%s)::jsonb, (%s)::jsonpath)", args[0], args[2])
	}
	mode := strings.Trim(args[1], "'\"`")
	joinOp := " OR "
	if strings.EqualFold(mode, "all") {
		joinOp = " AND "
	}
	parts := make([]string, 0, len(args)-2)
	for i := 2; i < len(args); i++ {
		parts = append(parts, fmt.Sprintf("jsonb_path_exists((%s)::jsonb, (%s)::jsonpath)", args[0], args[i]))
	}
	return "(" + strings.Join(parts, joinOp) + ")"
}

func registerPGConditionalAndMathPolyfills(m map[string]polyfillMapper) {
	m["LastInsertID"] = constSQLExpr("LASTVAL()")
	m["RowCount"] = constSQLExpr("ROW_COUNT()")
	m["Rand"] = constSQLExpr("RANDOM()")

	m["If"] = func(args []string) string {
		if len(args) >= 3 {
			return fmt.Sprintf("(CASE WHEN %s THEN %s ELSE %s END)", args[0], args[1], args[2])
		}
		return "NULL"
	}
	m["IfNullString"] = func(args []string) string {
		if len(args) >= 2 {
			return fmt.Sprintf("COALESCE((%s)::text, %s)", args[0], args[1])
		}
		return "COALESCE(" + strings.Join(args, ", ") + ")"
	}
	m["BitCount"] = func(args []string) string {
		return "bit_count((" + args[0] + ")::bit(64))"
	}

	direct := map[string]string{
		"IfNull":   "COALESCE",
		"Coalesce": "COALESCE",
		"NullIf":   "NULLIF",
		"Greatest": "GREATEST",
		"Least":    "LEAST",
		"Abs":      "ABS",
		"Round":    "ROUND",
		"Floor":    "FLOOR",
		"Ceil":     "CEIL",
		"Pow":      "POW",
		"Mod":      "MOD",
	}
	for goName, sqlName := range direct {
		m[goName] = directSQLCall(sqlName)
	}
}

func registerPGStringPolyfills(m map[string]polyfillMapper) {
	m["TrimTrailing"] = func(args []string) string {
		if len(args) >= 2 {
			return "TRIM(TRAILING " + args[1] + " FROM " + args[0] + ")"
		}
		return "TRIM(" + strings.Join(args, ", ") + ")"
	}
	m["TrimLeading"] = func(args []string) string {
		if len(args) >= 2 {
			return "TRIM(LEADING " + args[1] + " FROM " + args[0] + ")"
		}
		return "TRIM(" + strings.Join(args, ", ") + ")"
	}
	m["SubstringIndex"] = func(args []string) string {
		if len(args) >= 3 {
			return fmt.Sprintf("split_part(%s, %s, %s)", args[0], args[1], args[2])
		}
		return "split_part(" + strings.Join(args, ", ") + ")"
	}
	m["FindInSet"] = func(args []string) string {
		if len(args) >= 2 {
			return fmt.Sprintf("COALESCE(array_position(string_to_array(%s, ','), %s), 0)", args[1], args[0])
		}
		return "0"
	}
	m["Format"] = func(args []string) string {
		if len(args) >= 2 {
			return fmt.Sprintf("ROUND((%s)::numeric, %s)::text", args[0], args[1])
		}
		return "''"
	}
	m["Locate"] = func(args []string) string {
		if len(args) >= 2 {
			return fmt.Sprintf("POSITION(%s IN %s)", args[0], args[1])
		}
		return "0"
	}

	direct := map[string]string{
		"Concat":     "CONCAT",
		"ConcatWS":   "CONCAT_WS",
		"Lower":      "LOWER",
		"Upper":      "UPPER",
		"Trim":       "TRIM",
		"LTrim":      "LTRIM",
		"RTrim":      "RTRIM",
		"Replace":    "REPLACE",
		"Substring":  "SUBSTRING",
		"Left":       "LEFT",
		"Right":      "RIGHT",
		"LPad":       "LPAD",
		"RPad":       "RPAD",
		"CharLength": "CHAR_LENGTH",
		"ByteLength": "OCTET_LENGTH",
	}
	for goName, sqlName := range direct {
		m[goName] = directSQLCall(sqlName)
	}
}

func registerPGDateAndCryptoPolyfills(m map[string]polyfillMapper) {
	m["Now"] = constSQLExpr("CURRENT_TIMESTAMP::TEXT")
	m["CurDate"] = constSQLExpr("CURRENT_DATE::text")
	m["UTCDate"] = constSQLExpr("(CURRENT_TIMESTAMP AT TIME ZONE 'UTC')::date::text")
	m["UTCTimestamp"] = constSQLExpr("(CURRENT_TIMESTAMP AT TIME ZONE 'UTC')::text")
	m["UUID"] = constSQLExpr("gen_random_uuid()::text")
	m["MD5"] = directSQLCall("MD5")

	m["DateFormat"] = func(args []string) string {
		if len(args) >= 2 {
			pgFmt := mysqlDateFormatToPostgres(args[1])
			return fmt.Sprintf("to_char((%s)::timestamp, %s)", args[0], pgFmt)
		}
		return "to_char(" + strings.Join(args, ", ") + ")"
	}
	m["DateAdd"] = func(args []string) string {
		if len(args) >= 3 {
			ivExpr := formatPostgresIntervalExpr(args[1], args[2])
			return fmt.Sprintf("((%s)::timestamp + %s)::text", args[0], ivExpr)
		}
		return "''"
	}
	m["DateSub"] = func(args []string) string {
		if len(args) >= 3 {
			ivExpr := formatPostgresIntervalExpr(args[1], args[2])
			return fmt.Sprintf("((%s)::timestamp - %s)::text", args[0], ivExpr)
		}
		return "''"
	}
	m["DateDiff"] = func(args []string) string {
		if len(args) >= 2 {
			return fmt.Sprintf("((%s)::date - (%s)::date)", args[0], args[1])
		}
		return "0"
	}
	m["TimestampDiff"] = pgMapTimestampDiff
	m["UnixTimestamp"] = func(args []string) string {
		if len(args) >= 1 {
			return fmt.Sprintf("EXTRACT(EPOCH FROM (%s)::timestamp)::bigint", args[0])
		}
		return "EXTRACT(EPOCH FROM CURRENT_TIMESTAMP)::bigint"
	}
	m["FromUnixTime"] = func(args []string) string {
		if len(args) >= 1 {
			return fmt.Sprintf("to_timestamp(%s)::text", args[0])
		}
		return "''"
	}
	m["SHA2"] = pgMapSHA2
}

func pgMapTimestampDiff(args []string) string {
	if len(args) < 3 {
		return "0"
	}
	unit := strings.ToUpper(strings.Trim(args[0], "'\"`"))
	dt1, dt2 := args[1], args[2]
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

func pgMapSHA2(args []string) string {
	if len(args) < 2 {
		return "encode(sha256((" + args[0] + ")::bytea), 'hex')"
	}
	fn := "sha256"
	switch strings.TrimSpace(args[1]) {
	case "224":
		fn = "sha224"
	case "384":
		fn = "sha384"
	case "512":
		fn = "sha512"
	}
	return fmt.Sprintf("encode(%s((%s)::bytea), 'hex')", fn, args[0])
}

func pgMapJSONArrayAppend(rawArgs []ast.Expr, extract func(ast.Expr) string) string {
	if len(rawArgs) < 3 {
		return "''"
	}
	return "((" + extract(rawArgs[0]) + ")::jsonb || jsonb_build_array(" + pgToJsonbExpr(rawArgs[2], extract) + "))::text"
}

func pgMapJSONObject(rawArgs []ast.Expr, extract func(ast.Expr) string) string {
	argStrs := make([]string, 0, len(rawArgs))
	for i, arg := range rawArgs {
		val := extract(arg)
		if i%2 == 1 && isPGJSONTextExpr(arg, val) {
			argStrs = append(argStrs, "("+strings.TrimSpace(val)+")::jsonb")
		} else {
			argStrs = append(argStrs, val)
		}
	}
	return "jsonb_build_object(" + strings.Join(argStrs, ", ") + ")::text"
}

func pgMapJSONArray(rawArgs []ast.Expr, extract func(ast.Expr) string) string {
	argStrs := make([]string, 0, len(rawArgs))
	for _, arg := range rawArgs {
		val := extract(arg)
		if isPGJSONTextExpr(arg, val) {
			argStrs = append(argStrs, "("+strings.TrimSpace(val)+")::jsonb")
		} else {
			argStrs = append(argStrs, val)
		}
	}
	return "jsonb_build_array(" + strings.Join(argStrs, ", ") + ")::text"
}

func pgMapJSONSetOrInsert(rawArgs []ast.Expr, extract func(ast.Expr) string) string {
	if len(rawArgs) < 3 {
		return "jsonb_set(" + joinExtractedArgs(rawArgs, extract) + ")::text"
	}
	expr := fmt.Sprintf("(%s)::jsonb", extract(rawArgs[0]))
	for i := 1; i+1 < len(rawArgs); i += 2 {
		expr = fmt.Sprintf("jsonb_set(%s, string_to_array(trim(leading '$.' from %s), '.'), %s, true)", expr, extract(rawArgs[i]), pgToJsonbExpr(rawArgs[i+1], extract))
	}
	return expr + "::text"
}

func pgMapJSONReplace(rawArgs []ast.Expr, extract func(ast.Expr) string) string {
	if len(rawArgs) < 3 {
		return "jsonb_set(" + joinExtractedArgs(rawArgs, extract) + ", false)::text"
	}
	expr := fmt.Sprintf("(%s)::jsonb", extract(rawArgs[0]))
	for i := 1; i+1 < len(rawArgs); i += 2 {
		expr = fmt.Sprintf("jsonb_set(%s, string_to_array(trim(leading '$.' from %s), '.'), %s, false)", expr, extract(rawArgs[i]), pgToJsonbExpr(rawArgs[i+1], extract))
	}
	return expr + "::text"
}

func pgMapJSONQuote(rawArgs []ast.Expr, extract func(ast.Expr) string) string {
	if len(rawArgs) < 1 {
		return "''"
	}
	trimmed := strings.TrimSpace(extract(rawArgs[0]))
	if strings.EqualFold(strings.Trim(trimmed, "()"), "NULL") {
		return "to_jsonb(NULL::text)::text"
	}
	if isPGStringLitExpr(rawArgs[0], trimmed) {
		return "to_jsonb((" + trimmed + ")::text)::text"
	}
	return "to_jsonb(" + trimmed + ")::text"
}

func joinExtractedArgs(rawArgs []ast.Expr, extract func(ast.Expr) string) string {
	parts := make([]string, len(rawArgs))
	for i, arg := range rawArgs {
		parts[i] = extract(arg)
	}
	return strings.Join(parts, ", ")
}

func unwrapParenExpr(expr ast.Expr) ast.Expr {
	for {
		p, ok := expr.(*ast.ParenExpr)
		if !ok {
			return expr
		}
		expr = p.X
	}
}

func isPGJSONTextExpr(arg ast.Expr, val string) bool {
	expr := unwrapParenExpr(arg)
	if ce, ok := expr.(*ast.CallExpr); ok {
		cf := unwrapIndexExpr(ce.Fun)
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
	if !strings.HasSuffix(trimmed, "::text") {
		return false
	}
	return strings.HasPrefix(trimmed, "jsonb_build_object(") ||
		strings.HasPrefix(trimmed, "jsonb_build_array(") ||
		strings.HasPrefix(trimmed, "jsonb_set(") ||
		strings.HasPrefix(trimmed, "jsonb_path_query_first(")
}

func isSingleSQLStringLit(s string) bool {
	if len(s) < 2 || s[0] != '\'' || s[len(s)-1] != '\'' {
		return false
	}
	for i := 1; i < len(s)-1; i++ {
		if s[i] != '\'' {
			continue
		}
		if i+1 < len(s)-1 && s[i+1] == '\'' {
			i++
			continue
		}
		return false
	}
	return true
}

func isPGStringLitExpr(arg ast.Expr, trimmed string) bool {
	if isSingleSQLStringLit(trimmed) {
		return true
	}
	lit, ok := unwrapParenExpr(arg).(*ast.BasicLit)
	return ok && lit.Kind == token.STRING
}

func isPGNonNullLitExpr(arg ast.Expr) bool {
	expr := unwrapParenExpr(arg)
	if lit, ok := expr.(*ast.BasicLit); ok && lit.Kind != token.STRING {
		return true
	}
	if u, ok := expr.(*ast.UnaryExpr); ok && (u.Op == token.SUB || u.Op == token.ADD) {
		if lit, ok := u.X.(*ast.BasicLit); ok && lit.Kind != token.STRING {
			return true
		}
	}
	id, ok := expr.(*ast.Ident)
	return ok && (id.Name == "true" || id.Name == "false")
}

func pgToJsonbExpr(arg ast.Expr, extract func(ast.Expr) string) string {
	trimmed := strings.TrimSpace(extract(arg))
	if strings.EqualFold(strings.Trim(trimmed, "()"), "NULL") {
		return "'null'::jsonb"
	}
	if isPGJSONTextExpr(arg, trimmed) {
		return "COALESCE((" + trimmed + ")::jsonb, 'null'::jsonb)"
	}
	if isPGStringLitExpr(arg, trimmed) {
		return "to_jsonb((" + trimmed + ")::text)"
	}
	if isPGNonNullLitExpr(arg) {
		return "to_jsonb(" + trimmed + ")"
	}
	return "COALESCE(to_jsonb(" + trimmed + "), 'null'::jsonb)"
}

func unwrapIndexExpr(expr ast.Expr) ast.Expr {
	if idxExpr, ok := expr.(*ast.IndexExpr); ok {
		return idxExpr.X
	}
	if idxListExpr, ok := expr.(*ast.IndexListExpr); ok {
		return idxListExpr.X
	}
	return expr
}
