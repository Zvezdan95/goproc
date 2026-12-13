package gormproc

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
)

var (
	timeReflectType      = reflect.TypeOf(time.Time{})
	deletedAtReflectType = reflect.TypeOf(gorm.DeletedAt{})
	nullTimeReflectType  = reflect.TypeOf(sql.NullTime{})
	scannerReflectType   = reflect.TypeOf((*sql.Scanner)(nil)).Elem()
)

// Scan executes tx.Rows() and scans the result into dest with case-insensitive column-to-field
// matching (checking both struct field names and gorm:"column:..." tags). This ensures PostgreSQL's
// lowercase-folded RETURNS TABLE(...) column names map accurately to camelCase Go struct tags.
func Scan(tx *gorm.DB, dest interface{}) error {
	if tx == nil {
		return errors.New("gormproc: db cannot be nil")
	}
	if tx.Error != nil {
		return tx.Error
	}
	rows, err := tx.Rows()
	if err != nil {
		return err
	}
	defer rows.Close()
	return ScanRows(rows, dest)
}

func isScalarStructReflectType(t reflect.Type) bool {
	if t == nil {
		return false
	}
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return false
	}
	if t == timeReflectType || t == deletedAtReflectType {
		return true
	}
	return reflect.PointerTo(t).Implements(scannerReflectType)
}

func isAssociationReflectType(t reflect.Type) bool {
	if t == nil {
		return false
	}
	if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
		return false
	}
	for t.Kind() == reflect.Ptr || t.Kind() == reflect.Slice {
		t = t.Elem()
	}
	return t.Kind() == reflect.Struct && !isScalarStructReflectType(t)
}

func toSnakeCaseRuntime(name string) string {
	if name == "" {
		return ""
	}
	var out strings.Builder
	runes := []rune(name)
	for i, r := range runes {
		if r < 'A' || r > 'Z' {
			out.WriteRune(r)
			continue
		}
		if i > 0 {
			prev := runes[i-1]
			prevLower := prev >= 'a' && prev <= 'z'
			prevDigit := prev >= '0' && prev <= '9'
			nextLower := i+1 < len(runes) && runes[i+1] >= 'a' && runes[i+1] <= 'z'
			if prevLower || prevDigit || (prev >= 'A' && prev <= 'Z' && nextLower) {
				out.WriteByte('_')
			}
		}
		out.WriteRune(r + ('a' - 'A'))
	}
	return out.String()
}

// ScanRows scans rows into dest (struct pointer, slice-of-struct pointer, slice-of-scalar pointer, or scalar pointer)
// using case-insensitive matching against struct field names and gorm:"column:..." tags.
func ScanRows(rows *sql.Rows, dest interface{}) error {
	if rows == nil {
		return errors.New("gormproc: rows cannot be nil")
	}
	rv := reflect.ValueOf(dest)
	if rv.Kind() != reflect.Ptr || rv.IsNil() {
		return errors.New("gormproc: Scan dest must be a non-nil pointer")
	}
	elem := rv.Elem()
	if elem.Kind() == reflect.Slice {
		return scanRowsIntoSlice(rows, elem)
	}
	if !rows.Next() {
		return rows.Err()
	}
	elem = derefAllocStructPtr(elem)
	if elem.Kind() == reflect.Struct && !isScalarStructReflectType(elem.Type()) {
		return scanSingleStructRow(rows, elem)
	}
	if err := rows.Scan(&flexFieldScanner{val: elem}); err != nil {
		return err
	}
	return rows.Err()
}

func derefAllocStructPtr(elem reflect.Value) reflect.Value {
	if elem.Kind() != reflect.Ptr {
		return elem
	}
	targetType := elem.Type().Elem()
	if targetType.Kind() != reflect.Struct || isScalarStructReflectType(targetType) {
		return elem
	}
	if elem.IsNil() {
		elem.Set(reflect.New(targetType))
	}
	return elem.Elem()
}

func scanSingleStructRow(rows *sql.Rows, elem reflect.Value) error {
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	fieldMap := buildCaseInsensitiveFieldMap(elem.Type())
	if err := scanRowIntoStruct(rows, cols, fieldMap, elem); err != nil {
		return err
	}
	return rows.Err()
}

