package generator

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"

	coreParser "github.com/Zvezdan95/goproc/pkg/parser"
	"golang.org/x/tools/go/packages"
)

func TestGenerateHash(t *testing.T) {
	proc := &coreParser.Procedure{Name: "TestProc"}
	h1 := GenerateHash(proc, "SQL1", "SQL2")
	h2 := GenerateHash(proc, "SQL1", "SQL2")
	h3 := GenerateHash(proc, "SQL_DIFFERENT", "SQL2")

	if len(h1) != 8 {
		t.Errorf("Expected 8-character hash, got %d chars: %s", len(h1), h1)
	}
	if h1 != h2 {
		t.Errorf("Expected deterministic hash, got %s != %s", h1, h2)
	}
	if h1 == h3 {
		t.Errorf("Expected different hash for different SQL, got same: %s", h1)
	}
}

func TestGenerateCode(t *testing.T) {
	code := `package test
import "context"
func SimpleProc(ctx context.Context, id int64) error { return nil }
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "test.go", code, 0)
	if err != nil {
		t.Fatalf("ParseFile failed: %v", err)
	}

	fn := file.Decls[1].(*ast.FuncDecl)
	proc := &coreParser.Procedure{
		Name: "SimpleProc",
		Func: fn,
		Pkg:  &packages.Package{Fset: fset},
	}

	genProcs := []GeneratedProc{
		{
			Proc:     proc,
			Hash:     "12345678",
			PgSQL:    "SELECT 1;",
			MySQLSQL: "SELECT 1;",
		},
	}

	src, err := GenerateCode("github.com/Zvezdan95/goproc/example/procedures", genProcs)
	if err != nil {
		t.Fatalf("GenerateCode failed: %v", err)
	}

	str := string(src)
	if !strings.Contains(str, "SimpleProc(ctx context.Context, id int64) error") {
		t.Errorf("Expected interface signature missing. Got:\n%s", str)
	}
	if !strings.Contains(str, "p.db.WithContext(ctx).Exec(\"CALL simpleproc_12345678(?)\", id).Error") {
		t.Errorf("Expected Exec call missing in generated code. Got:\n%s", str)
	}
	if !strings.Contains(str, "return err") {
		t.Errorf("Expected return err missing. Got:\n%s", str)
	}
	// Primitive-only procedure must NOT emit an unused procedures package import.
	if strings.Contains(str, `"github.com/Zvezdan95/goproc/example/procedures"`) {
		t.Errorf("Unexpected unused procedures import in primitive-only generated code:\n%s", str)
	}
	if !strings.Contains(str, `gormproc "github.com/Zvezdan95/goproc"`) {
		t.Errorf("Expected runtime module import missing. Got:\n%s", str)
	}
}

func TestGenerateMultiResultSetCode(t *testing.T) {
	code := `package test
import "context"
type Res1 struct { ID int64 }
type Res2 struct { Name string }
func MultiProc(ctx context.Context, id int64) (Res1, Res2, error) { return Res1{}, Res2{}, nil }
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "test.go", code, 0)
	if err != nil {
		t.Fatalf("ParseFile failed: %v", err)
	}

	fn := file.Decls[len(file.Decls)-1].(*ast.FuncDecl)
	proc := &coreParser.Procedure{
		Name: "MultiProc",
		Func: fn,
		Pkg:  &packages.Package{Fset: fset},
	}

	genProcs := []GeneratedProc{
		{
			Proc:     proc,
			Hash:     "87654321",
			PgSQL:    "SELECT 1;",
			MySQLSQL: "SELECT 1;",
		},
	}

	src, err := GenerateCode("github.com/Zvezdan95/goproc/example/procedures", genProcs)
	if err != nil {
		t.Fatalf("GenerateCode failed: %v", err)
	}

	str := string(src)
	if !strings.Contains(str, `"github.com/Zvezdan95/goproc/example/procedures"`) {
		t.Errorf("Expected procedures import when custom result structs are used. Got:\n%s", str)
	}
	if !strings.Contains(str, "MultiProc(ctx context.Context, id int64) (procedures.Res1, procedures.Res2, error)") {
		t.Errorf("Expected multi-result signature missing. Got:\n%s", str)
	}
	if !strings.Contains(str, "rows, err := p.db.WithContext(ctx).Raw(\"CALL multiproc_87654321(?)\", id).Rows()") {
		t.Errorf("Expected Rows call missing. Got:\n%s", str)
	}
	if !strings.Contains(str, "rows.NextResultSet()") {
		t.Errorf("Expected rows.NextResultSet() missing. Got:\n%s", str)
	}
	if !strings.Contains(str, "return result1, result2, err") {
		t.Errorf("Expected multi-result return missing. Got:\n%s", str)
	}
	if !strings.Contains(str, "gormproc.ScanRows(rows, &result1)") {
		t.Errorf("Expected gormproc.ScanRows in Postgres multi-result branch. Got:\n%s", str)
	}
}

