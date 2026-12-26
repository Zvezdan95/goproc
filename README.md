# gormproc (`github.com/Zvezdan95/goproc`)

Write database stored procedures in idiomatic Go with GORM, compile them into **MySQL 8.0+** and **PostgreSQL 16+ (PL/pgSQL)** SQL with typed Go client wrappers, and execute the exact same Go functions natively against GORM in unit tests.

---

## Why gormproc?

Stored procedures eliminate network round-trips and keep transactional logic close to your data, but writing and maintaining raw SQL procedures by hand brings untyped strings, duplicated business logic across dialects, and risky deployments.

`gormproc` compiles a strictly validated, SQL-transpilable subset of Go into:

1. **Stable SQL files on disk** (`<name>.mysql.sql` and `<name>.postgres.sql`, overwritten in place for clean Git diffs) containing **content-hashed SQL stored procedure names** (`<name>_<hash>`) for zero-downtime rolling deploys.
2. **A type-safe Go client wrapper** (`gen.Procedures` / `gen.NewProcedures(db)`) with `//go:embed`-bundled SQL and automatic dialect routing.
3. **Runtime migration and lifecycle helpers** (`gormproc.AutoMigrate`, `gormproc.PruneProceduresWithOptions`) backed by a `gorm_procedure_registry` table.

Because every `//gorm:procedure` function is valid Go code using standard GORM APIs and `gormproc` polyfills, you can unit-test the exact same Go methods natively against GORM (including in-memory SQLite) without deploying stored procedures.

---

## Requirements

- **Go** 1.25+
- **GORM** v1.31+ (`gorm.io/gorm`)
- **Database targets**: MySQL 8.0+ and/or PostgreSQL 16+

---

## Installation

```bash
go get github.com/Zvezdan95/goproc
go install github.com/Zvezdan95/goproc/cmd/gormproc@latest
```

---

## 5-Minute Quickstart

### 1. Write a stored procedure in Go

Annotate a Go function or service method with `//gorm:procedure`:

```go
package procedures

import (
	"context"
	"errors"

	"gorm.io/gorm"
)

type BillingResult struct {
	ID    int64   `gorm:"column:id"`
	Total float64 `gorm:"column:total"`
}

type BillingService struct {
	db *gorm.DB
}

//gorm:procedure
func (b *BillingService) ProcessBilling(ctx context.Context, userID int64, amount float64) (BillingResult, error) {
	var res BillingResult

	err := b.db.Transaction(func(tx *gorm.DB) error {
		if amount <= 0 {
			return errors.New("amount must be greater than zero")
		}
		return tx.Raw("SELECT id, total FROM invoices WHERE user_id = ?", userID).Scan(&res).Error
	})

	return res, err
}
```

### 2. Generate SQL and Go wrappers

Run the `gormproc` CLI (or wire it into `//go:generate`):

```bash
gormproc -dir ./procedures -out ./gen/procedures.go
```

This generates:
- `gen/ProcessBilling.mysql.sql`
- `gen/ProcessBilling.postgres.sql`
- `gen/procedures.go` containing `gen.Procedures`, `gen.NewProcedures(db)`, and `gen.RegisteredProcedures`

### 3. Migrate and call from Go

```go
package main

import (
	"context"
	"log"

	gormproc "github.com/Zvezdan95/goproc"
	"yourmodule/gen"
	"gorm.io/gorm"
)

func run(ctx context.Context, db *gorm.DB) error {
	// Deploy content-hashed procedures to MySQL or PostgreSQL (no-op DDL on SQLite)
	if err := gormproc.AutoMigrate(db, gen.RegisteredProcedures...); err != nil {
		return err
	}

	// Call the generated stored procedure with full Go type safety
	procs := gen.NewProcedures(db)
	res, err := procs.ProcessBilling(ctx, 1001, 49.99)
	if err != nil {
		return err
	}
	log.Printf("invoice #%d total=%.2f", res.ID, res.Total)
	return nil
}
```

In tests, you can call `(&BillingService{db: testDB}).ProcessBilling(ctx, 1001, 49.99)` directly to verify the exact same logic in pure Go.

---

## Feature Overview