func scanRowsIntoSlice(rows *sql.Rows, sliceVal reflect.Value) error {
	elemType := sliceVal.Type().Elem()
	isPtrElem := elemType.Kind() == reflect.Ptr
	structType := elemType
	if isPtrElem {
		structType = elemType.Elem()
	}
	if structType.Kind() != reflect.Struct || isScalarStructReflectType(structType) {
		return scanScalarSlice(rows, sliceVal, elemType)
	}
	return scanStructSlice(rows, sliceVal, structType, isPtrElem)
}

func scanScalarSlice(rows *sql.Rows, sliceVal reflect.Value, elemType reflect.Type) error {
	for rows.Next() {
		item := reflect.New(elemType)
		if err := rows.Scan(&flexFieldScanner{val: item.Elem()}); err != nil {
			return err
		}
		sliceVal.Set(reflect.Append(sliceVal, item.Elem()))
	}
	return rows.Err()
}

func scanStructSlice(rows *sql.Rows, sliceVal reflect.Value, structType reflect.Type, isPtrElem bool) error {
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	fieldMap := buildCaseInsensitiveFieldMap(structType)
	for rows.Next() {
		rowVal := reflect.New(structType).Elem()
		if err := scanRowIntoStruct(rows, cols, fieldMap, rowVal); err != nil {
			return err
		}
		if isPtrElem {
			ptr := reflect.New(structType)
			ptr.Elem().Set(rowVal)
			sliceVal.Set(reflect.Append(sliceVal, ptr))
		} else {
			sliceVal.Set(reflect.Append(sliceVal, rowVal))
		}
	}
	return rows.Err()
}

func isEmbeddedStructField(f reflect.StructField) (reflect.Type, bool) {
	if !f.Anonymous {
		return nil, false
	}
	ft := f.Type
	if ft.Kind() == reflect.Ptr {
		if f.PkgPath != "" {
			return nil, false
		}
		ft = ft.Elem()
	}
	if ft.Kind() == reflect.Struct && !isScalarStructReflectType(ft) {
		return ft, true
	}
	return nil, false
}

func collectOrderedStructFieldIndices(t reflect.Type) [][]int {
	var indices [][]int
	var walk func(typ reflect.Type, prefix []int)
	walk = func(typ reflect.Type, prefix []int) {
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			if (f.PkgPath != "" && !f.Anonymous) || strings.TrimSpace(f.Tag.Get("gorm")) == "-" {
				continue
			}
			idx := append(append([]int(nil), prefix...), i)
			if embeddedType, ok := isEmbeddedStructField(f); ok {
				walk(embeddedType, idx)
				continue
			}
			if f.PkgPath != "" || isAssociationReflectType(f.Type) {
				continue
			}
			indices = append(indices, idx)
		}
	}
	walk(t, nil)
	return indices
}

func setFieldMapKey(m map[string][]int, key string, idx []int, overwrite bool) {
	if key == "" {
		return
	}
	if overwrite || m[key] == nil {
		m[key] = idx
	}
}

func registerFieldKeys(m map[string][]int, f reflect.StructField, idx []int, gormTag string, overwrite bool) {
	setFieldMapKey(m, strings.ToLower(f.Name), idx, overwrite)
	setFieldMapKey(m, strings.ToLower(toSnakeCaseRuntime(f.Name)), idx, overwrite)

	if jsonTag := strings.TrimSpace(f.Tag.Get("json")); jsonTag != "" && jsonTag != "-" {
		jName := strings.TrimSpace(strings.Split(jsonTag, ",")[0])
		if jName != "" && jName != "-" {
			setFieldMapKey(m, strings.ToLower(jName), idx, overwrite)
		}
	}
	for _, part := range strings.Split(gormTag, ";") {
		p := strings.TrimSpace(part)
		if !strings.HasPrefix(strings.ToLower(p), "column:") {
			continue
		}
		col := strings.TrimSpace(p[len("column:"):])
		if col != "" && col != "-" {
			setFieldMapKey(m, strings.ToLower(col), idx, overwrite)
		}
	}
}

