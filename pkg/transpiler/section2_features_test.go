package transpiler

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Zvezdan95/goproc/pkg/parser"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

type section2WriteUser struct {
	ID        uint
	Name      string
	Age       int
	CreatedAt time.Time
	UpdatedAt time.Time
	DeletedAt gorm.DeletedAt
}

func (section2WriteUser) TableName() string { return "users" }

type section2PlainUser struct {
	ID   uint
	Name string
	Age  int
}

func (section2PlainUser) TableName() string { return "users" }

type section2Account struct {
	ID      uint
	Owner   string
	Balance float64
}

func (section2Account) TableName() string { return "accounts" }

var fixedOracleTime = time.Date(2026, 2, 3, 4, 5, 6, 789000000, time.UTC)

// openDryRunMySQLWithFixedClock opens an offline GORM v1.31.2 DryRun session with a deterministic NowFunc.
func openDryRunMySQLWithFixedClock(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(mysql.New(mysql.Config{
		Conn:                      noopConnPool{},
		SkipInitializeWithVersion: true,
	}), &gorm.Config{
		DryRun:  true,
		Logger:  logger.Default.LogMode(logger.Silent),
		NowFunc: func() time.Time { return fixedOracleTime },
	})
	if err != nil {
		t.Fatalf("failed to open offline GORM DryRun session: %v", err)
	}
	return db
}

// extractSingleWriteDryRunSQL captures the SQL statement emitted by a single GORM v1.31.2 DryRun call
// on an isolated session across Create, Update, Delete, Raw, and Query callbacks.
func extractSingleWriteDryRunSQL(t *testing.T, fn func(tx *gorm.DB)) string {
	t.Helper()
	var captured string
	tx := openDryRunMySQLWithFixedClock(t).Session(&gorm.Session{NewDB: true, Initialized: true, DryRun: true})
	record := func(d *gorm.DB) {
		if d.Statement != nil && d.Statement.SQL.Len() > 0 {
			sqlStr := strings.TrimSpace(d.Dialector.Explain(d.Statement.SQL.String(), d.Statement.Vars...))
			if sqlStr != "" {
				captured = sqlStr
			}
		}
	}
	if err := tx.Callback().Create().After("gorm:create").Register("capture_create_sql", record); err != nil {
		t.Fatalf("register create callback: %v", err)
	}
	if err := tx.Callback().Update().After("gorm:update").Register("capture_update_sql", record); err != nil {
		t.Fatalf("register update callback: %v", err)
	}
	if err := tx.Callback().Delete().After("gorm:delete").Register("capture_delete_sql", record); err != nil {
		t.Fatalf("register delete callback: %v", err)
	}
	if err := tx.Callback().Raw().After("gorm:raw").Register("capture_raw_sql", record); err != nil {
		t.Fatalf("register raw callback: %v", err)
	}
	if err := tx.Callback().Query().After("gorm:query").Register("capture_query_sql", record); err != nil {
		t.Fatalf("register query callback: %v", err)
	}
	fn(tx)
	return captured
}

func extractWriteDryRunSQLList(t *testing.T, fns ...func(tx *gorm.DB)) []string {
	t.Helper()
	out := make([]string, 0, len(fns))
	for _, fn := range fns {
		if sqlStr := extractSingleWriteDryRunSQL(t, fn); sqlStr != "" {
			out = append(out, sqlStr)
		}
	}
	return out
}

// normalizeWriteSQLForOracle canonicalizes GORM DryRun SQL and gormproc MySQL SQL so full DML statements
// can be compared semantically (stripping backticks, canonicalizing comma/equals spacing, table-qualified
// `users.` prefixes in WHERE, `deleted_at IS NULL AND <pk>` conjunct ordering, and fixedOracleTime -> `now(3)`).
func normalizeWriteSQLForOracle(s string) string {
	s = strings.ReplaceAll(s, "`", "")
	s = strings.ReplaceAll(s, "'2026-02-03 04:05:06.789'", "now(3)")
	s = strings.ReplaceAll(s, "\"", "'")
	s = strings.ReplaceAll(s, "users.id", "id")
	s = strings.ReplaceAll(s, "users.deleted_at", "deleted_at")
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), ";"))
	ws := regexp.MustCompile(`\s+`)
	s = ws.ReplaceAllString(s, " ")
	s = strings.ToLower(s)
	// Canonicalize punctuation spacing (", " -> ",", " = " -> "=")
	s = regexp.MustCompile(`\s*,\s*`).ReplaceAllString(s, ",")
	s = regexp.MustCompile(`\s*=\s*`).ReplaceAllString(s, "=")
	// Canonicalize GORM's `where deleted_at is null and id=10` vs `where id=10 and deleted_at is null`
	reWhere := regexp.MustCompile(`where deleted_at is null and ([^;]+)`)
	s = reWhere.ReplaceAllString(s, "where $1 and deleted_at is null")
	return s
}

func parseSection2Package(t *testing.T, src string) map[string]*parser.Procedure {
	t.Helper()
	procs, err := parser.ParseSource(map[string]string{"section2_procs.go": src})
	if err != nil {
		t.Fatalf("ParseSource failed: %v\nSource:\n%s", err, src)
	}
	byName := make(map[string]*parser.Procedure, len(procs))
	for _, p := range procs {
		if err := parser.Validate(p); err != nil {
			t.Fatalf("Validate(%s) failed: %v", p.Name, err)
		}
		byName[p.Name] = p
	}
	return byName
}

const section2ModelHeader = `package testprocs

import (
	"context"
	"time"

	"github.com/Zvezdan95/goproc"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type WriteUser struct {
	ID        uint
	Name      string
	Age       int
	CreatedAt time.Time
	UpdatedAt time.Time
	DeletedAt gorm.DeletedAt
}

func (WriteUser) TableName() string { return "users" }

type WritePlainUser struct {
	ID   uint
	Name string
	Age  int
}

func (WritePlainUser) TableName() string { return "users" }

type WriteAccount struct {
	ID      uint
	Owner   string
	Balance float64
}

func (WriteAccount) TableName() string { return "accounts" }

type Svc struct {
	db *gorm.DB
}
`

