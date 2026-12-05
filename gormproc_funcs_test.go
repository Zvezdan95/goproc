package gormproc_test

import (
	"strings"
	"testing"

	"github.com/Zvezdan95/goproc"
	"gorm.io/gorm"
)

func TestJSONBuiltinPolyfills(t *testing.T) {
	// 1. JSONObject & JSONArray
	obj := gormproc.JSONObject("name", "Alice", "age", 30, "active", true)
	if gormproc.JSONExtractString(obj, "$.name") != "Alice" || gormproc.JSONExtractFloat64(obj, "$.age") != 30 {
		t.Fatalf("JSONObject mismatch: %s", obj)
	}

	arr := gormproc.JSONArray("a", 1, true, obj)
	if gormproc.JSONLength(arr, "$") != 4 || gormproc.JSONExtractString(arr, "$[3].name") != "Alice" {
		t.Fatalf("JSONArray mismatch: %s", arr)
	}

	// 1b. JSONArrayAppend: plain string, nested JSONObject, nested JSONArray (not flattened), nil
	app := gormproc.JSONArrayAppend("[]", "$", "plain err")
	app = gormproc.JSONArrayAppend(app, "$", gormproc.JSONObject("msg", "bad", "code", 42))
	app = gormproc.JSONArrayAppend(app, "$", gormproc.JSONArray("x", 2))
	app = gormproc.JSONArrayAppend(app, "$", nil)
	if gormproc.JSONLength(app, "$") != 4 {
		t.Fatalf("JSONArrayAppend expected length 4 (nested array not flattened), got %d: %s", gormproc.JSONLength(app, "$"), app)
	}
	if gormproc.JSONExtractString(app, "$[0]") != "plain err" {
		t.Fatalf("JSONArrayAppend[0] mismatch: %s", app)
	}
	if gormproc.JSONExtractString(app, "$[1].msg") != "bad" || gormproc.JSONExtractFloat64(app, "$[1].code") != 42 {
		t.Fatalf("JSONArrayAppend[1] nested object mismatch: %s", app)
	}
	if gormproc.JSONLength(app, "$[2]") != 2 || gormproc.JSONExtractString(app, "$[2][0]") != "x" || gormproc.JSONExtractFloat64(app, "$[2][1]") != 2 {
		t.Fatalf("JSONArrayAppend[2] nested array mismatch: %s", app)
	}
	if gormproc.JSONExtract(app, "$[3]") != "null" {
		t.Fatalf("JSONArrayAppend[3] nil mismatch: %s", app)
	}
	// Empty / "null" root and nested paths
	if got := gormproc.JSONArrayAppend("", "$", "x"); got != `["x"]` {
		t.Fatalf("JSONArrayAppend empty root mismatch: %s", got)
	}
	if got := gormproc.JSONArrayAppend("null", "$", "x"); got != `["x"]` {
		t.Fatalf("JSONArrayAppend null root mismatch: %s", got)
	}
	if got := gormproc.JSONArrayAppend(`{"items":[1,2]}`, "$.items", 3); got != `{"items":[1,2,3]}` {
		t.Fatalf("JSONArrayAppend nested $.items mismatch: %s", got)
	}
	if got := gormproc.JSONArrayAppend(`{"a":[{"b":["x"]}]}`, "$.a[0].b", "y"); got != `{"a":[{"b":["x","y"]}]}` {
		t.Fatalf("JSONArrayAppend nested $.a[0].b mismatch: %s", got)
	}
	if got := gormproc.JSONArrayAppend(`{"a":1}`, "$.a", 2); got != `{"a":[1,2]}` {
		t.Fatalf("JSONArrayAppend scalar-to-array wrap mismatch: %s", got)
	}
	if got := gormproc.JSONArrayAppend(`{"a":1}`, "$.missing", 2); got != `{"a":1}` {
		t.Fatalf("JSONArrayAppend missing path should be no-op: %s", got)
	}

	// 2. JSONSet, JSONInsert, JSONReplace, JSONRemove
	doc := `{"a": 1, "b": 2}`
	setDoc := gormproc.JSONSet(doc, "$.a", 10, "$.c", 30)
	if gormproc.JSONExtractFloat64(setDoc, "$.a") != 10 || gormproc.JSONExtractFloat64(setDoc, "$.c") != 30 {
		t.Fatalf("JSONSet failed: %s", setDoc)
	}

	insDoc := gormproc.JSONInsert(doc, "$.a", 99, "$.c", 3)
	if gormproc.JSONExtractFloat64(insDoc, "$.a") != 1 || gormproc.JSONExtractFloat64(insDoc, "$.c") != 3 {
		t.Fatalf("JSONInsert failed: %s", insDoc)
	}

	repDoc := gormproc.JSONReplace(doc, "$.a", 99, "$.c", 3)
	if gormproc.JSONExtractFloat64(repDoc, "$.a") != 99 || gormproc.JSONContainsPath(repDoc, "one", "$.c") {
		t.Fatalf("JSONReplace failed: %s", repDoc)
	}

	remDoc := gormproc.JSONRemove(setDoc, "$.b", "$.c")
	if gormproc.JSONContainsPath(remDoc, "one", "$.b", "$.c") || !gormproc.JSONContainsPath(remDoc, "one", "$.a") {
		t.Fatalf("JSONRemove failed: %s", remDoc)
	}

	// 3. JSONContains & JSONContainsPath
	if !gormproc.JSONContains(`{"a": 1, "b": [2, 3]}`, `{"a": 1}`) {
		t.Errorf("JSONContains expected true for subset object")
	}
	if !gormproc.JSONContains(`{"a": 1, "b": [2, 3]}`, `2`, "$.b") {
		t.Errorf("JSONContains expected true for array element at $.b")
	}
	if gormproc.JSONContains(`{"a": 1}`, `{"a": 2}`) {
		t.Errorf("JSONContains expected false")
	}
	if !gormproc.JSONContainsPath(`{"a": 1, "b": {"c": 2}}`, "all", "$.a", "$.b.c") {
		t.Errorf("JSONContainsPath(all) expected true")
	}
	if gormproc.JSONContainsPath(`{"a": 1}`, "all", "$.a", "$.missing") {
		t.Errorf("JSONContainsPath(all) expected false when one path is missing")
	}
	if !gormproc.JSONContainsPath(`{"a": 1}`, "one", "$.missing", "$.a") {
		t.Errorf("JSONContainsPath(one) expected true when one path exists")
	}

	// 4. JSONKeys, JSONQuote, JSONUnquote, JSONExtract, JSONType, JSONValid, JSONSearch
	keys := gormproc.JSONKeys(`{"z": 1, "a": 2, "m": {"x": 10}}`)
	if keys != `["a","m","z"]` {
		t.Errorf("JSONKeys root mismatch: %s", keys)
	}
	subKeys := gormproc.JSONKeys(`{"z": 1, "m": {"x": 10, "b": 20}}`, "$.m")
	if subKeys != `["b","x"]` {
		t.Errorf("JSONKeys $.m mismatch: %s", subKeys)
	}

	quoted := gormproc.JSONQuote(`hello "world"`)
	if quoted != `"hello \"world\""` {
		t.Errorf("JSONQuote mismatch: %s", quoted)
	}
	if unq := gormproc.JSONUnquote(quoted); unq != `hello "world"` {
		t.Errorf("JSONUnquote mismatch: %s", unq)
	}

	ext := gormproc.JSONExtract(`{"user": {"id": 42, "tags": ["vip"]}}`, "$.user.tags")
	if ext != `["vip"]` {
		t.Errorf("JSONExtract mismatch: %s", ext)
	}

	if got := gormproc.JSONType(`{"a":1}`); got != "OBJECT" {
		t.Errorf("JSONType object = %s", got)
	}
	if got := gormproc.JSONType(`[1,2]`); got != "ARRAY" {
		t.Errorf("JSONType array = %s", got)
	}
	if got := gormproc.JSONType(`"hi"`); got != "STRING" {
		t.Errorf("JSONType string = %s", got)
	}
	if got := gormproc.JSONType(`123`); got != "INTEGER" {
		t.Errorf("JSONType integer = %s", got)
	}
	if got := gormproc.JSONType(`12.5`); got != "DOUBLE" {
		t.Errorf("JSONType double = %s", got)
	}
	if got := gormproc.JSONType(`true`); got != "BOOLEAN" {
		t.Errorf("JSONType boolean = %s", got)
	}
	if got := gormproc.JSONType(`null`); got != "NULL" {
		t.Errorf("JSONType null = %s", got)
	}

	if !gormproc.JSONValid(`{"ok": true}`) || gormproc.JSONValid(`{bad`) {
		t.Errorf("JSONValid failed")
	}

	searchDoc := `{"a": "apple", "b": ["banana", "apricot"]}`
	if s1 := gormproc.JSONSearch(searchDoc, "one", "ap%"); s1 != `"$.a"` {
		t.Errorf("JSONSearch one = %s", s1)
	}
	if sAll := gormproc.JSONSearch(searchDoc, "all", "ap%"); sAll != `["$.a","$.b[1]"]` {
		t.Errorf("JSONSearch all = %s", sAll)
	}
}