func TestGenerateSingleStructResultCode(t *testing.T) {
	code := `package test
import "context"
type Res1 struct { ID int64 ` + "`gorm:\"column:id\"`" + ` }
func SingleProc(ctx context.Context, id int64) (Res1, error) { return Res1{}, nil }
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "test.go", code, 0)
	if err != nil {
		t.Fatalf("ParseFile failed: %v", err)
	}
	fn := file.Decls[len(file.Decls)-1].(*ast.FuncDecl)
	proc := &coreParser.Procedure{
		Name: "SingleProc",
		Func: fn,
		Pkg:  &packages.Package{Fset: fset},
	}
	src, err := GenerateCode("github.com/Zvezdan95/goproc/example/procedures", []GeneratedProc{{
		Proc: proc, Hash: "11223344", PgSQL: "SELECT 1;", MySQLSQL: "SELECT 1;",
	}})
	if err != nil {
		t.Fatalf("GenerateCode failed: %v", err)
	}
	str := string(src)
	if !strings.Contains(str, "gormproc.Scan(p.db.WithContext(ctx).Raw(\"SELECT * FROM singleproc_11223344(?)\", id), &result)") {
		t.Errorf("Expected gormproc.Scan in Postgres single-struct branch. Got:\n%s", str)
	}
}

func TestGenerateCodeWithOptionsCustomPkgContextAndDialects(t *testing.T) {
	code := `package test
import "context"
func CustomCtxProc(c context.Context, id int64) (int64, error) { return 0, nil }
func NoCtxProc(id int64) error { return nil }
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "test.go", code, 0)
	if err != nil {
		t.Fatalf("ParseFile failed: %v", err)
	}
	fnCustomCtx := file.Decls[1].(*ast.FuncDecl)
	fnNoCtx := file.Decls[2].(*ast.FuncDecl)

	// 1. Custom OutPkg + custom context variable name `c` + mysql-only dialect
	srcMySQL, err := GenerateCodeWithOptions("github.com/Zvezdan95/goproc/example/procedures", []GeneratedProc{
		{
			Proc:     &coreParser.Procedure{Name: "CustomCtxProc", Func: fnCustomCtx, Pkg: &packages.Package{Fset: fset}},
			Hash:     "aaaa1111",
			MySQLSQL: "SELECT 1;",
		},
	}, GenerateOptions{OutPkg: "db-procs", Dialect: "mysql"})
	if err != nil {
		t.Fatalf("GenerateCodeWithOptions(mysql) failed: %v", err)
	}
	sMy := string(srcMySQL)
	if !strings.Contains(sMy, "package db_procs") {
		t.Errorf("expected sanitized package db_procs, got:\n%s", sMy)
	}
	if !strings.Contains(sMy, `p.db.WithContext(c).Raw("CALL customctxproc_aaaa1111(?)", id).Scan(&result).Error`) {
		t.Errorf("expected custom context param `c` and direct mysql branch, got:\n%s", sMy)
	}
	if strings.Contains(sMy, ".postgres.sql") || strings.Contains(sMy, "PostgresSQL:") {
		t.Errorf("mysql-only output must not embed postgres SQL, got:\n%s", sMy)
	}

	// 2. Context-less procedure + postgres-only dialect (no unused "context" import)
	srcPG, err := GenerateCodeWithOptions("github.com/Zvezdan95/goproc/example/procedures", []GeneratedProc{
		{
			Proc:  &coreParser.Procedure{Name: "NoCtxProc", Func: fnNoCtx, Pkg: &packages.Package{Fset: fset}},
			Hash:  "bbbb2222",
			PgSQL: "SELECT 1;",
		},
	}, GenerateOptions{OutPkg: "pgprocs", Dialect: "postgres"})
	if err != nil {
		t.Fatalf("GenerateCodeWithOptions(postgres) failed: %v", err)
	}
	sPG := string(srcPG)
	if !strings.Contains(sPG, "package pgprocs") {
		t.Errorf("expected package pgprocs, got:\n%s", sPG)
	}
	if strings.Contains(sPG, `"context"`) {
		t.Errorf("context-less procedures must not import context, got:\n%s", sPG)
	}
	if !strings.Contains(sPG, `p.db.Exec("CALL noctxproc_bbbb2222(?)", id).Error`) {
		t.Errorf("expected p.db.Exec without WithContext, got:\n%s", sPG)
	}
	if strings.Contains(sPG, ".mysql.sql") || strings.Contains(sPG, "MySQLSQL:") {
		t.Errorf("postgres-only output must not embed mysql SQL, got:\n%s", sPG)
	}

	// 3. Invalid dialect rejected
	if _, err := GenerateCodeWithOptions("", nil, GenerateOptions{Dialect: "oracle"}); err == nil {
		t.Fatalf("expected error for unsupported dialect")
	}
}

