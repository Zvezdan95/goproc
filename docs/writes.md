# GORM Write & Upsert Guide

[← Back to README](../README.md)

`gormproc` compiles both **Traditional `*gorm.DB`** and **Generics `gorm.G[T](db)`** write builders into dialect-accurate MySQL 8.0 and PostgreSQL 16 SQL, preserving GORM's auto-increment PK writeback, automatic timestamps, `clause.OnConflict` upserts, zero-value update semantics, soft-delete behavior, and `RowsAffected` tracking.

All SQL excerpts below come directly from [`example/procedures/gorm_write_and_roadmap.go`](../example/procedures/gorm_write_and_roadmap.go) and its generated SQL files in [`example/gen/`](../example/gen).

---

## `Create` & `CreateInBatches`

### Single-Row Struct `Create` (Auto-PK Writeback & Auto Timestamps)

When an integer primary key is omitted or zero (`0`), `gormproc` omits it from the `INSERT` column list so the database generates the key, then automatically writes the generated ID back into `v_<var>_<PKField>`. Explicit non-zero PKs are included in the `INSERT`.

`CreatedAt` and `UpdatedAt` fields (`time.Time` / `sql.NullTime`) are automatically populated with `NOW(3)` on MySQL and `NOW()` on PostgreSQL unless explicitly set or excluded with `.Omit(...)`.

```go
// Traditional API
user := QueryUser{Name: name, Age: age, Role: "member", CompanyID: 1}
if err := s.db.Create(&user).Error; err != nil {
	return 0, err
}

// Generics API
u := QueryUser{Name: newName, Age: 25, Role: "starter", CompanyID: 1}
if err := gorm.G[QueryUser](s.db).Create(ctx, &u); err != nil {
	return 0, err
}
```

**Generated MySQL:**

```sql
INSERT INTO users (name, age, role, company_id, updated_at, deleted_at)
VALUES (v_user_Name, v_user_Age, v_user_Role, v_user_CompanyID, NOW(3), NULL);
SET v_user_ID = LAST_INSERT_ID();
```

**Generated PostgreSQL:**

```sql
INSERT INTO users (name, age, role, company_id, updated_at, deleted_at)
VALUES (v_user_Name, v_user_Age, v_user_Role, v_user_CompanyID, NOW(), NULL)
RETURNING id INTO v_user_ID;
```

### Batch `Create`, `CreateInBatches`, Map `Create`, and `Select` / `Omit`

- **Slice / batch `Create`**: `s.db.Create(&[]QueryCompany{{Name: "Northwind", Alive: true}, {Name: "Contoso", Alive: true}})` compiles to a multi-row `INSERT INTO companies (name, alive) VALUES (...), (...)`.
- **`CreateInBatches`**: `s.db.CreateInBatches(&companies, 50)` and `gorm.G[QueryCompany](s.db).CreateInBatches(ctx, &companies, 50)` chunk static slice literals into batched `INSERT` statements of at most `batchSize` rows.
- **Map `Create`**: `s.db.Table("users").Create(map[string]any{"name": "Ada", "age": 30})` inserts the specified columns directly.
- **`.Select(...)` and `.Omit(...)`**: Restrict or exclude columns from the `INSERT` statement just as in GORM.

---

## Upserts via `clause.OnConflict`

`gormproc` supports `clause.OnConflict` through both `.Clauses(clause.OnConflict{...}).Create(...)` and `gorm.G[T](db, clause.OnConflict{...}).Create(ctx, &model)`:

| `clause.OnConflict` Option | MySQL SQL | PostgreSQL SQL |
| :--- | :--- | :--- |
| `DoNothing: true` | `INSERT IGNORE INTO ...` | `INSERT INTO ... ON CONFLICT [(cols) \| ON CONSTRAINT name] DO NOTHING` |
| `UpdateAll: true` | `... ON DUPLICATE KEY UPDATE col1 = VALUES(col1), ...` | `... ON CONFLICT (cols) DO UPDATE SET col1 = EXCLUDED.col1, ...` |
| `DoUpdates: clause.AssignmentColumns([]string{"name"})` | `... ON DUPLICATE KEY UPDATE name = VALUES(name)` | `... ON CONFLICT (cols) DO UPDATE SET name = EXCLUDED.name` |
| `DoUpdates: clause.Assignments(map[string]any{...})` | `... ON DUPLICATE KEY UPDATE col = expr, ...` | `... ON CONFLICT (cols) DO UPDATE SET col = expr, ...` |
| `Columns: []clause.Column{{Name: "code"}}` | *(MySQL matches unique/PK index automatically)* | `ON CONFLICT (code) ...` |
| `OnConstraint: "uq_users_email"` | *(MySQL matches unique/PK index automatically)* | `ON CONFLICT ON CONSTRAINT uq_users_email ...` |