// TestSection2GormWriteDryRunOracle compares GORM v1.31.2's offline DryRun SQL engine directly against
// gormproc's MySQL and PostgreSQL transpiler output across Traditional *gorm.DB and Generics gorm.G[T]
// write operations, clause.OnConflict, Save, Update/UpdateColumn, Updates/UpdateColumns, and Soft/Hard Delete.
func TestSection2GormWriteDryRunOracle(t *testing.T) {
	ctx := context.Background()
	_ = gorm.ErrRecordNotFound
	_ = clause.OnConflict{}

	type writeOracleCase struct {
		name         string
		procRet      string
		procParams   string
		procBody     string
		gormOracle   func() []string
		wantMySQL    []string
		notWantMySQL []string
		wantPG       []string
		notWantPG    []string
	}

	cases := []writeOracleCase{
		{
			name:    "CreateLocalStructAutoIDAndTimestamps",
			procRet: "(uint, error)",
			procBody: `
	u := WriteUser{Name: "Alice", Age: 30}
	if err := s.db.Create(&u).Error; err != nil {
		return 0, err
	}
	if u.CreatedAt == u.UpdatedAt {
		return u.ID, nil
	}
	return u.ID, nil`,
			gormOracle: func() []string {
				return extractWriteDryRunSQLList(t, func(tx *gorm.DB) {
					u := section2WriteUser{Name: "Alice", Age: 30}
					tx.Create(&u)
				})
			},
			wantMySQL: []string{
				"INSERT INTO users (name, age, created_at, updated_at, deleted_at) VALUES (v_u_Name, v_u_Age, NOW(3), NOW(3), NULL);",
				"SET v_u_ID = LAST_INSERT_ID();",
				"SET v_u_CreatedAt = NOW(3);",
				"SET v_u_UpdatedAt = NOW(3);",
				"SELECT v_u_ID AS result;",
			},
			wantPG: []string{
				"INSERT INTO users (name, age, created_at, updated_at, deleted_at) VALUES (v_u_Name, v_u_Age, NOW(), NOW(), NULL) RETURNING id INTO v_u_ID;",
				"v_u_CreatedAt := NOW();",
				"v_u_UpdatedAt := NOW();",
				"RETURN QUERY SELECT (v_u_ID)::BIGINT AS result;",
			},
		},
		{
			name: "CreateLiteralAutoIDvsExplicitPK",
			procBody: `
	if err := s.db.Create(&WriteUser{Name: "Bob", Age: 25}).Error; err != nil {
		return err
	}
	return s.db.Create(&WriteUser{ID: 42, Name: "Explicit", Age: 40}).Error`,
			gormOracle: func() []string {
				return extractWriteDryRunSQLList(t,
					func(tx *gorm.DB) { tx.Create(&section2WriteUser{Name: "Bob", Age: 25}) },
					func(tx *gorm.DB) { tx.Create(&section2WriteUser{ID: 42, Name: "Explicit", Age: 40}) },
				)
			},
			wantMySQL: []string{
				`INSERT INTO users (name, age, created_at, updated_at, deleted_at) VALUES ("Bob", 25, NOW(3), NOW(3), NULL);`,
				`INSERT INTO users (name, age, created_at, updated_at, deleted_at, id) VALUES ("Explicit", 40, NOW(3), NOW(3), NULL, 42);`,
			},
			notWantMySQL: []string{"LAST_INSERT_ID()"},
			wantPG: []string{
				"INSERT INTO users (name, age, created_at, updated_at, deleted_at) VALUES ('Bob', 25, NOW(), NOW(), NULL);",
				"INSERT INTO users (name, age, created_at, updated_at, deleted_at, id) VALUES ('Explicit', 40, NOW(), NOW(), NULL, 42);",
			},
		},
		{
			name: "CreateWithSelectAndOmit",
			procBody: `
	if err := s.db.Select("Name").Create(&WriteUser{Name: "OnlyName", Age: 99}).Error; err != nil {
		return err
	}
	return s.db.Omit("Age", "UpdatedAt", "DeletedAt").Create(&WriteUser{Name: "NoAge", Age: 99}).Error`,
			gormOracle: func() []string {
				return extractWriteDryRunSQLList(t,
					func(tx *gorm.DB) { tx.Select("Name").Create(&section2WriteUser{Name: "OnlyName", Age: 99}) },
					func(tx *gorm.DB) {
						tx.Omit("Age", "UpdatedAt", "DeletedAt").Create(&section2WriteUser{Name: "NoAge", Age: 99})
					},
				)
			},
			wantMySQL: []string{
				`INSERT INTO users (name, created_at, updated_at) VALUES ("OnlyName", NOW(3), NOW(3));`,
				`INSERT INTO users (name, created_at) VALUES ("NoAge", NOW(3));`,
			},
			wantPG: []string{
				"INSERT INTO users (name, created_at, updated_at) VALUES ('OnlyName', NOW(), NOW());",
				"INSERT INTO users (name, created_at) VALUES ('NoAge', NOW());",
			},
		},
		{
			name: "CreateBatchSliceAndCreateInBatchesAndMap",
			procBody: `
	if err := s.db.Create(&[]WritePlainUser{{Name: "u1", Age: 10}, {Name: "u2", Age: 20}}).Error; err != nil {
		return err
	}
	batch := []WritePlainUser{{Name: "b1", Age: 1}, {Name: "b2", Age: 2}, {Name: "b3", Age: 3}}
	if err := s.db.CreateInBatches(&batch, 2).Error; err != nil {
		return err
	}
	return s.db.Table("users").Create(map[string]any{"name": "mapped", "age": 33}).Error`,
			gormOracle: func() []string {
				return extractWriteDryRunSQLList(t,
					func(tx *gorm.DB) {
						tx.Create(&[]section2PlainUser{{Name: "u1", Age: 10}, {Name: "u2", Age: 20}})
					},
					func(tx *gorm.DB) {
						tx.Table("users").Create(map[string]any{"name": "mapped", "age": 33})
					},
				)
			},
			wantMySQL: []string{
				`INSERT INTO users (name, age) VALUES ("u1", 10), ("u2", 20);`,
				`INSERT INTO users (name, age) VALUES ("b1", 1), ("b2", 2);`,
				`INSERT INTO users (name, age) VALUES ("b3", 3);`,
				`INSERT INTO users (age, name) VALUES (33, "mapped");`,
			},
			wantPG: []string{
				"INSERT INTO users (name, age) VALUES ('u1', 10), ('u2', 20);",
				"INSERT INTO users (name, age) VALUES ('b1', 1), ('b2', 2);",
				"INSERT INTO users (name, age) VALUES ('b3', 3);",
				"INSERT INTO users (age, name) VALUES (33, 'mapped');",
			},
		},
		{
			name: "OnConflictDoNothingUpdateAllAssignmentColumnsAssignments",
			procBody: `
	if err := s.db.Clauses(clause.OnConflict{DoNothing: true}).Create(&WritePlainUser{ID: 1, Name: "a", Age: 10}).Error; err != nil {
		return err
	}
	if err := s.db.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, DoNothing: true}).Create(&WritePlainUser{ID: 2, Name: "b", Age: 20}).Error; err != nil {
		return err
	}
	if err := s.db.Clauses(clause.OnConflict{OnConstraint: "uni_users_name", DoNothing: true}).Create(&WritePlainUser{ID: 3, Name: "c", Age: 30}).Error; err != nil {
		return err
	}
	if err := s.db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&WriteUser{ID: 4, Name: "d", Age: 40}).Error; err != nil {
		return err
	}
	if err := s.db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&WritePlainUser{ID: 44, Name: "dp", Age: 41}).Error; err != nil {
		return err
	}
	if err := s.db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "id"}},
		DoUpdates: clause.AssignmentColumns([]string{"name", "age"}),
	}).Create(&WritePlainUser{ID: 5, Name: "e", Age: 50}).Error; err != nil {
		return err
	}
	return s.db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "id"}},
		DoUpdates: clause.Assignments(map[string]any{"name": "merged", "age": gorm.Expr("age + ?", 1)}),
	}).Create(&WritePlainUser{ID: 6, Name: "f", Age: 60}).Error`,
			gormOracle: func() []string {
				return extractWriteDryRunSQLList(t,
					func(tx *gorm.DB) {
						tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(&section2PlainUser{ID: 44, Name: "dp", Age: 41})
					},
					func(tx *gorm.DB) {
						tx.Clauses(clause.OnConflict{
							Columns:   []clause.Column{{Name: "id"}},
							DoUpdates: clause.AssignmentColumns([]string{"name", "age"}),
						}).Create(&section2PlainUser{ID: 5, Name: "e", Age: 50})
					},
					func(tx *gorm.DB) {
						tx.Clauses(clause.OnConflict{
							Columns:   []clause.Column{{Name: "id"}},
							DoUpdates: clause.Assignments(map[string]any{"name": "merged", "age": gorm.Expr("age + ?", 1)}),
						}).Create(&section2PlainUser{ID: 6, Name: "f", Age: 60})
					},
				)
			},
			wantMySQL: []string{
				`INSERT IGNORE INTO users (name, age, id) VALUES ("a", 10, 1);`,
				`INSERT INTO users (name, age, created_at, updated_at, deleted_at, id) VALUES ("d", 40, NOW(3), NOW(3), NULL, 4) ON DUPLICATE KEY UPDATE name = VALUES(name), age = VALUES(age), updated_at = VALUES(updated_at), deleted_at = VALUES(deleted_at);`,
				`INSERT INTO users (name, age, id) VALUES ("e", 50, 5) ON DUPLICATE KEY UPDATE name = VALUES(name), age = VALUES(age);`,
				`INSERT INTO users (name, age, id) VALUES ("f", 60, 6) ON DUPLICATE KEY UPDATE age = age + 1, name = "merged";`,
			},
			notWantMySQL: []string{
				"id = VALUES(id)",
			},
			wantPG: []string{
				"INSERT INTO users (name, age, id) VALUES ('a', 10, 1) ON CONFLICT DO NOTHING;",
				"INSERT INTO users (name, age, id) VALUES ('b', 20, 2) ON CONFLICT (id) DO NOTHING;",
				"INSERT INTO users (name, age, id) VALUES ('c', 30, 3) ON CONFLICT ON CONSTRAINT uni_users_name DO NOTHING;",
				"INSERT INTO users (name, age, created_at, updated_at, deleted_at, id) VALUES ('d', 40, NOW(), NOW(), NULL, 4) ON CONFLICT (id) DO UPDATE SET name = EXCLUDED.name, age = EXCLUDED.age, updated_at = EXCLUDED.updated_at, deleted_at = EXCLUDED.deleted_at;",
				"INSERT INTO users (name, age, id) VALUES ('e', 50, 5) ON CONFLICT (id) DO UPDATE SET name = EXCLUDED.name, age = EXCLUDED.age;",
				"INSERT INTO users (name, age, id) VALUES ('f', 60, 6) ON CONFLICT (id) DO UPDATE SET age = age + 1, name = 'merged';",
			},
			notWantPG: []string{
				"id = EXCLUDED.id",
			},
		},
		{
			name:       "SaveLocalVarAndLiterals",
			procParams: "inID uint",
			procBody: `
	var u WriteUser
	u.ID = inID
	u.Name = "SavedVar"
	u.Age = 28
	if err := s.db.Save(&u).Error; err != nil {
		return err
	}
	if err := s.db.Save(&WritePlainUser{ID: 10, Name: "jinzhu", Age: 100}).Error; err != nil {
		return err
	}
	return s.db.Save(&WritePlainUser{Name: "fresh", Age: 18}).Error`,
			gormOracle: func() []string {
				return extractWriteDryRunSQLList(t,
					func(tx *gorm.DB) { tx.Save(&section2PlainUser{ID: 10, Name: "jinzhu", Age: 100}) },
					func(tx *gorm.DB) { tx.Save(&section2PlainUser{Name: "fresh", Age: 18}) },
				)
			},
			wantMySQL: []string{
				"IF v_u_ID = 0 THEN",
				"INSERT INTO users (name, age, created_at, updated_at, deleted_at) VALUES (v_u_Name, v_u_Age, NOW(3), NOW(3), NULL);",
				"SET v_u_ID = LAST_INSERT_ID();",
				"ELSE",
				"UPDATE users SET name = v_u_Name, age = v_u_Age, updated_at = NOW(3), deleted_at = NULL WHERE id = v_u_ID AND deleted_at IS NULL;",
				"END IF;",
				`UPDATE users SET name = "jinzhu", age = 100 WHERE id = 10;`,
				`INSERT INTO users (name, age) VALUES ("fresh", 18);`,
			},
			wantPG: []string{
				"IF v_u_ID = 0 THEN",
				"INSERT INTO users (name, age, created_at, updated_at, deleted_at) VALUES (v_u_Name, v_u_Age, NOW(), NOW(), NULL) RETURNING id INTO v_u_ID;",
				"ELSE",
				"UPDATE users SET name = v_u_Name, age = v_u_Age, updated_at = NOW(), deleted_at = NULL WHERE id = v_u_ID AND deleted_at IS NULL;",
				"END IF;",
				"UPDATE users SET name = 'jinzhu', age = 100 WHERE id = 10;",
				"INSERT INTO users (name, age) VALUES ('fresh', 18);",
			},
		},
		{
			name: "UpdateVsUpdateColumnWithGormExpr",
			procBody: `
	if err := s.db.Model(&WriteUser{ID: 10}).Update("name", "hello").Error; err != nil {
		return err
	}
	if err := s.db.Model(&WriteUser{ID: 10}).Update("age", gorm.Expr("age + ?", 1)).Error; err != nil {
		return err
	}
	return s.db.Model(&WriteUser{ID: 10}).UpdateColumn("age", clause.Expr{SQL: "age + ?", Vars: []any{2}}).Error`,
			gormOracle: func() []string {
				return extractWriteDryRunSQLList(t,
					func(tx *gorm.DB) { tx.Model(&section2WriteUser{ID: 10}).Update("name", "hello") },
					func(tx *gorm.DB) { tx.Model(&section2WriteUser{ID: 10}).Update("age", gorm.Expr("age + ?", 1)) },
					func(tx *gorm.DB) {
						tx.Model(&section2WriteUser{ID: 10}).UpdateColumn("age", clause.Expr{SQL: "age + ?", Vars: []any{2}})
					},
				)
			},
			wantMySQL: []string{
				`UPDATE users SET name = "hello", updated_at = NOW(3) WHERE id = 10 AND deleted_at IS NULL;`,
				"UPDATE users SET age = age + 1, updated_at = NOW(3) WHERE id = 10 AND deleted_at IS NULL;",
				"UPDATE users SET age = age + 2 WHERE id = 10 AND deleted_at IS NULL;",
			},
			notWantMySQL: []string{
				"SET age = age + 2, updated_at",
			},
			wantPG: []string{
				"UPDATE users SET name = 'hello', updated_at = NOW() WHERE id = 10 AND deleted_at IS NULL;",
				"UPDATE users SET age = age + 1, updated_at = NOW() WHERE id = 10 AND deleted_at IS NULL;",
				"UPDATE users SET age = age + 2 WHERE id = 10 AND deleted_at IS NULL;",
			},
		},
		{
			name: "UpdatesVsUpdateColumnsStructAndMap",
			procBody: `
	if err := s.db.Model(&WriteUser{ID: 10}).Updates(WriteUser{Name: "hello", Age: 0}).Error; err != nil {
		return err
	}
	if err := s.db.Model(&WriteUser{ID: 10}).Select("Name", "Age").Updates(WriteUser{Name: "hello", Age: 0}).Error; err != nil {
		return err
	}
	if err := s.db.Model(&WriteUser{ID: 10}).Updates(map[string]any{"name": "", "age": 0}).Error; err != nil {
		return err
	}
	return s.db.Model(&WriteUser{ID: 10}).UpdateColumns(map[string]any{"name": "raw", "age": 0}).Error`,
			gormOracle: func() []string {
				return extractWriteDryRunSQLList(t,
					func(tx *gorm.DB) {
						tx.Model(&section2WriteUser{ID: 10}).Updates(section2WriteUser{Name: "hello", Age: 0})
					},
					func(tx *gorm.DB) {
						tx.Model(&section2WriteUser{ID: 10}).Select("Name", "Age").Updates(section2WriteUser{Name: "hello", Age: 0})
					},
					func(tx *gorm.DB) { tx.Model(&section2WriteUser{ID: 10}).Updates(map[string]any{"name": "", "age": 0}) },
					func(tx *gorm.DB) {
						tx.Model(&section2WriteUser{ID: 10}).UpdateColumns(map[string]any{"name": "raw", "age": 0})
					},
				)
			},
			wantMySQL: []string{
				`UPDATE users SET name = "hello", updated_at = NOW(3) WHERE id = 10 AND deleted_at IS NULL;`,
				`UPDATE users SET name = "hello", age = 0, updated_at = NOW(3) WHERE id = 10 AND deleted_at IS NULL;`,
				`UPDATE users SET age = 0, name = "", updated_at = NOW(3) WHERE id = 10 AND deleted_at IS NULL;`,
				`UPDATE users SET age = 0, name = "raw" WHERE id = 10 AND deleted_at IS NULL;`,
			},
			notWantMySQL: []string{
				`name = "raw", updated_at`,
			},
			wantPG: []string{
				"UPDATE users SET name = 'hello', updated_at = NOW() WHERE id = 10 AND deleted_at IS NULL;",
				"UPDATE users SET name = 'hello', age = 0, updated_at = NOW() WHERE id = 10 AND deleted_at IS NULL;",
				"UPDATE users SET age = 0, name = '', updated_at = NOW() WHERE id = 10 AND deleted_at IS NULL;",
				"UPDATE users SET age = 0, name = 'raw' WHERE id = 10 AND deleted_at IS NULL;",
			},
		},
		{
			name:    "DeleteSoftVsUnscopedHardAndRowsAffected",
			procRet: "(int64, error)",
			procBody: `
	if err := s.db.Delete(&WriteUser{ID: 10}).Error; err != nil {
		return 0, err
	}
	if err := s.db.Delete(&WriteUser{}, []int{1, 2, 3}).Error; err != nil {
		return 0, err
	}
	if err := s.db.Unscoped().Delete(&WriteUser{ID: 10}).Error; err != nil {
		return 0, err
	}
	res := s.db.Delete(&WritePlainUser{}, "10")
	if res.Error != nil {
		return 0, res.Error
	}
	return res.RowsAffected, nil`,
			gormOracle: func() []string {
				return extractWriteDryRunSQLList(t,
					func(tx *gorm.DB) { tx.Delete(&section2WriteUser{ID: 10}) },
					func(tx *gorm.DB) { tx.Delete(&section2WriteUser{}, []int{1, 2, 3}) },
					func(tx *gorm.DB) { tx.Unscoped().Delete(&section2WriteUser{ID: 10}) },
					func(tx *gorm.DB) { tx.Delete(&section2PlainUser{}, "10") },
				)
			},
			wantMySQL: []string{
				"UPDATE users SET deleted_at = NOW(3) WHERE id = 10 AND deleted_at IS NULL;",
				"UPDATE users SET deleted_at = NOW(3) WHERE id IN (1, 2, 3) AND deleted_at IS NULL;",
				"DELETE FROM users WHERE id = 10;",
				`DELETE FROM users WHERE id = "10";`,
				"SET v_res_RowsAffected = ROW_COUNT();",
				"SELECT v_res_RowsAffected AS result;",
			},
			wantPG: []string{
				"UPDATE users SET deleted_at = NOW() WHERE id = 10 AND deleted_at IS NULL;",
				"UPDATE users SET deleted_at = NOW() WHERE id IN (1, 2, 3) AND deleted_at IS NULL;",
				"DELETE FROM users WHERE id = 10;",
				"DELETE FROM users WHERE id = '10';",
				"GET DIAGNOSTICS v_res_RowsAffected = ROW_COUNT;",
				"RETURN QUERY SELECT (v_res_RowsAffected)::BIGINT AS result;",
			},
		},
		{
			name:    "GenericsGormGWriteOperations",
			procRet: "(int, error)",
			procBody: `
	u := WriteUser{Name: "GenUser", Age: 21}
	if err := gorm.G[WriteUser](s.db).Create(ctx, &u); err != nil {
		return 0, err
	}
	up := WritePlainUser{ID: 7, Name: "Upsert", Age: 35}
	if err := gorm.G[WritePlainUser](s.db, clause.OnConflict{UpdateAll: true}).Create(ctx, &up); err != nil {
		return 0, err
	}
	batch := []WritePlainUser{{Name: "gb1", Age: 11}, {Name: "gb2", Age: 22}}
	if err := gorm.G[WritePlainUser](s.db).CreateInBatches(ctx, &batch, 100); err != nil {
		return 0, err
	}
	ra1, err := gorm.G[WriteUser](s.db).Where("id = ?", 10).Update(ctx, "name", "gen_hello")
	if err != nil {
		return 0, err
	}
	ra2, err := gorm.G[WriteUser](s.db).Where("id = ?", 10).Updates(ctx, WriteUser{Name: "gen_multi", Age: 18})
	if err != nil {
		return 0, err
	}
	ra3, err := gorm.G[WriteUser](s.db).Where("id = ?", 10).Delete(ctx)
	if err != nil {
		return 0, err
	}
	ra4, err := gorm.G[WriteUser](s.db.Unscoped()).Where("id = ?", 10).Delete(ctx)
	if err != nil {
		return 0, err
	}
	if err := gorm.G[WritePlainUser](s.db).Exec(ctx, "UPDATE users SET age = age + ? WHERE id = ?", 5, 10); err != nil {
		return 0, err
	}
	return ra1 + ra2 + ra3 + ra4, nil`,
			gormOracle: func() []string {
				return extractWriteDryRunSQLList(t,
					func(tx *gorm.DB) {
						_ = gorm.G[section2PlainUser](tx, clause.OnConflict{UpdateAll: true}).Create(ctx, &section2PlainUser{ID: 7, Name: "Upsert", Age: 35})
					},
					func(tx *gorm.DB) {
						batch := []section2PlainUser{{Name: "gb1", Age: 11}, {Name: "gb2", Age: 22}}
						_ = gorm.G[section2PlainUser](tx).CreateInBatches(ctx, &batch, 100)
					},
					func(tx *gorm.DB) {
						_, _ = gorm.G[section2WriteUser](tx).Where("id = ?", 10).Update(ctx, "name", "gen_hello")
					},
					func(tx *gorm.DB) {
						_, _ = gorm.G[section2WriteUser](tx).Where("id = ?", 10).Updates(ctx, section2WriteUser{Name: "gen_multi", Age: 18})
					},
					func(tx *gorm.DB) {
						_, _ = gorm.G[section2WriteUser](tx).Where("id = ?", 10).Delete(ctx)
					},
					func(tx *gorm.DB) {
						_, _ = gorm.G[section2WriteUser](tx.Unscoped()).Where("id = ?", 10).Delete(ctx)
					},
					func(tx *gorm.DB) {
						_ = gorm.G[section2PlainUser](tx).Exec(ctx, "UPDATE users SET age = age + ? WHERE id = ?", 5, 10)
					},
				)
			},
			wantMySQL: []string{
				"INSERT INTO users (name, age, created_at, updated_at, deleted_at) VALUES (v_u_Name, v_u_Age, NOW(3), NOW(3), NULL);",
				"SET v_u_ID = LAST_INSERT_ID();",
				"INSERT INTO users (name, age, id) VALUES (v_up_Name, v_up_Age, v_up_ID) ON DUPLICATE KEY UPDATE name = VALUES(name), age = VALUES(age);",
				`INSERT INTO users (name, age) VALUES ("gb1", 11), ("gb2", 22);`,
				`UPDATE users SET name = "gen_hello", updated_at = NOW(3) WHERE id = 10 AND deleted_at IS NULL;`,
				"SET v_ra1 = ROW_COUNT();",
				`UPDATE users SET name = "gen_multi", age = 18, updated_at = NOW(3) WHERE id = 10 AND deleted_at IS NULL;`,
				"SET v_ra2 = ROW_COUNT();",
				"UPDATE users SET deleted_at = NOW(3) WHERE id = 10 AND deleted_at IS NULL;",
				"SET v_ra3 = ROW_COUNT();",
				"DELETE FROM users WHERE id = 10;",
				"SET v_ra4 = ROW_COUNT();",
				"UPDATE users SET age = age + 5 WHERE id = 10;",
			},
			notWantMySQL: []string{
				"CALL createinbatches",
			},
			wantPG: []string{
				"INSERT INTO users (name, age, created_at, updated_at, deleted_at) VALUES (v_u_Name, v_u_Age, NOW(), NOW(), NULL) RETURNING id INTO v_u_ID;",
				"INSERT INTO users (name, age, id) VALUES (v_up_Name, v_up_Age, v_up_ID) ON CONFLICT (id) DO UPDATE SET name = EXCLUDED.name, age = EXCLUDED.age;",
				"INSERT INTO users (name, age) VALUES ('gb1', 11), ('gb2', 22);",
				"UPDATE users SET name = 'gen_hello', updated_at = NOW() WHERE id = 10 AND deleted_at IS NULL;",
				"GET DIAGNOSTICS v_ra1 = ROW_COUNT;",
				"UPDATE users SET name = 'gen_multi', age = 18, updated_at = NOW() WHERE id = 10 AND deleted_at IS NULL;",
				"GET DIAGNOSTICS v_ra2 = ROW_COUNT;",
				"UPDATE users SET deleted_at = NOW() WHERE id = 10 AND deleted_at IS NULL;",
				"GET DIAGNOSTICS v_ra3 = ROW_COUNT;",
				"DELETE FROM users WHERE id = 10;",
				"GET DIAGNOSTICS v_ra4 = ROW_COUNT;",
				"UPDATE users SET age = age + 5 WHERE id = 10;",
				"RETURN QUERY SELECT (v_ra1 + v_ra2 + v_ra3 + v_ra4)::INTEGER AS result;",
			},
		},
	}

	var sb strings.Builder
	sb.WriteString(section2ModelHeader)
	for _, tc := range cases {
		retSig := tc.procRet
		if retSig == "" {
			retSig = "error"
		}
		paramSig := "ctx context.Context"
		if tc.procParams != "" {
			paramSig += ", " + tc.procParams
		}
		sb.WriteString("\n//gorm:procedure\n")
		sb.WriteString("func (s *Svc) " + tc.name + "(" + paramSig + ") " + retSig + " {" + tc.procBody + "\n}\n")
	}
	sb.WriteString("\nvar _ gormproc.Decimal\n")

	procs := parseSection2Package(t, sb.String())

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			proc := procs[tc.name]
			if proc == nil {
				t.Fatalf("procedure %s not parsed", tc.name)
			}
			mysqlSQL, err := ToMySQL(proc, "s2hash")
			if err != nil {
				t.Fatalf("ToMySQL(%s) failed: %v", tc.name, err)
			}
			pgSQL, err := ToPostgres(proc, "s2hash")
			if err != nil {
				t.Fatalf("ToPostgres(%s) failed: %v", tc.name, err)
			}
			assertPostgresReturnsTableParity(t, pgSQL)

			// 1. Verify against GORM v1.31.2 DryRun SQL oracle!
			if tc.gormOracle != nil {
				oracleStmts := tc.gormOracle()
				if len(oracleStmts) == 0 {
					t.Fatalf("GORM DryRun oracle captured 0 SQL statements for %s", tc.name)
				}
				normMySQL := normalizeWriteSQLForOracle(mysqlSQL)
				normMySQLVarSubst := strings.NewReplacer(
					"v_u_name", "'alice'",
					"v_u_age", "30",
					"v_up_name", "'upsert'",
					"v_up_age", "35",
					"v_up_id", "7",
				).Replace(normMySQL)

				for _, rawOracle := range oracleStmts {
					normOracle := normalizeWriteSQLForOracle(rawOracle)
					if !strings.Contains(normMySQL, normOracle) && !strings.Contains(normMySQLVarSubst, normOracle) {
						t.Errorf("GORM DryRun SQL mismatch!\nGORM DryRun (normalized): %s\nGORM DryRun (raw):        %s\ngormproc MySQL (norm):    %s\ngormproc MySQL (raw):\n%s",
							normOracle, rawOracle, normMySQL, mysqlSQL)
					}
				}
			}

			// 2. Verify exact MySQL expectations
			for _, want := range tc.wantMySQL {
				if !strings.Contains(mysqlSQL, want) {
					t.Errorf("MySQL output missing expected substring %q\nGot:\n%s", want, mysqlSQL)
				}
			}
			for _, notWant := range tc.notWantMySQL {
				if strings.Contains(mysqlSQL, notWant) {
					t.Errorf("MySQL output unexpectedly contained %q\nGot:\n%s", notWant, mysqlSQL)
				}
			}

			// 3. Verify exact PostgreSQL expectations
			for _, want := range tc.wantPG {
				if !strings.Contains(pgSQL, want) {
					t.Errorf("Postgres output missing expected substring %q\nGot:\n%s", want, pgSQL)
				}
			}
			for _, notWant := range tc.notWantPG {
				if strings.Contains(pgSQL, notWant) {
					t.Errorf("Postgres output unexpectedly contained %q\nGot:\n%s", notWant, pgSQL)
				}
			}
		})
	}
}