func buildCaseInsensitiveFieldMap(t reflect.Type) map[string][]int {
	m := make(map[string][]int)
	var walk func(typ reflect.Type, prefix []int, overwrite bool)
	walk = func(typ reflect.Type, prefix []int, overwrite bool) {
		// First pass: register direct fields so outer fields shadow embedded ones.
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			gormTag := strings.TrimSpace(f.Tag.Get("gorm"))
			if f.PkgPath != "" || gormTag == "-" {
				continue
			}
			if _, isEmbedded := isEmbeddedStructField(f); isEmbedded {
				continue
			}
			idx := append(append([]int(nil), prefix...), i)
			registerFieldKeys(m, f, idx, gormTag, overwrite)
		}
		// Second pass: recurse into embedded structs without overwriting outer fields.
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			if strings.TrimSpace(f.Tag.Get("gorm")) == "-" {
				continue
			}
			if embeddedType, ok := isEmbeddedStructField(f); ok {
				idx := append(append([]int(nil), prefix...), i)
				walk(embeddedType, idx, false)
			}
		}
	}
	walk(t, nil, true)
	return m
}

type multiRowTarget struct {
	val      reflect.Value
	isStruct bool
	fieldMap map[string][]int
}

func prepareMultiRowTargets(targets []any) ([]multiRowTarget, error) {
	prepared := make([]multiRowTarget, len(targets))
	for i, tgt := range targets {
		rv := reflect.ValueOf(tgt)
		if !rv.IsValid() || rv.Kind() != reflect.Ptr || rv.IsNil() {
			return nil, fmt.Errorf("gormproc: ScanMultiRow target %d must be a non-nil pointer", i)
		}
		elem := derefAllocStructPtr(rv.Elem())
		mt := multiRowTarget{val: elem}
		if elem.Kind() == reflect.Struct && !isScalarStructReflectType(elem.Type()) {
			mt.isStruct = true
			mt.fieldMap = buildCaseInsensitiveFieldMap(elem.Type())
		}
		prepared[i] = mt
	}
	return prepared, nil
}

func tryBuildSlotScanners(cols []string, targets []multiRowTarget) ([]interface{}, bool) {
	if len(cols) == 0 || !strings.HasPrefix(strings.ToLower(cols[0]), "_r") {
		return nil, false
	}
	scanners := make([]interface{}, len(cols))
	for i, col := range cols {
		lower := strings.ToLower(col)
		if !strings.HasPrefix(lower, "_r") {
			return nil, false
		}
		slotStr, subCol, _ := strings.Cut(lower[2:], "_")
		slotIdx, err := strconv.Atoi(slotStr)
		if err != nil || slotIdx < 0 || slotIdx >= len(targets) {
			return nil, false
		}
		scanners[i] = scannerForSlotTarget(targets[slotIdx], subCol)
	}
	return scanners, true
}

func scannerForSlotTarget(mt multiRowTarget, subCol string) interface{} {
	if !mt.isStruct {
		return &flexFieldScanner{val: mt.val}
	}
	if subCol != "" {
		if idxPath, ok := mt.fieldMap[subCol]; ok {
			fv := fieldByIndexAlloc(mt.val, idxPath)
			if fv.IsValid() && fv.CanSet() {
				return &flexFieldScanner{val: fv}
			}
		}
	}
	var discard interface{}
	return &discard
}

func buildPositionalScanners(cols []string, targets []multiRowTarget) []interface{} {
	var positional []*flexFieldScanner
	for _, mt := range targets {
		if !mt.isStruct {
			positional = append(positional, &flexFieldScanner{val: mt.val})
			continue
		}
		for _, idxPath := range collectOrderedStructFieldIndices(mt.val.Type()) {
			positional = append(positional, &flexFieldScanner{val: fieldByIndexAlloc(mt.val, idxPath)})
		}
	}

	scanners := make([]interface{}, len(cols))
	for i := range cols {
		if i < len(positional) {
			scanners[i] = positional[i]
			continue
		}
		var discard interface{}
		scanners[i] = &discard
	}
	return scanners
}

