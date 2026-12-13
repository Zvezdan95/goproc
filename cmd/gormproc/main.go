package main

import (
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/Zvezdan95/goproc/pkg/generator"
	"github.com/Zvezdan95/goproc/pkg/parser"
	"github.com/Zvezdan95/goproc/pkg/transpiler"
)

// version can be overridden at build time via:
//
//	go build -ldflags "-X main.version=v0.1.0" ./cmd/gormproc
var version = "v0.1.0"

type cliConfig struct {
	dir          string
	pkg          string
	out          string
	outPkg       string
	dialect      string
	schema       string
	clean        bool
	showVersion  bool
	includePG    bool
	includeMySQL bool
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func parseFlags(args []string) (cliConfig, error) {
	fs := flag.NewFlagSet("gormproc", flag.ContinueOnError)
	var cfg cliConfig
	fs.StringVar(&cfg.dir, "dir", ".", "Directory containing Go files to parse")
	fs.StringVar(&cfg.pkg, "pkg", "", "Import path of the procedures package (auto-detected if omitted)")
	fs.StringVar(&cfg.out, "out", "gen/procedures.go", "Output file for generated code")
	fs.StringVar(&cfg.outPkg, "out-pkg", "", "Package name for generated Go code (auto-derived from output directory if omitted)")
	fs.StringVar(&cfg.dialect, "dialect", "both", "Target SQL dialect: both, mysql, or postgres")
	fs.StringVar(&cfg.schema, "schema", "", "Optional default database schema for generated procedures")
	fs.BoolVar(&cfg.clean, "clean", true, "Remove stale generated *.mysql.sql and *.postgres.sql files in output directory")
	fs.BoolVar(&cfg.showVersion, "version", false, "Print gormproc version and exit")
	return cfg, fs.Parse(args)
}

func validateConfig(cfg *cliConfig) error {
	cfg.dialect = strings.ToLower(strings.TrimSpace(cfg.dialect))
	switch cfg.dialect {
	case "both", "mysql", "postgres":
	default:
		return fmt.Errorf("unsupported -dialect %q (expected both, mysql, or postgres)", cfg.dialect)
	}
	cfg.includePG = cfg.dialect == "both" || cfg.dialect == "postgres"
	cfg.includeMySQL = cfg.dialect == "both" || cfg.dialect == "mysql"

	cfg.schema = strings.TrimSpace(cfg.schema)
	if cfg.schema != "" && !parser.IsValidSQLIdent(cfg.schema) {
		return fmt.Errorf("invalid -schema %q (expected valid SQL identifier)", cfg.schema)
	}
	return nil
}

func formatProcLocation(p *parser.Procedure) string {
	if p == nil || p.Func == nil || p.Pkg == nil || p.Pkg.Fset == nil {
		return ""
	}
	pos := p.Pkg.Fset.Position(p.Func.Pos())
	if !pos.IsValid() {
		return ""
	}
	return fmt.Sprintf(" (%s:%d)", pos.Filename, pos.Line)
}

func cleanStaleSQLFiles(outDir string, keep map[string]bool) error {
	entries, err := os.ReadDir(outDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".mysql.sql") && !strings.HasSuffix(name, ".postgres.sql") {
			continue
		}
		if keep[name] {
			continue
		}
		if err := os.Remove(filepath.Join(outDir, name)); err != nil {
			return fmt.Errorf("failed to remove stale SQL file %s: %w", name, err)
		}
	}
	return nil
}

func transpileSQLPass(p *parser.Procedure, hash string, cfg cliConfig, loc string) (string, string, error) {
	var pgSQL, mysqlSQL string
	var err error
	if cfg.includePG {
		pgSQL, err = transpiler.ToPostgres(p, hash)
		if err != nil {
			return "", "", fmt.Errorf("transpile to Postgres failed for %s%s: %w", p.Name, loc, err)
		}
	}
	if cfg.includeMySQL {
		mysqlSQL, err = transpiler.ToMySQL(p, hash)
		if err != nil {
			return "", "", fmt.Errorf("transpile to MySQL failed for %s%s: %w", p.Name, loc, err)
		}
	}
	return pgSQL, mysqlSQL, nil
}

