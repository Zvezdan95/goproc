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

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		log.Fatal(err)
	}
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
		if !keep[name] {
			if err := os.Remove(filepath.Join(outDir, name)); err != nil {
				return fmt.Errorf("failed to remove stale SQL file %s: %w", name, err)
			}
		}
	}
	return nil
}

func run(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("gormproc", flag.ContinueOnError)
	var (
		dir         string
		pkg         string
		out         string
		outPkg      string
		dialect     string
		clean       bool
		showVersion bool
	)

	fs.StringVar(&dir, "dir", ".", "Directory containing Go files to parse")
	fs.StringVar(&pkg, "pkg", "", "Import path of the procedures package (auto-detected if omitted)")
	fs.StringVar(&out, "out", "gen/procedures.go", "Output file for generated code")
	fs.StringVar(&outPkg, "out-pkg", "", "Package name for generated Go code (auto-derived from output directory if omitted)")
	fs.StringVar(&dialect, "dialect", "both", "Target SQL dialect: both, mysql, or postgres")
	fs.BoolVar(&clean, "clean", true, "Remove stale generated *.mysql.sql and *.postgres.sql files in output directory")
	fs.BoolVar(&showVersion, "version", false, "Print gormproc version and exit")

	if err := fs.Parse(args); err != nil {
		return err
	}

	if showVersion {
		fmt.Fprintf(stdout, "gormproc %s\n", version)
		return nil
	}

	dialect = strings.ToLower(strings.TrimSpace(dialect))
	switch dialect {
	case "both", "mysql", "postgres":
	default:
		return fmt.Errorf("unsupported -dialect %q (expected both, mysql, or postgres)", dialect)
	}
	includePG := dialect == "both" || dialect == "postgres"
	includeMySQL := dialect == "both" || dialect == "mysql"

	log.Printf("Parsing directory: %s", dir)
	procs, err := parser.ParseDir(dir)
	if err != nil {
		return fmt.Errorf("parse error: %w", err)
	}

	if len(procs) == 0 {
		log.Println("No gorm:procedure functions found. Exiting.")
		return nil
	}

	if pkg == "" && procs[0].Pkg != nil && procs[0].Pkg.PkgPath != "" {
		pkg = procs[0].Pkg.PkgPath
	}

	var generated []generator.GeneratedProc

	for _, p := range procs {
		loc := formatProcLocation(p)
		if err := parser.Validate(p); err != nil {
			return fmt.Errorf("validation error in %s%s: %w", p.Name, loc, err)
		}

		var pgSQL, mysqlSQL string
		if includePG {
			pgSQL, err = transpiler.ToPostgres(p, "")
			if err != nil {
				return fmt.Errorf("transpile to Postgres failed for %s%s: %w", p.Name, loc, err)
			}
		}
		if includeMySQL {
			mysqlSQL, err = transpiler.ToMySQL(p, "")
			if err != nil {
				return fmt.Errorf("transpile to MySQL failed for %s%s: %w", p.Name, loc, err)
			}
		}

		hash := generator.GenerateHash(p, pgSQL, mysqlSQL)

		// Regenerate with actual hash included in procedure names
		if includePG {
			pgSQL, err = transpiler.ToPostgres(p, hash)
			if err != nil {
				return fmt.Errorf("transpile to Postgres failed for %s%s: %w", p.Name, loc, err)
			}
		}
		if includeMySQL {
			mysqlSQL, err = transpiler.ToMySQL(p, hash)
			if err != nil {
				return fmt.Errorf("transpile to MySQL failed for %s%s: %w", p.Name, loc, err)
			}
		}

		generated = append(generated, generator.GeneratedProc{
			Proc:     p,
			Hash:     hash,
			PgSQL:    pgSQL,
			MySQLSQL: mysqlSQL,
		})
		log.Printf("Successfully transpiled %s (Hash: %s)", p.Name, hash)
	}

	outDir := filepath.Dir(out)
	if outPkg == "" {
		base := filepath.Base(outDir)
		if base == "." || base == string(filepath.Separator) || base == "" {
			outPkg = "gen"
		} else {
			outPkg = base
		}
	}

	codeBytes, err := generator.GenerateCodeWithOptions(pkg, generated, generator.GenerateOptions{
		OutPkg:  outPkg,
		Dialect: dialect,
	})
	if err != nil {
		return fmt.Errorf("code generation failed: %w", err)
	}

	if err := os.MkdirAll(outDir, 0755); err != nil {
		return fmt.Errorf("failed to create output directory: %w", err)
	}

	keepFiles := make(map[string]bool)
	for _, p := range generated {
		baseName := strings.ToLower(p.Proc.Name)
		fullName := fmt.Sprintf("%s_%s", baseName, p.Hash)

		if includePG {
			pgName := fullName + ".postgres.sql"
			keepFiles[pgName] = true
			if err := os.WriteFile(filepath.Join(outDir, pgName), []byte(p.PgSQL), 0644); err != nil {
				return fmt.Errorf("failed to write postgres sql: %w", err)
			}
		}

		if includeMySQL {
			myName := fullName + ".mysql.sql"
			keepFiles[myName] = true
			if err := os.WriteFile(filepath.Join(outDir, myName), []byte(p.MySQLSQL), 0644); err != nil {
				return fmt.Errorf("failed to write mysql sql: %w", err)
			}
		}
	}

	if clean {
		if err := cleanStaleSQLFiles(outDir, keepFiles); err != nil {
			return err
		}
	}

	if err := os.WriteFile(out, codeBytes, 0644); err != nil {
		return fmt.Errorf("failed to write output file: %w", err)
	}

	log.Printf("Generated code written to %s", out)
	return nil
}