func TestConditionalAndNullBuiltins(t *testing.T) {
	if gormproc.If(true, "yes", "no") != "yes" || gormproc.If(false, 10, 20) != 20 {
		t.Errorf("If failed")
	}

	var nilInt *int64
	v := int64(42)
	if gormproc.IfNull(nilInt, 99) != 99 || gormproc.IfNull(&v, 99) != 42 {
		t.Errorf("IfNull failed")
	}
	if gormproc.IfNullString(nilInt, "<NULL>") != "<NULL>" || gormproc.IfNullString(&v, "<NULL>") != "42" {
		t.Errorf("IfNullString failed")
	}

	v2 := int64(100)
	if gormproc.Coalesce(nilInt, &v, &v2) != 42 || gormproc.Coalesce[int64](nil, nil) != 0 {
		t.Errorf("Coalesce failed")
	}

	if gormproc.NullIf(5, 5) != nil {
		t.Errorf("NullIf(5, 5) expected nil")
	}
	if ptr := gormproc.NullIf(5, 6); ptr == nil || *ptr != 5 {
		t.Errorf("NullIf(5, 6) expected *5")
	}

	if gormproc.Greatest(10, 50, 30, 5) != 50 || gormproc.Greatest("a", "z", "m") != "z" {
		t.Errorf("Greatest failed")
	}
	if gormproc.Least(10, 50, 30, 5) != 5 || gormproc.Least("a", "z", "m") != "a" {
		t.Errorf("Least failed")
	}
}