// ScanMultiRow scans a single multi-column result row (such as PostgreSQL Mode A RETURNS TABLE(_r0_..., _r1_...))
// into multiple Go targets (scalar pointers and/or single-struct pointers).
func ScanMultiRow(tx *gorm.DB, targets ...any) error {
	if tx == nil {
		return errors.New("gormproc: db cannot be nil")
	}
	if tx.Error != nil {
		return tx.Error
	}
	prepared, err := prepareMultiRowTargets(targets)
	if err != nil {
		return err
	}

	rows, err := tx.Rows()
	if err != nil {
		return err
	}
	defer rows.Close()

	if !rows.Next() {
		return rows.Err()
	}
	cols, err := rows.Columns()
	if err != nil {
		return err
	}

	scanners, ok := tryBuildSlotScanners(cols, prepared)
	if !ok {
		scanners = buildPositionalScanners(cols, prepared)
	}
	if err := rows.Scan(scanners...); err != nil {
		return err
	}
	return rows.Err()
}

// ScanMultiJSON reads a single JSONB envelope column (`{"r0": ..., "r1": ...}`) returned by PostgreSQL Mode B
// multi-return functions and decodes each slot into the corresponding Go target pointer.
func ScanMultiJSON(tx *gorm.DB, targets ...any) error {
	if tx == nil {
		return errors.New("gormproc: db cannot be nil")
	}
	if tx.Error != nil {
		return tx.Error
	}
	for i, tgt := range targets {
		rv := reflect.ValueOf(tgt)
		if !rv.IsValid() || rv.Kind() != reflect.Ptr || rv.IsNil() {
			return fmt.Errorf("gormproc: ScanMultiJSON target %d must be a non-nil pointer", i)
		}
	}

	rows, err := tx.Rows()
	if err != nil {
		return err
	}
	defer rows.Close()

	if !rows.Next() {
		return rows.Err()
	}
	var rawPayload interface{}
	if err := rows.Scan(&rawPayload); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}

	payloadBytes, err := extractRawJSONBytes(rawPayload)
	if err != nil || len(payloadBytes) == 0 {
		return err
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(payloadBytes, &envelope); err != nil {
		return fmt.Errorf("gormproc: failed to unmarshal multi-return JSON payload: %w", err)
	}
	for i, tgt := range targets {
		slotKey := fmt.Sprintf("r%d", i)
		rawSlot, exists := envelope[slotKey]
		if !exists {
			continue
		}
		if err := decodeMultiJSONValue(rawSlot, reflect.ValueOf(tgt).Elem()); err != nil {
			return fmt.Errorf("gormproc: failed to decode multi-return slot %s: %w", slotKey, err)
		}
	}
	return nil
}

func extractRawJSONBytes(rawPayload interface{}) ([]byte, error) {
	switch v := rawPayload.(type) {
	case nil:
		return nil, nil
	case []byte:
		trimmed := bytes.TrimSpace(v)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			return nil, nil
		}
		return trimmed, nil
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" || trimmed == "null" {
			return nil, nil
		}
		return []byte(trimmed), nil
	default:
		return nil, fmt.Errorf("gormproc: unexpected JSON payload type %T", rawPayload)
	}
}

func decodeMultiJSONValue(raw json.RawMessage, dst reflect.Value) error {
	if !dst.IsValid() || !dst.CanSet() {
		return nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		dst.Set(reflect.Zero(dst.Type()))
		return nil
	}
	if dst.Kind() == reflect.Ptr {
		elemVal := reflect.New(dst.Type().Elem())
		if err := decodeMultiJSONValue(trimmed, elemVal.Elem()); err != nil {
			return err
		}
		dst.Set(elemVal)
		return nil
	}

	if handled, err := decodeJSONSpecialType(trimmed, dst); handled {
		return err
	}

	switch dst.Kind() {
	case reflect.Slice:
		return decodeJSONSlice(trimmed, dst)
	case reflect.Struct:
		return decodeJSONStruct(trimmed, dst)
	case reflect.String:
		return decodeJSONString(trimmed, dst)
	case reflect.Bool:
		return decodeJSONBool(trimmed, dst)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return decodeJSONInt(trimmed, dst)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return decodeJSONUint(trimmed, dst)
	case reflect.Float32, reflect.Float64:
		return decodeJSONFloat(trimmed, dst)
	default:
		return json.Unmarshal(trimmed, dst.Addr().Interface())
	}
}

