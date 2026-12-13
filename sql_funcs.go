package gormproc

import (
	"cmp"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"math"
	"math/bits"
	mathrand "math/rand/v2"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// If is the Go polyfill for MySQL IF(cond, thenVal, elseVal) / Postgres (CASE WHEN cond THEN thenVal ELSE elseVal END).
func If[T any](cond bool, thenVal, elseVal T) T {
	if cond {
		return thenVal
	}
	return elseVal
}

// IfNull is the Go polyfill for MySQL IFNULL(val, fallback) / Postgres COALESCE(val, fallback).
func IfNull[T any](val *T, fallback T) T {
	if val != nil {
		return *val
	}
	return fallback
}

// IfNullString is the Go polyfill for MySQL IFNULL(val, fallback) / Postgres COALESCE((val)::text, fallback)
// when val is a typed pointer (such as *gormproc.Decimal or *int64) and fallback is a string.
func IfNullString[T any](val *T, fallback string) string {
	if val == nil {
		return fallback
	}
	return fmt.Sprintf("%v", *val)
}

// Coalesce is the Go polyfill for SQL COALESCE(v1, v2, ...).
func Coalesce[T any](vals ...*T) T {
	for _, v := range vals {
		if v != nil {
			return *v
		}
	}
	var zero T
	return zero
}

// NullIf is the Go polyfill for SQL NULLIF(a, b).
func NullIf[T comparable](a, b T) *T {
	if a == b {
		return nil
	}
	res := a
	return &res
}

// Greatest is the Go polyfill for SQL GREATEST(v1, v2, ...).
func Greatest[T cmp.Ordered](vals ...T) T {
	if len(vals) == 0 {
		var zero T
		return zero
	}
	maxVal := vals[0]
	for _, v := range vals[1:] {
		if cmp.Compare(v, maxVal) > 0 {
			maxVal = v
		}
	}
	return maxVal
}

// Least is the Go polyfill for SQL LEAST(v1, v2, ...).
func Least[T cmp.Ordered](vals ...T) T {
	if len(vals) == 0 {
		var zero T
		return zero
	}
	minVal := vals[0]
	for _, v := range vals[1:] {
		if cmp.Compare(v, minVal) < 0 {
			minVal = v
		}
	}
	return minVal
}

// Abs is the Go polyfill for SQL ABS(x).
func Abs(x float64) float64 {
	return math.Abs(x)
}

// Round is the Go polyfill for SQL ROUND(x[, decimals]).
func Round(x float64, decimals ...int) float64 {
	if len(decimals) == 0 || decimals[0] == 0 {
		return math.Round(x)
	}
	p := math.Pow(10, float64(decimals[0]))
	return math.Round(x*p) / p
}

// Floor is the Go polyfill for SQL FLOOR(x).
func Floor(x float64) float64 {
	return math.Floor(x)
}

// Ceil is the Go polyfill for SQL CEIL(x).
func Ceil(x float64) float64 {
	return math.Ceil(x)
}

// Pow is the Go polyfill for SQL POW(x, y) / POWER(x, y).
func Pow(x, y float64) float64 {
	return math.Pow(x, y)
}

// Mod is the Go polyfill for SQL MOD(x, y).
func Mod(x, y int64) int64 {
	if y == 0 {
		return 0
	}
	return x % y
}

// BitCount is the Go polyfill for MySQL BIT_COUNT(x) / Postgres bit_count(x::bit(64)).
func BitCount(x uint64) int64 {
	return int64(bits.OnesCount64(x))
}

// Rand is the Go polyfill for MySQL RAND() / Postgres RANDOM().
func Rand() float64 {
	return mathrand.Float64()
}

func unwrapConcatArg(v interface{}) (interface{}, bool) {
	if v == nil {
		return nil, true
	}
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Ptr {
		if rv.IsNil() {
			return nil, true
		}
		rv = rv.Elem()
	}
	return rv.Interface(), false
}

// Concat is the Go polyfill for SQL CONCAT(...).
func Concat(vals ...interface{}) string {
	var b strings.Builder
	for _, v := range vals {
		unwrapped, isNil := unwrapConcatArg(v)
		if isNil {
			return ""
		}
		b.WriteString(fmt.Sprint(unwrapped))
	}
	return b.String()
}

// ConcatWS is the Go polyfill for SQL CONCAT_WS(sep, ...).
func ConcatWS(sep string, vals ...interface{}) string {
	var parts []string
	for _, v := range vals {
		unwrapped, isNil := unwrapConcatArg(v)
		if isNil {
			continue
		}
		parts = append(parts, fmt.Sprint(unwrapped))
	}
	return strings.Join(parts, sep)
}

// Lower is the Go polyfill for SQL LOWER(s).
func Lower(s string) string {
	return strings.ToLower(s)
}

// Upper is the Go polyfill for SQL UPPER(s).
func Upper(s string) string {
	return strings.ToUpper(s)
}

// Trim is the Go polyfill for SQL TRIM(s).
func Trim(s string) string {
	return strings.TrimSpace(s)
}

// LTrim is the Go polyfill for SQL LTRIM(s).
func LTrim(s string) string {
	return strings.TrimLeft(s, " \t\n\r")
}

// RTrim is the Go polyfill for SQL RTRIM(s).
func RTrim(s string) string {
	return strings.TrimRight(s, " \t\n\r")
}

// TrimTrailing is the Go polyfill for SQL TRIM(TRAILING cutset FROM s).
func TrimTrailing(s, cutset string) string {
	if cutset == "" {
		return s
	}
	for strings.HasSuffix(s, cutset) {
		s = strings.TrimSuffix(s, cutset)
	}
	return s
}

// TrimLeading is the Go polyfill for SQL TRIM(LEADING cutset FROM s).
func TrimLeading(s, cutset string) string {
	if cutset == "" {
		return s
	}
	for strings.HasPrefix(s, cutset) {
		s = strings.TrimPrefix(s, cutset)
	}
	return s
}

// Replace is the Go polyfill for SQL REPLACE(s, old, new).
func Replace(s, old, newStr string) string {
	return strings.ReplaceAll(s, old, newStr)
}

// Substring is the Go polyfill for SQL SUBSTRING(s, pos[, length]) (1-based index; negative pos counts from end).
func Substring(s string, pos int, length ...int) string {
	runes := []rune(s)
	n := len(runes)
	if n == 0 || pos == 0 {
		return ""
	}
	startIdx := n + pos
	if pos > 0 {
		startIdx = pos - 1
	}
	if startIdx < 0 || startIdx >= n {
		return ""
	}
	if len(length) == 0 {
		return string(runes[startIdx:])
	}
	if length[0] <= 0 {
		return ""
	}
	endIdx := min(startIdx+length[0], n)
	return string(runes[startIdx:endIdx])
}

// SubstringIndex is the Go polyfill for MySQL SUBSTRING_INDEX(s, delim, count).
func SubstringIndex(s, delim string, count int) string {
	if delim == "" || count == 0 {
		return ""
	}
	parts := strings.Split(s, delim)
	if count > 0 {
		if count >= len(parts) {
			return s
		}
		return strings.Join(parts[:count], delim)
	}
	negCount := -count
	if negCount >= len(parts) {
		return s
	}
	return strings.Join(parts[len(parts)-negCount:], delim)
}

// Left is the Go polyfill for SQL LEFT(s, n).
func Left(s string, n int) string {
	if n <= 0 {
		return ""
	}
	runes := []rune(s)
	if n >= len(runes) {
		return s
	}
	return string(runes[:n])
}

// Right is the Go polyfill for SQL RIGHT(s, n).
func Right(s string, n int) string {
	if n <= 0 {
		return ""
	}
	runes := []rune(s)
	if n >= len(runes) {
		return s
	}
	return string(runes[len(runes)-n:])
}

func repeatPadRunes(pad string, needed int) (string, bool) {
	padRunes := []rune(pad)
	if len(padRunes) == 0 {
		return "", false
	}
	buf := make([]rune, 0, needed+len(padRunes))
	for len(buf) < needed {
		buf = append(buf, padRunes...)
	}
	return string(buf[:needed]), true
}

// LPad is the Go polyfill for SQL LPAD(s, length, pad).
func LPad(s string, length int, pad string) string {
	if length <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) >= length {
		return string(runes[:length])
	}
	prefix, ok := repeatPadRunes(pad, length-len(runes))
	if !ok {
		return ""
	}
	return prefix + s
}