func TestMathAndBitwiseBuiltins(t *testing.T) {
	if gormproc.Abs(-15.5) != 15.5 {
		t.Errorf("Abs failed")
	}
	if gormproc.Round(3.14159, 2) != 3.14 || gormproc.Round(3.6) != 4 {
		t.Errorf("Round failed")
	}
	if gormproc.Floor(3.9) != 3 || gormproc.Ceil(3.1) != 4 {
		t.Errorf("Floor/Ceil failed")
	}
	if gormproc.Pow(2, 8) != 256 {
		t.Errorf("Pow failed")
	}
	if gormproc.Mod(17, 5) != 2 {
		t.Errorf("Mod failed")
	}
	if gormproc.BitCount(0b101101) != 4 {
		t.Errorf("BitCount failed")
	}
	r := gormproc.Rand()
	if r < 0.0 || r >= 1.0 {
		t.Errorf("Rand out of range: %f", r)
	}
}

func TestStringBuiltins(t *testing.T) {
	if gormproc.Concat("user_", 123, "_ok") != "user_123_ok" {
		t.Errorf("Concat failed")
	}
	var nilStrPtr *string
	if gormproc.Concat("a", nilStrPtr, "b") != "" {
		t.Errorf("Concat with typed nil pointer expected empty string")
	}
	strVal := "hello"
	intVal := int64(99)
	if got := gormproc.Concat(&strVal, "_", &intVal); got != "hello_99" {
		t.Errorf("Concat with non-nil pointers failed: %s", got)
	}
	if gormproc.ConcatWS("-", "2026", "11", nil, nilStrPtr, "28") != "2026-11-28" {
		t.Errorf("ConcatWS failed")
	}
	if got := gormproc.ConcatWS(":", &strVal, nilStrPtr, &intVal); got != "hello:99" {
		t.Errorf("ConcatWS with non-nil and typed-nil pointers failed: %s", got)
	}
	if gormproc.Lower("HeLLo") != "hello" || gormproc.Upper("HeLLo") != "HELLO" {
		t.Errorf("Lower/Upper failed")
	}
	if gormproc.Trim("  hi \n") != "hi" || gormproc.LTrim("  hi ") != "hi " || gormproc.RTrim(" hi  ") != " hi" {
		t.Errorf("Trim/LTrim/RTrim failed")
	}
	if gormproc.TrimTrailing("barxxx", "x") != "bar" || gormproc.TrimLeading("xxxbar", "x") != "bar" {
		t.Errorf("TrimTrailing/TrimLeading failed")
	}
	if gormproc.Replace("a-b-c", "-", "_") != "a_b_c" {
		t.Errorf("Replace failed")
	}
	if gormproc.Substring("abcdef", 2, 3) != "bcd" || gormproc.Substring("abcdef", 4) != "def" || gormproc.Substring("abcdef", -2) != "ef" {
		t.Errorf("Substring failed")
	}
	if gormproc.Substring("abcdef", 0) != "" || gormproc.Substring("abcdef", 10) != "" || gormproc.Substring("abcdef", -10) != "" || gormproc.Substring("abcdef", 2, 0) != "" || gormproc.Substring("abcdef", 2, -1) != "" || gormproc.Substring("", 1, 2) != "" {
		t.Errorf("Substring edge cases failed")
	}
	if gormproc.SubstringIndex("www.mysql.com", ".", 2) != "www.mysql" || gormproc.SubstringIndex("www.mysql.com", ".", -2) != "mysql.com" {
		t.Errorf("SubstringIndex failed")
	}
	if gormproc.Left("abcdef", 3) != "abc" || gormproc.Right("abcdef", 2) != "ef" {
		t.Errorf("Left/Right failed")
	}
	if gormproc.LPad("7", 4, "0") != "0007" || gormproc.RPad("hi", 5, "!") != "hi!!!" {
		t.Errorf("LPad/RPad failed")
	}
	if gormproc.LPad("abcdef", 3, "0") != "abc" || gormproc.RPad("abcdef", 3, "0") != "abc" {
		t.Errorf("LPad/RPad truncation failed")
	}
	if gormproc.LPad("a", 5, "xy") != "xyxya" || gormproc.RPad("a", 5, "xy") != "axyxy" {
		t.Errorf("LPad/RPad multi-char pad failed")
	}
	if gormproc.LPad("a", 4, "") != "" || gormproc.RPad("a", 4, "") != "" || gormproc.LPad("a", 0, "x") != "" || gormproc.RPad("a", -1, "x") != "" {
		t.Errorf("LPad/RPad empty/non-positive length failed")
	}
	if gormproc.CharLength("čćž") != 3 || gormproc.ByteLength("čćž") != 6 {
		t.Errorf("CharLength/ByteLength failed")
	}
	if gormproc.FindInSet("b", "a,b,c,d") != 2 || gormproc.FindInSet("z", "a,b,c") != 0 {
		t.Errorf("FindInSet failed")
	}
	if got := gormproc.Format(1234567.891, 2); got != "1,234,567.89" {
		t.Errorf("Format failed: %s", got)
	}
	if got := gormproc.Format(-1234567.891, 2); got != "-1,234,567.89" {
		t.Errorf("Format negative failed: %s", got)
	}
	if got := gormproc.Format(1234.56, 0); got != "1,235" {
		t.Errorf("Format 0 decimals failed: %s", got)
	}
	if gormproc.Locate("bar", "foobarbaz") != 4 || gormproc.Locate("xyz", "foobarbaz") != 0 {
		t.Errorf("Locate failed")
	}
}