func decodeJSONSpecialType(trimmed []byte, dst reflect.Value) (bool, error) {
	dstType := dst.Type()
	switch dstType {
	case timeReflectType:
		return true, decodeJSONTime(trimmed, dst)
	case deletedAtReflectType:
		return true, decodeJSONDeletedAt(trimmed, dst)
	case nullTimeReflectType:
		if trimmed[0] == '"' {
			return true, decodeJSONNullTimeString(trimmed, dst)
		}
	}
	if dst.CanAddr() && dstType.PkgPath() == "database/sql" && strings.HasPrefix(dstType.Name(), "Null") {
		if scanner, ok := dst.Addr().Interface().(sql.Scanner); ok {
			return true, decodeJSONSQLNullScanner(trimmed, scanner)
		}
	}
	return false, nil
}

func decodeJSONTime(trimmed []byte, dst reflect.Value) error {
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return fmt.Errorf("cannot decode JSON %s into time.Time: %w", string(trimmed), err)
	}
	if s == "" {
		dst.Set(reflect.Zero(timeReflectType))
		return nil
	}
	t, ok := parseFlexibleTimestampString(s)
	if !ok {
		return fmt.Errorf("cannot parse timestamp %q into time.Time", s)
	}
	dst.Set(reflect.ValueOf(t))
	return nil
}

func decodeJSONDeletedAt(trimmed []byte, dst reflect.Value) error {
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		if s == "" {
			dst.Set(reflect.Zero(deletedAtReflectType))
			return nil
		}
		t, ok := parseFlexibleTimestampString(s)
		if !ok {
			return fmt.Errorf("cannot parse timestamp %q into gorm.DeletedAt", s)
		}
		dst.Set(reflect.ValueOf(gorm.DeletedAt{Time: t, Valid: true}))
		return nil
	}

	var obj struct {
		Time  string `json:"Time"`
		Valid bool   `json:"Valid"`
	}
	if err := json.Unmarshal(trimmed, &obj); err == nil && obj.Valid && obj.Time != "" {
		if t, ok := parseFlexibleTimestampString(obj.Time); ok {
			dst.Set(reflect.ValueOf(gorm.DeletedAt{Time: t, Valid: true}))
			return nil
		}
	}
	dst.Set(reflect.Zero(deletedAtReflectType))
	return nil
}

func decodeJSONNullTimeString(trimmed []byte, dst reflect.Value) error {
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return err
	}
	if s == "" {
		dst.Set(reflect.Zero(nullTimeReflectType))
		return nil
	}
	t, ok := parseFlexibleTimestampString(s)
	if !ok {
		return fmt.Errorf("cannot parse timestamp %q into sql.NullTime", s)
	}
	dst.Set(reflect.ValueOf(sql.NullTime{Time: t, Valid: true}))
	return nil
}

func decodeJSONSQLNullScanner(trimmed []byte, scanner sql.Scanner) error {
	var val interface{}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&val); err != nil {
		return err
	}
	if num, ok := val.(json.Number); ok {
		val = num.String()
	}
	return scanner.Scan(val)
}

func decodeJSONSlice(trimmed []byte, dst reflect.Value) error {
	if dst.Type().Elem().Kind() == reflect.Uint8 && trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		dst.SetBytes([]byte(s))
		return nil
	}
	var rawItems []json.RawMessage
	if err := json.Unmarshal(trimmed, &rawItems); err != nil {
		return err
	}
	sliceVal := reflect.MakeSlice(dst.Type(), len(rawItems), len(rawItems))
	for i, item := range rawItems {
		if err := decodeMultiJSONValue(item, sliceVal.Index(i)); err != nil {
			return err
		}
	}
	dst.Set(sliceVal)
	return nil
}

func decodeJSONStruct(trimmed []byte, dst reflect.Value) error {
	var rawObj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &rawObj); err != nil {
		return err
	}
	fieldMap := buildCaseInsensitiveFieldMap(dst.Type())
	for k, v := range rawObj {
		idxPath, ok := fieldMap[strings.ToLower(k)]
		if !ok {
			continue
		}
		fv := fieldByIndexAlloc(dst, idxPath)
		if !fv.IsValid() || !fv.CanSet() {
			continue
		}
		if err := decodeMultiJSONValue(v, fv); err != nil {
			return err
		}
	}
	return nil
}

