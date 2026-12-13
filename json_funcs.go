package gormproc

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

type pathToken struct {
	isIndex bool
	index   int
	key     string
}

func parseJSONPath(path string) []pathToken {
	path = strings.TrimPrefix(strings.TrimSpace(path), "$")
	var tokens []pathToken
	for i := 0; i < len(path); {
		if path[i] == '.' {
			i++
			continue
		}
		if path[i] == '[' {
			end := strings.IndexByte(path[i+1:], ']')
			if end == -1 {
				break
			}
			idxStr := path[i+1 : i+1+end]
			i += end + 2
			if idx, err := strconv.Atoi(idxStr); err == nil {
				tokens = append(tokens, pathToken{isIndex: true, index: idx})
			}
			continue
		}
		start := i
		for i < len(path) && path[i] != '.' && path[i] != '[' {
			i++
		}
		if key := path[start:i]; key != "" {
			tokens = append(tokens, pathToken{key: key})
		}
	}
	return tokens
}

func resolveJSONPath(jsonStr, path string) (interface{}, bool) {
	if strings.TrimSpace(jsonStr) == "" {
		return nil, false
	}
	var current interface{}
	if err := json.Unmarshal([]byte(jsonStr), &current); err != nil {
		return nil, false
	}
	for _, t := range parseJSONPath(path) {
		if current == nil {
			return nil, false
		}
		if t.isIndex {
			arr, ok := current.([]interface{})
			if !ok || t.index < 0 || t.index >= len(arr) {
				return nil, false
			}
			current = arr[t.index]
			continue
		}
		m, ok := current.(map[string]interface{})
		if !ok {
			return nil, false
		}
		val, exists := m[t.key]
		if !exists {
			return nil, false
		}
		current = val
	}
	return current, true
}

func extractJSONPath(jsonStr, path string) interface{} {
	val, ok := resolveJSONPath(jsonStr, path)
	if !ok {
		return nil
	}
	return val
}

func jsonPathExists(doc, path string) bool {
	_, ok := resolveJSONPath(doc, path)
	return ok
}

func normalizeJSONInputValue(v interface{}) interface{} {
	s, ok := v.(string)
	if !ok {
		return v
	}
	trimmed := strings.TrimSpace(s)
	isObj := strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}")
	isArr := strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]")
	if !isObj && !isArr {
		return v
	}
	var parsed interface{}
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return v
	}
	return parsed
}

// JSONExtract is the Go polyfill for MySQL JSON_EXTRACT / Postgres jsonb_path_query_first(...)::text.
func JSONExtract(doc, path string) string {
	val, exists := resolveJSONPath(doc, path)
	if !exists {
		return ""
	}
	if val == nil {
		return "null"
	}
	b, err := json.Marshal(val)
	if err != nil {
		return ""
	}
	return string(b)
}

// JSONExtractString is the Go polyfill for MySQL JSON_UNQUOTE(JSON_EXTRACT(...)) / Postgres ->>
func JSONExtractString(jsonStr, path string) string {
	val := extractJSONPath(jsonStr, path)
	if val == nil {
		return ""
	}
	switch v := val.(type) {
	case string:
		return v
	case fmt.Stringer:
		return v.String()
	case float64:
		if v == float64(int64(v)) {
			return strconv.FormatInt(int64(v), 10)
		}
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(v)
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return ""
		}
		return string(b)
	}
}

// JSONExtractFloat64 polyfill extracts a numeric value from a JSON document.
func JSONExtractFloat64(jsonStr, path string) float64 {
	val := extractJSONPath(jsonStr, path)
	if val == nil {
		return 0
	}
	switch v := val.(type) {
	case float64:
		return v
	case int64:
		return float64(v)
	case int:
		return float64(v)
	case string:
		f, _ := strconv.ParseFloat(v, 64)
		return f
	default:
		return 0
	}
}

// JSONLength is the Go polyfill for MySQL JSON_LENGTH
func JSONLength(jsonStr, path string) int64 {
	val := extractJSONPath(jsonStr, path)
	if val == nil {
		return 0
	}
	switch v := val.(type) {
	case []interface{}:
		return int64(len(v))
	case map[string]interface{}:
		return int64(len(v))
	default:
		return 1
	}
}

