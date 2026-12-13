package transpiler

import (
	"fmt"
	"strings"
	"sync"
)

type polyfillMapper func(args []string) string

var goScalarCastTypes = map[string]bool{
	"int": true, "int8": true, "int16": true, "int32": true, "int64": true,
	"uint": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true,
	"float32": true, "float64": true, "byte": true, "rune": true, "string": true,
}

var mathBuiltinSQLNames = map[string]string{
	"Abs":   "ABS",
	"Floor": "FLOOR",
	"Ceil":  "CEIL",
	"Round": "ROUND",
	"Pow":   "POW",
}

func mapMathBuiltin(name string, args []string) (string, bool) {
	sqlName, ok := mathBuiltinSQLNames[name]
	if !ok {
		return "", false
	}
	return sqlName + "(" + strings.Join(args, ", ") + ")", true
}

func directSQLCall(sqlName string) polyfillMapper {
	return func(args []string) string {
		return sqlName + "(" + strings.Join(args, ", ") + ")"
	}
}

func constSQLExpr(expr string) polyfillMapper {
	return func(_ []string) string {
		return expr
	}
}

var (
	mysqlPolyfillsOnce sync.Once
	mysqlPolyfillsMap  map[string]polyfillMapper
)

func lookupMySQLPolyfill(name string) (polyfillMapper, bool) {
	mysqlPolyfillsOnce.Do(initMySQLPolyfills)
	fn, ok := mysqlPolyfillsMap[name]
	return fn, ok
}

func initMySQLPolyfills() {
	m := make(map[string]polyfillMapper, 64)
	registerMySQLJSONPolyfills(m)
	registerMySQLConditionalAndMathPolyfills(m)
	registerMySQLStringPolyfills(m)
	registerMySQLDateAndCryptoPolyfills(m)
	mysqlPolyfillsMap = m
}

func registerMySQLJSONPolyfills(m map[string]polyfillMapper) {
	m["JSONExtractFloat64"] = func(args []string) string {
		return "JSON_UNQUOTE(JSON_EXTRACT(" + args[0] + ", " + args[1] + "))"
	}
	m["JSONExtractString"] = m["JSONExtractFloat64"]
	m["JSONLength"] = func(args []string) string {
		path := "\"$\""
		if len(args) > 1 {
			path = args[1]
		}
		return "JSON_LENGTH(" + args[0] + ", " + path + ")"
	}
	m["JSONOverlaps"] = func(args []string) string {
		return "JSON_OVERLAPS(" + args[0] + ", " + args[1] + ")"
	}
	m["JSONArrayAppend"] = func(args []string) string {
		return "JSON_ARRAY_APPEND(" + args[0] + ", " + args[1] + ", " + args[2] + ")"
	}
	m["JSONMergePreserve"] = func(args []string) string {
		return "JSON_MERGE_PRESERVE(" + args[0] + ", " + args[1] + ")"
	}
	m["Decimal"] = func(args []string) string {
		if len(args) == 1 {
			return args[0]
		}
		return "''"
	}
	m["JSON"] = m["Decimal"]

	direct := map[string]string{
		"JSONObject":       "JSON_OBJECT",
		"JSONArray":        "JSON_ARRAY",
		"JSONSet":          "JSON_SET",
		"JSONInsert":       "JSON_INSERT",
		"JSONReplace":      "JSON_REPLACE",
		"JSONRemove":       "JSON_REMOVE",
		"JSONContains":     "JSON_CONTAINS",
		"JSONContainsPath": "JSON_CONTAINS_PATH",
		"JSONKeys":         "JSON_KEYS",
		"JSONQuote":        "JSON_QUOTE",
		"JSONUnquote":      "JSON_UNQUOTE",
		"JSONExtract":      "JSON_EXTRACT",
		"JSONType":         "JSON_TYPE",
		"JSONValid":        "JSON_VALID",
		"JSONSearch":       "JSON_SEARCH",
	}
	for goName, sqlName := range direct {
		m[goName] = directSQLCall(sqlName)
	}
}