func decodeJSONString(trimmed []byte, dst reflect.Value) error {
	if trimmed[0] != '"' {
		dst.SetString(string(trimmed))
		return nil
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return err
	}
	dst.SetString(s)
	return nil
}

func decodeJSONBool(trimmed []byte, dst reflect.Value) error {
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		b, err := strconv.ParseBool(s)
		if err != nil {
			return err
		}
		dst.SetBool(b)
		return nil
	}
	var b bool
	if err := json.Unmarshal(trimmed, &b); err == nil {
		dst.SetBool(b)
		return nil
	}
	var n int64
	if err := json.Unmarshal(trimmed, &n); err == nil {
		dst.SetBool(n != 0)
		return nil
	}
	return fmt.Errorf("cannot decode JSON %s into bool", string(trimmed))
}

func decodeJSONInt(trimmed []byte, dst reflect.Value) error {
	numStr := strings.Trim(string(trimmed), "\"")
	if n, err := strconv.ParseInt(numStr, 10, 64); err == nil {
		dst.SetInt(n)
		return nil
	}
	if f, err := strconv.ParseFloat(numStr, 64); err == nil {
		dst.SetInt(int64(f))
		return nil
	}
	return fmt.Errorf("cannot decode JSON %s into %s", string(trimmed), dst.Type())
}

func decodeJSONUint(trimmed []byte, dst reflect.Value) error {
	numStr := strings.Trim(string(trimmed), "\"")
	if n, err := strconv.ParseUint(numStr, 10, 64); err == nil {
		dst.SetUint(n)
		return nil
	}
	if f, err := strconv.ParseFloat(numStr, 64); err == nil {
		dst.SetUint(uint64(f))
		return nil
	}
	return fmt.Errorf("cannot decode JSON %s into %s", string(trimmed), dst.Type())
}

func decodeJSONFloat(trimmed []byte, dst reflect.Value) error {
	numStr := strings.Trim(string(trimmed), "\"")
	f, err := strconv.ParseFloat(numStr, 64)
	if err != nil {
		return fmt.Errorf("cannot decode JSON %s into %s: %w", string(trimmed), dst.Type(), err)
	}
	dst.SetFloat(f)
	return nil
}

func fieldByIndexAlloc(v reflect.Value, idxPath []int) reflect.Value {
	for i, x := range idxPath {
		if i > 0 && v.Kind() == reflect.Ptr {
			if v.IsNil() {
				if !v.CanSet() {
					return reflect.Value{}
				}
				v.Set(reflect.New(v.Type().Elem()))
			}
			v = v.Elem()
		}
		v = v.Field(x)
	}
	return v
}

func scanRowIntoStruct(rows *sql.Rows, cols []string, fieldMap map[string][]int, structVal reflect.Value) error {
	targets := make([]interface{}, len(cols))
	for i, col := range cols {
		if idxPath, ok := fieldMap[strings.ToLower(col)]; ok {
			fv := fieldByIndexAlloc(structVal, idxPath)
			if fv.IsValid() && fv.CanSet() {
				targets[i] = &flexFieldScanner{val: fv}
				continue
			}
		}
		var discard interface{}
		targets[i] = &discard
	}
	return rows.Scan(targets...)
}

type flexFieldScanner struct {
	val reflect.Value
}

func (s *flexFieldScanner) Scan(src interface{}) error {
	if !s.val.CanSet() {
		return nil
	}
	if src == nil {
		s.val.Set(reflect.Zero(s.val.Type()))
		return nil
	}
	if s.val.Kind() == reflect.Ptr {
		elem := reflect.New(s.val.Type().Elem())
		if err := assignSQLValue(elem.Elem(), src); err != nil {
			return err
		}
		s.val.Set(elem)
		return nil
	}
	return assignSQLValue(s.val, src)
}

