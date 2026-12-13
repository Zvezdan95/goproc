# Multi-Return, INOUT Parameters & External Calls

[← Back to README](../README.md)

This guide covers procedures that return multiple values, procedures that mutate top-level pointer parameters (`OUT` / `INOUT`), and invoking existing database stored procedures (`//gorm:proc`) or custom UDFs (`//gorm:func`).

---

## 1. Multi-Return Procedures (`(A, B, ..., error)`)

`gormproc` supports procedures returning two or more non-error values—any combination of scalars, structs, and slices—in **a single database round-trip** on both dialects using a **Hybrid Model**.

### How the Hybrid Model Works

| Signature Shape | PostgreSQL Strategy | MySQL Strategy | Go Runtime Scanner |
| :--- | :--- | :--- | :--- |
| **Mode A**: Only scalars and/or single structs (no `[]T` slice) | Single flattened row via `RETURNS TABLE(_r0_..., _r1_...)` — **native binary wire types, zero JSON** | Ordered `SELECT` statements in exact Go return-slot order `0..N-1` | PG: `gormproc.ScanMultiRow`<br>MySQL: `gormproc.ScanRows` + `rows.NextResultSet()` |
| **Mode B**: Contains at least one slice (`[]T`) | Single-RTT `RETURNS JSONB` (`jsonb_build_object('r0', ..., 'r1', ...)`) with in-DB `COALESCE(jsonb_agg(...), '[]'::jsonb)` | Ordered `SELECT` statements in exact Go return-slot order `0..N-1` (streaming directly or materializing via temp tables if executed out of order) | PG: `gormproc.ScanMultiJSON`<br>MySQL: `gormproc.ScanRows` + `rows.NextResultSet()` |

### Mode A Example: `(SummaryA, SummaryB, error)`

From [`example/procedures/gorm_write_and_roadmap.go`](../example/procedures/gorm_write_and_roadmap.go):

```go
type SummaryA struct {
	ActiveUsers int64  `gorm:"column:active_users"`
	TopRole     string `gorm:"column:top_role"`
}

type SummaryB struct {
	OrderCount   int64   `gorm:"column:order_count"`
	TotalRevenue float64 `gorm:"column:total_revenue"`
}

//gorm:procedure
func (s *QueryDocsService) GetDashboardSummaries(ctx context.Context, companyID uint) (SummaryA, SummaryB, error) {
	var sumA SummaryA
	if err := s.db.Model(&QueryUser{}).
		Select("COUNT(*) AS active_users, COALESCE(MAX(role), '') AS top_role").
		Where("company_id = ?", companyID).
		Scan(&sumA).Error; err != nil {
		return SummaryA{}, SummaryB{}, err
	}

	var sumB SummaryB
	if err := s.db.Model(&QueryOrder{}).
		Select("COUNT(*) AS order_count, COALESCE(SUM(amount), 0) AS total_revenue").
		Scan(&sumB).Error; err != nil {
		return SummaryA{}, SummaryB{}, err
	}

	return sumA, sumB, nil
}
```

**Generated PostgreSQL (Mode A — native `RETURNS TABLE`):**

```sql
CREATE OR REPLACE FUNCTION
getdashboardsummaries_cc5a964f(p_companyID BIGINT)
RETURNS TABLE(_r0_active_users BIGINT, _r0_top_role TEXT, _r1_order_count BIGINT, _r1_total_revenue NUMERIC)
LANGUAGE plpgsql AS $$
...
	RETURN QUERY SELECT
		(v_sumA_ActiveUsers)::BIGINT AS _r0_active_users,
		(v_sumA_TopRole)::TEXT AS _r0_top_role,
		(v_sumB_OrderCount)::BIGINT AS _r1_order_count,
		(v_sumB_TotalRevenue)::NUMERIC AS _r1_total_revenue;
END;
$$;
```

**Generated MySQL (2 ordered result sets):**

```sql
CREATE PROCEDURE getdashboardsummaries_cc5a964f(IN p_companyID BIGINT)
BEGIN
	...
	SELECT COUNT(*) AS active_users, COALESCE(MAX(role), '') AS top_role
	  INTO v_sumA_ActiveUsers, v_sumA_TopRole
	  FROM users WHERE company_id = p_companyID AND deleted_at IS NULL;
	SELECT COUNT(*) AS order_count, COALESCE(SUM(amount), 0) AS total_revenue
	  INTO v_sumB_OrderCount, v_sumB_TotalRevenue
	  FROM orders;
	SELECT v_sumA_ActiveUsers AS active_users, v_sumA_TopRole AS top_role;
	SELECT v_sumB_OrderCount AS order_count, v_sumB_TotalRevenue AS total_revenue;
END;
```

### Mode B Example: `([]QueryUser, []QueryOrder, error)`