// TestSection2MultiReturnHybridModel verifies both Mode A (native RETURNS TABLE flattened single row, zero JSON)
// and Mode B (single-RTT RETURNS JSONB on Postgres + exact return-slot-order multi-result-set / temp-table
// materialization on MySQL) for multi-return procedures `(A, B, error)`.
func TestSection2MultiReturnHybridModel(t *testing.T) {
	src := section2ModelHeader + `
var _ gormproc.Decimal
var _ = clause.OnConflict{}

// Mode A1: Two scalars -> native RETURNS TABLE on Postgres, 2 ordered SELECTs on MySQL
//gorm:procedure
func (s *Svc) GetCountAndTotal(ctx context.Context, minAge int) (int64, float64, error) {
	var cnt int64
	if err := s.db.Model(&WritePlainUser{}).Where("age >= ?", minAge).Count(&cnt).Error; err != nil {
		return 0, 0, err
	}
	var total float64
	if err := s.db.Model(&WriteAccount{}).Select("COALESCE(SUM(balance), 0)").Scan(&total).Error; err != nil {
		return 0, 0, err
	}
	return cnt, total, nil
}

// Mode A2: Two single structs -> flattened local vars + native single-row RETURNS TABLE on Postgres (zero JSON!)
//gorm:procedure
func (s *Svc) GetUserAndAccount(ctx context.Context, userID uint, accID uint) (WritePlainUser, WriteAccount, error) {
	var u WritePlainUser
	if err := s.db.First(&u, userID).Error; err != nil {
		return WritePlainUser{}, WriteAccount{}, err
	}
	acc, err := gorm.G[WriteAccount](s.db).Where("id = ?", accID).First(ctx)
	if err != nil {
		return WritePlainUser{}, WriteAccount{}, err
	}
	return u, acc, nil
}

// Mode B1: Two slices queried in REVERSE statement order (accounts first, users second), returned as (users, accounts, nil)
//gorm:procedure
func (s *Svc) ListUsersAndAccountsOutOfOrder(ctx context.Context, minAge int) ([]WritePlainUser, []WriteAccount, error) {
	var accounts []WriteAccount
	if err := s.db.Order("id ASC").Find(&accounts).Error; err != nil {
		return nil, nil, err
	}
	users, err := gorm.G[WritePlainUser](s.db).Where("age >= ?", minAge).Order("id ASC").Find(ctx)
	if err != nil {
		return nil, nil, err
	}
	return users, accounts, nil
}

// Mode B2: Scalar slice (Pluck) + scalar count in prefix order -> single-RTT JSONB on Postgres, direct ordered SELECTs on MySQL
//gorm:procedure
func (s *Svc) ListUserNamesAndTotal(ctx context.Context, minAge int) ([]string, int64, error) {
	var names []string
	if err := s.db.Model(&WritePlainUser{}).Where("age >= ?", minAge).Order("id ASC").Pluck("name", &names).Error; err != nil {
		return nil, 0, err
	}
	var total int64
	if err := s.db.Model(&WritePlainUser{}).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	return names, total, nil
}
`
	procs := parseSection2Package(t, src)

	t.Run("ModeA_TwoScalars", func(t *testing.T) {
		proc := procs["GetCountAndTotal"]
		mySQL, err := ToMySQL(proc, "s2hash")
		if err != nil {
			t.Fatalf("ToMySQL failed: %v", err)
		}
		pgSQL, err := ToPostgres(proc, "s2hash")
		if err != nil {
			t.Fatalf("ToPostgres failed: %v", err)
		}
		assertPostgresReturnsTableParity(t, pgSQL)

		if !strings.Contains(pgSQL, "RETURNS TABLE(_r0 BIGINT, _r1 NUMERIC)") {
			t.Errorf("expected native RETURNS TABLE for two scalars, got:\n%s", pgSQL)
		}
		if strings.Contains(pgSQL, "JSONB") || strings.Contains(pgSQL, "jsonb") {
			t.Errorf("Mode A must NOT use JSONB:\n%s", pgSQL)
		}
		if !strings.Contains(pgSQL, "RETURN QUERY SELECT (v_cnt)::BIGINT AS _r0, (v_total)::NUMERIC AS _r1;") {
			t.Errorf("expected single RETURN QUERY SELECT for Mode A scalars, got:\n%s", pgSQL)
		}

		idxCnt := strings.Index(mySQL, "SELECT v_cnt AS result;")
		idxTot := strings.Index(mySQL, "SELECT v_total AS result;")
		if idxCnt == -1 || idxTot == -1 || idxCnt >= idxTot {
			t.Errorf("MySQL must emit SELECT v_cnt before SELECT v_total:\n%s", mySQL)
		}
	})

	t.Run("ModeA_TwoSingleStructs", func(t *testing.T) {
		proc := procs["GetUserAndAccount"]
		mySQL, err := ToMySQL(proc, "s2hash")
		if err != nil {
			t.Fatalf("ToMySQL failed: %v", err)
		}
		pgSQL, err := ToPostgres(proc, "s2hash")
		if err != nil {
			t.Fatalf("ToPostgres failed: %v", err)
		}
		assertPostgresReturnsTableParity(t, pgSQL)

		if !strings.Contains(pgSQL, "RETURNS TABLE(_r0_id BIGINT, _r0_name TEXT, _r0_age INTEGER, _r1_id BIGINT, _r1_owner TEXT, _r1_balance NUMERIC)") {
			t.Errorf("expected flattened native RETURNS TABLE for (WritePlainUser, WriteAccount), got:\n%s", pgSQL)
		}
		if strings.Contains(pgSQL, "JSONB") || strings.Contains(pgSQL, "jsonb") {
			t.Errorf("Mode A struct return must NOT use JSONB:\n%s", pgSQL)
		}
		if !strings.Contains(pgSQL, "INTO v_u_ID, v_u_Name, v_u_Age") || !strings.Contains(pgSQL, "INTO v_acc_ID, v_acc_Owner, v_acc_Balance") {
			t.Errorf("expected SELECT ... INTO flattened local struct vars, got:\n%s", pgSQL)
		}
		if !strings.Contains(pgSQL, "RETURN QUERY SELECT (v_u_ID)::BIGINT AS _r0_id, (v_u_Name)::TEXT AS _r0_name, (v_u_Age)::INTEGER AS _r0_age, (v_acc_ID)::BIGINT AS _r1_id, (v_acc_Owner)::TEXT AS _r1_owner, (v_acc_Balance)::NUMERIC AS _r1_balance;") {
			t.Errorf("expected single RETURN QUERY SELECT of all flattened fields, got:\n%s", pgSQL)
		}

		idxU := strings.Index(mySQL, "SELECT v_u_ID AS id, v_u_Name AS name, v_u_Age AS age;")
		idxAcc := strings.Index(mySQL, "SELECT v_acc_ID AS id, v_acc_Owner AS owner, v_acc_Balance AS balance;")
		if idxU == -1 || idxAcc == -1 || idxU >= idxAcc {
			t.Errorf("MySQL must emit user struct SELECT before account struct SELECT:\n%s", mySQL)
		}
	})

	t.Run("ModeB_TwoSlicesOutOfOrder", func(t *testing.T) {
		proc := procs["ListUsersAndAccountsOutOfOrder"]
		mySQL, err := ToMySQL(proc, "s2hash")
		if err != nil {
			t.Fatalf("ToMySQL failed: %v", err)
		}
		pgSQL, err := ToPostgres(proc, "s2hash")
		if err != nil {
			t.Fatalf("ToPostgres failed: %v", err)
		}

		// Postgres Mode B: single-RTT RETURNS JSONB
		for _, wantPG := range []string{
			"RETURNS JSONB",
			"v__slice_accounts JSONB := '[]'::jsonb;",
			"v__slice_users JSONB := '[]'::jsonb;",
			"SELECT COALESCE(jsonb_agg(to_jsonb(_gp_q)), '[]'::jsonb) INTO v__slice_accounts FROM (SELECT id, owner, balance FROM accounts ORDER BY id ASC) AS _gp_q;",
			"SELECT COALESCE(jsonb_agg(to_jsonb(_gp_q)), '[]'::jsonb) INTO v__slice_users FROM (SELECT id, name, age FROM users WHERE age >= p_minAge ORDER BY id ASC) AS _gp_q;",
			"RETURN jsonb_build_object('r0', v__slice_users, 'r1', v__slice_accounts);",
		} {
			if !strings.Contains(pgSQL, wantPG) {
				t.Errorf("Postgres Mode B missing %q\nGot:\n%s", wantPG, pgSQL)
			}
		}

		// MySQL: because accounts (slot 1) was queried before users (slot 0), MySQL must materialize into temp tables
		// and emit SELECT * FROM _gp_tmp_users BEFORE SELECT * FROM _gp_tmp_accounts!
		for _, wantMy := range []string{
			"DROP TEMPORARY TABLE IF EXISTS _gp_tmp_accounts;",
			"CREATE TEMPORARY TABLE _gp_tmp_accounts AS SELECT id, owner, balance FROM accounts ORDER BY id ASC;",
			"DROP TEMPORARY TABLE IF EXISTS _gp_tmp_users;",
			"CREATE TEMPORARY TABLE _gp_tmp_users AS SELECT id, name, age FROM users WHERE age >= p_minAge ORDER BY id ASC;",
		} {
			if !strings.Contains(mySQL, wantMy) {
				t.Errorf("MySQL out-of-order multi-return missing %q\nGot:\n%s", wantMy, mySQL)
			}
		}
		idxSel0 := strings.Index(mySQL, "SELECT * FROM _gp_tmp_users;")
		idxSel1 := strings.Index(mySQL, "SELECT * FROM _gp_tmp_accounts;")
		if idxSel0 == -1 || idxSel1 == -1 || idxSel0 >= idxSel1 {
			t.Errorf("MySQL must emit result set 0 (_gp_tmp_users) before result set 1 (_gp_tmp_accounts):\n%s", mySQL)
		}
	})

	t.Run("ModeB_PluckScalarSliceAndCount", func(t *testing.T) {
		proc := procs["ListUserNamesAndTotal"]
		mySQL, err := ToMySQL(proc, "s2hash")
		if err != nil {
			t.Fatalf("ToMySQL failed: %v", err)
		}
		pgSQL, err := ToPostgres(proc, "s2hash")
		if err != nil {
			t.Fatalf("ToPostgres failed: %v", err)
		}

		for _, wantPG := range []string{
			"RETURNS JSONB",
			"SELECT COALESCE(jsonb_agg(_gp_q.name), '[]'::jsonb) INTO v__slice_names FROM (SELECT name FROM users WHERE age >= p_minAge ORDER BY id ASC) AS _gp_q;",
			"RETURN jsonb_build_object('r0', v__slice_names, 'r1', to_jsonb((v_total)::BIGINT));",
		} {
			if !strings.Contains(pgSQL, wantPG) {
				t.Errorf("Postgres Pluck Mode B missing %q\nGot:\n%s", wantPG, pgSQL)
			}
		}

		// Prefix-ordered slice query on MySQL does NOT need temporary tables
		if strings.Contains(mySQL, "TEMPORARY TABLE") {
			t.Errorf("MySQL prefix-ordered slice multi-return should stream direct SELECT without TEMPORARY TABLE:\n%s", mySQL)
		}
		idxPluck := strings.Index(mySQL, "SELECT name FROM users WHERE age >= p_minAge ORDER BY id ASC;")
		idxTotal := strings.Index(mySQL, "SELECT v_total AS result;")
		if idxPluck == -1 || idxTotal == -1 || idxPluck >= idxTotal {
			t.Errorf("MySQL must emit Pluck result set before v_total scalar result set:\n%s", mySQL)
		}
	})
}

