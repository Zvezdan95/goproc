# GORM Read & Query Guide

[← Back to README](../README.md)

`gormproc` compiles both the **Traditional `*gorm.DB` API** and the **GORM v1.31+ Generics `gorm.G[T](db)` API** into native MySQL 8.0 and PostgreSQL 16 SQL. All examples below are grounded in [`example/procedures/gorm_query_docs.go`](../example/procedures/gorm_query_docs.go) and its compiled output in [`example/gen/`](../example/gen).

---

## Models & Table Resolution

`gormproc` reads struct fields, `gorm:"column:..."` / `gorm:"primaryKey"` tags, `gorm.DeletedAt`, association tags (`foreignKey`, `references`), and `TableName() string` methods directly from the Go type graph:

```go
type QueryCompany struct {
	ID    uint   `gorm:"column:id;primaryKey"`
	Name  string `gorm:"column:name"`
	Alive bool   `gorm:"column:alive"`
}
func (QueryCompany) TableName() string { return "companies" }

type QueryUser struct {
	ID        uint           `gorm:"column:id;primaryKey"`
	Name      string         `gorm:"column:name"`
	Age       uint8          `gorm:"column:age"`
	Role      string         `gorm:"column:role"`
	CompanyID uint           `gorm:"column:company_id"`
	Company   QueryCompany   `gorm:"foreignKey:CompanyID;references:ID"`
	UpdatedAt time.Time      `gorm:"column:updated_at"`
	DeletedAt gorm.DeletedAt `gorm:"column:deleted_at"`
}
func (QueryUser) TableName() string { return "users" }
```

- When a model defines `gorm.DeletedAt`, read queries automatically append `deleted_at IS NULL` unless `.Unscoped()` is used.
- When a model has no `primaryKey` / `ID` field (e.g., `type QueryLanguage struct { Code string; Name string }`), `First` and `Last` fall back to ordering by the **first field** (`ORDER BY code ASC LIMIT 1` / `ORDER BY code DESC LIMIT 1`), matching GORM.

---

## Automatic `SELECT ... INTO` vs Result-Set Returns

`gormproc` distinguishes between **local queries** (reading into local Go variables inside the procedure) and **returned result sets** (returning a struct or `[]T` to the caller):

- **Local struct or scalar destination** (`var user QueryUser; db.First(&user)`, `u, err := gorm.G[QueryUser](db).First(ctx)`, `.Count(&cnt)`, `db.Row().Scan(...)`):
  - Struct fields are automatically flattened into local SQL variables named `v_<var>_<Field>` (e.g. `v_user_ID`, `v_user_Name`, `v_user_Age`).
  - Compiles to `SELECT ... INTO v_<var>_<Field>, ...`.
  - **Zero-row value preservation**: If 0 rows match, prior variable values are preserved on both dialects—MySQL uses `DECLARE CONTINUE HANDLER FOR NOT FOUND BEGIN END;`, and PostgreSQL wraps the `SELECT ... INTO` in a sub-block that saves `_prev_*` and restores them `IF NOT FOUND`.
- **Returned struct or slice** (`var users []QueryUser; db.Find(&users); return users, nil`):
  - Emits a direct `SELECT ...` in MySQL and `RETURN QUERY SELECT ...` in PostgreSQL (or `jsonb_agg` in multi-return Mode B).

---

## Retrieving a Single Object (`First`, `Take`, `Last`)

### Traditional `*gorm.DB` vs Generics `gorm.G[T]`

```go
// Generics API
u1, err := gorm.G[QueryUser](s.db).First(ctx) // ORDER BY id ASC LIMIT 1
u2, err := gorm.G[QueryUser](s.db).Take(ctx)  // LIMIT 1 (no ORDER BY)
u3, err := gorm.G[QueryUser](s.db).Last(ctx)  // ORDER BY id DESC LIMIT 1

// Traditional API
var user QueryUser
result := s.db.First(&user)
if errors.Is(result.Error, gorm.ErrRecordNotFound) {
	return nil
}
_ = result.RowsAffected

_ = s.db.Take(&user).Error
_ = s.db.Last(&user).Error
```

**Generated MySQL** (excerpt from [`querysingleobject_29fd62d7.mysql.sql`](../example/gen/querysingleobject_29fd62d7.mysql.sql)):

```sql
SELECT id, name, age, role, company_id, updated_at, deleted_at
  INTO v_u1_ID, v_u1_Name, v_u1_Age, v_u1_Role, v_u1_CompanyID, v_u1_UpdatedAt, v_u1_DeletedAt
  FROM users WHERE deleted_at IS NULL ORDER BY id ASC LIMIT 1;

SELECT id, name, age, role, company_id, updated_at, deleted_at
  INTO v_user_ID, v_user_Name, v_user_Age, v_user_Role, v_user_CompanyID, v_user_UpdatedAt, v_user_DeletedAt
  FROM users WHERE deleted_at IS NULL ORDER BY id ASC LIMIT 1;
SET v_result_RowsAffected = FOUND_ROWS();
IF v_result_RowsAffected = 0 THEN
	LEAVE proc;
END IF;
```