// JSONMergePreserve polyfill
func JSONMergePreserve(json1, json2 string) string {
	var val1, val2 interface{}
	if err := json.Unmarshal([]byte(json1), &val1); err != nil {
		return json2
	}
	if err := json.Unmarshal([]byte(json2), &val2); err != nil {
		return json1
	}
	arr1, ok1 := val1.([]interface{})
	arr2, ok2 := val2.([]interface{})
	var merged []interface{}
	switch {
	case ok1 && ok2:
		merged = append(arr1, arr2...)
	case ok1:
		merged = append(arr1, val2)
	case ok2:
		merged = append([]interface{}{val1}, arr2...)
	default:
		merged = []interface{}{val1, val2}
	}
	b, _ := json.Marshal(merged)
	return string(b)
}

func appendJSONAtTokens(node interface{}, tokens []pathToken, val interface{}) interface{} {
	if len(tokens) == 0 {
		if arr, ok := node.([]interface{}); ok {
			return append(arr, val)
		}
		return []interface{}{node, val}
	}
	t, rest := tokens[0], tokens[1:]
	if t.isIndex {
		arr, ok := node.([]interface{})
		if !ok || t.index < 0 || t.index >= len(arr) {
			return node
		}
		arr[t.index] = appendJSONAtTokens(arr[t.index], rest, val)
		return arr
	}
	m, ok := node.(map[string]interface{})
	if !ok {
		return node
	}
	child, exists := m[t.key]
	if !exists {
		return node
	}
	m[t.key] = appendJSONAtTokens(child, rest, val)
	return m
}

// JSONArrayAppend polyfill appends a value to the end of a JSON array at the given path
// (matching MySQL JSON_ARRAY_APPEND semantics for both root "$" and nested paths).
func JSONArrayAppend(jsonStr, path string, val interface{}) string {
	trimmed := strings.TrimSpace(jsonStr)
	if trimmed == "" || trimmed == "null" {
		trimmed = "[]"
	}
	var root interface{}
	if err := json.Unmarshal([]byte(trimmed), &root); err != nil {
		return jsonStr
	}
	root = appendJSONAtTokens(root, parseJSONPath(path), normalizeJSONInputValue(val))
	b, err := json.Marshal(root)
	if err != nil {
		return jsonStr
	}
	return string(b)
}

// JSONOverlaps polyfill checks if two JSON documents share any common elements or key-values.
func JSONOverlaps(json1, json2 string) bool {
	var val1, val2 interface{}
	if err := json.Unmarshal([]byte(json1), &val1); err != nil {
		return false
	}
	if err := json.Unmarshal([]byte(json2), &val2); err != nil {
		return false
	}

	if arr1, ok1 := val1.([]interface{}); ok1 {
		if arr2, ok2 := val2.([]interface{}); ok2 {
			for _, item1 := range arr1 {
				for _, item2 := range arr2 {
					if reflect.DeepEqual(item1, item2) {
						return true
					}
				}
			}
			return false
		}
	}

	if map1, ok1 := val1.(map[string]interface{}); ok1 {
		if map2, ok2 := val2.(map[string]interface{}); ok2 {
			for k, v1 := range map1 {
				if v2, exists := map2[k]; exists && reflect.DeepEqual(v1, v2) {
					return true
				}
			}
			return false
		}
	}

	return reflect.DeepEqual(val1, val2)
}