// TestSection2SchemaQualifiedProcedures verifies `//gorm:procedure schema.CustomName` and `//gorm:procedure schema.`
// across parser metadata, MySQL transpilation, and PostgreSQL transpilation.
func TestSection2SchemaQualifiedProcedures(t *testing.T) {
	src := section2ModelHeader + `
var _ gormproc.Decimal
var _ = clause.OnConflict{}

//gorm:procedure billing.ProcessInvoice
func (s *Svc) RunInvoiceJob(ctx context.Context, userID uint) (int64, error) {
	var cnt int64
	if err := s.db.Model(&WritePlainUser{}).Where("id = ?", userID).Count(&cnt).Error; err != nil {
		return 0, err
	}
	return cnt, nil
}

//gorm:procedure analytics.
func (s *Svc) RefreshMetrics(ctx context.Context) error {
	return s.db.Exec("UPDATE accounts SET balance = balance").Error
}
`
	procs := parseSection2Package(t, src)

	inv := procs["RunInvoiceJob"]
	if inv.Schema != "billing" || inv.CustomSQLName != "ProcessInvoice" {
		t.Fatalf("unexpected schema/customName: schema=%q custom=%q", inv.Schema, inv.CustomSQLName)
	}
	hashInv := "s2inv1"
	myInv, err := ToMySQL(inv, hashInv)
	if err != nil {
		t.Fatalf("ToMySQL failed: %v", err)
	}
	pgInv, err := ToPostgres(inv, hashInv)
	if err != nil {
		t.Fatalf("ToPostgres failed: %v", err)
	}
	wantFullInv := "billing.processinvoice_" + hashInv
	wantFileInv := "billing_processinvoice_" + hashInv
	if inv.SQLFullName(hashInv) != wantFullInv {
		t.Errorf("SQLFullName = %q, want %q", inv.SQLFullName(hashInv), wantFullInv)
	}
	if inv.SQLFileBase(hashInv) != wantFileInv {
		t.Errorf("SQLFileBase = %q, want %q", inv.SQLFileBase(hashInv), wantFileInv)
	}
	if !strings.Contains(myInv, "CREATE PROCEDURE "+wantFullInv+"(") {
		t.Errorf("MySQL missing schema-qualified CREATE PROCEDURE %s:\n%s", wantFullInv, myInv)
	}
	if !strings.Contains(pgInv, "CREATE OR REPLACE FUNCTION\n"+wantFullInv+"(") {
		t.Errorf("Postgres missing schema-qualified CREATE OR REPLACE FUNCTION %s:\n%s", wantFullInv, pgInv)
	}

	ref := procs["RefreshMetrics"]
	if ref.Schema != "analytics" || ref.CustomSQLName != "" {
		t.Fatalf("unexpected analytics schema/customName: schema=%q custom=%q", ref.Schema, ref.CustomSQLName)
	}
	hashRef := "s2ref1"
	myRef, err := ToMySQL(ref, hashRef)
	if err != nil {
		t.Fatalf("ToMySQL failed: %v", err)
	}
	pgRef, err := ToPostgres(ref, hashRef)
	if err != nil {
		t.Fatalf("ToPostgres failed: %v", err)
	}
	wantFullRef := "analytics.refreshmetrics_" + hashRef
	if !strings.Contains(myRef, "CREATE PROCEDURE "+wantFullRef+"(") {
		t.Errorf("MySQL missing %s:\n%s", wantFullRef, myRef)
	}
	if !strings.Contains(pgRef, "CREATE OR REPLACE PROCEDURE\n"+wantFullRef+"(") {
		t.Errorf("Postgres missing %s:\n%s", wantFullRef, pgRef)
	}
}