**Generated PostgreSQL** (excerpt from [`querysingleobject_29fd62d7.postgres.sql`](../example/gen/querysingleobject_29fd62d7.postgres.sql)):

```sql
DECLARE
	_prev_0 v_user_ID%TYPE := v_user_ID;
	...
BEGIN
	SELECT id, name, age, role, company_id, updated_at, deleted_at
	  INTO v_user_ID, v_user_Name, v_user_Age, v_user_Role, v_user_CompanyID, v_user_UpdatedAt, v_user_DeletedAt
	  FROM users WHERE deleted_at IS NULL ORDER BY id ASC LIMIT 1;
	GET DIAGNOSTICS v_result_RowsAffected = ROW_COUNT;
	IF NOT FOUND THEN
		v_user_ID := _prev_0;
		...
	END IF;
END;
IF v_result_RowsAffected = 0 THEN
	RETURN;
END IF;
```

### Ordering with Explicit `.Order(...)` + `First` vs `Take`

When an explicit `.Order(...)` is present, `First` appends primary-key (or first-field) ordering, while `Take` preserves only your explicit `ORDER BY`:

```go
s.db.Table("languages l").
	Joins("JOIN user_languages ul ON ul.language_code = l.code").
	Order("l.name DESC").
	First(&joinFirst)
// -> ... ORDER BY l.name DESC, l.code ASC LIMIT 1

s.db.Table("languages l").
	Joins("JOIN user_languages ul ON ul.language_code = l.code").
	Order("l.name DESC").
	Take(&joinTake)
// -> ... ORDER BY l.name DESC LIMIT 1
```

> **Map destinations (`map[string]interface{}{}`)**: Scanning into a local map (`s.db.Model(&QueryUser{}).First(&mapResult)`) compiles to an executable query (`SELECT ...` in MySQL, `PERFORM ...` in PostgreSQL), but SQL procedures do not have dynamic map variables—use a typed struct or scalar variables whenever you need to read column values inside the procedure.

---

## Primary Keys, Pre-Populated PKs, and `Unscoped()`

```go
// Generics API
u1, err := gorm.G[QueryUser](s.db).Where("id = ?", 10).First(ctx)
u3, err := gorm.G[QueryUUIDUser](s.db).Where("id = ?", uuid).First(ctx)
users, err := gorm.G[QueryUser](s.db).Where("id IN ?", []int{1, 2, 3}).Find(ctx)

// Traditional API: numeric, string, UUID, and slice PKs
s.db.First(&user, 10)
s.db.First(&user, "10")
s.db.First(&uuidUser, "id = ?", uuid)

// Pre-populated PK on destination struct or Model(...)
var preUser = QueryUser{ID: 10}
s.db.First(&preUser)                          // WHERE id = 10 AND deleted_at IS NULL ...
s.db.Model(QueryUser{ID: 10}).First(&dest)    // WHERE id = 10 AND deleted_at IS NULL ...

// Bypass gorm.DeletedAt soft-delete filter
s.db.Unscoped().First(&user, 10)              // WHERE id = 10 ORDER BY id ASC LIMIT 1
```

---

## Conditions (`Where`, `Or`, `Not`, and Inline Conditions)

`gormproc` supports GORM's full condition vocabulary across both Traditional and Generics APIs:

| Pattern | Go Example | Compiled SQL Predicate |
| :--- | :--- | :--- |
| String & placeholders | `Where("name = ? AND age >= ?", "jinzhu", 22)` | `name = 'jinzhu' AND age >= 22` |
| `BETWEEN` | `Where("updated_at BETWEEN ? AND ?", lastWeek, today)` | `updated_at BETWEEN p_lastWeek AND p_today` |
| `IN ?` slice expansion | `Where("name IN ?", []string{"a", "b"})` | `name IN ('a', 'b')` |
| Struct (skips zero values) | `Where(&QueryUser{Name: "jinzhu", Age: 0})` | `name = 'jinzhu'` |
| Struct + explicit fields | `Where(&QueryUser{Name: "jinzhu"}, "name", "Age")` | `name = 'jinzhu' AND age = 0` |
| Map (keeps zero values) | `Where(map[string]any{"name": "jinzhu", "age": 0})` | `name = 'jinzhu' AND age = 0` |
| PK slice | `Where([]int64{20, 21, 22})` | `id IN (20, 21, 22)` |
| Inline conditions | `Find(&users, "age > ?", 20)` / `Find(&users, QueryUser{Age: 20})` | `age > 20` / `age = 20` |
| `Not` (string/map/struct/slice) | `Not([]int64{1, 2, 3})` / `Not(map[string]any{"name": []string{"a", "b"}})` | `id NOT IN (1, 2, 3)` / `name NOT IN ('a', 'b')` |
| `Or` chaining | `Where("role = ?", "admin").Or("role = ?", "super_admin")` | `role = 'admin' OR role = 'super_admin'` |