```go
//gorm:procedure
func (s *QueryDocsService) ListCompanyUsersAndOrders(ctx context.Context, companyID uint, minAmount float64) ([]QueryUser, []QueryOrder, error) {
	var users []QueryUser
	if err := s.db.Where("company_id = ?", companyID).Order("id ASC").Find(&users).Error; err != nil {
		return nil, nil, err
	}

	orders, err := gorm.G[QueryOrder](s.db).Where("amount >= ?", minAmount).Order("id ASC").Find(ctx)
	if err != nil {
		return nil, nil, err
	}

	return users, orders, nil
}
```

**Generated PostgreSQL (Mode B — 1-RTT `RETURNS JSONB`):**

```sql
CREATE OR REPLACE FUNCTION
listcompanyusersandorders_d1349ede(p_companyID BIGINT, p_minAmount NUMERIC)
RETURNS JSONB
LANGUAGE plpgsql AS $$
#variable_conflict use_variable
DECLARE
	v__slice_users JSONB := '[]'::jsonb;
	v__slice_orders JSONB := '[]'::jsonb;
BEGIN
	SELECT COALESCE(jsonb_agg(to_jsonb(_gp_q)), '[]'::jsonb) INTO v__slice_users
	  FROM (SELECT id, name, age, role, company_id, updated_at, deleted_at
	        FROM users WHERE company_id = p_companyID AND deleted_at IS NULL ORDER BY id ASC) AS _gp_q;
	SELECT COALESCE(jsonb_agg(to_jsonb(_gp_q)), '[]'::jsonb) INTO v__slice_orders
	  FROM (SELECT id, user_id, amount, finished_at, created_at
	        FROM orders WHERE amount >= p_minAmount ORDER BY id ASC) AS _gp_q;
	RETURN jsonb_build_object('r0', v__slice_users, 'r1', v__slice_orders);
END;
$$;
```

**Generated MySQL (2 ordered result sets):**

```sql
CREATE PROCEDURE listcompanyusersandorders_d1349ede(IN p_companyID BIGINT, IN p_minAmount DOUBLE)
BEGIN
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	  FROM users WHERE company_id = p_companyID AND deleted_at IS NULL ORDER BY id ASC;
	SELECT id, user_id, amount, finished_at, created_at
	  FROM orders WHERE amount >= p_minAmount ORDER BY id ASC;
END;
```

---

## 2. Top-Level `OUT` / `INOUT` Pointer Parameters

`gormproc` automatically classifies every pointer parameter (`*T`) on a `//gorm:procedure` function via static mutation analysis (`parser.ClassifyPointerParam`):

### Classification Rules

1. **Naming prefix overrides**:
   - Parameters named `o_*` or `out_*` → **`OUT`**
   - Parameters named `io_*` or `inout_*` → **`INOUT`**
2. **Automatic mutation detection** (for any other `*T` parameter name):
   - Mutated via dereference assignment (`*total = ...`, `*total += bonus`) or increment/decrement (`*count++`, `*count--`) → **`INOUT`**
   - Passed as a scan destination to `.Count(ptr)`, `.Pluck(col, ptr)`, `.Scan(ptr)`, or `gormproc.SelectInto(..., ptr)` → **`INOUT`**
   - Forwarded to an inlined helper that mutates it, or passed to an external `//gorm:proc` sub-procedure → **`INOUT`**
3. **Read-only pointer parameters**:
   - Any pointer parameter that is only read or nil-checked (e.g., `defaultNote *string` in [`example/procedures/edgecases.go`](../example/procedures/edgecases.go)) stays a backward-compatible **nullable `IN` parameter**.

### Example

From [`example/procedures/gorm_write_and_roadmap.go`](../example/procedures/gorm_write_and_roadmap.go):

```go
//gorm:procedure billing.SyncCompanyQuota
func (s *QueryDocsService) SyncCompanyQuotaInOut(
	ctx context.Context,
	companyID uint,
	bonus int64,
	runningTotal *int64,
	activeUsers *int64,
) error {
	*runningTotal += bonus
	return s.db.Model(&QueryUser{}).Where("company_id = ?", companyID).Count(activeUsers).Error
}
```

**Generated MySQL (`billing_synccompanyquota_80943f52.mysql.sql`):**

```sql
CREATE PROCEDURE billing.synccompanyquota_80943f52(
	IN p_companyID BIGINT,
	IN p_bonus BIGINT,
	INOUT p_runningTotal BIGINT,
	INOUT p_activeUsers BIGINT
)
BEGIN
	DECLARE CONTINUE HANDLER FOR NOT FOUND BEGIN END;
	SET p_runningTotal = p_runningTotal + (p_bonus);
	SELECT COUNT(*) INTO p_activeUsers FROM users WHERE company_id = p_companyID AND deleted_at IS NULL;
END;
```