func registerMySQLConditionalAndMathPolyfills(m map[string]polyfillMapper) {
	m["LastInsertID"] = constSQLExpr("LAST_INSERT_ID()")
	m["RowCount"] = constSQLExpr("ROW_COUNT()")
	m["Rand"] = constSQLExpr("RAND()")

	direct := map[string]string{
		"If":           "IF",
		"IfNull":       "IFNULL",
		"IfNullString": "IFNULL",
		"Coalesce":     "COALESCE",
		"NullIf":       "NULLIF",
		"Greatest":     "GREATEST",
		"Least":        "LEAST",
		"Abs":          "ABS",
		"Round":        "ROUND",
		"Floor":        "FLOOR",
		"Ceil":         "CEIL",
		"Pow":          "POW",
		"Mod":          "MOD",
		"BitCount":     "BIT_COUNT",
	}
	for goName, sqlName := range direct {
		m[goName] = directSQLCall(sqlName)
	}
}

func registerMySQLStringPolyfills(m map[string]polyfillMapper) {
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

	direct := map[string]string{
		"Concat":         "CONCAT",
		"ConcatWS":       "CONCAT_WS",
		"Lower":          "LOWER",
		"Upper":          "UPPER",
		"Trim":           "TRIM",
		"LTrim":          "LTRIM",
		"RTrim":          "RTRIM",
		"Replace":        "REPLACE",
		"Substring":      "SUBSTRING",
		"SubstringIndex": "SUBSTRING_INDEX",
		"Left":           "LEFT",
		"Right":          "RIGHT",
		"LPad":           "LPAD",
		"RPad":           "RPAD",
		"CharLength":     "CHAR_LENGTH",
		"ByteLength":     "LENGTH",
		"FindInSet":      "FIND_IN_SET",
		"Format":         "FORMAT",
		"Locate":         "LOCATE",
	}
	for goName, sqlName := range direct {
		m[goName] = directSQLCall(sqlName)
	}
}

func registerMySQLDateAndCryptoPolyfills(m map[string]polyfillMapper) {
	m["Now"] = constSQLExpr("NOW(3)")
	m["CurDate"] = constSQLExpr("CURDATE()")
	m["UTCDate"] = constSQLExpr("UTC_DATE()")
	m["UTCTimestamp"] = constSQLExpr("UTC_TIMESTAMP()")
	m["UUID"] = constSQLExpr("UUID()")

	m["DateAdd"] = func(args []string) string {
		if len(args) >= 3 {
			unit := strings.Trim(args[2], "\"'`")
			return fmt.Sprintf("DATE_ADD(%s, INTERVAL %s %s)", args[0], args[1], strings.ToUpper(unit))
		}
		return "DATE_ADD(" + strings.Join(args, ", ") + ")"
	}
	m["DateSub"] = func(args []string) string {
		if len(args) >= 3 {
			unit := strings.Trim(args[2], "\"'`")
			return fmt.Sprintf("DATE_SUB(%s, INTERVAL %s %s)", args[0], args[1], strings.ToUpper(unit))
		}
		return "DATE_SUB(" + strings.Join(args, ", ") + ")"
	}
	m["TimestampDiff"] = func(args []string) string {
		if len(args) >= 3 {
			unit := strings.Trim(args[0], "\"'`")
			return fmt.Sprintf("TIMESTAMPDIFF(%s, %s, %s)", strings.ToUpper(unit), args[1], args[2])
		}
		return "TIMESTAMPDIFF(" + strings.Join(args, ", ") + ")"
	}

	direct := map[string]string{
		"DateFormat":    "DATE_FORMAT",
		"DateDiff":      "DATEDIFF",
		"UnixTimestamp": "UNIX_TIMESTAMP",
		"FromUnixTime":  "FROM_UNIXTIME",
		"MD5":           "MD5",
		"SHA2":          "SHA2",
	}
	for goName, sqlName := range direct {
		m[goName] = directSQLCall(sqlName)
	}
}
