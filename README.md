# gormproc (`github.com/Zvezdan95/goproc`)

A Go library, AST transpiler, and code generator that compiles a strictly validated subset of idiomatic Go functions into SQL stored procedures for **MySQL 8.0+** and **PostgreSQL 16+ (PL/pgSQL)**—while letting the exact same Go code execute natively against GORM in tests or non-procedure builds.

## Why gormproc?

Stored procedures give you database-side execution speed and transactional locality, but maintaining them by hand means untyped SQL strings, duplicated logic, and brittle migration scripts. `gormproc` lets you write stored procedures in idiomatic Go using GORM query builders (both Traditional and Generics `gorm.G[T]` APIs) and compiles them into content-hashed `.mysql.sql` and `.postgres.sql` procedures plus a typed Go client wrapper with embedded SQL and automatic migrations.

---

## Quickstart

### 1. Install the library and CLI

```bash
go get github.com/Zvezdan95/goproc
go install github.com/Zvezdan95/goproc/cmd/gormproc@latest
```

### 2. Author a stored procedure in Go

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
		return tx.Table("invoices").
			Select("id, total").
			Where("user_id = ?", userID).
			First(&res).Error
	})

	return res, err
}
```

### 3. Generate SQL procedures and Go wrappers

Run the CLI directly or add a `//go:generate` directive:

```go
//go:generate gormproc -dir ./procedures -out ./gen/procedures.go
```

```bash
gormproc -dir ./example/procedures -out ./example/gen/procedures.go
```

#### CLI Flags

| Flag | Default | Description |
| :--- | :--- | :--- |
| `-dir` | `.` | Directory containing Go files with `//gorm:procedure` functions |
| `-out` | `gen/procedures.go` | Output path for the generated Go wrapper |
| `-out-pkg` | *(dir name)* | Package name for the generated Go wrapper (auto-derived from `-out` directory) |
| `-pkg` | *(auto-detected)* | Import path of the procedures package |
| `-dialect` | `both` | Target SQL dialect: `both`, `mysql`, or `postgres` |
| `-clean` | `true` | Automatically remove stale `*.mysql.sql` / `*.postgres.sql` files in the output directory |
| `-version` | `false` | Print CLI version and exit |

### 4. Auto-migrate and call from Go

```go
import (
	gormproc "github.com/Zvezdan95/goproc"
	"yourmodule/gen"
)

if err := gormproc.AutoMigrate(db, gen.RegisteredProcedures...); err != nil {
	log.Fatal(err)
}

procs := gen.NewProcedures(db)
res, err := procs.ProcessBilling(ctx, 1001, 49.99)
```

---

## Core Features

### 1. Idiomatic GORM Query Builders (Traditional & Generics `gorm.G[T]`)

