package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIVersionFlag(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"-version"}, &out); err != nil {
		t.Fatalf("run(-version) failed: %v", err)
	}
	if !strings.Contains(out.String(), "gormproc ") {
		t.Fatalf("expected version output, got %q", out.String())
	}
}

func TestCLIInvalidDialect(t *testing.T) {
	var out bytes.Buffer
	err := run([]string{"-dialect", "sqlite"}, &out)
	if err == nil || !strings.Contains(err.Error(), "unsupported -dialect") {
		t.Fatalf("expected unsupported dialect error, got %v", err)
	}
}

func TestCleanStaleSQLFiles(t *testing.T) {
	dir := t.TempDir()
	files := []string{
		"oldproc_00000000.mysql.sql",
		"oldproc_00000000.postgres.sql",
		"newproc_11111111.mysql.sql",
		"handwritten.sql",
		"procedures.go",
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("-- test"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	keep := map[string]bool{"newproc_11111111.mysql.sql": true}
	if err := cleanStaleSQLFiles(dir, keep); err != nil {
		t.Fatalf("cleanStaleSQLFiles failed: %v", err)
	}

	for _, stale := range []string{"oldproc_00000000.mysql.sql", "oldproc_00000000.postgres.sql"} {
		if _, err := os.Stat(filepath.Join(dir, stale)); !os.IsNotExist(err) {
			t.Errorf("expected stale file %s to be deleted", stale)
		}
	}
	for _, preserved := range []string{"newproc_11111111.mysql.sql", "handwritten.sql", "procedures.go"} {
		if _, err := os.Stat(filepath.Join(dir, preserved)); err != nil {
			t.Errorf("expected file %s to be preserved, err=%v", preserved, err)
		}
	}
}

func TestCLIDialectAndOutPkgDerivation(t *testing.T) {
	outDir := filepath.Join(t.TempDir(), "customprocs")
	outFile := filepath.Join(outDir, "procedures.go")

	// Seed a stale SQL file to verify -clean removes it automatically.
	if err := os.MkdirAll(outDir, 0755); err != nil {
		t.Fatal(err)
	}
	staleFile := filepath.Join(outDir, "stale_deadbeef.mysql.sql")
	if err := os.WriteFile(staleFile, []byte("SELECT 1;"), 0644); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	err := run([]string{
		"-dir", "../../example/procedures",
		"-out", outFile,
		"-dialect", "mysql",
	}, &out)
	if err != nil {
		t.Fatalf("run(mysql) failed: %v", err)
	}

	if _, err := os.Stat(staleFile); !os.IsNotExist(err) {
		t.Errorf("expected stale file to be removed by -clean=true")
	}

	data, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("failed to read generated file: %v", err)
	}
	code := string(data)
	if !strings.Contains(code, "package customprocs") {
		t.Errorf("expected package customprocs derived from output dir, got:\n%s", code[:min(len(code), 300)])
	}
	if strings.Contains(code, ".postgres.sql") {
		t.Errorf("mysql-only generation must not embed .postgres.sql files")
	}

	entries, err := os.ReadDir(outDir)
	if err != nil {
		t.Fatal(err)
	}
	mysqlCount := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".postgres.sql") {
			t.Errorf("unexpected .postgres.sql file in mysql-only output: %s", e.Name())
		}
		if strings.HasSuffix(e.Name(), ".mysql.sql") {
			mysqlCount++
		}
	}
	if mysqlCount == 0 {
		t.Errorf("expected generated .mysql.sql files in %s", outDir)
	}
}

func TestCLISchemaFlagAndAnnotationOverride(t *testing.T) {
	// Invalid -schema rejected
	var errOut bytes.Buffer
	if err := run([]string{"-schema", "123-invalid"}, &errOut); err == nil || !strings.Contains(err.Error(), "invalid -schema") {
		t.Fatalf("expected invalid -schema error, got: %v", err)
	}

	// Create temporary Go procedure source inside workspace temp or test against example/procedures with -schema
	outDir := filepath.Join(t.TempDir(), "schemagen")
	outFile := filepath.Join(outDir, "procedures.go")
	var out bytes.Buffer
	err := run([]string{
		"-dir", "../../example/procedures",
		"-out", outFile,
		"-schema", "billing",
	}, &out)
	if err != nil {
		t.Fatalf("run(-schema billing) failed: %v", err)
	}

	data, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("read generated file: %v", err)
	}
	code := string(data)
	if !strings.Contains(code, `Schema:      "billing",`) {
		t.Errorf("expected Schema: \"billing\" in RegisteredProcedures, got:\n%s", code[:min(len(code), 800)])
	}
	if !strings.Contains(code, "//go:embed billing_ProcessBilling.postgres.sql") {
		t.Errorf("expected hash-free //go:embed billing_ProcessBilling.postgres.sql in generated file")
	}

	entries, err := os.ReadDir(outDir)
	if err != nil {
		t.Fatal(err)
	}
	foundPrefixedSQL := false
	for _, e := range entries {
		if e.Name() == "billing_ProcessBilling.postgres.sql" {
			foundPrefixedSQL = true
			sqlBytes, err := os.ReadFile(filepath.Join(outDir, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(sqlBytes), "billing.ProcessBilling_") {
				t.Errorf("expected schema-qualified hashed billing.ProcessBilling_<hash> in %s:\n%s", e.Name(), string(sqlBytes))
			}
		}
	}
	if !foundPrefixedSQL {
		t.Errorf("expected hash-free billing_ProcessBilling.postgres.sql in %s", outDir)
	}
}