func TestDateTimeCryptoAndSessionBuiltins(t *testing.T) {
	if got := gormproc.DateFormat("2026-05-19 14:30:45", "%Y-%m-%d %H:%i:%s"); got != "2026-05-19 14:30:45" {
		t.Errorf("DateFormat failed: %s", got)
	}
	if got := gormproc.DateAdd("2026-05-10 12:00:00", 5, "DAY"); got != "2026-05-15 12:00:00" {
		t.Errorf("DateAdd failed: %s", got)
	}
	if got := gormproc.DateSub("2026-05-10 12:00:00", 2, "HOUR"); got != "2026-05-10 10:00:00" {
		t.Errorf("DateSub failed: %s", got)
	}
	if got := gormproc.DateDiff("2026-05-15", "2026-05-10"); got != 5 {
		t.Errorf("DateDiff failed: %d", got)
	}
	if got := gormproc.TimestampDiff("MINUTE", "2026-05-10 12:00:00", "2026-05-10 13:30:00"); got != 90 {
		t.Errorf("TimestampDiff MINUTE failed: %d", got)
	}
	if got := gormproc.TimestampDiff("SECOND", "2026-05-10 12:00:10", "2026-05-10 12:00:00"); got != -10 {
		t.Errorf("TimestampDiff negative SECOND failed: %d", got)
	}
	if got := gormproc.TimestampDiff("DAY", "2026-05-01 00:00:00", "2026-05-11 00:00:00"); got != 10 {
		t.Errorf("TimestampDiff DAY failed: %d", got)
	}
	if got := gormproc.TimestampDiff("MONTH", "2026-01-15", "2026-04-20"); got != 3 {
		t.Errorf("TimestampDiff MONTH failed: %d", got)
	}
	if got := gormproc.TimestampDiff("YEAR", "2020-05-10", "2026-05-10"); got != 6 {
		t.Errorf("TimestampDiff YEAR failed: %d", got)
	}

	ts := gormproc.UnixTimestamp("2026-01-01 00:00:00")
	if ts != 1767225600 {
		t.Errorf("UnixTimestamp failed: %d", ts)
	}
	if got := gormproc.FromUnixTime(1767225600); got != "2026-01-01 00:00:00" {
		t.Errorf("FromUnixTime failed: %s", got)
	}
	if len(gormproc.CurDate()) != 10 || len(gormproc.UTCDate()) != 10 || len(gormproc.UTCTimestamp()) != 19 {
		t.Errorf("CurDate/UTCDate/UTCTimestamp format error")
	}

	db := &gorm.DB{RowsAffected: 7}
	if gormproc.RowCount(db) != 7 || gormproc.RowCount(nil) != 0 {
		t.Errorf("RowCount failed")
	}

	u := gormproc.UUID()
	if len(u) != 36 || strings.Count(u, "-") != 4 {
		t.Errorf("UUID invalid: %s", u)
	}

	if got := gormproc.MD5("hello"); got != "5d41402abc4b2a76b9719d911017c592" {
		t.Errorf("MD5 failed: %s", got)
	}
	if got := gormproc.SHA2("hello", 224); len(got) != 56 {
		t.Errorf("SHA2(224) length = %d", len(got))
	}
	if got := gormproc.SHA2("hello", 256); got != "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824" {
		t.Errorf("SHA2(256) failed: %s", got)
	}
	if got := gormproc.SHA2("hello", 0); got != "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824" {
		t.Errorf("SHA2(0) failed: %s", got)
	}
	if got := gormproc.SHA2("hello", 384); len(got) != 96 {
		t.Errorf("SHA2(384) length = %d", len(got))
	}
	if got := gormproc.SHA2("hello", 512); len(got) != 128 {
		t.Errorf("SHA2(512) length = %d", len(got))
	}
}
