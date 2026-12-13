package gormproc

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestOnlyNativeSQLFunctionsInGormproc enforces that the public gormproc package
// only exports core runtime APIs and standard native MySQL / PostgreSQL built-in
// SQL functions — never proprietary or schema-qualified application UDFs.
func TestOnlyNativeSQLFunctionsInGormproc(t *testing.T) {
	allowedExportedFuncs := map[string]bool{
		// Core runtime & migration API
		"AutoMigrate":                true,
		"PruneProcedures":            true,
		"PruneProceduresWithOptions": true,
		"Scan":                       true,
		"ScanRows":                   true,
		"ScanMultiRow":               true,
		"ScanMultiJSON":              true,
		"CallInOut":                  true,
		"SelectInto":                 true,
		"SignalError":                true,

		// Native SQL session / sequence functions
		"LastInsertID": true,
		"RowCount":     true,

		// Native SQL JSON functions
		"JSONExtract":        true,
		"JSONExtractString":  true,
		"JSONExtractFloat64": true,
		"JSONLength":         true,
		"JSONMergePreserve":  true,
		"JSONArrayAppend":    true,
		"JSONOverlaps":       true,
		"JSONObject":         true,
		"JSONArray":          true,
		"JSONSet":            true,
		"JSONInsert":         true,
		"JSONReplace":        true,
		"JSONRemove":         true,
		"JSONContains":       true,
		"JSONContainsPath":   true,
		"JSONKeys":           true,
		"JSONQuote":          true,
		"JSONUnquote":        true,
		"JSONType":           true,
		"JSONValid":          true,
		"JSONSearch":         true,

		// Native SQL conditional & null-handling functions
		"If":           true,
		"IfNull":       true,
		"IfNullString": true,
		"Coalesce":     true,
		"NullIf":       true,
		"Greatest":     true,
		"Least":        true,

		// Native SQL math & bitwise functions
		"Abs":      true,
		"Round":    true,
		"Floor":    true,
		"Ceil":     true,
		"Pow":      true,
		"Mod":      true,
		"BitCount": true,
		"Rand":     true,

		// Native SQL string functions
		"Concat":         true,
		"ConcatWS":       true,
		"Lower":          true,
		"Upper":          true,
		"Trim":           true,
		"LTrim":          true,
		"RTrim":          true,
		"TrimTrailing":   true,
		"TrimLeading":    true,
		"Replace":        true,
		"Substring":      true,
		"SubstringIndex": true,
		"Left":           true,
		"Right":          true,
		"LPad":           true,
		"RPad":           true,
		"CharLength":     true,
		"ByteLength":     true,
		"FindInSet":      true,
		"Format":         true,
		"Locate":         true,

		// Native SQL date/time & crypto functions
		"Now":           true,
		"DateFormat":    true,
		"DateAdd":       true,
		"DateSub":       true,
		"DateDiff":      true,
		"TimestampDiff": true,
		"UnixTimestamp": true,
		"FromUnixTime":  true,
		"CurDate":       true,
		"UTCDate":       true,
		"UTCTimestamp":  true,
		"UUID":          true,
		"MD5":           true,
		"SHA2":          true,
	}

	rootFiles := listNonTestGoFiles(t, ".")
	if len(rootFiles) == 0 {
		t.Fatalf("expected non-test .go files in root directory")
	}

	fset := token.NewFileSet()
	for _, filename := range rootFiles {
		file, err := parser.ParseFile(fset, filename, nil, 0)
		if err != nil {
			t.Fatalf("failed to parse %s: %v", filename, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !fn.Name.IsExported() {
				continue
			}
			if !allowedExportedFuncs[fn.Name.Name] {
				t.Errorf("%s exports non-allowlisted function %q; only native MySQL/PostgreSQL built-ins and core runtime APIs belong in gormproc (declare app-specific UDFs using //gorm:func or //gorm:proc in the consumer repo)", filename, fn.Name.Name)
			}
		}
	}

	// Ensure no transpiler gormproc.* built-in mapping emits a schema-qualified custom SQL call
	// like "myschema.MyUDF(" in pkg/transpiler/*.go.
	schemaCallRe := regexp.MustCompile(`"[a-zA-Z_][a-zA-Z0-9_]*\.[a-zA-Z_][a-zA-Z0-9_]*\(`)
	transpilerDir := filepath.Join("pkg", "transpiler")
	transpilerFiles := listNonTestGoFiles(t, transpilerDir)
	if len(transpilerFiles) == 0 {
		t.Fatalf("expected non-test .go files in %s", transpilerDir)
	}
	for _, relPath := range transpilerFiles {
		data, err := os.ReadFile(relPath)
		if err != nil {
			t.Fatalf("failed to read %s: %v", relPath, err)
		}
		for i, line := range strings.Split(string(data), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "//") {
				continue
			}
			if schemaCallRe.MatchString(line) {
				t.Errorf("%s:%d emits a hardcoded schema-qualified SQL function/procedure call: %s", relPath, i+1, trimmed)
			}
		}
	}
}

func listNonTestGoFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("failed to read directory %s: %v", dir, err)
	}
	var files []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		files = append(files, filepath.Join(dir, name))
	}
	return files
}
