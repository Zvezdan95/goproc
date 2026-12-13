# Functions, Polyfills & Type Mapping

[← Back to README](../README.md)

The root `gormproc` package exports pure-Go polyfills for standard **MySQL** and **PostgreSQL** built-in SQL functions, plus SQL type aliases. Using these functions inside a `//gorm:procedure` lets the exact same code run natively in Go tests and compile to native SQL on both dialects.

> **Design rule**: `gormproc` only exports core runtime APIs and standard native SQL built-in functions (enforced by [`native_sql_guard_test.go`](../native_sql_guard_test.go)). Application-specific database functions should be declared in your own repo using `//gorm:func` (see [External Calls](multi-return-and-inout.md#3-calling-external-sub-procedures-gormproc--custom-udfs-gormfunc)).

---

## SQL Type Aliases & Go-to-SQL Type Mapping

### Built-in Type Aliases

```go
type JSON = string      // MySQL: JSON             | PostgreSQL: TEXT
type Decimal = float64  // MySQL: DECIMAL(65,18)   | PostgreSQL: NUMERIC
```

### Go → SQL Type Mapping Table

| Go Type | MySQL SQL Type | PostgreSQL SQL Type |
| :--- | :--- | :--- |
| `gormproc.JSON` | `JSON` | `TEXT` |
| `gormproc.Decimal` | `DECIMAL(65,18)` | `NUMERIC` |
| `bool`, `sql.NullBool` | `BOOLEAN` | `BOOLEAN` |
| `int8`, `uint8`, `byte` | `TINYINT` | `SMALLINT` |
| `int16`, `uint16`, `sql.NullInt16` | `SMALLINT` | `SMALLINT` |
| `int`, `int32` | `INT` | `INTEGER` |
| `int64`, `uint`, `uint32`, `uint64`, `sql.NullInt32`, `sql.NullInt64` | `BIGINT` | `BIGINT` |
| `float32`, `float64`, `sql.NullFloat64` | `DOUBLE` | `NUMERIC` |
| `string`, `sql.NullString` | `TEXT` | `TEXT` |
| `time.Time`, `gorm.DeletedAt`, `sql.NullTime` | `DATETIME` | `TIMESTAMP` |
| `*T` (pointer to any of the above) | Same SQL type (nullable) | Same SQL type (nullable) |

> **Struct field inference note:** When flattening a Go `string` struct field on MySQL (via `goTypeToMySQLSQL`), field names containing `error`, `warning`, `json`, `data`, or `payload` default to `JSON`; all other `string` fields default to `TEXT`. Explicit `gormproc.JSON` always maps to `JSON` on MySQL and `TEXT` on PostgreSQL.

---

## Session, Query & Error Helpers

| Go Signature | MySQL SQL | PostgreSQL SQL |
| :--- | :--- | :--- |
| `LastInsertID(db *gorm.DB) int64` | `LAST_INSERT_ID()` | `LASTVAL()` |
| `RowCount(db *gorm.DB) int64` | `ROW_COUNT()` | `GET DIAGNOSTICS v_<var> = ROW_COUNT;` *(on direct assignment `cnt := gormproc.RowCount(tx)` / `cnt = gormproc.RowCount(tx)`; inline expression usage is not valid PostgreSQL SQL—use direct assignment, GORM `RowsAffected`, or generics `(ra, err)`)* |
| `SelectInto(db *gorm.DB, query string, args ...interface{}) error` | `SELECT ... INTO v_a, v_b ...` *(0 rows preserve prior values)* | `DECLARE _prev_0 ... BEGIN SELECT ... INTO ...; IF NOT FOUND THEN ... END IF; END;` |
| `SignalError(errno int64, msg string) error` | `SIGNAL SQLSTATE '45000' SET MYSQL_ERRNO = errno, MESSAGE_TEXT = msg;` | `RAISE EXCEPTION 'msg' USING ERRCODE = '45000';` |

Standard Go error constructors `errors.New("msg")` and `fmt.Errorf("msg")` also transpile directly to `SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = "msg";` (MySQL) and `RAISE EXCEPTION 'msg';` (PostgreSQL).

---

## JSON Functions

All JSON path arguments follow JSONPath syntax (e.g., `"$.user.name"`, `"$.items[0]"`):

| Go Signature | MySQL SQL | PostgreSQL SQL |
| :--- | :--- | :--- |
| `JSONExtract(doc, path string) string` | `JSON_EXTRACT(doc, path)` | `jsonb_path_query_first((doc)::jsonb, (path)::jsonpath)::text` |
| `JSONExtractString(jsonStr, path string) string` | `JSON_UNQUOTE(JSON_EXTRACT(jsonStr, path))` | `(jsonStr ->> path)` |
| `JSONExtractFloat64(jsonStr, path string) float64` | `JSON_UNQUOTE(JSON_EXTRACT(jsonStr, path))` | `(jsonStr ->> path)` |
| `JSONLength(jsonStr, path string) int64` | `JSON_LENGTH(jsonStr, path)` | `jsonb_array_length((jsonStr)::jsonb)` |
| `JSONMergePreserve(json1, json2 string) string` | `JSON_MERGE_PRESERVE(json1, json2)` | `((json1)::jsonb \|\| (json2)::jsonb)::text` |
| `JSONArrayAppend(jsonStr, path string, val interface{}) string` | `JSON_ARRAY_APPEND(jsonStr, path, val)` | `((jsonStr)::jsonb \|\| jsonb_build_array(to_jsonb(val)))::text` |
| `JSONOverlaps(json1, json2 string) bool` | `JSON_OVERLAPS(json1, json2)` | `((json1)::jsonb ?\| array[json2])` |
| `JSONObject(keyValPairs ...interface{}) string` | `JSON_OBJECT(k1, v1, ...)` | `jsonb_build_object(k1, v1, ...)::text` |
| `JSONArray(vals ...interface{}) string` | `JSON_ARRAY(v1, ...)` | `jsonb_build_array(v1, ...)::text` |
| `JSONSet(doc string, pathValPairs ...interface{}) string` | `JSON_SET(doc, p1, v1, ...)` | `jsonb_set((doc)::jsonb, ..., true)::text` |
| `JSONInsert(doc string, pathValPairs ...interface{}) string` | `JSON_INSERT(doc, p1, v1, ...)` | `jsonb_set((doc)::jsonb, ..., true)::text` |
| `JSONReplace(doc string, pathValPairs ...interface{}) string` | `JSON_REPLACE(doc, p1, v1, ...)` | `jsonb_set((doc)::jsonb, ..., false)::text` |
| `JSONRemove(doc string, paths ...string) string` | `JSON_REMOVE(doc, p1, ...)` | `((doc)::jsonb #- string_to_array(...))::text` |
| `JSONContains(target, candidate string, path ...string) bool` | `JSON_CONTAINS(target, candidate[, path])` | `((target)::jsonb @> (candidate)::jsonb)` *(or `jsonb_path_query_first(...) @> ...` with `path`)* |
| `JSONContainsPath(doc, oneOrAll string, paths ...string) bool` | `JSON_CONTAINS_PATH(doc, oneOrAll, p1, ...)` | `jsonb_path_exists((doc)::jsonb, (p)::jsonpath)` *(joined with `OR` for `"one"`, `AND` for `"all"`)* |
| `JSONKeys(doc string, path ...string) string` | `JSON_KEYS(doc[, path])` | `(SELECT COALESCE(jsonb_agg(k), '[]'::jsonb)::text FROM jsonb_object_keys(...) AS k)` |
| `JSONQuote(s string) string` | `JSON_QUOTE(s)` | `to_jsonb(s)::text` |
| `JSONUnquote(s string) string` | `JSON_UNQUOTE(s)` | `((s)::jsonb #>> '{}')` |
| `JSONType(val string) string` | `JSON_TYPE(val)` | `UPPER(jsonb_typeof((val)::jsonb))` |
| `JSONValid(val string) bool` | `JSON_VALID(val)` | `((val) IS JSON)` *(PostgreSQL 16+)* |
| `JSONSearch(doc, oneOrAll, searchStr string) string` | `JSON_SEARCH(doc, oneOrAll, searchStr)` | `JSON_SEARCH(doc, oneOrAll, searchStr)` *(MySQL-specific; requires custom function on PG)* |

---

## Conditional & Null-Handling Functions

| Go Signature | MySQL SQL | PostgreSQL SQL |
| :--- | :--- | :--- |
| `If[T any](cond bool, thenVal, elseVal T) T` | `IF(cond, thenVal, elseVal)` | `(CASE WHEN cond THEN thenVal ELSE elseVal END)` |
| `IfNull[T any](val *T, fallback T) T` | `IFNULL(val, fallback)` | `COALESCE(val, fallback)` |
| `IfNullString[T any](val *T, fallback string) string` | `IFNULL(val, fallback)` | `COALESCE((val)::text, fallback)` |
| `Coalesce[T any](vals ...*T) T` | `COALESCE(v1, v2, ...)` | `COALESCE(v1, v2, ...)` |
| `NullIf[T comparable](a, b T) *T` | `NULLIF(a, b)` | `NULLIF(a, b)` |
| `Greatest[T cmp.Ordered](vals ...T) T` | `GREATEST(v1, v2, ...)` | `GREATEST(v1, v2, ...)` |
| `Least[T cmp.Ordered](vals ...T) T` | `LEAST(v1, v2, ...)` | `LEAST(v1, v2, ...)` |

---

## Math & Bitwise Functions

| Go Signature | MySQL SQL | PostgreSQL SQL |
| :--- | :--- | :--- |
| `Abs(x float64) float64` | `ABS(x)` | `ABS(x)` |
| `Round(x float64, decimals ...int) float64` | `ROUND(x[, decimals])` | `ROUND(x[, decimals])` |
| `Floor(x float64) float64` | `FLOOR(x)` | `FLOOR(x)` |
| `Ceil(x float64) float64` | `CEIL(x)` | `CEIL(x)` |
| `Pow(x, y float64) float64` | `POW(x, y)` | `POW(x, y)` |
| `Mod(x, y int64) int64` | `MOD(x, y)` | `MOD(x, y)` |
| `BitCount(x uint64) int64` | `BIT_COUNT(x)` | `bit_count((x)::bit(64))` |
| `Rand() float64` | `RAND()` | `RANDOM()` |

Standard Go `math.Abs`, `math.Floor`, `math.Ceil`, `math.Round`, and `math.Pow` are also accepted directly and compile to `ABS`, `FLOOR`, `CEIL`, `ROUND`, and `POW`.

---

## String Functions

| Go Signature | MySQL SQL | PostgreSQL SQL |
| :--- | :--- | :--- |
| `Concat(vals ...interface{}) string` | `CONCAT(v1, v2, ...)` | `CONCAT(v1, v2, ...)` |
| `ConcatWS(sep string, vals ...interface{}) string` | `CONCAT_WS(sep, v1, ...)` | `CONCAT_WS(sep, v1, ...)` |
| `Lower(s string) string` | `LOWER(s)` | `LOWER(s)` |
| `Upper(s string) string` | `UPPER(s)` | `UPPER(s)` |
| `Trim(s string) string` | `TRIM(s)` | `TRIM(s)` |
| `LTrim(s string) string` | `LTRIM(s)` | `LTRIM(s)` |
| `RTrim(s string) string` | `RTRIM(s)` | `RTRIM(s)` |
| `TrimTrailing(s, cutset string) string` | `TRIM(TRAILING cutset FROM s)` | `TRIM(TRAILING cutset FROM s)` |
| `TrimLeading(s, cutset string) string` | `TRIM(LEADING cutset FROM s)` | `TRIM(LEADING cutset FROM s)` |
| `Replace(s, old, newStr string) string` | `REPLACE(s, old, newStr)` | `REPLACE(s, old, newStr)` |
| `Substring(s string, pos int, length ...int) string` | `SUBSTRING(s, pos[, length])` | `SUBSTRING(s, pos[, length])` |
| `SubstringIndex(s, delim string, count int) string` | `SUBSTRING_INDEX(s, delim, count)` | `split_part(s, delim, count)` |
| `Left(s string, n int) string` | `LEFT(s, n)` | `LEFT(s, n)` |
| `Right(s string, n int) string` | `RIGHT(s, n)` | `RIGHT(s, n)` |
| `LPad(s string, length int, pad string) string` | `LPAD(s, length, pad)` | `LPAD(s, length, pad)` |
| `RPad(s string, length int, pad string) string` | `RPAD(s, length, pad)` | `RPAD(s, length, pad)` |
| `CharLength(s string) int64` | `CHAR_LENGTH(s)` | `CHAR_LENGTH(s)` |
| `ByteLength(s string) int64` | `LENGTH(s)` | `OCTET_LENGTH(s)` |
| `FindInSet(needle, haystackList string) int64` | `FIND_IN_SET(needle, haystackList)` | `COALESCE(array_position(string_to_array(haystackList, ','), needle), 0)` |
| `Format(x float64, decimals int) string` | `FORMAT(x, decimals)` | `ROUND((x)::numeric, decimals)::text` |
| `Locate(substr, str string) int64` | `LOCATE(substr, str)` | `POSITION(substr IN str)` |

Go's builtin `len(s)` is also allowed and compiles to `CHAR_LENGTH(s)` on MySQL and `LENGTH(s)` on PostgreSQL. `fmt.Sprintf` is compiled to `CONCAT(...)` on both dialects.

---

## Date & Time Functions

| Go Signature | MySQL SQL | PostgreSQL SQL |
| :--- | :--- | :--- |
| `Now() string` | `NOW(3)` | `CURRENT_TIMESTAMP::TEXT` |
| `CurDate() string` | `CURDATE()` | `CURRENT_DATE::text` |
| `UTCDate() string` | `UTC_DATE()` | `(CURRENT_TIMESTAMP AT TIME ZONE 'UTC')::date::text` |
| `UTCTimestamp() string` | `UTC_TIMESTAMP()` | `(CURRENT_TIMESTAMP AT TIME ZONE 'UTC')::text` |
| `DateFormat(dt, format string) string` | `DATE_FORMAT(dt, format)` | `to_char((dt)::timestamp, <pgFormat>)` *(auto-converts MySQL `%Y`, `%m`, `%d`, `%H`, `%i`, `%s`, etc.)* |
| `DateAdd(dt string, amount int64, unit string) string` | `DATE_ADD(dt, INTERVAL amount UNIT)` | `((dt)::timestamp + ((amount)::text \|\| ' UNIT')::interval)::text` *(converts `QUARTER` to `* 3 MONTH`)* |
| `DateSub(dt string, amount int64, unit string) string` | `DATE_SUB(dt, INTERVAL amount UNIT)` | `((dt)::timestamp - ((amount)::text \|\| ' UNIT')::interval)::text` *(converts `QUARTER` to `* 3 MONTH`)* |
| `DateDiff(dt1, dt2 string) int64` | `DATEDIFF(dt1, dt2)` | `((dt1)::date - (dt2)::date)` |
| `TimestampDiff(unit, dt1, dt2 string) int64` | `TIMESTAMPDIFF(UNIT, dt1, dt2)` | `EXTRACT(EPOCH FROM ((dt2)::timestamp - (dt1)::timestamp))...::bigint` *(scaled for `MICROSECOND`, `SECOND`, `MINUTE`, `HOUR`, `DAY`)* |
| `UnixTimestamp(dt ...string) int64` | `UNIX_TIMESTAMP([dt])` | `EXTRACT(EPOCH FROM [CURRENT_TIMESTAMP \| (dt)::timestamp])::bigint` |
| `FromUnixTime(ts int64) string` | `FROM_UNIXTIME(ts)` | `to_timestamp(ts)::text` |

---

## Crypto & UUID Functions

| Go Signature | MySQL SQL | PostgreSQL SQL |
| :--- | :--- | :--- |
| `UUID() string` | `UUID()` | `gen_random_uuid()::text` |
| `MD5(s string) string` | `MD5(s)` | `MD5(s)` |
| `SHA2(s string, bits int) string` | `SHA2(s, bits)` | `encode(sha224\|sha256\|sha384\|sha512((s)::bytea), 'hex')` |

---

## Next Steps

- [CLI Reference & Migrations](cli-and-migrations.md) — Flags, schemas, `AutoMigrate`, and `PruneProcedures`
- [Architecture, Inlining & Compile-Time Limits](architecture-and-limits.md) — Helper inlining and what is allowed/rejected at compile time