`gormproc` transpiles GORM query builder chains—including the full [GORM Query API](https://gorm.io/docs/query.html) (see [example/procedures/gorm_query_docs.go](example/procedures/gorm_query_docs.go) and generated SQL in [example/gen/](example/gen))—into dialect-accurate MySQL and PostgreSQL SQL:

- **Generics API (`gorm.G[T](db)`)**: `First(ctx)`, `Take(ctx)`, `Last(ctx)`, `Find(ctx)`, `Where`, `Or`, `Not`, `Joins(clause.Has(...))`, `Joins(clause.LeftJoin.Association(...), fn)`, and `AssociationFrom(..., subquery).As(...)`.
- **Traditional API**: `Model`, `Table`, `Select` (string, varargs, `[]string`, expressions), `Distinct` (including `Pluck` and `Count`), `Where` / `Or` / `Not` (string, struct with zero-value skipping & explicit search fields, map preserving zero values, PK slices, `IN ?` / `NOT IN ?` slice expansion), `Order` (including `Clauses(clause.OrderBy{Expression: clause.Expr{...}})`), `Limit` / `Offset` (including `-1` resets), `Group`, `Having`, `Clauses(clause.Locking{...})`, `Joins` / `InnerJoins` (raw string, association preloading, conditional joins, derived-table subqueries), `Unscoped`, `Scan`, `Row().Scan`, and `Raw`.
- **Automatic `SELECT ... INTO` & Struct Flattening**: Scanning into local scalar variables or local structs automatically compiles to `SELECT ... INTO v_<var>_<Field>` (preserving prior values on 0 rows in both MySQL and PostgreSQL).
- **Model Semantics**: Primary-key / first-field fallback ordering, pre-populated PK filters (`User{ID: 10}`), automatic `gorm.DeletedAt` soft-delete (`deleted_at IS NULL`), `result.RowsAffected`, and `errors.Is(err, gorm.ErrRecordNotFound)`.
- **SQL Cursor Loops**: `rows, err := db.Table(...).Rows()` with `defer rows.Close()` and `for rows.Next() { rows.Scan(...) }` compiles to MySQL `DECLARE CURSOR` + `FETCH` loops and PostgreSQL `FOR v_rec IN SELECT ... LOOP`.

### 2. Procedure Discovery & Recursive Helper Inlining

Only functions or methods annotated with `//gorm:procedure` are compiled into standalone SQL stored procedures. Shared logic extracted into standalone helper functions, unmarked structs/methods, or statically resolvable Go interfaces is recursively inlined directly into the parent SQL procedure with hygienic local variable renaming.

### 3. Native SQL Polyfills & Type Aliases

Call native SQL functions through the `gormproc` package (`Now`, `Coalesce`, `IfNull`, `JSONExtract`, `JSONExtractString`, `JSONSet`, `JSONArrayAppend`, `DateAdd`, `DateDiff`, `TimestampDiff`, `Concat`, `Lower`, `Upper`, `Round`, `Abs`, `LastInsertID`, `RowCount`, `SelectInto`, `SignalError`, etc.). They run natively in Go for unit tests and live-DB pure-Go mode, and transpile directly to native MySQL / PostgreSQL functions.

Built-in SQL type aliases:
- `gormproc.JSON` (`= string`) → `JSON` (MySQL) / `TEXT` (PostgreSQL)
- `gormproc.Decimal` (`= float64`) → `DECIMAL(65,18)` (MySQL) / `NUMERIC(65,18)` (PostgreSQL)

### 4. External Sub-Procedures (`//gorm:proc`) & Custom Database UDFs (`//gorm:func`)

- Embed `gormproc.BaseService` on an injected service and annotate methods with `//gorm:proc <schema.ProcName>` to emit `CALL <schema.ProcName>(...)` (with pointer args mapped to `OUT`/`INOUT` parameters).
- Annotate standalone Go stub functions or methods with `//gorm:func <schema.FuncName>` to map custom database UDFs without modifying the `gormproc` library itself.

```go
//gorm:func myschema.CalculateFee
func CalculateFee(amount gormproc.Decimal, tier int64) gormproc.Decimal {
	return amount * 0.05 // Go fallback for pure-Go testing
}
```

### 5. Explicit `SelectInto`

For complex raw SQL queries fetching into local variables, `gormproc.SelectInto` compiles directly to `SELECT ... INTO`:

```go
var balance float64
var accountID int64
gormproc.SelectInto(tx, "SELECT balance, id FROM accounts WHERE user_id = ? FOR UPDATE", userID, &balance, &accountID)
```

---

## Supported Go Subset & Compile-Time Validation

The static analyzer enforces strict transpilability across the entire transitive call graph:

- **Allowed:**
  - Primitive types (`int*`, `uint*`, `float*`, `string`, `bool`), `time.Time`, `gorm.DeletedAt`, `gormproc.JSON`, `gormproc.Decimal`, and model/result structs.
  - Control flow: `if` / `else if` / `else`, `for` loops (`continue`, `break`), `switch` / `case`, compound assignments (`+=`, `-=`, `*=`, `/=`), and `++` / `--`.
  - GORM query builders (including slice/map literals passed as GORM conditions/selections and `defer rows.Close()` on `*sql.Rows`).
  - Recursive inlining of helper functions, unmarked struct methods, and statically bound interfaces.
  - `gormproc.*` polyfills, `//gorm:func` UDF stubs, and `gormproc.BaseService` / `//gorm:proc` calls.
- **Forbidden (Rejected at Compile Time with Call-Chain Diagnostics):**
  - Disk/file I/O (`os`, `io`, `bufio`, `path/filepath`), network I/O (`net`, `net/http`), `reflect`, `unsafe`, `syscall`, `os/exec`.
  - Factory patterns (returning non-`error` interfaces, returning closures, ambiguous multi-implementation interfaces, recursive call cycles).
  - Goroutines (`go`), channels (`<-`), `select`, arbitrary `defer` statements, and non-GORM slices/maps/`make`.

---

## License

MIT — see [LICENSE](LICENSE).