---

## `Select`, `Distinct`, `Pluck`, `Count`, `Order`, `Limit`, `Offset`

```go
// Select: varargs, []string, or SQL expressions
s.db.Select("name", "age").Find(&users)
s.db.Select([]string{"name", "age"}).Find(&users)
s.db.Table("users").Select("COALESCE(age, ?)", 42).Find(&users)

// Order: string, chained Order, and clause.OrderBy with clause.Expr
s.db.Order("age desc").Order("name").Find(&users)
s.db.Clauses(clause.OrderBy{
	Expression: clause.Expr{SQL: "FIELD(id,?)", Vars: []interface{}{[]int{1, 2, 3}}, WithoutParentheses: true},
}).Find(&users)

// Limit & Offset including -1 cancel/reset in chained queries
s.db.Limit(10).Find(&users1).Limit(-1).Find(&users2)
s.db.Offset(3).Find(&users)
s.db.Limit(10).Offset(5).Find(&users)
s.db.Offset(10).Find(&users1).Offset(-1).Find(&users2)

// Distinct with Find, Pluck, and Count
s.db.Distinct("name", "age").Order("name, age desc").Find(&users)
s.db.Model(&QueryUser{}).Distinct("name").Pluck("name", &names)
s.db.Model(&QueryUser{}).Distinct("name").Count(&distinctNameCnt)
s.db.Model(&QueryUser{}).Distinct("name", "age").Count(&distinctPairCnt)
```

Dialect-specific details handled automatically (from [`queryselectorderlimitdistinct_412d8675.mysql.sql`](../example/gen/queryselectorderlimitdistinct_412d8675.mysql.sql) and [`.postgres.sql`](../example/gen/queryselectorderlimitdistinct_412d8675.postgres.sql)):

- **`Offset` without `Limit`**: MySQL requires a `LIMIT` when `OFFSET` is present, so `gormproc` emits `LIMIT 18446744073709551615 OFFSET 3` on MySQL and `OFFSET 3` on PostgreSQL.
- **Multi-column `Distinct(...).Count(...)`**: Emits `COUNT(DISTINCT name, age)` on MySQL and `COUNT(DISTINCT (name, age))` on PostgreSQL.

---

## `Group`, `Having`, and Row-Level Locking (`clause.Locking`)

```go
var summaries []QueryOrderSummary
s.db.Model(&QueryUser{}).
	Select("name, sum(age) as total").
	Group("name").
	Having("name = ?", "group").
	Find(&summaries)
```

Row-level locking via `clause.Locking{Strength, Table, Options}` is supported on both dialects:

```go
s.db.Clauses(clause.Locking{
	Strength: "UPDATE",
	Options:  "SKIP LOCKED",
}).Where("id = ?", accountID).First(&acct)
// -> SELECT ... FROM accounts WHERE id = p_accountID ORDER BY id ASC LIMIT 1 FOR UPDATE SKIP LOCKED
```

Supported `clause.Locking` fields: `Strength` (e.g., `"UPDATE"`, `"SHARE"`), `Table` (`clause.Table{Name: ...}`), and `Options` (e.g., `"NOWAIT"`, `"SKIP LOCKED"`).

---

## Joins (Traditional & Generics)

All four GORM join styles are supported:

### 1. Generics Joins (`clause.Has`, `clause.LeftJoin.Association`, `AssociationFrom`)

```go
// INNER JOIN via clause.Has
users, err := gorm.G[QueryUser](s.db).Joins(clause.Has("Company"), nil).Find(ctx)

// LEFT JOIN with callback filter
joinedUser, err := gorm.G[QueryUser](s.db).
	Joins(clause.LeftJoin.Association("Company"), func(db gorm.JoinBuilder, joinTable clause.Table, curTable clause.Table) error {
		db.Where(map[string]any{"name": company.Name})
		return nil
	}).
	Where(map[string]any{"name": u.Name}).
	First(ctx)

// LEFT JOIN against a derived-table subquery with .As("t")
_, err = gorm.G[QueryUser](s.db).
	Joins(clause.LeftJoin.AssociationFrom("Company", gorm.G[QueryCompany](s.db).Select("Name")).As("t"), func(db gorm.JoinBuilder, joinTable clause.Table, curTable clause.Table) error {
		db.Where("?.name = ?", joinTable, u.Company.Name)
		return nil
	}).
	Find(ctx)
```

### 2. Traditional Raw & Parameterized Joins