// JSONObject is the Go polyfill for MySQL JSON_OBJECT / Postgres jsonb_build_object(...)::text.
func JSONObject(keyValPairs ...interface{}) string {
	m := make(map[string]interface{}, len(keyValPairs)/2)
	for i := 0; i+1 < len(keyValPairs); i += 2 {
		m[fmt.Sprint(keyValPairs[i])] = normalizeJSONInputValue(keyValPairs[i+1])
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// JSONArray is the Go polyfill for MySQL JSON_ARRAY / Postgres jsonb_build_array(...)::text.
func JSONArray(vals ...interface{}) string {
	if len(vals) == 0 {
		return "[]"
	}
	arr := make([]interface{}, len(vals))
	for i, v := range vals {
		arr[i] = normalizeJSONInputValue(v)
	}
	b, err := json.Marshal(arr)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func mutateJSONArray(arr []interface{}, idx int, rest []pathToken, val interface{}, mode string) []interface{} {
	if len(rest) > 0 {
		if idx >= 0 && idx < len(arr) {
			arr[idx] = mutateJSONAtTokens(arr[idx], rest, val, mode)
		}
		return arr
	}
	switch mode {
	case "set":
		if idx >= 0 && idx < len(arr) {
			arr[idx] = val
		} else if idx >= len(arr) {
			arr = append(arr, val)
		}
	case "insert":
		if idx >= len(arr) {
			arr = append(arr, val)
		}
	case "replace":
		if idx >= 0 && idx < len(arr) {
			arr[idx] = val
		}
	case "remove":
		if idx >= 0 && idx < len(arr) {
			arr = append(arr[:idx], arr[idx+1:]...)
		}
	}
	return arr
}

func mutateJSONMap(m map[string]interface{}, key string, rest []pathToken, val interface{}, mode string) map[string]interface{} {
	_, exists := m[key]
	if len(rest) == 0 {
		switch mode {
		case "set":
			m[key] = val
		case "insert":
			if !exists {
				m[key] = val
			}
		case "replace":
			if exists {
				m[key] = val
			}
		case "remove":
			delete(m, key)
		}
		return m
	}
	if !exists {
		if mode != "set" && mode != "insert" {
			return m
		}
		if rest[0].isIndex {
			m[key] = []interface{}{}
		} else {
			m[key] = make(map[string]interface{})
		}
	}
	m[key] = mutateJSONAtTokens(m[key], rest, val, mode)
	return m
}

func mutateJSONAtTokens(node interface{}, tokens []pathToken, val interface{}, mode string) interface{} {
	if len(tokens) == 0 {
		return val
	}
	t, rest := tokens[0], tokens[1:]
	if t.isIndex {
		arr, ok := node.([]interface{})
		if !ok {
			return node
		}
		return mutateJSONArray(arr, t.index, rest, val, mode)
	}
	m, ok := node.(map[string]interface{})
	if !ok {
		if mode != "set" && mode != "insert" {
			return node
		}
		m = make(map[string]interface{})
	}
	return mutateJSONMap(m, t.key, rest, val, mode)
}

func applyJSONPathValPairs(doc string, mode string, pathValPairs ...interface{}) string {
	var root interface{}
	if err := json.Unmarshal([]byte(doc), &root); err != nil {
		return doc
	}
	for i := 0; i+1 < len(pathValPairs); i += 2 {
		path := fmt.Sprint(pathValPairs[i])
		val := normalizeJSONInputValue(pathValPairs[i+1])
		root = mutateJSONAtTokens(root, parseJSONPath(path), val, mode)
	}
	b, err := json.Marshal(root)
	if err != nil {
		return doc
	}
	return string(b)
}

// JSONSet is the Go polyfill for MySQL JSON_SET / Postgres jsonb_set(..., true)::text.
func JSONSet(doc string, pathValPairs ...interface{}) string {
	return applyJSONPathValPairs(doc, "set", pathValPairs...)
}

// JSONInsert is the Go polyfill for MySQL JSON_INSERT / Postgres jsonb_set(..., true)::text.
func JSONInsert(doc string, pathValPairs ...interface{}) string {
	return applyJSONPathValPairs(doc, "insert", pathValPairs...)
}

// JSONReplace is the Go polyfill for MySQL JSON_REPLACE / Postgres jsonb_set(..., false)::text.
func JSONReplace(doc string, pathValPairs ...interface{}) string {
	return applyJSONPathValPairs(doc, "replace", pathValPairs...)
}

// JSONRemove is the Go polyfill for MySQL JSON_REMOVE / Postgres ((doc)::jsonb #- ...)::text.
func JSONRemove(doc string, paths ...string) string {
	var root interface{}
	if err := json.Unmarshal([]byte(doc), &root); err != nil {
		return doc
	}
	for _, p := range paths {
		root = mutateJSONAtTokens(root, parseJSONPath(p), nil, "remove")
	}
	b, err := json.Marshal(root)
	if err != nil {
		return doc
	}
	return string(b)
}

func jsonValueContains(targetVal, candVal interface{}) bool {
	switch tv := targetVal.(type) {
	case map[string]interface{}:
		cm, ok := candVal.(map[string]interface{})
		if !ok {
			return false
		}
		for k, cv := range cm {
			subT, exists := tv[k]
			if !exists || !jsonValueContains(subT, cv) {
				return false
			}
		}
		return true
	case []interface{}:
		if ca, ok := candVal.([]interface{}); ok {
			for _, cElem := range ca {
				if !jsonValueContains(tv, cElem) {
					return false
				}
			}
			return true
		}
		for _, tElem := range tv {
			if jsonValueContains(tElem, candVal) {
				return true
			}
		}
		return false
	default:
		return reflect.DeepEqual(targetVal, candVal)
	}
}

// JSONContains is the Go polyfill for MySQL JSON_CONTAINS / Postgres ((target)::jsonb @> (candidate)::jsonb).
func JSONContains(target, candidate string, path ...string) bool {
	p := "$"
	if len(path) > 0 && path[0] != "" {
		p = path[0]
	}
	targetVal := extractJSONPath(target, p)
	if targetVal == nil && strings.TrimSpace(target) != "null" {
		return false
	}
	var candVal interface{}
	if err := json.Unmarshal([]byte(candidate), &candVal); err != nil {
		return false
	}
	return jsonValueContains(targetVal, candVal)
}

// JSONContainsPath is the Go polyfill for MySQL JSON_CONTAINS_PATH / Postgres jsonb_path_exists.
func JSONContainsPath(doc, oneOrAll string, paths ...string) bool {
	if len(paths) == 0 {
		return false
	}
	isAll := strings.EqualFold(strings.TrimSpace(oneOrAll), "all")
	for _, p := range paths {
		exists := jsonPathExists(doc, p)
		if isAll && !exists {
			return false
		}
		if !isAll && exists {
			return true
		}
	}
	return isAll
}

// JSONKeys is the Go polyfill for MySQL JSON_KEYS / Postgres jsonb_object_keys aggregation.
func JSONKeys(doc string, path ...string) string {
	p := "$"
	if len(path) > 0 && path[0] != "" {
		p = path[0]
	}
	m, ok := extractJSONPath(doc, p).(map[string]interface{})
	if !ok {
		return "[]"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	b, err := json.Marshal(keys)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// JSONQuote is the Go polyfill for MySQL JSON_QUOTE / Postgres to_jsonb(s)::text.
func JSONQuote(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		return strconv.Quote(s)
	}
	return string(b)
}

// JSONUnquote is the Go polyfill for MySQL JSON_UNQUOTE / Postgres ((s)::jsonb #>> '{}').
func JSONUnquote(s string) string {
	var out string
	if err := json.Unmarshal([]byte(s), &out); err == nil {
		return out
	}
	if unq, err := strconv.Unquote(s); err == nil {
		return unq
	}
	return s
}

// JSONType is the Go polyfill for MySQL JSON_TYPE / Postgres upper(jsonb_typeof(...)).
func JSONType(val string) string {
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return ""
	}
	var parsed interface{}
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return ""
	}
	switch v := parsed.(type) {
	case nil:
		return "NULL"
	case bool:
		return "BOOLEAN"
	case float64:
		if strings.ContainsAny(trimmed, ".eE") || v != float64(int64(v)) {
			return "DOUBLE"
		}
		return "INTEGER"
	case string:
		return "STRING"
	case []interface{}:
		return "ARRAY"
	case map[string]interface{}:
		return "OBJECT"
	default:
		return "OPAQUE"
	}
}

// JSONValid is the Go polyfill for MySQL JSON_VALID.
func JSONValid(val string) bool {
	trimmed := strings.TrimSpace(val)
	return trimmed != "" && json.Valid([]byte(trimmed))
}

func matchSQLLike(str, pattern string) bool {
	sIdx, pIdx := 0, 0
	starIdx, matchIdx := -1, 0
	for sIdx < len(str) {
		if pIdx < len(pattern) && (pattern[pIdx] == '_' || pattern[pIdx] == str[sIdx]) {
			sIdx++
			pIdx++
			continue
		}
		if pIdx < len(pattern) && pattern[pIdx] == '%' {
			starIdx = pIdx
			matchIdx = sIdx
			pIdx++
			continue
		}
		if starIdx != -1 {
			pIdx = starIdx + 1
			matchIdx++
			sIdx = matchIdx
			continue
		}
		return false
	}
	for pIdx < len(pattern) && pattern[pIdx] == '%' {
		pIdx++
	}
	return pIdx == len(pattern)
}

func walkJSONSearch(node interface{}, curPath, searchStr string, matches *[]string) {
	switch v := node.(type) {
	case string:
		if matchSQLLike(v, searchStr) {
			*matches = append(*matches, curPath)
		}
	case []interface{}:
		for i, elem := range v {
			walkJSONSearch(elem, fmt.Sprintf("%s[%d]", curPath, i), searchStr, matches)
		}
	case map[string]interface{}:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			walkJSONSearch(v[k], fmt.Sprintf("%s.%s", curPath, k), searchStr, matches)
		}
	}
}

// JSONSearch is the Go polyfill for MySQL JSON_SEARCH.
func JSONSearch(doc, oneOrAll, searchStr string) string {
	var root interface{}
	if err := json.Unmarshal([]byte(doc), &root); err != nil {
		return ""
	}
	var matches []string
	walkJSONSearch(root, "$", searchStr, &matches)
	if len(matches) == 0 {
		return ""
	}
	if !strings.EqualFold(strings.TrimSpace(oneOrAll), "all") || len(matches) == 1 {
		b, _ := json.Marshal(matches[0])
		return string(b)
	}
	b, _ := json.Marshal(matches)
	return string(b)
}
