# Architecture, Inlining & Compile-Time Limits

[← Back to README](../README.md)

`gormproc` compiles Go to SQL using a static analysis and AST transpilation pipeline. This guide explains how compilation and recursive inlining work, lists the exact Go subset that is accepted vs rejected at compile time, and notes known dialect caveats.

---

## 1. Compilation Pipeline

When you run `gormproc -dir ./procedures -out ./gen/procedures.go`:

1. **Load & Type-Check (`pkg/parser`)**: Uses `golang.org/x/tools/go/packages` to load the target package and its user-module dependencies with full type information (`go/types`) and ASTs. Indexes all functions, methods, named types, and struct declarations, and discovers every function annotated with `//gorm:procedure`.
2. **Validate & Recursively Inline (`pkg/parser`)**: Walks the entire transitive call graph of each procedure, rejecting untranspilable constructs or packages with full call-chain diagnostics, and recursively inlining unmarked helper functions, struct methods, and statically resolvable interface calls into a single self-contained AST per procedure.
3. **Two-Pass Transpile & Hash (`pkg/transpiler` + `pkg/generator`)**:
   - Pass 1 transpiles each inlined procedure to MySQL and/or PostgreSQL SQL without a hash suffix.
   - Computes the 8-character SHA-256 content hash (`generator.GenerateHash`).
   - Pass 2 emits the final `.mysql.sql` and/or `.postgres.sql` files with the embedded `<base>_<hash>` identifier.
4. **Generate Go Wrapper (`pkg/generator`)**: Emits `gen/procedures.go` with `//go:embed` SQL variables, `RegisteredProcedures`, the `Procedures` interface, `NewProcedures(db)`, and dialect-routing methods.

---

## 2. Recursive Helper, Method & Interface Inlining

You do not have to write monolithic procedure functions. `gormproc` recursively inlines:

- Package-level helper functions (in the same package or imported user-module packages)
- Unmarked methods on helper or service structs
- Methods invoked through a Go **interface** when the concrete implementation is statically resolvable (either via a single implementation in the indexed program or a non-conditional concrete assignment)

During inlining, local variables and parameters are hygienically renamed to avoid collisions, and return values are rewritten into assignments in the caller.

### Example

```go
type TaxCalculator interface {
	ComputeNet(gross float64) float64
}

type flatTaxCalc struct {
	rate float64
}

func (c *flatTaxCalc) ComputeNet(gross float64) float64 {
	if gross <= 0 {
		return 0
	}
	return applyMultiplier(gross, 1.0-c.rate)
}

func applyMultiplier(v float64, m float64) float64 {
	return v * m
}
```

If a `//gorm:procedure` calls `s.taxCalc.ComputeNet(amount)` where `flatTaxCalc` is the single statically resolvable implementation of `TaxCalculator`, `gormproc` inlines both `ComputeNet` and `applyMultiplier` directly into the generated SQL procedure body—no runtime dispatch or external SQL call required.

> **When calls are NOT inlined**: Calls to another `//gorm:procedure`, methods annotated with `//gorm:proc` (or methods on another struct embedding `gormproc.BaseService` without GORM SQL), and functions annotated with `//gorm:func` emit direct SQL `CALL` or UDF expressions instead of being inlined.

---

## 3. Supported Go Subset (Allowed)

The static analyzer in `pkg/parser` allows:

- **Types**:
  - Primitives: `bool`, `int`, `int8`, `int16`, `int32`, `int64`, `uint`, `uint8`/`byte`, `uint16`, `uint32`, `uint64`, `float32`, `float64`, `string`
  - Nullable/INOUT pointer parameters (`*T`)
  - `time.Time`, `gorm.DeletedAt`, `database/sql` nullable scalars (`sql.NullString`, `sql.NullInt64`, `sql.NullInt32`, `sql.NullInt16`, `sql.NullFloat64`, `sql.NullBool`, `sql.NullTime`)
  - `gormproc.JSON`, `gormproc.Decimal`
  - Model and result structs, and slices `[]T` for query results / GORM arguments
- **Procedure Signatures**:
  - Void (`error`), single-value (`(T, error)`), slice (`([]T, error)`), and multi-value (`(A, B, ..., error)`) returns
  - Optional `ctx context.Context` parameter (forwarded to `db.WithContext(ctx)` in Go and omitted from SQL)
  - Read-only nullable pointer `IN` parameters and mutated `OUT` / `INOUT` pointer parameters
- **Control Flow & Expressions**:
  - `if` / `else if` / `else`, `switch` / `case` / `default`
  - Indexed and condition-based `for` loops with `break` and `continue`
  - Assignments (`=`, `:=`), compound assignments (`+=`, `-=`, `*=`, `/=`), `++` / `--`
  - Builtin `len(...)` and scalar type conversions (`int64(x)`, `float64(x)`, `string(x)`, etc.)