// TestSection2TopLevelInOutPointerParams verifies detection and transpilation of top-level INOUT pointer
// parameters (direct deref assignment, ++, Count/SelectInto destination, helper forwarding, and combined
// value+INOUT return) while keeping read-only nullable pointer parameters as plain IN parameters.
func TestSection2TopLevelInOutPointerParams(t *testing.T) {
	src := section2ModelHeader + `
var _ = clause.OnConflict{}

func bumpViaHelper(target *int64, bonus int64) {
	*target += bonus
}

// Void procedure mutating multiple pointer parameters -> INOUT on both MySQL and PostgreSQL PROCEDURE
//gorm:procedure
func (s *Svc) AccumulateStats(ctx context.Context, minAge int, runningTotal *int64, matchedUsers *int64, latestOwner *string, readOnlyNote *string) error {
	bumpViaHelper(runningTotal, 10)
	*runningTotal++
	if readOnlyNote != nil && *readOnlyNote == "reset" {
		*runningTotal = 0
	}
	if err := gormproc.SelectInto(s.db, "SELECT owner FROM accounts ORDER BY id ASC LIMIT 1", latestOwner); err != nil {
		return err
	}
	return s.db.Model(&WritePlainUser{}).Where("age >= ?", minAge).Count(matchedUsers).Error
}

// Value-returning procedure that ALSO mutates a top-level INOUT pointer parameter
//gorm:procedure
func (s *Svc) FetchOwnerAndBumpVisits(ctx context.Context, accID uint, visits *int64) (string, error) {
	*visits = *visits + 1
	var owner string
	if err := gormproc.SelectInto(s.db, "SELECT owner FROM accounts WHERE id = ?", accID, &owner); err != nil {
		return "", err
	}
	return owner, nil
}
`
	procs := parseSection2Package(t, src)

	t.Run("VoidProcedureWithInOutAndReadOnlyPtr", func(t *testing.T) {
		proc := procs["AccumulateStats"]
		if got, _ := parser.ClassifyPointerParam(proc, "runningTotal"); got != "INOUT" {
			t.Errorf("runningTotal classified as %q, want INOUT", got)
		}
		if got, _ := parser.ClassifyPointerParam(proc, "matchedUsers"); got != "INOUT" {
			t.Errorf("matchedUsers classified as %q, want INOUT", got)
		}
		if got, _ := parser.ClassifyPointerParam(proc, "latestOwner"); got != "INOUT" {
			t.Errorf("latestOwner classified as %q, want INOUT", got)
		}
		if got, _ := parser.ClassifyPointerParam(proc, "readOnlyNote"); got != "IN" {
			t.Errorf("readOnlyNote classified as %q, want IN (backward-compatible nullable input!)", got)
		}

		mySQL, err := ToMySQL(proc, "s2io1")
		if err != nil {
			t.Fatalf("ToMySQL failed: %v", err)
		}
		pgSQL, err := ToPostgres(proc, "s2io1")
		if err != nil {
			t.Fatalf("ToPostgres failed: %v", err)
		}

		for _, wantMy := range []string{
			"INOUT p_runningTotal BIGINT, INOUT p_matchedUsers BIGINT, INOUT p_latestOwner",
			"IN p_readOnlyNote",
			"SET p_runningTotal = p_runningTotal + (10);",
			"SET p_runningTotal = p_runningTotal + 1;",
			"SELECT owner INTO p_latestOwner FROM accounts ORDER BY id ASC LIMIT 1;",
			"SELECT COUNT(*) INTO p_matchedUsers FROM users WHERE age >= p_minAge;",
		} {
			if !strings.Contains(mySQL, wantMy) {
				t.Errorf("MySQL INOUT output missing %q\nGot:\n%s", wantMy, mySQL)
			}
		}

		for _, wantPG := range []string{
			"CREATE OR REPLACE PROCEDURE\naccumulatestats_s2io1(",
			"INOUT p_runningTotal BIGINT, INOUT p_matchedUsers BIGINT, INOUT p_latestOwner TEXT, p_readOnlyNote TEXT)",
			"p_runningTotal := p_runningTotal + (10);",
			"p_runningTotal := p_runningTotal + 1;",
			"SELECT owner INTO p_latestOwner FROM accounts ORDER BY id ASC LIMIT 1;",
			"SELECT COUNT(*) INTO p_matchedUsers FROM users WHERE age >= p_minAge;",
		} {
			if !strings.Contains(pgSQL, wantPG) {
				t.Errorf("Postgres INOUT output missing %q\nGot:\n%s", wantPG, pgSQL)
			}
		}
	})

	t.Run("ValueReturningProcedureWithInOut", func(t *testing.T) {
		proc := procs["FetchOwnerAndBumpVisits"]
		if got, _ := parser.ClassifyPointerParam(proc, "visits"); got != "INOUT" {
			t.Errorf("visits classified as %q, want INOUT", got)
		}
		mySQL, err := ToMySQL(proc, "s2io2")
		if err != nil {
			t.Fatalf("ToMySQL failed: %v", err)
		}
		pgSQL, err := ToPostgres(proc, "s2io2")
		if err != nil {
			t.Fatalf("ToPostgres failed: %v", err)
		}

		if !strings.Contains(mySQL, "INOUT p_visits BIGINT") || !strings.Contains(mySQL, "SELECT v_owner AS result;") {
			t.Errorf("MySQL combined value+INOUT output unexpected:\n%s", mySQL)
		}
		for _, wantPG := range []string{
			"RETURNS JSONB",
			"p_visits := p_visits + 1;",
			"RETURN jsonb_build_object('r0', to_jsonb(",
			"'io0', to_jsonb(",
		} {
			if !strings.Contains(pgSQL, wantPG) {
				t.Errorf("Postgres combined value+INOUT output missing %q\nGot:\n%s", wantPG, pgSQL)
			}
		}
	})
}