```go
s.db.Table("users").
	Select("users.name, emails.email").
	Joins("left join emails on emails.user_id = users.id").
	Joins("left join credit_cards on credit_cards.user_id = users.id AND credit_cards.number = ?", "411111111111").
	Scan(&scanRes)
```

### 3. Association Preloading (`Joins` & `InnerJoins`)

```go
s.db.Joins("Company").Find(&users)                                       // LEFT JOIN companies AS Company ...
s.db.InnerJoins("Company").Find(&users)                                  // INNER JOIN companies AS Company ...
s.db.Joins("Company", s.db.Where(&QueryCompany{Alive: true})).Find(&users) // LEFT JOIN ... AND Company.alive = ...
```

### 4. Derived-Table Subquery Joins

```go
query := s.db.Table("orders").
	Select("MAX(orders.finished_at) as latest").
	Joins("left join users u on orders.user_id = u.id").
	Where("u.age > ?", 18).
	Group("orders.user_id")

s.db.Model(&QueryOrder{}).
	Joins("join (?) q on orders.finished_at = q.latest", query).
	Scan(&orderResults)
```

> **Tip for PostgreSQL compatibility:** Avoid using SQL reserved words like `user` as unquoted table aliases (use `u` instead, as shown above).

---

## SQL Cursor Loops (`Rows()` + `defer rows.Close()`)

When you need to iterate row-by-row inside a stored procedure, use GORM's `.Rows()` with `defer rows.Close()` and `for rows.Next()`:

```go
var grandTotal float64
rows, err := s.db.Table("orders").
	Select("date(created_at) as date, sum(amount) as total").
	Group("date(created_at)").
	Having("sum(amount) > ?", 100).
	Rows()
if err != nil {
	return 0, err
}
defer rows.Close()

var dt string
var total float64
for rows.Next() {
	if err := rows.Scan(&dt, &total); err != nil {
		return 0, err
	}
	grandTotal = grandTotal + total
}
```

**Generated MySQL** ([`querygroupbyhavingandrows_24a49bc7.mysql.sql`](../example/gen/querygroupbyhavingandrows_24a49bc7.mysql.sql)):

```sql
DECLARE v_done_rows BOOLEAN DEFAULT FALSE;
DECLARE cur_rows CURSOR FOR SELECT date(created_at) as date, sum(amount) as total FROM orders GROUP BY date(created_at) HAVING sum(amount) > 100;
DECLARE CONTINUE HANDLER FOR NOT FOUND SET v_done_rows = TRUE;
...
OPEN cur_rows;
cur_rows_loop: LOOP
	SET v_done_rows = FALSE;
	FETCH cur_rows INTO v_dt, v_total;
	IF v_done_rows THEN
		LEAVE cur_rows_loop;
	END IF;
	SET v_grandTotal = v_grandTotal + v_total;
END LOOP cur_rows_loop;
CLOSE cur_rows;
```

**Generated PostgreSQL** ([`querygroupbyhavingandrows_24a49bc7.postgres.sql`](../example/gen/querygroupbyhavingandrows_24a49bc7.postgres.sql)):

```sql
FOR v_rec_rows IN SELECT date(created_at) as date, sum(amount) as total FROM orders GROUP BY date(created_at) HAVING sum(amount) > 100 LOOP
	v_dt := v_rec_rows.date;
	v_total := v_rec_rows.total;
	v_grandTotal := v_grandTotal + v_total;
END LOOP;
```

---

## `Raw().Scan(...)`, `Row().Scan(...)`, and `gormproc.SelectInto`

For hand-crafted SQL queries inside procedures, you have three options:

1. **`tx.Raw(sql, args...).Scan(&dest)`** — Scans into a local struct/scalar (compiled to `SELECT ... INTO`) or into a returned struct/slice.
2. **`tx.Table(...).Select(...).Row().Scan(&a, &b)`** — Scans a single row into scalar variables.
3. **`gormproc.SelectInto(tx, query, inArgs..., &out1, &out2)`** — A Go polyfill and transpiler helper specifically for `SELECT ... INTO`:
   - Pass all `?` bind arguments first, followed by pointers to destination variables.
   - If 0 rows are returned, `SelectInto` returns `nil` and leaves destination variables unchanged in Go, MySQL, and PostgreSQL alike.

```go
var roundID int64
var amount float64
if err := gormproc.SelectInto(
	tx,
	"SELECT id, amount FROM rounds WHERE id = ?",
	inputRoundID,
	&roundID, &amount,
); err != nil {
	return err
}
```

---

## Next Steps

- [GORM Write & Upsert Guide](writes.md) — `Create`, `OnConflict`, `Save`, `Update`, and `Delete`
- [Multi-Return, INOUT & External Calls](multi-return-and-inout.md) — Returning multiple values and mutating pointer parameters