**Generated PostgreSQL (`billing_synccompanyquota_80943f52.postgres.sql`):**

```sql
CREATE OR REPLACE PROCEDURE
billing.synccompanyquota_80943f52(
	p_companyID BIGINT,
	p_bonus BIGINT,
	INOUT p_runningTotal BIGINT,
	INOUT p_activeUsers BIGINT
)
LANGUAGE plpgsql AS $$
#variable_conflict use_variable
BEGIN
	p_runningTotal := p_runningTotal + (p_bonus);
	DECLARE
		_prev_0 p_activeUsers%TYPE := p_activeUsers;
	BEGIN
		SELECT COUNT(*) INTO p_activeUsers FROM users WHERE company_id = p_companyID AND deleted_at IS NULL;
		IF NOT FOUND THEN
			p_activeUsers := _prev_0;
		END IF;
	END;
END;
$$;
```

**Generated Go Wrapper:**

```go
func (p *gormProcedures) SyncCompanyQuotaInOut(
	ctx context.Context,
	companyID uint,
	bonus int64,
	runningTotal *int64,
	activeUsers *int64,
) error {
	err := gormproc.CallInOut(
		p.db.WithContext(ctx),
		"billing.synccompanyquota_80943f52",
		[]any{companyID, bonus, runningTotal, activeUsers},
		[]int{2, 3},
	)
	return err
}
```

### How `gormproc.CallInOut` Executes

- **MySQL**: Pins a single `*sql.Conn` (or reuses the active `*sql.Tx` / `*sql.Conn` inside a GORM transaction) and executes individual statements:
  1. `SET @gp_io_0 = ?`, `SET @gp_io_1 = ?`, ...
  2. `CALL billing.synccompanyquota_80943f52(?, ?, @gp_io_0, @gp_io_1)` (scanning any returned result sets via `ScanRows` + `rows.NextResultSet()`)
  3. `SELECT @gp_io_0, @gp_io_1` to write updated values back into the Go pointers
  - Because each statement runs separately on the pinned connection, **`multiStatements=true` is never required** in your MySQL DSN.
- **PostgreSQL**:
  - **Void procedures** (`error` only): Runs `CALL proc(?, ?, ?, ?)` in **1 round-trip** and scans the returned row directly back into the `OUT`/`INOUT` pointers.
  - **Value-returning procedures with `OUT`/`INOUT` parameters**: Emits a PostgreSQL `FUNCTION ... RETURNS JSONB` carrying return slots (`r0`, `r1`, ...) and updated pointer slots (`io0`, `io1`, ...), executed in **1 round-trip** via `SELECT proc(...)`.

---

## 3. Calling External Sub-Procedures (`//gorm:proc`) & Custom UDFs (`//gorm:func`)

You can invoke pre-existing database procedures and database-defined functions without `gormproc` attempting to inline them, while still providing pure-Go fallback bodies for unit tests.

### External Sub-Procedures (`gormproc.BaseService` + `//gorm:proc`)

Embed `gormproc.BaseService` on a stub service struct and annotate methods with `//gorm:proc <schema.ProcName>` (or `<ProcName>`):

```go
type ExternalProcs struct {
	gormproc.BaseService
}

//gorm:proc appdb.NotifyOrderEvent
func (e *ExternalProcs) NotifyOrderEvent(userID int64, amount float64) error {
	// Pure-Go test stub (never transpiled; calls emit CALL appdb.NotifyOrderEvent(...))
	return nil
}
```

Inside a `//gorm:procedure`, calling `s.ext.NotifyOrderEvent(userID, amount)` emits:

```sql
CALL appdb.NotifyOrderEvent(p_userID, p_amount);
```

### Custom Database UDFs (`//gorm:func`)

Annotate a Go function or method with `//gorm:func <schema.FuncName>` (or `<FuncName>`):

```go
//gorm:func appdb.ParseJsonInt64
func (e *ExternalProcs) ParseJsonInt64(doc gormproc.JSON, path string) int64 {
	// Optional pure-Go fallback implementation for unit tests
	return 0
}
```

Calling `s.ext.ParseJsonInt64(payload, "$.id")`:
- Preserves the exact SQL function name (`appdb.ParseJsonInt64(p_payload, '$.id')`) in both MySQL and PostgreSQL.
- Automatically infers the SQL variable type of the assigned Go variable from the `//gorm:func` Go return type (including `gormproc.JSON`, `gormproc.Decimal`, pointers `*uint64` → nullable `BIGINT`, `bool` → `BOOLEAN`, etc.).

---

## Next Steps

- [Functions, Polyfills & Type Mapping](functions-and-polyfills.md) — Complete reference of all native SQL polyfills and Go-to-SQL type mappings
- [CLI Reference & Migrations](cli-and-migrations.md) — Schema-qualified procedures, `AutoMigrate`, and `PruneProcedures`
