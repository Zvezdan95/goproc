# CLI Reference & Migrations

[← Back to README](../README.md)

This guide covers every flag of the `gormproc` CLI, schema-qualified procedure naming, content hashing, `gormproc.AutoMigrate`, `gorm_procedure_registry`, `gormproc.PruneProcedures` / `PruneProceduresWithOptions`, and SQLite in-memory testing behavior.

---

## 1. CLI Reference (`cmd/gormproc`)

```bash
gormproc [flags]
```

### Flags

| Flag | Default | Description |
| :--- | :--- | :--- |
| `-dir` | `.` | Directory containing Go files with `//gorm:procedure` functions to parse |
| `-out` | `gen/procedures.go` | Output file path for the generated Go client wrapper (SQL files are written to the same directory) |
| `-out-pkg` | *(dir name)* | Go package name emitted in `-out`; derived from `filepath.Base(filepath.Dir(-out))` if omitted (falls back to `gen`) |
| `-pkg` | *(auto-detected)* | Import path of the procedures package; auto-detected from the parsed Go package if omitted |
| `-schema` | `""` | Optional default SQL schema applied to procedures that do not declare an explicit schema in `//gorm:procedure` (must match `[a-zA-Z_][a-zA-Z0-9_]*`) |
| `-dialect` | `both` | Target SQL dialect(s) to generate and embed: `both`, `mysql`, or `postgres` |
| `-clean` | `true` | Remove stale `*.mysql.sql` and `*.postgres.sql` files in the output directory that were not produced in the current run |
| `-version` | `false` | Print `gormproc <version>` and exit |

### Common `//go:generate` Recipes

```go
// Dual-dialect (MySQL + PostgreSQL, default)
//go:generate gormproc -dir ./procedures -out ./gen/procedures.go

// PostgreSQL-only in a custom schema and package name
//go:generate gormproc -dir ./procedures -out ./internal/dbprocs/client.go -out-pkg dbprocs -dialect postgres -schema billing

// MySQL-only without deleting other .sql files in the output directory
//go:generate gormproc -dir ./procedures -out ./gen/procedures.go -dialect mysql -clean=false
```

---

## 2. Schema Qualification & Procedure Naming

You can control the SQL schema and base procedure name with the `//gorm:procedure` annotation or the `-schema` CLI flag. Both schema and procedure identifiers must match `[a-zA-Z_][a-zA-Z0-9_]*`.

| Annotation (on Go func `SyncCompanyQuotaInOut`) | `-schema` Flag | SQL Full Name (`ProcedureMeta.FullName`) | Embedded SQL File Stem | Generated Go Interface Method |
| :--- | :--- | :--- | :--- | :--- |
| `//gorm:procedure` | `""` | `synccompanyquotainout_<hash>` | `synccompanyquotainout_<hash>.{mysql,postgres}.sql` | `SyncCompanyQuotaInOut(...)` |
| `//gorm:procedure` | `billing` | `billing.synccompanyquotainout_<hash>` | `billing_synccompanyquotainout_<hash>.{mysql,postgres}.sql` | `SyncCompanyQuotaInOut(...)` |
| `//gorm:procedure billing.` | *(any)* | `billing.synccompanyquotainout_<hash>` | `billing_synccompanyquotainout_<hash>.{mysql,postgres}.sql` | `SyncCompanyQuotaInOut(...)` |
| `//gorm:procedure billing.SyncCompanyQuota` | *(any)* | `billing.synccompanyquota_<hash>` | `billing_synccompanyquota_<hash>.{mysql,postgres}.sql` | `SyncCompanyQuotaInOut(...)` |
| `//gorm:procedure SyncCompanyQuota` | `""` | `synccompanyquota_<hash>` | `synccompanyquota_<hash>.{mysql,postgres}.sql` | `SyncCompanyQuotaInOut(...)` |

Notice that renaming the SQL procedure via `//gorm:procedure billing.SyncCompanyQuota` does **not** rename the Go method on the generated `Procedures` interface (`SyncCompanyQuotaInOut`).

### Content Hashing

`gormproc` computes a deterministic 8-character lowercase hex hash (`SHA-256` prefix) from the Go procedure name and its transpiled SQL bodies (`generator.GenerateHash`). Any change to a procedure's transpiled SQL produces a new hash and a new versioned procedure name (`<base>_<newhash>`).

---

## 3. `gormproc.AutoMigrate` & `gorm_procedure_registry`

```go
func AutoMigrate(db *gorm.DB, procs ...ProcedureMeta) error
```

Each entry in `gen.RegisteredProcedures` is a `gormproc.ProcedureMeta`:

```go
type ProcedureMeta struct {
	Schema      string
	BaseName    string
	Hash        string
	FullName    string
	PostgresSQL string
	MySQLSQL    string
}
```

### What `AutoMigrate` Does