// TestSection2Round2EdgeCases covers Round 2 reviewer fixes:
// - Early return nil, nil, nil in MySQL/Postgres multi-return (FROM DUAL WHERE 1 = 0)
// - OnConflict{DoNothing: true}.Create(&u) auto-ID guard on MySQL and Postgres
// - Create(&uuidUser) with string PK never emits LAST_INSERT_ID() or RETURNING ... INTO
// - Multi-return pointer struct slot returning nil across PG Mode A, PG Mode B, and MySQL
func TestSection2Round2EdgeCases(t *testing.T) {
	src := section2ModelHeader + `
var _ gormproc.Decimal
var _ = clause.OnConflict{}

type UUIDUser struct {
	ID   string ` + "`gorm:\"primaryKey\"`" + `
	Name string
}

func (UUIDUser) TableName() string { return "uuid_users" }

//gorm:procedure
func (s *Svc) EarlyNilMultiReturn(ctx context.Context, skip bool) ([]WritePlainUser, []string, error) {
	if skip {
		return nil, nil, nil
	}
	var users []WritePlainUser
	if err := s.db.Where("age > ?", 0).Find(&users).Error; err != nil {
		return nil, nil, err
	}
	var names []string
	if err := s.db.Model(&WritePlainUser{}).Pluck("name", &names).Error; err != nil {
		return nil, nil, err
	}
	return users, names, nil
}

//gorm:procedure
func (s *Svc) OnConflictDoNothingLocalStruct(ctx context.Context, name string) (uint, error) {
	u := WritePlainUser{Name: name, Age: 25}
	if err := s.db.Clauses(clause.OnConflict{DoNothing: true}).Create(&u).Error; err != nil {
		return 0, err
	}
	return u.ID, nil
}

//gorm:procedure
func (s *Svc) OnConflictDoNothingWithRowsAffected(ctx context.Context, name string) (int64, error) {
	u := WritePlainUser{Name: name, Age: 25}
	res := s.db.Clauses(clause.OnConflict{DoNothing: true}).Create(&u)
	if res.Error != nil {
		return 0, res.Error
	}
	if u.ID > 0 {
		return res.RowsAffected, nil
	}
	return res.RowsAffected, nil
}

//gorm:procedure
func (s *Svc) CreateUUIDUser(ctx context.Context, id string, name string) (string, error) {
	u := UUIDUser{ID: id, Name: name}
	if err := s.db.Create(&u).Error; err != nil {
		return "", err
	}
	return u.ID, nil
}

//gorm:procedure
func (s *Svc) NilPointerStructModeA(ctx context.Context, userID uint) (*WritePlainUser, int64, error) {
	if userID == 0 {
		return nil, 0, nil
	}
	var u WritePlainUser
	if err := s.db.Where("id = ?", userID).First(&u).Error; err != nil {
		return nil, 0, err
	}
	return &u, 1, nil
}

//gorm:procedure
func (s *Svc) NilPointerStructModeB(ctx context.Context, userID uint) (*WritePlainUser, []WriteAccount, error) {
	var accounts []WriteAccount
	if err := s.db.Where("balance > ?", 0).Find(&accounts).Error; err != nil {
		return nil, nil, err
	}
	if userID == 0 {
		return nil, accounts, nil
	}
	var u WritePlainUser
	if err := s.db.Where("id = ?", userID).First(&u).Error; err != nil {
		return nil, nil, err
	}
	return &u, accounts, nil
}
`
	procs := parseSection2Package(t, src)

	t.Run("EarlyNilMultiReturn_FromDualAndJSONB", func(t *testing.T) {
		proc := procs["EarlyNilMultiReturn"]
		mySQL, err := ToMySQL(proc, "r2nil1")
		if err != nil {
			t.Fatalf("ToMySQL failed: %v", err)
		}
		pgSQL, err := ToPostgres(proc, "r2nil1")
		if err != nil {
			t.Fatalf("ToPostgres failed: %v", err)
		}

		for _, wantMy := range []string{
			"SELECT NULL AS id, NULL AS name, NULL AS age FROM DUAL WHERE 1 = 0;",
			"SELECT NULL AS result FROM DUAL WHERE 1 = 0;",
			"LEAVE proc;",
		} {
			if !strings.Contains(mySQL, wantMy) {
				t.Errorf("MySQL early nil multi-return missing %q\nGot:\n%s", wantMy, mySQL)
			}
		}
		if strings.Contains(mySQL, "AS age WHERE 1 = 0") || strings.Contains(mySQL, "AS result WHERE 1 = 0") {
			t.Errorf("MySQL must not emit WHERE 1 = 0 without FROM DUAL:\n%s", mySQL)
		}
		if !strings.Contains(pgSQL, "RETURN jsonb_build_object('r0', '[]'::jsonb, 'r1', '[]'::jsonb);") {
			t.Errorf("Postgres early nil multi-return missing empty JSONB arrays:\n%s", pgSQL)
		}
	})

	t.Run("OnConflictDoNothingLocalStruct_AutoIDGuard", func(t *testing.T) {
		proc := procs["OnConflictDoNothingLocalStruct"]
		mySQL, err := ToMySQL(proc, "r2oc1")
		if err != nil {
			t.Fatalf("ToMySQL failed: %v", err)
		}
		pgSQL, err := ToPostgres(proc, "r2oc1")
		if err != nil {
			t.Fatalf("ToPostgres failed: %v", err)
		}

		for _, wantMy := range []string{
			"INSERT IGNORE INTO users (name, age) VALUES (v_u_Name, v_u_Age);",
			"IF ROW_COUNT() > 0 THEN\n\t\tSET v_u_ID = LAST_INSERT_ID();\n\tEND IF;",
		} {
			if !strings.Contains(mySQL, wantMy) {
				t.Errorf("MySQL OnConflict DoNothing missing %q\nGot:\n%s", wantMy, mySQL)
			}
		}
		for _, wantPG := range []string{
			"INSERT INTO users (name, age) VALUES (v_u_Name, v_u_Age) ON CONFLICT DO NOTHING RETURNING id INTO v_u_ID;",
			"IF NOT FOUND THEN\n\t\tv_u_ID := 0;\n\tEND IF;",
			"RETURN QUERY SELECT (v_u_ID)::BIGINT AS result;",
		} {
			if !strings.Contains(pgSQL, wantPG) {
				t.Errorf("Postgres OnConflict DoNothing missing %q\nGot:\n%s", wantPG, pgSQL)
			}
		}

		procRA := procs["OnConflictDoNothingWithRowsAffected"]
		mySQLRA, err := ToMySQL(procRA, "r2oc2")
		if err != nil {
			t.Fatalf("ToMySQL(RA) failed: %v", err)
		}
		pgSQLRA, err := ToPostgres(procRA, "r2oc2")
		if err != nil {
			t.Fatalf("ToPostgres(RA) failed: %v", err)
		}
		for _, wantMy := range []string{
			"SET v_res_RowsAffected = ROW_COUNT();",
			"IF v_res_RowsAffected > 0 THEN\n\t\tSET v_u_ID = LAST_INSERT_ID();\n\tEND IF;",
		} {
			if !strings.Contains(mySQLRA, wantMy) {
				t.Errorf("MySQL OnConflict DoNothing with RowsAffected missing %q\nGot:\n%s", wantMy, mySQLRA)
			}
		}
		if strings.Count(mySQLRA, "ROW_COUNT()") != 1 {
			t.Errorf("MySQL must call ROW_COUNT() only once before reusing v_res_RowsAffected:\n%s", mySQLRA)
		}
		for _, wantPG := range []string{
			"GET DIAGNOSTICS v_res_RowsAffected = ROW_COUNT;",
			"IF NOT FOUND THEN\n\t\tv_u_ID := 0;\n\tEND IF;",
		} {
			if !strings.Contains(pgSQLRA, wantPG) {
				t.Errorf("Postgres OnConflict DoNothing with RowsAffected missing %q\nGot:\n%s", wantPG, pgSQLRA)
			}
		}
	})

	t.Run("CreateStringPK_NoAutoIDWriteback", func(t *testing.T) {
		proc := procs["CreateUUIDUser"]
		mySQL, err := ToMySQL(proc, "r2uuid")
		if err != nil {
			t.Fatalf("ToMySQL failed: %v", err)
		}
		pgSQL, err := ToPostgres(proc, "r2uuid")
		if err != nil {
			t.Fatalf("ToPostgres failed: %v", err)
		}
		if strings.Contains(mySQL, "LAST_INSERT_ID()") {
			t.Errorf("MySQL string-PK Create must not emit LAST_INSERT_ID():\n%s", mySQL)
		}
		if strings.Contains(pgSQL, "RETURNING ") {
			t.Errorf("Postgres string-PK Create must not emit RETURNING ... INTO:\n%s", pgSQL)
		}
		if !strings.Contains(mySQL, "INSERT INTO uuid_users (id, name) VALUES (v_u_ID, v_u_Name);") {
			t.Errorf("MySQL string-PK Create unexpected INSERT:\n%s", mySQL)
		}
		if !strings.Contains(pgSQL, "INSERT INTO uuid_users (id, name) VALUES (v_u_ID, v_u_Name);") {
			t.Errorf("Postgres string-PK Create unexpected INSERT:\n%s", pgSQL)
		}
	})

	t.Run("NilPointerStructSlot_ModeA_ModeB_MySQL", func(t *testing.T) {
		procA := procs["NilPointerStructModeA"]
		myA, err := ToMySQL(procA, "r2ptrA")
		if err != nil {
			t.Fatalf("ToMySQL(ModeA) failed: %v", err)
		}
		pgA, err := ToPostgres(procA, "r2ptrA")
		if err != nil {
			t.Fatalf("ToPostgres(ModeA) failed: %v", err)
		}
		assertPostgresReturnsTableParity(t, pgA)
		if strings.Contains(myA, "v_nil_") || strings.Contains(pgA, "v_nil_") {
			t.Errorf("nil pointer struct slot must never synthesize v_nil_* vars!\nMySQL:\n%s\nPG:\n%s", myA, pgA)
		}
		if !strings.Contains(myA, "SELECT NULL AS id, NULL AS name, NULL AS age FROM DUAL WHERE 1 = 0;") {
			t.Errorf("MySQL ModeA nil struct slot missing empty FROM DUAL SELECT:\n%s", myA)
		}
		if !strings.Contains(pgA, "RETURN QUERY SELECT NULL::BIGINT AS _r0_id, NULL::TEXT AS _r0_name, NULL::INTEGER AS _r0_age, (0)::BIGINT AS _r1;") {
			t.Errorf("Postgres ModeA nil struct slot missing typed NULL columns:\n%s", pgA)
		}
		if !strings.Contains(pgA, "RETURN QUERY SELECT (v_u_ID)::BIGINT AS _r0_id, (v_u_Name)::TEXT AS _r0_name, (v_u_Age)::INTEGER AS _r0_age, (1)::BIGINT AS _r1;") {
			t.Errorf("Postgres ModeA &u struct slot missing flattened fields:\n%s", pgA)
		}

		procB := procs["NilPointerStructModeB"]
		myB, err := ToMySQL(procB, "r2ptrB")
		if err != nil {
			t.Fatalf("ToMySQL(ModeB) failed: %v", err)
		}
		pgB, err := ToPostgres(procB, "r2ptrB")
		if err != nil {
			t.Fatalf("ToPostgres(ModeB) failed: %v", err)
		}
		if strings.Contains(myB, "v_nil_") || strings.Contains(pgB, "v_nil_") {
			t.Errorf("nil pointer struct slot (ModeB) must never synthesize v_nil_* vars!\nMySQL:\n%s\nPG:\n%s", myB, pgB)
		}
		if !strings.Contains(myB, "SELECT NULL AS id, NULL AS name, NULL AS age FROM DUAL WHERE 1 = 0;") {
			t.Errorf("MySQL ModeB nil struct slot missing empty FROM DUAL SELECT:\n%s", myB)
		}
		if !strings.Contains(pgB, "RETURN jsonb_build_object('r0', 'null'::jsonb, 'r1', v__slice_accounts);") {
			t.Errorf("Postgres ModeB nil struct slot missing 'null'::jsonb:\n%s", pgB)
		}
		if !strings.Contains(pgB, "RETURN jsonb_build_object('r0', jsonb_build_object('id', v_u_ID, 'name', v_u_Name, 'age', v_u_Age), 'r1', v__slice_accounts);") {
			t.Errorf("Postgres ModeB &u struct slot missing jsonb_build_object:\n%s", pgB)
		}
	})
}