- **Allowed Standard & GORM Calls**:
  - `gormproc.*` polyfills and runtime helpers
  - `gorm.G[T]`, `gorm.Expr`, `clause.Has`, `clause.AssignmentColumns`, `clause.Assignments`, `clause.LeftJoin.Association`, `AssociationFrom(...).As(...)`
  - `*gorm.DB` methods: `Transaction`, `WithContext`, `Unscoped`, `Table`, `Model`, `Select`, `Omit` *(writes only)*, `Distinct`, `Where`, `Or`, `Not`, `Joins`, `InnerJoins`, `Group`, `Having`, `Order`, `Limit`, `Offset`, `Clauses`, `First`, `Take`, `Last`, `Find`, `Pluck`, `Count`, `Scan`, `ScanRows`, `Row`, `Rows`, `Raw`, `Exec`, `Create`, `CreateInBatches`, `Save`, `Update`, `Updates`, `UpdateColumn`, `UpdateColumns`, `Delete`
  - `gorm.G[T]` methods: `Table`, `Select`, `Omit` *(writes only)*, `Distinct`, `Where`, `Or`, `Not`, `Joins`, `Group`, `Having`, `Order`, `Limit`, `Offset`, `First`, `Take`, `Last`, `Find`, `Scan`, `Row`, `Rows`, `Count`, `Raw`, `Exec`, `Create`, `CreateInBatches`, `Update`, `Updates`, `Delete`
  - `*sql.Row` methods (`Scan`, `Err`) and `*sql.Rows` methods (`Next`, `Scan`, `Close`, `Err`), plus `defer rows.Close()`
  - `errors.New`, `errors.Is`, `fmt.Sprintf`, `fmt.Errorf`, `context.Background`, `context.TODO`
  - `math.Abs`, `math.Floor`, `math.Ceil`, `math.Round`, `math.Pow`

---

## 4. Compile-Time Rejections (Forbidden)

The validator rejects the following anywhere in a procedure's transitive call graph and prints the full call chain:

| Category | Rejected Constructs / Packages | Reason |
| :--- | :--- | :--- |
| **Disk / File I/O** | `os`, `io`, `io/*`, `bufio`, `path`, `path/*`, `archive/*`, `compress/*` | Cannot access local filesystem from SQL |
| **Network I/O** | `net`, `net/*`, `crypto/tls` | Cannot perform network calls from SQL |
| **System / Runtime** | `os/exec`, `syscall`, `unsafe`, `reflect`, `runtime`, `sync`, `sync/*`, `plugin`, `time.Sleep` | Non-transpilable host/runtime operations |
| **Concurrency** | `go` statements, channel send (`<-`), channel receive (`<-`), `select` statements | SQL procedures are single-threaded |
| **Unsupported Control Flow** | `for ... range` loops (use indexed `for` or `rows.Next()`), arbitrary `defer` (only `defer rows.Close()` on `*sql.Rows` is allowed) | No direct SQL equivalent |
| **Dynamic Allocations & Builtins** | `new(...)`, `make(...)`, `append(...)`, `delete(...)`, `copy(...)`, `close(...)`, `panic(...)`, `recover(...)` | Only `len(...)` and scalar type casts are transpilable |
| **Closures** | Anonymous `func(...) { ... }` literals except when passed directly to `db.Transaction(...)` or Generics `.Joins(..., fn)` | Closures cannot be represented in SQL |
| **Non-GORM Slices / Maps** | Slice/map composite literals not passed as GORM query/write arguments | SQL procedures have no general-purpose Go slice/map runtime |
| **Factory / Strategy Patterns** | Dynamic function/closure variable calls; helpers returning non-`error` interfaces, functions, or service/factory structs; conditional interface reassignment across branches; interface calls with 0 or >1 concrete implementations | Dynamic runtime dispatch cannot be compiled to static SQL |
| **Recursion** | Direct or mutual recursive call cycles (`A -> A`, `A -> B -> A`) | Cannot inline unbounded call cycles |

---

## 5. Known Dialect Caveats & Practical Notes

- **Transactions (`db.Transaction`)**:
  - On **MySQL**, `db.Transaction(func(tx *gorm.DB) error { ... })` emits `DECLARE EXIT HANDLER FOR SQLEXCEPTION BEGIN ROLLBACK AND NO CHAIN; RESIGNAL; END;`, `SET TRANSACTION ISOLATION LEVEL READ COMMITTED;`, `START TRANSACTION;`, and `COMMIT AND NO CHAIN;`.
  - On **PostgreSQL**, procedures returning rows compile to `CREATE OR REPLACE FUNCTION ...` (which execute atomically inside the caller's transaction rather than issuing nested `BEGIN`/`COMMIT` statements).
- **Map query destinations (`map[string]interface{}{}`)**:
  - `db.Model(&User{}).First(&mapResult)` and `db.Table("users").Take(&mapResult)` compile to executable SQL (`SELECT ...` on MySQL, `PERFORM ...` on PostgreSQL), but do not populate local map variables inside SQL. Scan into a typed struct or scalar variables if you need to inspect fields inside the procedure.
- **PostgreSQL reserved words as table aliases**:
  - In raw SQL or `Joins(...)` strings, avoid unquoted PostgreSQL reserved keywords such as `user` as table aliases (use `u` instead).
- **`gormproc.JSONSearch`**:
  - Maps to native `JSON_SEARCH(...)` on MySQL. PostgreSQL does not provide a built-in `JSON_SEARCH` function, so avoid `JSONSearch` in cross-dialect procedures targeting PostgreSQL unless you define a matching custom function.
- **SQLite in tests**:
  - SQLite does not support stored procedures. `gormproc.AutoMigrate` and `gormproc.PruneProceduresWithOptions` safely operate on `gorm_procedure_registry` on SQLite so startup/migration tests pass, while unit tests execute your original Go service methods directly against SQLite via GORM.

---

## See Also

- [Getting Started](getting-started.md) — End-to-end setup and native Go testing
- [Functions, Polyfills & Type Mapping](functions-and-polyfills.md) — Full polyfill and type-mapping reference