func assignSQLValue(dst reflect.Value, src interface{}) error {
	if dst.CanAddr() {
		if scanner, ok := dst.Addr().Interface().(sql.Scanner); ok {
			return scanner.Scan(src)
		}
	}
	switch dst.Kind() {
	case reflect.String:
		return assignSQLString(dst, src)
	case reflect.Bool:
		return assignSQLBool(dst, src)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return assignSQLInt(dst, src)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return assignSQLUint(dst, src)
	case reflect.Float32, reflect.Float64:
		return assignSQLFloat(dst, src)
	default:
		return assignSQLFallback(dst, src)
	}
}

func assignSQLString(dst reflect.Value, src interface{}) error {
	switch v := src.(type) {
	case string:
		dst.SetString(v)
	case []byte:
		dst.SetString(string(v))
	default:
		dst.SetString(fmt.Sprint(v))
	}
	return nil
}

func assignSQLBool(dst reflect.Value, src interface{}) error {
	switch v := src.(type) {
	case bool:
		dst.SetBool(v)
	case int64:
		dst.SetBool(v != 0)
	case []byte:
		if len(v) == 1 && (v[0] == 0 || v[0] == 1) {
			dst.SetBool(v[0] == 1)
			return nil
		}
		b, err := strconv.ParseBool(string(v))
		if err != nil {
			return err
		}
		dst.SetBool(b)
	case string:
		b, err := strconv.ParseBool(v)
		if err != nil {
			return err
		}
		dst.SetBool(b)
	default:
		return fmt.Errorf("gormproc: cannot scan %T into bool", src)
	}
	return nil
}

func assignSQLInt(dst reflect.Value, src interface{}) error {
	switch v := src.(type) {
	case int64:
		dst.SetInt(v)
	case uint64:
		dst.SetInt(int64(v))
	case float64:
		dst.SetInt(int64(v))
	case []byte:
		n, err := strconv.ParseInt(string(v), 10, 64)
		if err != nil {
			return err
		}
		dst.SetInt(n)
	case string:
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return err
		}
		dst.SetInt(n)
	default:
		return fmt.Errorf("gormproc: cannot scan %T into %s", src, dst.Type())
	}
	return nil
}

func assignSQLUint(dst reflect.Value, src interface{}) error {
	switch v := src.(type) {
	case int64:
		dst.SetUint(uint64(v))
	case uint64:
		dst.SetUint(v)
	case float64:
		dst.SetUint(uint64(v))
	case []byte:
		n, err := strconv.ParseUint(string(v), 10, 64)
		if err != nil {
			return err
		}
		dst.SetUint(n)
	case string:
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return err
		}
		dst.SetUint(n)
	default:
		return fmt.Errorf("gormproc: cannot scan %T into %s", src, dst.Type())
	}
	return nil
}

func assignSQLFloat(dst reflect.Value, src interface{}) error {
	switch v := src.(type) {
	case float64:
		dst.SetFloat(v)
	case float32:
		dst.SetFloat(float64(v))
	case int64:
		dst.SetFloat(float64(v))
	case uint64:
		dst.SetFloat(float64(v))
	case []byte:
		f, err := strconv.ParseFloat(string(v), 64)
		if err != nil {
			return err
		}
		dst.SetFloat(f)
	case string:
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return err
		}
		dst.SetFloat(f)
	default:
		return fmt.Errorf("gormproc: cannot scan %T into %s", src, dst.Type())
	}
	return nil
}

func assignSQLFallback(dst reflect.Value, src interface{}) error {
	if dst.Type() == timeReflectType {
		if t, ok := parseAnyTimestampValue(src); ok {
			dst.Set(reflect.ValueOf(t))
			return nil
		}
		if s, ok := src.(string); ok && strings.TrimSpace(s) == "" {
			dst.Set(reflect.Zero(timeReflectType))
			return nil
		}
		if b, ok := src.([]byte); ok && len(bytes.TrimSpace(b)) == 0 {
			dst.Set(reflect.Zero(timeReflectType))
			return nil
		}
	}
	sv := reflect.ValueOf(src)
	if sv.Type().AssignableTo(dst.Type()) {
		dst.Set(sv)
		return nil
	}
	if sv.Type().ConvertibleTo(dst.Type()) {
		dst.Set(sv.Convert(dst.Type()))
		return nil
	}
	return fmt.Errorf("gormproc: cannot scan %T into %s", src, dst.Type())
}