func transpileProcedures(procs []*parser.Procedure, cfg cliConfig) ([]generator.GeneratedProc, error) {
	generated := make([]generator.GeneratedProc, 0, len(procs))
	for _, p := range procs {
		if p.Schema == "" && cfg.schema != "" {
			p.Schema = cfg.schema
		}
		loc := formatProcLocation(p)
		if err := parser.Validate(p); err != nil {
			return nil, fmt.Errorf("validation error in %s%s: %w", p.Name, loc, err)
		}

		// First pass computes the content hash; second pass embeds the hash in procedure names.
		pgSQL, mysqlSQL, err := transpileSQLPass(p, "", cfg, loc)
		if err != nil {
			return nil, err
		}
		hash := generator.GenerateHash(p, pgSQL, mysqlSQL)
		pgSQL, mysqlSQL, err = transpileSQLPass(p, hash, cfg, loc)
		if err != nil {
			return nil, err
		}

		generated = append(generated, generator.GeneratedProc{
			Proc:     p,
			Hash:     hash,
			PgSQL:    pgSQL,
			MySQLSQL: mysqlSQL,
		})
		log.Printf("Successfully transpiled %s (Hash: %s)", p.Name, hash)
	}
	return generated, nil
}

func resolveOutPkg(outDir, outPkg string) string {
	if outPkg != "" {
		return outPkg
	}
	base := filepath.Base(outDir)
	if base == "." || base == string(filepath.Separator) || base == "" {
		return "gen"
	}
	return base
}

func writeGeneratedOutputs(outDir string, generated []generator.GeneratedProc, codeBytes []byte, cfg cliConfig) error {
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return fmt.Errorf("failed to create output directory: %w", err)
	}

	keepFiles := make(map[string]bool)
	for _, p := range generated {
		fileBase := p.Proc.SQLFileBase(p.Hash)
		if cfg.includePG {
			pgName := fileBase + ".postgres.sql"
			keepFiles[pgName] = true
			if err := os.WriteFile(filepath.Join(outDir, pgName), []byte(p.PgSQL), 0644); err != nil {
				return fmt.Errorf("failed to write postgres sql: %w", err)
			}
		}
		if cfg.includeMySQL {
			myName := fileBase + ".mysql.sql"
			keepFiles[myName] = true
			if err := os.WriteFile(filepath.Join(outDir, myName), []byte(p.MySQLSQL), 0644); err != nil {
				return fmt.Errorf("failed to write mysql sql: %w", err)
			}
		}
	}

	if cfg.clean {
		if err := cleanStaleSQLFiles(outDir, keepFiles); err != nil {
			return err
		}
	}
	if err := os.WriteFile(cfg.out, codeBytes, 0644); err != nil {
		return fmt.Errorf("failed to write output file: %w", err)
	}
	return nil
}

func run(args []string, stdout io.Writer) error {
	cfg, err := parseFlags(args)
	if err != nil {
		return err
	}
	if cfg.showVersion {
		fmt.Fprintf(stdout, "gormproc %s\n", version)
		return nil
	}
	if err := validateConfig(&cfg); err != nil {
		return err
	}

	log.Printf("Parsing directory: %s", cfg.dir)
	procs, err := parser.ParseDir(cfg.dir)
	if err != nil {
		return fmt.Errorf("parse error: %w", err)
	}
	if len(procs) == 0 {
		log.Println("No gorm:procedure functions found. Exiting.")
		return nil
	}
	if cfg.pkg == "" && procs[0].Pkg != nil && procs[0].Pkg.PkgPath != "" {
		cfg.pkg = procs[0].Pkg.PkgPath
	}

	generated, err := transpileProcedures(procs, cfg)
	if err != nil {
		return err
	}

	outDir := filepath.Dir(cfg.out)
	codeBytes, err := generator.GenerateCodeWithOptions(cfg.pkg, generated, generator.GenerateOptions{
		OutPkg:  resolveOutPkg(outDir, cfg.outPkg),
		Dialect: cfg.dialect,
	})
	if err != nil {
		return fmt.Errorf("code generation failed: %w", err)
	}
	if err := writeGeneratedOutputs(outDir, generated, codeBytes, cfg); err != nil {
		return err
	}
	log.Printf("Generated code written to %s", cfg.out)
	return nil
}