| Capability | Summary | Guide |
| :--- | :--- | :--- |
| **GORM Query Builders** | Traditional `*gorm.DB` & Generics `gorm.G[T]` (`First`/`Take`/`Last`/`Find`, `Where`/`Or`/`Not`, `Select`/`Distinct`/`Pluck`/`Count`, `Order`/`Limit`/`Offset`, `Group`/`Having`, `Joins`/`InnerJoins`, `clause.Locking`, `Rows()` cursors, soft-delete & `Unscoped`) | [Queries Guide](docs/queries.md) |
| **GORM Write Builders** | Traditional `*gorm.DB` & Generics `gorm.G[T]` (`Create`, `CreateInBatches`, `Select`/`Omit`, `clause.OnConflict` upserts, `Save`, `Update`/`UpdateColumn`, `Updates`/`UpdateColumns`, `gorm.Expr`, soft/hard `Delete`, auto-PK writeback, `RowsAffected`) | [Writes Guide](docs/writes.md) |
| **Multi-Return Procedures** | `(A, B, error)` in 1 RTT: PostgreSQL Hybrid Model (`RETURNS TABLE` for scalars/structs, `RETURNS JSONB` when slices are returned) and ordered MySQL multi-result sets | [Multi-Return & INOUT](docs/multi-return-and-inout.md) |
| **OUT / INOUT Parameters** | Automatic mutation analysis on pointer parameters; MySQL pinned `*sql.Conn` execution (no `multiStatements=true` required) and 1-RTT PostgreSQL `CALL`/JSONB | [Multi-Return & INOUT](docs/multi-return-and-inout.md) |
| **External Procs & UDFs** | Call existing database procedures (`//gorm:proc`) via `gormproc.BaseService` and custom UDFs (`//gorm:func`) with pure-Go test stubs | [Multi-Return & INOUT](docs/multi-return-and-inout.md) |
| **Native SQL Polyfills** | 65+ native SQL built-in polyfills (JSON, Conditional/Null, Math/Bitwise, String, Date/Time, Crypto, Session/Error) plus `gormproc.JSON` & `gormproc.Decimal` aliases | [Functions & Polyfills](docs/functions-and-polyfills.md) |
| **CLI, Schemas & Migrations** | `-dialect`, `-schema`, `-out-pkg`, `-clean`, schema-qualified `//gorm:procedure schema.Name`, content-hashed `AutoMigrate`, and `PruneProceduresWithOptions` | [CLI & Migrations](docs/cli-and-migrations.md) |
| **Inlining & Static Validation** | Recursive inlining of helpers, struct methods, and statically bound interfaces; compile-time rejection of I/O, factories, goroutines, channels, and cycles | [Architecture & Limits](docs/architecture-and-limits.md) |

---

## Documentation

- [Getting Started](docs/getting-started.md) — Project setup, code generation, migrations, native Go testing, and zero-downtime rolling deploys
- [GORM Read & Query Guide](docs/queries.md) — Traditional `*gorm.DB` and Generics `gorm.G[T]` queries, struct flattening, joins, cursors, and `SelectInto`
- [GORM Write & Upsert Guide](docs/writes.md) — `Create`, `CreateInBatches`, `clause.OnConflict`, `Save`, `Update`/`Updates`, soft/hard `Delete`, and `RowsAffected`
- [Multi-Return, INOUT & External Calls](docs/multi-return-and-inout.md) — Hybrid multi-return model, `OUT`/`INOUT` pointer parameters, `//gorm:proc`, and `//gorm:func`
- [Functions, Polyfills & Type Mapping](docs/functions-and-polyfills.md) — Complete reference of every exported `gormproc` polyfill and Go-to-SQL type mapping
- [CLI Reference & Migrations](docs/cli-and-migrations.md) — All CLI flags, schema qualification, `gorm_procedure_registry`, `AutoMigrate`, and `PruneProcedures`
- [Architecture, Inlining & Compile-Time Limits](docs/architecture-and-limits.md) — Transpiler pipeline, helper/interface inlining, supported Go subset, and dialect caveats

---

## Examples

The [`example/`](example) directory contains complete runnable procedure definitions and their generated SQL/Go output:

- [`example/procedures/billing.go`](example/procedures/billing.go) and [`example/procedures/edgecases.go`](example/procedures/edgecases.go) — Transactions, nullable pointer parameters, and error signaling
- [`example/procedures/gorm_query_docs.go`](example/procedures/gorm_query_docs.go) — Comprehensive Traditional & Generics GORM query patterns
- [`example/procedures/gorm_write_and_roadmap.go`](example/procedures/gorm_write_and_roadmap.go) — Writes, `OnConflict`, Mode A & Mode B multi-return, schema-qualified procedures, and `INOUT` parameters
- [`example/gen/`](example/gen) — Actual generated `.mysql.sql`, `.postgres.sql`, and [`procedures.go`](example/gen/procedures.go)
- [`example/main.go`](example/main.go) — Wiring `gormproc.AutoMigrate` and `gen.NewProcedures(db)`

---

## License

MIT — see [LICENSE](LICENSE).