// RPad is the Go polyfill for SQL RPAD(s, length, pad).
func RPad(s string, length int, pad string) string {
	if length <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) >= length {
		return string(runes[:length])
	}
	suffix, ok := repeatPadRunes(pad, length-len(runes))
	if !ok {
		return ""
	}
	return s + suffix
}

// CharLength is the Go polyfill for SQL CHAR_LENGTH(s).
func CharLength(s string) int64 {
	return int64(utf8.RuneCountInString(s))
}

// ByteLength is the Go polyfill for MySQL LENGTH(s) / Postgres OCTET_LENGTH(s).
func ByteLength(s string) int64 {
	return int64(len(s))
}

// FindInSet is the Go polyfill for MySQL FIND_IN_SET(needle, haystackList).
func FindInSet(needle, haystackList string) int64 {
	if haystackList == "" {
		return 0
	}
	for i, item := range strings.Split(haystackList, ",") {
		if item == needle {
			return int64(i + 1)
		}
	}
	return 0
}

// Format is the Go polyfill for MySQL FORMAT(x, decimals).
func Format(x float64, decimals int) string {
	if decimals < 0 {
		decimals = 0
	}
	raw := strconv.FormatFloat(x, 'f', decimals, 64)
	neg := strings.HasPrefix(raw, "-")
	if neg {
		raw = raw[1:]
	}
	intPart, fracPart, hasFrac := strings.Cut(raw, ".")
	var commafied []byte
	for i := 0; i < len(intPart); i++ {
		if i > 0 && (len(intPart)-i)%3 == 0 {
			commafied = append(commafied, ',')
		}
		commafied = append(commafied, intPart[i])
	}
	res := string(commafied)
	if hasFrac {
		res += "." + fracPart
	}
	if neg {
		return "-" + res
	}
	return res
}