func TestGenerateMultiReturnHybridSchemaAndInOut(t *testing.T) {
	code := `package test
import "context"
type User struct { ID int64 }
type Order struct { ID int64 }
func ModeAProc(ctx context.Context, id int64) (User, int64, error) { return User{}, 0, nil }
func ModeBProc(ctx context.Context, id int64) ([]User, []Order, error) { return nil, nil, nil }
func InOutProc(ctx context.Context, id int64, countOut *int64, readOnlyNote *string) error {
	*countOut = id + 1
	_ = readOnlyNote
	return nil
}
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "test.go", code, 0)
	if err != nil {
		t.Fatalf("ParseFile failed: %v", err)
	}

	var fnModeA, fnModeB, fnInOut *ast.FuncDecl
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok {
			switch fn.Name.Name {
			case "ModeAProc":
				fnModeA = fn
			case "ModeBProc":
				fnModeB = fn
			case "InOutProc":
				fnInOut = fn
			}
		}
	}

	src, err := GenerateCode("github.com/Zvezdan95/goproc/example/procedures", []GeneratedProc{
		{
			Proc: &coreParser.Procedure{
				Name:          "ModeAProc",
				Schema:        "billing",
				CustomSQLName: "FetchAccountPair",
				Func:          fnModeA,
				Pkg:           &packages.Package{Fset: fset},
			},
			Hash:     "1111aaaa",
			PgSQL:    "SELECT 1;",
			MySQLSQL: "SELECT 1;",
		},
		{
			Proc: &coreParser.Procedure{
				Name: "ModeBProc",
				Func: fnModeB,
				Pkg:  &packages.Package{Fset: fset},
			},
			Hash:     "2222bbbb",
			PgSQL:    "SELECT 1;",
			MySQLSQL: "SELECT 1;",
		},
		{
			Proc: &coreParser.Procedure{
				Name: "InOutProc",
				Func: fnInOut,
				Pkg:  &packages.Package{Fset: fset},
			},
			Hash:     "3333cccc",
			PgSQL:    "SELECT 1;",
			MySQLSQL: "SELECT 1;",
		},
	})
	if err != nil {
		t.Fatalf("GenerateCode failed: %v", err)
	}

	s := string(src)
	mustContain := []string{
		// Mode A + Schema + CustomSQLName:
		`gormproc.ScanMultiRow(p.db.WithContext(ctx).Raw("SELECT * FROM billing.fetchaccountpair_1111aaaa(?)", id), &result1, &result2)`,
		`p.db.WithContext(ctx).Raw("CALL billing.fetchaccountpair_1111aaaa(?)", id).Rows()`,
		`//go:embed billing_fetchaccountpair_1111aaaa.postgres.sql`,
		`//go:embed billing_fetchaccountpair_1111aaaa.mysql.sql`,
		`Schema:      "billing",`,
		`BaseName:    "fetchaccountpair",`,
		`FullName:    "billing.fetchaccountpair_1111aaaa",`,
		// Mode B (JSONB envelope):
		`gormproc.ScanMultiJSON(p.db.WithContext(ctx).Raw("SELECT modebproc_2222bbbb(?)", id), &result1, &result2)`,
		// Top-level INOUT pointer param (index 1 is countOut; index 2 readOnlyNote is NOT mutated!):
		`gormproc.CallInOut(p.db.WithContext(ctx), "inoutproc_3333cccc", []any{id, countOut, readOnlyNote}, []int{1})`,
	}
	for _, want := range mustContain {
		if !strings.Contains(s, want) {
			t.Errorf("generated code missing %q.\nFull code:\n%s", want, s)
		}
	}
}