### Example

```go
// DoNothing
s.db.Clauses(clause.OnConflict{DoNothing: true}).Create(&QueryLanguage{
	Code: "EN",
	Name: "English",
})

// Assignments with gorm.Expr
s.db.Clauses(clause.OnConflict{
	Columns:   []clause.Column{{Name: "id"}},
	DoUpdates: clause.Assignments(map[string]any{"age": gorm.Expr("age + ?", 1), "role": "verified"}),
}).Create(&QueryUser{ID: user.ID, Name: name, Age: age, Role: "member", CompanyID: 1})

// Generics API with UpdateAll
lang := QueryLanguage{Code: "DE", Name: "German"}
gorm.G[QueryLanguage](s.db, clause.OnConflict{
	Columns:   []clause.Column{{Name: "code"}},
	UpdateAll: true,
}).Create(ctx, &lang)
```

**Generated MySQL:**

```sql
INSERT IGNORE INTO languages (code, name) VALUES ("EN", "English");
INSERT INTO users (name, age, role, company_id, updated_at, deleted_at, id)
  VALUES (p_name, p_age, "member", 1, NOW(3), NULL, v_user_ID)
  ON DUPLICATE KEY UPDATE age = age + 1, role = "verified";
INSERT INTO languages (code, name) VALUES (v_lang_Code, v_lang_Name)
  ON DUPLICATE KEY UPDATE code = VALUES(code), name = VALUES(name);
```

**Generated PostgreSQL:**

```sql
INSERT INTO languages (code, name) VALUES ('EN', 'English') ON CONFLICT DO NOTHING;
INSERT INTO users (name, age, role, company_id, updated_at, deleted_at, id)
  VALUES (p_name, p_age, 'member', 1, NOW(), NULL, v_user_ID)
  ON CONFLICT (id) DO UPDATE SET age = age + 1, role = 'verified';
INSERT INTO languages (code, name) VALUES (v_lang_Code, v_lang_Name)
  ON CONFLICT (code) DO UPDATE SET code = EXCLUDED.code, name = EXCLUDED.name;
```

### Conflict-Safe Auto-ID Preservation on `DoNothing`

When `DoNothing: true` is used with an auto-increment primary key:
- **MySQL** guards the `LAST_INSERT_ID()` writeback with `IF ROW_COUNT() > 0 THEN SET v_user_ID = LAST_INSERT_ID(); END IF;` so a conflicted no-op insert never overwrites `v_user_ID` with a stale session `LAST_INSERT_ID()`.
- **PostgreSQL** follows `RETURNING id INTO v_user_ID` with `IF NOT FOUND THEN v_user_ID := 0; END IF;` so a skipped row leaves the ID cleanly at `0` rather than `NULL`.

---

## `Save`

`s.db.Save(&user)` compiles to a conditional upsert based on the model's primary key variable, updating `UpdatedAt` (and `CreatedAt` on insert) automatically:

```go
user.Role = "senior"
if err := s.db.Save(&user).Error; err != nil {
	return 0, err
}
```

**Generated MySQL:**

```sql
SET v_user_Role = "senior";
IF v_user_ID = 0 THEN
	INSERT INTO users (name, age, role, company_id, updated_at, deleted_at)
	  VALUES (v_user_Name, v_user_Age, v_user_Role, v_user_CompanyID, NOW(3), NULL);
	SET v_user_ID = LAST_INSERT_ID();
ELSE
	UPDATE users
	  SET name = v_user_Name, age = v_user_Age, role = v_user_Role,
	      company_id = v_user_CompanyID, updated_at = NOW(3), deleted_at = NULL
	  WHERE id = v_user_ID AND deleted_at IS NULL;
END IF;
```

**Generated PostgreSQL:**

```sql
v_user_Role := 'senior';
IF v_user_ID = 0 THEN
	INSERT INTO users (name, age, role, company_id, updated_at, deleted_at)
	  VALUES (v_user_Name, v_user_Age, v_user_Role, v_user_CompanyID, NOW(), NULL)
	  RETURNING id INTO v_user_ID;
ELSE
	UPDATE users
	  SET name = v_user_Name, age = v_user_Age, role = v_user_Role,
	      company_id = v_user_CompanyID, updated_at = NOW(), deleted_at = NULL
	  WHERE id = v_user_ID AND deleted_at IS NULL;
END IF;
```

---

## `Update` / `UpdateColumn` and `Updates` / `UpdateColumns`

GORM's exact update rules are preserved:

| Method | Auto-updates `updated_at`? | Zero-value handling |
| :--- | :---: | :--- |
| `Update(col, val)` | Yes | Updates the single column (supports `gorm.Expr` / `clause.Expr`) |
| `UpdateColumn(col, val)` | **No** | Updates the single column without touching `updated_at` |
| `Updates(structVal)` | Yes | **Skips zero-value struct fields** unless listed in `.Select(...)` |
| `Updates(mapVal)` | Yes | **Includes zero values** (`0`, `""`, `false`, `nil` → `NULL`) |
| `UpdateColumns(structOrMap)` | **No** | Same struct/map rules as `Updates`, without touching `updated_at` |

### Examples

```go
// Traditional API
s.db.Model(&user).Update("age", gorm.Expr("age + ?", 1))
s.db.Model(&user).UpdateColumn("role", "lead")
s.db.Model(&user).Updates(QueryUser{Name: name})
s.db.Model(&user).UpdateColumns(map[string]any{"role": "staff"})

// Generics API (returns rowsAffected, err)
ra1, err := gorm.G[QueryUser](s.db).Where("id = ?", userID).Update(ctx, "name", newName)
ra2, err := gorm.G[QueryUser](s.db).Where("id = ?", userID).Updates(ctx, QueryUser{Role: "editor"})
```

**Generated MySQL** (excerpt):

```sql
UPDATE users SET age = age + 1, updated_at = NOW(3) WHERE id = v_user_ID AND deleted_at IS NULL;
UPDATE users SET role = "lead" WHERE id = v_user_ID AND deleted_at IS NULL;
UPDATE users SET name = p_name, updated_at = NOW(3) WHERE id = v_user_ID AND deleted_at IS NULL;
UPDATE users SET role = "staff" WHERE id = v_user_ID AND deleted_at IS NULL;
```

**Generated PostgreSQL** (excerpt):

```sql
UPDATE users SET age = age + 1, updated_at = NOW() WHERE id = v_user_ID AND deleted_at IS NULL;
UPDATE users SET role = 'lead' WHERE id = v_user_ID AND deleted_at IS NULL;
UPDATE users SET name = p_name, updated_at = NOW() WHERE id = v_user_ID AND deleted_at IS NULL;
UPDATE users SET role = 'staff' WHERE id = v_user_ID AND deleted_at IS NULL;
```

---

## `Delete`: Soft Delete vs Unscoped Hard Delete

Models containing a `gorm.DeletedAt` field automatically compile `Delete` calls into **soft deletes**, while `.Unscoped().Delete(...)` (or models without `gorm.DeletedAt`) compile into **hard deletes**:

```go
// Traditional API
s.db.Delete(&QueryUser{}, 999991)               // Soft delete
s.db.Unscoped().Delete(&QueryUser{}, 999992)    // Hard delete
s.db.Delete(&QueryUser{}, []int{1, 2, 3})       // Batch soft delete by PK slice
s.db.Where("role = ?", "guest").Delete(&QueryUser{})

// Generics API
ra3, err := gorm.G[QueryUser](s.db).Where("id = ?", 999993).Delete(ctx)            // Soft delete
ra4, err := gorm.G[QueryUser](s.db.Unscoped()).Where("id = ?", 999994).Delete(ctx) // Hard delete
```

**Generated MySQL:**

```sql
UPDATE users SET deleted_at = NOW(3) WHERE id = 999991 AND deleted_at IS NULL;
DELETE FROM users WHERE id = 999992;
```

**Generated PostgreSQL:**

```sql
UPDATE users SET deleted_at = NOW() WHERE id = 999991 AND deleted_at IS NULL;
DELETE FROM users WHERE id = 999992;
```

---

## `RowsAffected` and Raw `Exec`

- **Traditional API**: Assign the GORM result (`res := s.db.Where(...).Updates(...)`) and read `res.RowsAffected` (or call `gormproc.RowCount(tx)`).
- **Generics API**: `Update`, `Updates`, and `Delete` return `(rowsAffected int, err error)` directly, compiled to:
  - MySQL: `SET v_ra1 = ROW_COUNT();`
  - PostgreSQL: `GET DIAGNOSTICS v_ra1 = ROW_COUNT;`
- **Raw `Exec`**: Both `s.db.Exec("UPDATE ...", args...)` and `gorm.G[QueryOrder](s.db).Exec(ctx, "UPDATE ...", args...)` emit the statement directly.

---

## Next Steps

- [Multi-Return, INOUT & External Calls](multi-return-and-inout.md) — Return multiple values, mutate pointer parameters, and invoke external routines
- [Functions, Polyfills & Type Mapping](functions-and-polyfills.md) — Native SQL polyfills and Go-to-SQL type mapping