1. Validates `db` and `db.Dialector`, then creates `gorm_procedure_registry` if it does not already exist:

   ```sql
   -- MySQL / SQLite
   CREATE TABLE IF NOT EXISTS gorm_procedure_registry (
       base_name VARCHAR(191) NOT NULL,
       hash VARCHAR(8) NOT NULL,
       full_name VARCHAR(191) NOT NULL PRIMARY KEY,
       dialect VARCHAR(32) NOT NULL,
       created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
   );

   -- PostgreSQL (uses TIMESTAMP WITH TIME ZONE)
   CREATE TABLE IF NOT EXISTS gorm_procedure_registry (
       base_name VARCHAR(191) NOT NULL,
       hash VARCHAR(8) NOT NULL,
       full_name VARCHAR(191) NOT NULL PRIMARY KEY,
       dialect VARCHAR(32) NOT NULL,
       created_at TIMESTAMP WITH TIME ZONE DEFAULT CURRENT_TIMESTAMP
   );
   ```

2. For each `ProcedureMeta`:
   - Validates `proc.FullName` as a safe SQL identifier (`name` or `schema.name`).
   - Checks whether `full_name` is already recorded in `gorm_procedure_registry`; if present, skips it idempotently.
   - Otherwise deploys the procedure for the active dialect and inserts the registry row:
     - **MySQL**: Executes `DROP PROCEDURE IF EXISTS <full_name>` followed by `CREATE PROCEDURE ...` outside an explicit transaction (because MySQL DDL implicitly commits), then inserts the registry row.
     - **PostgreSQL**: Inside a GORM transaction, executes `DROP FUNCTION IF EXISTS <full_name> CASCADE` (when the SQL contains `CREATE OR REPLACE FUNCTION`) or `DROP PROCEDURE IF EXISTS <full_name> CASCADE`, creates the routine, and inserts the registry row atomically.
     - **SQLite**: Records the entry in `gorm_procedure_registry` without executing stored-procedure DDL, allowing in-memory SQLite tests that call `AutoMigrate` to run cleanly.

---

## 4. Pruning Superseded Versions (`PruneProcedures`)

Because `AutoMigrate` deploys new content-hashed versions side-by-side without removing old ones, rolling deployments remain safe while old pods finish in-flight requests. Once rollout completes, drop old versions with `PruneProcedures` or `PruneProceduresWithOptions`:

```go
func PruneProcedures(db *gorm.DB, activeProcs ...ProcedureMeta) error

func PruneProceduresWithOptions(
	db *gorm.DB,
	opts PruneOptions,
	activeProcs ...ProcedureMeta,
) ([]string, error)
```

### `PruneOptions`

```go
type PruneOptions struct {
	// KeepVersions retains up to N most recent superseded versions per base_name (default 0 = keep only active).
	KeepVersions int
	// OlderThan only prunes superseded versions whose created_at in gorm_procedure_registry
	// is older than this duration (default 0 = any age).
	OlderThan time.Duration
	// IncludeRemovedProcedures also prunes procedures in gorm_procedure_registry whose
	// base_name is no longer present in activeProcs (default false).
	IncludeRemovedProcedures bool
	// DryRun computes and returns the full_names that would be pruned without dropping them
	// or deleting registry rows.
	DryRun bool
}
```

### Example

```go
// Preview what would be pruned first
wouldPrune, err := gormproc.PruneProceduresWithOptions(db, gormproc.PruneOptions{
	KeepVersions: 2,
	OlderThan:    24 * time.Hour,
	DryRun:       true,
}, gen.RegisteredProcedures...)
if err != nil {
	return err
}
log.Printf("Candidates for pruning: %v", wouldPrune)

// Execute cleanup
pruned, err := gormproc.PruneProceduresWithOptions(db, gormproc.PruneOptions{
	KeepVersions:             2,
	OlderThan:                24 * time.Hour,
	IncludeRemovedProcedures: false,
}, gen.RegisteredProcedures...)
```

### Dialect Behavior During Pruning

- **MySQL**: Executes `DROP PROCEDURE IF EXISTS <full_name>` and deletes the matching `(full_name, dialect='mysql')` row from `gorm_procedure_registry`.
- **PostgreSQL**: Inside a transaction, executes `DROP ROUTINE IF EXISTS <full_name> CASCADE` (covering both `FUNCTION` and `PROCEDURE`) and deletes the matching `(full_name, dialect='postgres')` row.
- **SQLite**: Deletes the matching `(full_name, dialect='sqlite')` row from `gorm_procedure_registry`.
- **Missing registry table**: If `gorm_procedure_registry` has not been created yet, `PruneProceduresWithOptions` returns `(nil, nil)` without error.

---

## Next Steps

- [Architecture, Inlining & Compile-Time Limits](architecture-and-limits.md) — Learn how helper/interface inlining works and exactly what is allowed or rejected at compile time