// Locate is the Go polyfill for MySQL LOCATE(substr, str) / Postgres POSITION(substr IN str).
func Locate(substr, str string) int64 {
	if substr == "" {
		return 1
	}
	byteIdx := strings.Index(str, substr)
	if byteIdx == -1 {
		return 0
	}
	return int64(utf8.RuneCountInString(str[:byteIdx]) + 1)
}

// Now polyfill returns the current UTC timestamp formatted with millisecond precision in Go,
// and transpiles to NOW(3) in MySQL / CURRENT_TIMESTAMP::TEXT in PostgreSQL.
func Now() string {
	return time.Now().UTC().Format("2006-01-02 15:04:05.000")
}

var sqlDateTimeLayouts = []string{
	"2006-01-02 15:04:05.999999999",
	"2006-01-02 15:04:05.000",
	"2006-01-02 15:04:05",
	time.RFC3339Nano,
	time.RFC3339,
	"2006-01-02T15:04:05",
	"2006-01-02",
}

func parseSQLDateTime(dt string) (time.Time, bool) {
	dt = strings.TrimSpace(dt)
	for _, layout := range sqlDateTimeLayouts {
		if t, err := time.Parse(layout, dt); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

var sqlDateFormatReplacer = strings.NewReplacer(
	"%Y", "2006",
	"%y", "06",
	"%m", "01",
	"%c", "1",
	"%d", "02",
	"%e", "2",
	"%H", "15",
	"%h", "03",
	"%I", "03",
	"%i", "04",
	"%s", "05",
	"%S", "05",
	"%f", "000000",
	"%p", "PM",
	"%W", "Monday",
	"%a", "Mon",
	"%M", "January",
	"%b", "Jan",
	"%T", "15:04:05",
	"%%", "%",
)

// DateFormat is the Go polyfill for MySQL DATE_FORMAT(dt, format) / Postgres to_char(dt::timestamp, ...).
func DateFormat(dt, format string) string {
	t, ok := parseSQLDateTime(dt)
	if !ok {
		return ""
	}
	return t.Format(sqlDateFormatReplacer.Replace(format))
}

func addSQLTimeInterval(t time.Time, amount int64, unit string) time.Time {
	switch strings.ToUpper(strings.TrimSpace(unit)) {
	case "MICROSECOND", "MICROSECONDS":
		return t.Add(time.Duration(amount) * time.Microsecond)
	case "MILLISECOND", "MILLISECONDS":
		return t.Add(time.Duration(amount) * time.Millisecond)
	case "SECOND", "SECONDS":
		return t.Add(time.Duration(amount) * time.Second)
	case "MINUTE", "MINUTES":
		return t.Add(time.Duration(amount) * time.Minute)
	case "HOUR", "HOURS":
		return t.Add(time.Duration(amount) * time.Hour)
	case "DAY", "DAYS":
		return t.AddDate(0, 0, int(amount))
	case "WEEK", "WEEKS":
		return t.AddDate(0, 0, int(amount)*7)
	case "MONTH", "MONTHS":
		return t.AddDate(0, int(amount), 0)
	case "QUARTER", "QUARTERS":
		return t.AddDate(0, int(amount)*3, 0)
	case "YEAR", "YEARS":
		return t.AddDate(int(amount), 0, 0)
	default:
		return t.Add(time.Duration(amount) * time.Second)
	}
}

func formatSQLTimePreservingLayout(orig string, t time.Time) string {
	trimmed := strings.TrimSpace(orig)
	if len(trimmed) == 10 && !strings.Contains(trimmed, ":") {
		return t.Format("2006-01-02")
	}
	if strings.Contains(trimmed, ".") {
		return t.Format("2006-01-02 15:04:05.000")
	}
	return t.Format("2006-01-02 15:04:05")
}

// DateAdd is the Go polyfill for MySQL DATE_ADD(dt, INTERVAL amount unit).
func DateAdd(dt string, amount int64, unit string) string {
	t, ok := parseSQLDateTime(dt)
	if !ok {
		return dt
	}
	return formatSQLTimePreservingLayout(dt, addSQLTimeInterval(t, amount, unit))
}

// DateSub is the Go polyfill for MySQL DATE_SUB(dt, INTERVAL amount unit).
func DateSub(dt string, amount int64, unit string) string {
	return DateAdd(dt, -amount, unit)
}

// DateDiff is the Go polyfill for MySQL DATEDIFF(dt1, dt2) (returns dt1 - dt2 in days).
func DateDiff(dt1, dt2 string) int64 {
	t1, ok1 := parseSQLDateTime(dt1)
	t2, ok2 := parseSQLDateTime(dt2)
	if !ok1 || !ok2 {
		return 0
	}
	d1 := time.Date(t1.Year(), t1.Month(), t1.Day(), 0, 0, 0, 0, time.UTC)
	d2 := time.Date(t2.Year(), t2.Month(), t2.Day(), 0, 0, 0, 0, time.UTC)
	return int64(d1.Sub(d2) / (24 * time.Hour))
}

// TimestampDiff is the Go polyfill for MySQL TIMESTAMPDIFF(unit, dt1, dt2) (returns dt2 - dt1 in unit).
func TimestampDiff(unit, dt1, dt2 string) int64 {
	t1, ok1 := parseSQLDateTime(dt1)
	t2, ok2 := parseSQLDateTime(dt2)
	if !ok1 || !ok2 {
		return 0
	}
	diff := t2.Sub(t1)
	switch strings.ToUpper(strings.TrimSpace(unit)) {
	case "MICROSECOND", "MICROSECONDS":
		return diff.Microseconds()
	case "SECOND", "SECONDS":
		return int64(diff / time.Second)
	case "MINUTE", "MINUTES":
		return int64(diff / time.Minute)
	case "HOUR", "HOURS":
		return int64(diff / time.Hour)
	case "DAY", "DAYS":
		return int64(diff / (24 * time.Hour))
	case "WEEK", "WEEKS":
		return int64(diff / (7 * 24 * time.Hour))
	case "MONTH", "MONTHS":
		total := (t2.Year()-t1.Year())*12 + int(t2.Month()) - int(t1.Month())
		if t2.Day() < t1.Day() && total > 0 {
			total--
		} else if t2.Day() > t1.Day() && total < 0 {
			total++
		}
		return int64(total)
	case "YEAR", "YEARS":
		years := t2.Year() - t1.Year()
		if (t2.Month() < t1.Month() || (t2.Month() == t1.Month() && t2.Day() < t1.Day())) && years > 0 {
			years--
		}
		return int64(years)
	default:
		return int64(diff / time.Second)
	}
}

// UnixTimestamp is the Go polyfill for MySQL UNIX_TIMESTAMP([dt]).
func UnixTimestamp(dt ...string) int64 {
	if len(dt) == 0 || strings.TrimSpace(dt[0]) == "" {
		return time.Now().UTC().Unix()
	}
	t, ok := parseSQLDateTime(dt[0])
	if !ok {
		return 0
	}
	return t.Unix()
}

// FromUnixTime is the Go polyfill for MySQL FROM_UNIXTIME(ts).
func FromUnixTime(ts int64) string {
	return time.Unix(ts, 0).UTC().Format("2006-01-02 15:04:05")
}

// CurDate is the Go polyfill for MySQL CURDATE() / Postgres CURRENT_DATE::text.
func CurDate() string {
	return time.Now().UTC().Format("2006-01-02")
}

// UTCDate is the Go polyfill for MySQL UTC_DATE().
func UTCDate() string {
	return time.Now().UTC().Format("2006-01-02")
}

// UTCTimestamp is the Go polyfill for MySQL UTC_TIMESTAMP().
func UTCTimestamp() string {
	return time.Now().UTC().Format("2006-01-02 15:04:05")
}

// UUID is the Go polyfill for MySQL UUID() / Postgres gen_random_uuid()::text.
func UUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// MD5 is the Go polyfill for SQL MD5(s).
func MD5(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

// SHA2 is the Go polyfill for MySQL SHA2(s, bits) / Postgres encode(sha256/sha384/sha512(...), 'hex').
func SHA2(s string, bits int) string {
	switch bits {
	case 224:
		sum := sha256.Sum224([]byte(s))
		return hex.EncodeToString(sum[:])
	case 384:
		sum := sha512.Sum384([]byte(s))
		return hex.EncodeToString(sum[:])
	case 512:
		sum := sha512.Sum512([]byte(s))
		return hex.EncodeToString(sum[:])
	default: // 0 or 256
		sum := sha256.Sum256([]byte(s))
		return hex.EncodeToString(sum[:])
	}
}
