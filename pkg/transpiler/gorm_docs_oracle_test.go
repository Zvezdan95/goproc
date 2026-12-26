package transpiler

import (
	"context"
	"database/sql"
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

type noopConnPool struct{}

func (noopConnPool) PrepareContext(context.Context, string) (*sql.Stmt, error) { return nil, nil }
func (noopConnPool) ExecContext(context.Context, string, ...interface{}) (sql.Result, error) {
	return nil, nil
}
func (noopConnPool) QueryContext(context.Context, string, ...interface{}) (*sql.Rows, error) {
	return nil, nil
}
func (noopConnPool) QueryRowContext(context.Context, string, ...interface{}) *sql.Row { return nil }

// openDryRunMySQL opens an offline GORM DryRun session without any network/DB connection.
func openDryRunMySQL(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(mysql.New(mysql.Config{
		Conn:                      noopConnPool{},
		SkipInitializeWithVersion: true,
	}), &gorm.Config{
		DryRun: true,
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("failed to open offline GORM DryRun session: %v", err)
	}
	return db
}

// normalizeSQLForOracle strips quotes/backticks, collapses whitespace, and lowercases keywords/identifiers
// so semantic SQL clauses from GORM DryRun and gormproc can be compared cleanly.
func normalizeSQLForOracle(s string) string {
	s = strings.ReplaceAll(s, "`", "")
	s = strings.ReplaceAll(s, "\"", "'")
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), ";"))
	ws := regexp.MustCompile(`\s+`)
	s = ws.ReplaceAllString(s, " ")
	return strings.ToLower(s)
}

// extractGenericDryRunSQL executes a DryRun GORM call (including gorm.G[T]) and captures the exact SQL string.
func extractGenericDryRunSQL(t *testing.T, fn func(tx *gorm.DB)) string {
	t.Helper()
	var captured string
	tx := openDryRunMySQL(t).Session(&gorm.Session{NewDB: true, Initialized: true, DryRun: true})
	cbName := "capture_dryrun_sql"
	if err := tx.Callback().Query().After("gorm:query").Register(cbName, func(d *gorm.DB) {
		if d.Statement != nil && d.Statement.SQL.Len() > 0 {
			captured = d.Dialector.Explain(d.Statement.SQL.String(), d.Statement.Vars...)
		}
	}); err != nil {
		t.Fatalf("register dryrun callback: %v", err)
	}
	fn(tx)
	return captured
}

func collapseSQLSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// assertPostgresReturnsTableParity verifies that if pgSQL defines a FUNCTION with RETURNS TABLE(...),
// every RETURN QUERY SELECT ... statement inside it projects the exact same number of columns.
func assertPostgresReturnsTableParity(t *testing.T, pgSQL string) {
	t.Helper()
	idx := strings.Index(pgSQL, "RETURNS TABLE(")
	if idx == -1 {
		return
	}
	openIdx := idx + len("RETURNS TABLE")
	closeIdx := findMatchingParen(pgSQL, openIdx)
	if closeIdx == -1 {
		t.Fatalf("malformed RETURNS TABLE in Postgres SQL:\n%s", pgSQL)
	}
	tableCols := splitTopLevelArgs(pgSQL[openIdx+1 : closeIdx])
	expectedCount := len(tableCols)

	for _, line := range strings.Split(pgSQL, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "RETURN QUERY SELECT ") {
			continue
		}
		selSQL := strings.TrimPrefix(trimmed, "RETURN QUERY ")
		projCols := splitSelectTopLevelColumns(selSQL)
		if len(projCols) != expectedCount {
			t.Errorf("Postgres RETURNS TABLE has %d columns (%v), but RETURN QUERY projects %d columns (%v).\nFull SQL:\n%s",
				expectedCount, tableCols, len(projCols), projCols, pgSQL)
		}
	}
}

// Oracle models matching GORM Query documentation (https://gorm.io/docs/query.html)
type oracleCompany struct {
	ID    uint
	Name  string
	Alive bool
}

func (oracleCompany) TableName() string { return "companies" }

type oracleUser struct {
	ID        uint
	Name      string
	Age       uint8
	CompanyID uint
	Company   oracleCompany
	UpdatedAt time.Time
	DeletedAt gorm.DeletedAt
}

func (oracleUser) TableName() string { return "users" }

type oraclePlainUser struct {
	ID   uint
	Name string
	Age  uint8
}

func (oraclePlainUser) TableName() string { return "users" }

type oracleLanguage struct {
	Code string
	Name string
}

func (oracleLanguage) TableName() string { return "languages" }

type oracleOrder struct {
	ID         uint
	UserID     uint
	Amount     float64
	FinishedAt time.Time
	CreatedAt  time.Time
}

func (oracleOrder) TableName() string { return "orders" }

// TestGormQueryDocsDryRunOracle verifies gormproc's MySQL & PostgreSQL transpiler output
// directly against GORM v1.31.2's own offline DryRun / ToSQL engine across all sections
// of https://gorm.io/docs/query.html.
func TestGormQueryDocsDryRunOracle(t *testing.T) {
	ctx := context.Background()

	type oracleCase struct {
		name           string
		gormSQL        func() string
		procBody       string
		procRet        string // empty => "error", else e.g. "([]PlainUser, error)"
		wantOracleSubs []string
		wantMySQLSubs  []string
		wantPGSubs     []string
		forbidMySQL    []string
		forbidPG       []string
	}

	cases := []oracleCase{
		{
			name: "generics_first_pk_and_soft_delete",
			gormSQL: func() string {
				return extractGenericDryRunSQL(t, func(tx *gorm.DB) {
					_, _ = gorm.G[oracleUser](tx).Where("id = ?", 10).First(ctx)
				})
			},
			procBody: `
				bgCtx := context.Background()
				user, err := gorm.G[User](s.db).Where("id = ?", 10).First(bgCtx)
				if err != nil {
					return err
				}
				_ = user.Name
				return nil
			`,
			wantOracleSubs: []string{"from users", "id = 10", "deleted_at is null", "order by", "limit 1"},
			wantMySQLSubs: []string{
				"SELECT id, name, age, company_id, updated_at, deleted_at INTO v_user_ID, v_user_Name, v_user_Age, v_user_CompanyID, v_user_UpdatedAt, v_user_DeletedAt FROM users WHERE id = 10 AND deleted_at IS NULL ORDER BY id ASC LIMIT 1;",
			},
			wantPGSubs: []string{
				"SELECT id, name, age, company_id, updated_at, deleted_at INTO v_user_ID, v_user_Name, v_user_Age, v_user_CompanyID, v_user_UpdatedAt, v_user_DeletedAt FROM users WHERE id = 10 AND deleted_at IS NULL ORDER BY id ASC LIMIT 1;",
			},
		},
		{
			name: "generics_take_and_last",
			gormSQL: func() string {
				return extractGenericDryRunSQL(t, func(tx *gorm.DB) {
					_, _ = gorm.G[oraclePlainUser](tx).Last(ctx)
				})
			},
			procBody: `
				u1, err := gorm.G[PlainUser](s.db).Take(ctx)
				if err != nil { return err }
				u2, err := gorm.G[PlainUser](s.db).Last(ctx)
				if err != nil { return err }
				_ = u1.Name
				_ = u2.Name
				return nil
			`,
			wantOracleSubs: []string{"from users", "order by", "desc", "limit 1"},
			wantMySQLSubs: []string{
				"SELECT id, name, age INTO v_u1_ID, v_u1_Name, v_u1_Age FROM users LIMIT 1;",
				"SELECT id, name, age INTO v_u2_ID, v_u2_Name, v_u2_Age FROM users ORDER BY id DESC LIMIT 1;",
			},
			wantPGSubs: []string{
				"SELECT id, name, age INTO v_u1_ID, v_u1_Name, v_u1_Age FROM users LIMIT 1;",
				"SELECT id, name, age INTO v_u2_ID, v_u2_Name, v_u2_Age FROM users ORDER BY id DESC LIMIT 1;",
			},
		},
		{
			name: "generics_find_in_slice",
			gormSQL: func() string {
				return extractGenericDryRunSQL(t, func(tx *gorm.DB) {
					_, _ = gorm.G[oraclePlainUser](tx).Where("id IN ?", []int{1, 2, 3}).Find(ctx)
				})
			},
			procRet: "([]PlainUser, error)",
			procBody: `
				users, err := gorm.G[PlainUser](s.db).Where("id IN ?", []int{1, 2, 3}).Find(ctx)
				return users, err
			`,
			wantOracleSubs: []string{"from users", "id in (1,2,3)"},
			wantMySQLSubs: []string{
				"SELECT id, name, age FROM users WHERE id IN (1, 2, 3);",
			},
			wantPGSubs: []string{
				"RETURN QUERY SELECT id::BIGINT, name::TEXT, age::SMALLINT FROM users WHERE id IN (1, 2, 3);",
			},
		},
		{
			name: "no_pk_language_first_field_ordering_and_inline_literal",
			gormSQL: func() string {
				return openDryRunMySQL(t).ToSQL(func(tx *gorm.DB) *gorm.DB {
					return tx.First(&oracleLanguage{})
				})
			},
			procBody: `
				_ = s.db.First(&Language{}).Error
				var lang Language
				_ = s.db.Last(&lang).Error
				_ = lang.Name
				return nil
			`,
			wantOracleSubs: []string{"from languages", "order by languages.code", "limit 1"},
			wantMySQLSubs: []string{
				"SELECT code, name FROM languages ORDER BY code ASC LIMIT 1;",
				"SELECT code, name INTO v_lang_Code, v_lang_Name FROM languages ORDER BY code DESC LIMIT 1;",
			},
			wantPGSubs: []string{
				"PERFORM code, name FROM languages ORDER BY code ASC LIMIT 1;",
				"SELECT code, name INTO v_lang_Code, v_lang_Name FROM languages ORDER BY code DESC LIMIT 1;",
			},
		},
		{
			name: "explicit_order_first_vs_take_with_alias_and_join_qualified_cols",
			gormSQL: func() string {
				return openDryRunMySQL(t).ToSQL(func(tx *gorm.DB) *gorm.DB {
					var res oracleLanguage
					return tx.Table("languages l").
						Joins("JOIN user_languages ul ON ul.language_code = l.code").
						Order("l.name DESC").
						First(&res)
				})
			},
			procBody: `
				var res1 Language
				var res2 Language
				_ = s.db.Table("languages l").Joins("JOIN user_languages ul ON ul.language_code = l.code").Order("l.name DESC").First(&res1).Error
				_ = s.db.Table("languages l").Joins("JOIN user_languages ul ON ul.language_code = l.code").Order("l.name DESC").Take(&res2).Error
				_ = res1.Name
				_ = res2.Name
				return nil
			`,
			wantOracleSubs: []string{"from languages l", "order by l.name desc", "limit 1"},
			wantMySQLSubs: []string{
				"SELECT l.code, l.name INTO v_res1_Code, v_res1_Name FROM languages l JOIN user_languages ul ON ul.language_code = l.code ORDER BY l.name DESC, l.code ASC LIMIT 1;",
				"SELECT l.code, l.name INTO v_res2_Code, v_res2_Name FROM languages l JOIN user_languages ul ON ul.language_code = l.code ORDER BY l.name DESC LIMIT 1;",
			},
			wantPGSubs: []string{
				"SELECT l.code, l.name INTO v_res1_Code, v_res1_Name FROM languages l JOIN user_languages ul ON ul.language_code = l.code ORDER BY l.name DESC, l.code ASC LIMIT 1;",
				"SELECT l.code, l.name INTO v_res2_Code, v_res2_Name FROM languages l JOIN user_languages ul ON ul.language_code = l.code ORDER BY l.name DESC LIMIT 1;",
			},
		},
		{
			name: "prepopulated_pk_on_dest_and_model",
			gormSQL: func() string {
				return openDryRunMySQL(t).ToSQL(func(tx *gorm.DB) *gorm.DB {
					u := oraclePlainUser{ID: 10}
					return tx.Where("id = ?", 20).First(&u)
				})
			},
			procBody: `
				var user = PlainUser{ID: 10}
				_ = s.db.Where("id = ?", 20).First(&user).Error
				var res2 PlainUser
				_ = s.db.Model(PlainUser{ID: 10}).First(&res2).Error
				_ = user.Name
				_ = res2.Name
				return nil
			`,
			wantOracleSubs: []string{"from users", "id = 20", "users.id = 10", "limit 1"},
			wantMySQLSubs: []string{
				"WHERE id = 10 AND id = 20 ORDER BY id ASC LIMIT 1;",
				"SELECT id, name, age INTO v_res2_ID, v_res2_Name, v_res2_Age FROM users WHERE id = 10 ORDER BY id ASC LIMIT 1;",
			},
			wantPGSubs: []string{
				"WHERE id = 10 AND id = 20 ORDER BY id ASC LIMIT 1;",
				"SELECT id, name, age INTO v_res2_ID, v_res2_Name, v_res2_Age FROM users WHERE id = 10 ORDER BY id ASC LIMIT 1;",
			},
		},
		{
			name: "between_string_condition",
			gormSQL: func() string {
				return openDryRunMySQL(t).ToSQL(func(tx *gorm.DB) *gorm.DB {
					var users []oraclePlainUser
					return tx.Where("age BETWEEN ? AND ?", 18, 30).Find(&users)
				})
			},
			procRet: "([]PlainUser, error)",
			procBody: `
				var users []PlainUser
				_ = s.db.Where("age BETWEEN ? AND ?", 18, 30).Find(&users).Error
				return users, nil
			`,
			wantOracleSubs: []string{"from users", "age between 18 and 30"},
			wantMySQLSubs: []string{
				"SELECT id, name, age FROM users WHERE age BETWEEN 18 AND 30;",
			},
			wantPGSubs: []string{
				"RETURN QUERY SELECT id::BIGINT, name::TEXT, age::SMALLINT FROM users WHERE age BETWEEN 18 AND 30;",
			},
		},
		{
			name: "struct_map_slice_not_or_conditions",
			gormSQL: func() string {
				return openDryRunMySQL(t).ToSQL(func(tx *gorm.DB) *gorm.DB {
					var users []oraclePlainUser
					return tx.Where(&oraclePlainUser{Name: "jinzhu", Age: 0}).
						Where(map[string]interface{}{"name": "jinzhu", "age": 0}).
						Not(oraclePlainUser{Name: "jinzhu", Age: 18}).
						Or(oraclePlainUser{Name: "jinzhu 2", Age: 18}).
						Find(&users)
				})
			},
			procRet: "([]PlainUser, error)",
			procBody: `
				var users []PlainUser
				_ = s.db.Where(&PlainUser{Name: "jinzhu", Age: 0}).
					Where(map[string]interface{}{"name": "jinzhu", "age": 0}).
					Not(PlainUser{Name: "jinzhu", Age: 18}).
					Or(PlainUser{Name: "jinzhu 2", Age: 18}).
					Find(&users).Error
				return users, nil
			`,
			wantOracleSubs: []string{"name = 'jinzhu'", "age = 0", "name <> 'jinzhu'", "age <> 18", "or"},
			wantMySQLSubs: []string{
				`WHERE name = "jinzhu" AND name = "jinzhu" AND age = 0 AND name <> "jinzhu" AND age <> 18 OR (name = "jinzhu 2" AND age = 18);`,
			},
			wantPGSubs: []string{
				`WHERE name = 'jinzhu' AND name = 'jinzhu' AND age = 0 AND name <> 'jinzhu' AND age <> 18 OR (name = 'jinzhu 2' AND age = 18);`,
			},
		},
		{
			name: "struct_explicit_search_fields_and_not_slice_and_map_slice",
			gormSQL: func() string {
				return openDryRunMySQL(t).ToSQL(func(tx *gorm.DB) *gorm.DB {
					var users []oraclePlainUser
					return tx.Where(&oraclePlainUser{Name: "jinzhu"}, "name", "Age").
						Not([]int64{1, 2, 3}).
						Not(map[string]interface{}{"name": []string{"jinzhu", "jinzhu 2"}}).
						Find(&users)
				})
			},
			procRet: "([]PlainUser, error)",
			procBody: `
				var users []PlainUser
				_ = s.db.Where(&PlainUser{Name: "jinzhu"}, "name", "Age").
					Not([]int64{1, 2, 3}).
					Not(map[string]interface{}{"name": []string{"jinzhu", "jinzhu 2"}}).
					Find(&users).Error
				return users, nil
			`,
			wantOracleSubs: []string{"name = 'jinzhu'", "age = 0", "not in (1,2,3)", "name not in ('jinzhu','jinzhu 2')"},
			wantMySQLSubs: []string{
				`WHERE name = "jinzhu" AND age = 0 AND id NOT IN (1, 2, 3) AND name NOT IN ("jinzhu", "jinzhu 2");`,
			},
			wantPGSubs: []string{
				`WHERE name = 'jinzhu' AND age = 0 AND id NOT IN (1, 2, 3) AND name NOT IN ('jinzhu', 'jinzhu 2');`,
			},
		},
		{
			name: "select_slice_and_clause_orderby_expr",
			gormSQL: func() string {
				return openDryRunMySQL(t).ToSQL(func(tx *gorm.DB) *gorm.DB {
					var users []oraclePlainUser
					return tx.Select([]string{"name", "age"}).
						Clauses(clause.OrderBy{
							Expression: clause.Expr{SQL: "FIELD(id,?)", Vars: []interface{}{[]int{1, 2, 3}}, WithoutParentheses: true},
						}).
						Find(&users)
				})
			},
			procRet: "([]PlainUser, error)",
			procBody: `
				var users []PlainUser
				_ = s.db.Select([]string{"name", "age"}).
					Clauses(clause.OrderBy{
						Expression: clause.Expr{SQL: "FIELD(id,?)", Vars: []interface{}{[]int{1, 2, 3}}, WithoutParentheses: true},
					}).
					Find(&users).Error
				return users, nil
			`,
			wantOracleSubs: []string{"select name,age from users", "order by field(id,1,2,3)"},
			wantMySQLSubs: []string{
				"SELECT name, age FROM users ORDER BY FIELD(id,1,2,3);",
			},
			wantPGSubs: []string{
				"RETURNS TABLE(name TEXT, age SMALLINT)",
				"RETURN QUERY SELECT name::TEXT, age::SMALLINT FROM users ORDER BY CASE id WHEN 1 THEN 1 WHEN 2 THEN 2 WHEN 3 THEN 3 ELSE 0 END;",
			},
		},
		{
			name: "chained_limit_and_offset_cancel_mysql_safe_offset",
			gormSQL: func() string {
				return openDryRunMySQL(t).ToSQL(func(tx *gorm.DB) *gorm.DB {
					var u1, u2 []oraclePlainUser
					return tx.Limit(10).Find(&u1).Limit(-1).Find(&u2)
				})
			},
			procBody: `
				var users1 []PlainUser
				var users2 []PlainUser
				_ = s.db.Limit(10).Find(&users1).Limit(-1).Find(&users2).Error
				_ = s.db.Offset(10).Find(&users1).Offset(-1).Find(&users2).Error
				return nil
			`,
			wantOracleSubs: []string{"from users"},
			wantMySQLSubs: []string{
				"SELECT id, name, age FROM users LIMIT 10;",
				"SELECT id, name, age FROM users;",
				"SELECT id, name, age FROM users LIMIT 18446744073709551615 OFFSET 10;",
			},
			forbidMySQL: []string{
				"FROM users OFFSET 10;",
			},
			wantPGSubs: []string{
				"PERFORM id, name, age FROM users LIMIT 10;",
				"PERFORM id, name, age FROM users;",
				"PERFORM id, name, age FROM users OFFSET 10;",
			},
		},
		{
			name: "distinct_pluck_and_distinct_count_single_and_multi",
			gormSQL: func() string {
				return openDryRunMySQL(t).ToSQL(func(tx *gorm.DB) *gorm.DB {
					var cnt int64
					return tx.Model(&oraclePlainUser{}).Distinct("name").Count(&cnt)
				})
			},
			procBody: `
				var names []string
				var cnt1 int64
				var cnt2 int64
				_ = s.db.Model(&PlainUser{}).Distinct("name").Pluck("name", &names).Error
				_ = s.db.Model(&PlainUser{}).Distinct("name").Count(&cnt1).Error
				_ = s.db.Model(&PlainUser{}).Distinct("name", "age").Count(&cnt2).Error
				_ = cnt1
				_ = cnt2
				return nil
			`,
			wantOracleSubs: []string{"count(distinct", "name", "from users"},
			wantMySQLSubs: []string{
				"SELECT DISTINCT name FROM users;",
				"SELECT COUNT(DISTINCT name) INTO v_cnt1 FROM users;",
				"SELECT COUNT(DISTINCT name, age) INTO v_cnt2 FROM users;",
			},
			wantPGSubs: []string{
				"PERFORM DISTINCT name FROM users;",
				"SELECT COUNT(DISTINCT name) INTO v_cnt1 FROM users;",
				"SELECT COUNT(DISTINCT (name, age)) INTO v_cnt2 FROM users;",
			},
		},
		{
			name: "group_by_first_no_illegal_pk_order_by",
			gormSQL: func() string {
				return openDryRunMySQL(t).ToSQL(func(tx *gorm.DB) *gorm.DB {
					var res struct {
						Name  string
						Total float64
					}
					return tx.Model(&oraclePlainUser{}).Select("name, sum(age) as total").Group("name").First(&res)
				})
			},
			procBody: `
				var summary GroupSummary
				_ = s.db.Model(&User{}).Select("name, sum(age) as total").Where("name LIKE ?", "group%").Group("name").First(&summary).Error
				_ = summary.Total
				return nil
			`,
			wantOracleSubs: []string{"select name, sum(age) as total from users", "group by name", "limit 1"},
			wantMySQLSubs: []string{
				`SELECT name, sum(age) as total INTO v_summary_Name, v_summary_Total FROM users WHERE name LIKE "group%" AND deleted_at IS NULL GROUP BY name LIMIT 1;`,
			},
			forbidMySQL: []string{"ORDER BY id"},
			wantPGSubs: []string{
				`SELECT name, sum(age) as total INTO v_summary_Name, v_summary_Total FROM users WHERE name LIKE 'group%' AND deleted_at IS NULL GROUP BY name LIMIT 1;`,
			},
			forbidPG: []string{"ORDER BY id"},
		},
		{
			name: "association_preloading_joins_and_conditional_joins",
			gormSQL: func() string {
				return openDryRunMySQL(t).ToSQL(func(tx *gorm.DB) *gorm.DB {
					var users []oracleUser
					return tx.Joins("Company", tx.Where(&oracleCompany{Alive: true})).Find(&users)
				})
			},
			procRet: "([]User, error)",
			procBody: `
				var users []User
				_ = s.db.Joins("Company", s.db.Where(&Company{Alive: true})).Find(&users).Error
				return users, nil
			`,
			wantOracleSubs: []string{"left join companies company on users.company_id = company.id and company.alive = true", "users.deleted_at is null"},
			wantMySQLSubs: []string{
				"LEFT JOIN companies AS Company ON users.company_id = Company.id AND Company.alive = 1 WHERE users.deleted_at IS NULL;",
			},
			wantPGSubs: []string{
				"Company__id BIGINT, Company__name TEXT, Company__alive BOOLEAN",
				"LEFT JOIN companies AS Company ON users.company_id = Company.id AND Company.alive = TRUE WHERE users.deleted_at IS NULL;",
			},
		},
		{
			name: "inner_joins_association",
			gormSQL: func() string {
				return openDryRunMySQL(t).ToSQL(func(tx *gorm.DB) *gorm.DB {
					var users []oracleUser
					return tx.InnerJoins("Company").Find(&users)
				})
			},
			procRet: "([]User, error)",
			procBody: `
				var users []User
				_ = s.db.InnerJoins("Company").Find(&users).Error
				return users, nil
			`,
			wantOracleSubs: []string{"inner join companies company on users.company_id = company.id"},
			wantMySQLSubs: []string{
				"INNER JOIN companies AS Company ON users.company_id = Company.id WHERE users.deleted_at IS NULL;",
			},
			wantPGSubs: []string{
				"Company__id BIGINT, Company__name TEXT, Company__alive BOOLEAN",
				"INNER JOIN companies AS Company ON users.company_id = Company.id WHERE users.deleted_at IS NULL;",
			},
		},
		{
			name: "generics_joins_has_leftjoin_and_associationfrom_qualified_where",
			gormSQL: func() string {
				return extractGenericDryRunSQL(t, func(tx *gorm.DB) {
					_, _ = gorm.G[oracleUser](tx).Joins(clause.Has("Company"), nil).Find(ctx)
				})
			},
			procBody: `
				company := Company{Name: "Acme"}
				u := User{Name: "Alice", Company: Company{Name: "Acme"}}
				users1, err := gorm.G[User](s.db).Joins(clause.Has("Company"), nil).Find(ctx)
				if err != nil { return err }
				user2, err := gorm.G[User](s.db).Joins(clause.LeftJoin.Association("Company"), func(db gorm.JoinBuilder, joinTable clause.Table, curTable clause.Table) error {
					db.Where(map[string]any{"name": company.Name})
					return nil
				}).Where(map[string]any{"name": u.Name}).First(ctx)
				if err != nil { return err }
				users3, err := gorm.G[User](s.db).Joins(clause.LeftJoin.AssociationFrom("Company", gorm.G[Company](s.db).Select("Name")).As("t"), func(db gorm.JoinBuilder, joinTable clause.Table, curTable clause.Table) error {
					db.Where("?.name = ?", joinTable, u.Company.Name)
					return nil
				}).Find(ctx)
				if err != nil { return err }
				_ = users1
				_ = user2.Name
				_ = users3
				return nil
			`,
			wantOracleSubs: []string{"inner join companies company on users.company_id = company.id"},
			wantMySQLSubs: []string{
				"INNER JOIN companies AS Company ON users.company_id = Company.id WHERE users.deleted_at IS NULL;",
				"LEFT JOIN companies AS Company ON users.company_id = Company.id AND Company.name = v_company_Name WHERE users.name = v_u_Name AND users.deleted_at IS NULL ORDER BY users.id ASC LIMIT 1;",
				"LEFT JOIN (SELECT name FROM companies) AS t ON t.name = v_u_Company_Name WHERE users.deleted_at IS NULL;",
			},
			wantPGSubs: []string{
				"INNER JOIN companies AS Company ON users.company_id = Company.id WHERE users.deleted_at IS NULL;",
				"LEFT JOIN companies AS Company ON users.company_id = Company.id AND Company.name = v_company_Name WHERE users.name = v_u_Name AND users.deleted_at IS NULL ORDER BY users.id ASC LIMIT 1;",
				"LEFT JOIN (SELECT name FROM companies) AS t ON t.name = v_u_Company_Name WHERE users.deleted_at IS NULL;",
			},
		},
		{
			name: "generics_joins_associationfrom_dryrun_oracle",
			gormSQL: func() string {
				return extractGenericDryRunSQL(t, func(tx *gorm.DB) {
					u := oracleUser{Company: oracleCompany{Name: "Acme"}}
					sub := gorm.G[oracleCompany](openDryRunMySQL(t).Session(&gorm.Session{NewDB: true, Initialized: true, DryRun: true})).Select("Name")
					_, _ = gorm.G[oracleUser](tx).Joins(clause.LeftJoin.AssociationFrom("Company", sub).As("t"), func(db gorm.JoinBuilder, joinTable clause.Table, curTable clause.Table) error {
						db.Where("?.name = ?", joinTable, u.Company.Name)
						return nil
					}).Find(ctx)
				})
			},
			procRet: "([]User, error)",
			procBody: `
				u := User{Company: Company{Name: "Acme"}}
				users, err := gorm.G[User](s.db).Joins(clause.LeftJoin.AssociationFrom("Company", gorm.G[Company](s.db).Select("Name")).As("t"), func(db gorm.JoinBuilder, joinTable clause.Table, curTable clause.Table) error {
					db.Where("?.name = ?", joinTable, u.Company.Name)
					return nil
				}).Find(ctx)
				return users, err
			`,
			wantOracleSubs: []string{"left join (select name from companies) as t on t.name = 'acme'", "users.deleted_at is null"},
			wantMySQLSubs: []string{
				"SELECT users.id, users.name, users.age, users.company_id, users.updated_at, users.deleted_at, t.name AS t__name FROM users LEFT JOIN (SELECT name FROM companies) AS t ON t.name = v_u_Company_Name WHERE users.deleted_at IS NULL;",
			},
			wantPGSubs: []string{
				"t__name TEXT",
				"RETURN QUERY SELECT users.id::BIGINT, users.name::TEXT, users.age::SMALLINT, users.company_id::BIGINT, users.updated_at::TIMESTAMP, users.deleted_at::TIMESTAMP, t.name::TEXT AS t__name FROM users LEFT JOIN (SELECT name FROM companies) AS t ON t.name = v_u_Company_Name WHERE users.deleted_at IS NULL;",
			},
		},
		{
			name: "generics_joins_leftjoin_reassignment_oracle",
			gormSQL: func() string {
				return extractGenericDryRunSQL(t, func(tx *gorm.DB) {
					company := oracleCompany{Name: "Acme"}
					u := oracleUser{Name: "Alice"}
					_, _ = gorm.G[oracleUser](tx).Joins(clause.LeftJoin.Association("Company"), func(db gorm.JoinBuilder, joinTable clause.Table, curTable clause.Table) error {
						db.Where(map[string]any{"name": company.Name})
						return nil
					}).Where(map[string]any{"name": u.Name}).First(ctx)
				})
			},
			procBody: `
				var user User
				var err error
				company := Company{Name: "Acme"}
				user, err = gorm.G[User](s.db).Joins(clause.LeftJoin.Association("Company"), func(db gorm.JoinBuilder, joinTable clause.Table, curTable clause.Table) error {
					db.Where(map[string]any{"name": company.Name})
					return nil
				}).Where(map[string]any{"name": user.Name}).First(ctx)
				if err != nil { return err }
				_ = user.Name
				return nil
			`,
			wantOracleSubs: []string{"left join companies company on users.company_id = company.id and company.name = 'acme'", "users.name = 'alice'", "users.deleted_at is null", "limit 1"},
			wantMySQLSubs: []string{
				"LEFT JOIN companies AS Company ON users.company_id = Company.id AND Company.name = v_company_Name WHERE users.name = v_user_Name AND users.deleted_at IS NULL ORDER BY users.id ASC LIMIT 1;",
			},
			wantPGSubs: []string{
				"LEFT JOIN companies AS Company ON users.company_id = Company.id AND Company.name = v_company_Name WHERE users.name = v_user_Name AND users.deleted_at IS NULL ORDER BY users.id ASC LIMIT 1;",
			},
		},
		{
			name: "derived_table_subquery_in_joins",
			gormSQL: func() string {
				fresh := openDryRunMySQL(t)
				return fresh.ToSQL(func(tx *gorm.DB) *gorm.DB {
					q := openDryRunMySQL(t).Table("orders").
						Select("MAX(orders.finished_at) as latest").
						Joins("left join users u on orders.user_id = u.id").
						Where("u.age > ?", 18).
						Group("orders.user_id")
					var results []oracleOrder
					return tx.Model(&oracleOrder{}).
						Joins("join (?) q on orders.finished_at = q.latest", q).
						Scan(&results)
				})
			},
			procRet: "([]Order, error)",
			procBody: `
				var results []Order
				query := s.db.Table("orders").
					Select("MAX(orders.finished_at) as latest").
					Joins("left join users u on orders.user_id = u.id").
					Where("u.age > ?", 18).
					Group("orders.user_id")
				_ = s.db.Model(&Order{}).
					Joins("join (?) q on orders.finished_at = q.latest", query).
					Scan(&results).Error
				return results, nil
			`,
			wantOracleSubs: []string{"from orders join (select max(orders.finished_at) as latest from orders left join users u on orders.user_id = u.id where u.age > 18 group by orders.user_id) q on orders.finished_at = q.latest"},
			wantMySQLSubs: []string{
				"SELECT orders.id, orders.user_id, orders.amount, orders.finished_at, orders.created_at FROM orders join (SELECT MAX(orders.finished_at) as latest FROM orders left join users u on orders.user_id = u.id WHERE u.age > 18 GROUP BY orders.user_id) q on orders.finished_at = q.latest;",
			},
			wantPGSubs: []string{
				"RETURN QUERY SELECT orders.id::BIGINT, orders.user_id::BIGINT, orders.amount::NUMERIC, orders.finished_at::TIMESTAMP, orders.created_at::TIMESTAMP FROM orders join (SELECT MAX(orders.finished_at) as latest FROM orders left join users u on orders.user_id = u.id WHERE u.age > 18 GROUP BY orders.user_id) q on orders.finished_at = q.latest;",
			},
		},
		{
			name: "inline_conditions_string_slice_struct_map_and_distinct",
			gormSQL: func() string {
				return openDryRunMySQL(t).ToSQL(func(tx *gorm.DB) *gorm.DB {
					var users []oraclePlainUser
					return tx.Distinct("name", "age").
						Where([]int64{20, 21, 22}).
						Not("name", []string{"jinzhu", "jinzhu 2"}).
						Or(map[string]interface{}{"name": "jinzhu 2", "age": 18}).
						Order("name, age desc").
						Find(&users, "name <> ? AND age > ?", "bob", 20)
				})
			},
			procRet: "([]PlainUser, error)",
			procBody: `
				var users []PlainUser
				_ = s.db.Distinct("name", "age").
					Where([]int64{20, 21, 22}).
					Not("name", []string{"jinzhu", "jinzhu 2"}).
					Or(map[string]interface{}{"name": "jinzhu 2", "age": 18}).
					Order("name, age desc").
					Find(&users, "name <> ? AND age > ?", "bob", 20).Error
				return users, nil
			`,
			wantOracleSubs: []string{"select distinct name,age from users", "in (20,21,22)", "name not in ('jinzhu','jinzhu 2')", "or", "name <> 'bob' and age > 20", "order by name, age desc"},
			wantMySQLSubs: []string{
				`SELECT DISTINCT name, age FROM users WHERE (id IN (20, 21, 22) AND name NOT IN ("jinzhu", "jinzhu 2") OR (name = "jinzhu 2" AND age = 18)) AND name <> "bob" AND age > 20 ORDER BY name, age desc;`,
			},
			wantPGSubs: []string{
				`RETURNS TABLE(name TEXT, age SMALLINT)`,
				`RETURN QUERY SELECT DISTINCT name::TEXT, age::SMALLINT FROM users WHERE (id IN (20, 21, 22) AND name NOT IN ('jinzhu', 'jinzhu 2') OR (name = 'jinzhu 2' AND age = 18)) AND name <> 'bob' AND age > 20 ORDER BY name, age desc;`,
			},
		},
		{
			name: "custom_fk_references_coalesce_and_embedded_gorm_model",
			gormSQL: func() string {
				return openDryRunMySQL(t).ToSQL(func(tx *gorm.DB) *gorm.DB {
					var users []oraclePlainUser
					return tx.Select("COALESCE(age, ?)", 42).Find(&users, []int{1, 2, 3})
				})
			},
			procBody: `
				var users []PlainUser
				var emps []Employee
				_ = s.db.Select("COALESCE(age, ?)", 42).Find(&users, []int{1, 2, 3}).Error
				_ = s.db.Joins("Dept").Find(&emps).Error
				return nil
			`,
			wantOracleSubs: []string{"select coalesce(age, 42) from users", "in (1,2,3)"},
			wantMySQLSubs: []string{
				"SELECT COALESCE(age, 42) FROM users WHERE id IN (1, 2, 3);",
				"LEFT JOIN departments AS Dept ON employees.dept_code = Dept.code WHERE employees.deleted_at IS NULL;",
			},
			wantPGSubs: []string{
				"PERFORM COALESCE(age, 42) FROM users WHERE id IN (1, 2, 3);",
				"LEFT JOIN departments AS Dept ON employees.dept_code = Dept.code WHERE employees.deleted_at IS NULL;",
			},
		},
	}

	var srcBuf strings.Builder
	srcBuf.WriteString(`package testpkg

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var _ = errors.Is
var _ *sql.Rows
var _ time.Time

type Company struct {
	ID    uint
	Name  string
	Alive bool
}

type User struct {
	ID        uint
	Name      string
	Age       uint8
	CompanyID uint
	Company   Company
	UpdatedAt time.Time
	DeletedAt gorm.DeletedAt
}

type PlainUser struct {
	ID   uint
	Name string
	Age  uint8
}

func (PlainUser) TableName() string { return "users" }

type Language struct {
	Code string
	Name string
}

type Order struct {
	ID         uint
	UserID     uint
	Amount     float64
	FinishedAt time.Time
	CreatedAt  time.Time
}

type GroupSummary struct {
	Name  string
	Total float64
}

type Department struct {
	ID   uint
	Code string
	Name string
}

type Employee struct {
	gorm.Model
	Name     string
	DeptCode string
	Dept     Department ` + "`gorm:\"foreignKey:DeptCode;references:Code\"`" + `
}

type Svc struct {
	db *gorm.DB
}
`)

	for _, tc := range cases {
		retSig := tc.procRet
		if retSig == "" {
			retSig = "error"
		}
		srcBuf.WriteString("\n//gorm:procedure\n")
		srcBuf.WriteString("func (s *Svc) Case_" + tc.name + "(ctx context.Context) " + retSig + " {\n")
		srcBuf.WriteString(tc.procBody)
		srcBuf.WriteString("\n}\n")
	}

	srcBuf.WriteString(`
//gorm:procedure
func (s *Svc) RowsAffectedAndErrCheck(ctx context.Context) (int64, error) {
	var user PlainUser
	result := s.db.First(&user)
	if errors.Is(result.Error, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if result.Error != nil {
		return 0, result.Error
	}
	return result.RowsAffected, nil
}

//gorm:procedure
func (s *Svc) ErrRecordNotFoundOnBareErr(ctx context.Context) (int64, error) {
	u1, err := gorm.G[PlainUser](s.db).First(ctx)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	var u2 PlainUser
	if err := s.db.Take(&u2).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	_ = u1.Name
	return int64(u2.ID), nil
}

//gorm:procedure
func (s *Svc) NonNotFoundErrorsIsNotMisclassified(ctx context.Context) (int64, error) {
	var user PlainUser
	result := s.db.First(&user)
	if errors.Is(result.Error, gorm.ErrInvalidTransaction) {
		return -1, nil
	}
	return int64(user.ID), nil
}

//gorm:procedure
func (s *Svc) GroupByRowsCursorWithInnerSelectInto(ctx context.Context) (float64, error) {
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
	var bonus float64
	for rows.Next() {
		if err := rows.Scan(&dt, &total); err != nil {
			return 0, err
		}
		_ = s.db.Table("bonuses").Select("amount").Where("dt = ?", dt).Scan(&bonus).Error
		grandTotal = grandTotal + total + bonus
	}
	return grandTotal, nil
}

//gorm:procedure
func (s *Svc) OverwrittenReturnSliceDedup(ctx context.Context) ([]PlainUser, error) {
	var users []PlainUser
	_ = s.db.Where("age > ?", 10).Find(&users).Error
	_ = s.db.Where("age > ?", 20).Find(&users).Error
	if err := s.db.Where("age > ?", 30).Find(&users).Error; err != nil {
		return nil, err
	}
	return users, nil
}

//gorm:procedure
func (s *Svc) UnscopedSoftDelete(ctx context.Context) ([]User, error) {
	var users []User
	if err := s.db.Unscoped().Find(&users).Error; err != nil {
		return nil, err
	}
	return users, nil
}
`)

	procs, err := parser.ParseSource(map[string]string{"oracle_cases.go": srcBuf.String()})
	if err != nil {
		t.Fatalf("ParseSource failed: %v", err)
	}
	procMap := make(map[string]*parser.Procedure)
	for _, p := range procs {
		if err := parser.Validate(p); err != nil {
			t.Fatalf("Validate(%s) failed: %v", p.Name, err)
		}
		procMap[p.Name] = p
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			oracleRaw := tc.gormSQL()
			oracleNorm := normalizeSQLForOracle(oracleRaw)
			for _, sub := range tc.wantOracleSubs {
				if !strings.Contains(oracleNorm, sub) {
					t.Errorf("GORM DryRun oracle SQL did not contain %q.\nOracle raw: %s\nOracle norm: %s", sub, oracleRaw, oracleNorm)
				}
			}

			proc := procMap["Case_"+tc.name]
			if proc == nil {
				t.Fatalf("procedure Case_%s not found", tc.name)
			}
			mySQL, err := ToMySQL(proc, "orcl")
			if err != nil {
				t.Fatalf("ToMySQL failed: %v", err)
			}
			myCompact := collapseSQLSpace(mySQL)
			for _, want := range tc.wantMySQLSubs {
				if !strings.Contains(myCompact, collapseSQLSpace(want)) {
					t.Errorf("MySQL output missing %q.\nOracle: %s\nGot MySQL:\n%s", want, oracleRaw, mySQL)
				}
			}
			for _, forbid := range tc.forbidMySQL {
				if strings.Contains(myCompact, collapseSQLSpace(forbid)) {
					t.Errorf("MySQL output contains forbidden %q.\nGot MySQL:\n%s", forbid, mySQL)
				}
			}

			pgSQL, err := ToPostgres(proc, "orcl")
			if err != nil {
				t.Fatalf("ToPostgres failed: %v", err)
			}
			assertPostgresReturnsTableParity(t, pgSQL)
			pgCompact := collapseSQLSpace(pgSQL)
			for _, want := range tc.wantPGSubs {
				if !strings.Contains(pgCompact, collapseSQLSpace(want)) {
					t.Errorf("Postgres output missing %q.\nOracle: %s\nGot Postgres:\n%s", want, oracleRaw, pgSQL)
				}
			}
			for _, forbid := range tc.forbidPG {
				if strings.Contains(pgCompact, collapseSQLSpace(forbid)) {
					t.Errorf("Postgres output contains forbidden %q.\nGot Postgres:\n%s", forbid, pgSQL)
				}
			}
		})
	}

	t.Run("rows_affected_and_err_record_not_found", func(t *testing.T) {
		p := procMap["RowsAffectedAndErrCheck"]
		mySQL, err := ToMySQL(p, "ra1")
		if err != nil {
			t.Fatalf("ToMySQL failed: %v", err)
		}
		for _, want := range []string{
			"DECLARE v_result_RowsAffected BIGINT DEFAULT 0;",
			"SELECT id, name, age INTO v_user_ID, v_user_Name, v_user_Age FROM users ORDER BY id ASC LIMIT 1;",
			"SET v_result_RowsAffected = FOUND_ROWS();",
			"IF v_result_RowsAffected = 0 THEN",
			"SELECT v_result_RowsAffected AS result;",
		} {
			if !strings.Contains(mySQL, want) {
				t.Errorf("MySQL RowsAffected missing %q.\nGot:\n%s", want, mySQL)
			}
		}

		pgSQL, err := ToPostgres(p, "ra1")
		if err != nil {
			t.Fatalf("ToPostgres failed: %v", err)
		}
		assertPostgresReturnsTableParity(t, pgSQL)
		for _, want := range []string{
			"v_result_RowsAffected BIGINT := 0;",
			"GET DIAGNOSTICS v_result_RowsAffected = ROW_COUNT;",
			"IF v_result_RowsAffected = 0 THEN",
			"RETURN QUERY SELECT (0)::BIGINT AS result;",
			"RETURN QUERY SELECT (v_result_RowsAffected)::BIGINT AS result;",
		} {
			if !strings.Contains(pgSQL, want) {
				t.Errorf("Postgres RowsAffected missing %q.\nGot:\n%s", want, pgSQL)
			}
		}
	})

	t.Run("errors_is_bare_err_and_non_notfound_sentinel", func(t *testing.T) {
		p := procMap["ErrRecordNotFoundOnBareErr"]
		mySQL, err := ToMySQL(p, "be1")
		if err != nil {
			t.Fatalf("ToMySQL failed: %v", err)
		}
		for _, want := range []string{
			"DECLARE v_err_RowsAffected BIGINT DEFAULT 0;",
			"SET v_err_RowsAffected = FOUND_ROWS();",
			"IF v_err_RowsAffected = 0 THEN",
		} {
			if !strings.Contains(mySQL, want) {
				t.Errorf("MySQL ErrRecordNotFoundOnBareErr missing %q.\nGot:\n%s", want, mySQL)
			}
		}
		if strings.Count(mySQL, "SET v_err_RowsAffected = FOUND_ROWS();") < 2 {
			t.Errorf("MySQL expected v_err_RowsAffected capture after both Generics First and Traditional Take.\nGot:\n%s", mySQL)
		}

		pgSQL, err := ToPostgres(p, "be1")
		if err != nil {
			t.Fatalf("ToPostgres failed: %v", err)
		}
		assertPostgresReturnsTableParity(t, pgSQL)
		for _, want := range []string{
			"v_err_RowsAffected BIGINT := 0;",
			"GET DIAGNOSTICS v_err_RowsAffected = ROW_COUNT;",
			"IF v_err_RowsAffected = 0 THEN",
		} {
			if !strings.Contains(pgSQL, want) {
				t.Errorf("Postgres ErrRecordNotFoundOnBareErr missing %q.\nGot:\n%s", want, pgSQL)
			}
		}
		if strings.Count(pgSQL, "GET DIAGNOSTICS v_err_RowsAffected = ROW_COUNT;") < 2 {
			t.Errorf("Postgres expected v_err_RowsAffected capture after both Generics First and Traditional Take.\nGot:\n%s", pgSQL)
		}

		// Non-ErrRecordNotFound sentinel must NOT trigger RowsAffected = 0
		pOther := procMap["NonNotFoundErrorsIsNotMisclassified"]
		myOther, err := ToMySQL(pOther, "be2")
		if err != nil {
			t.Fatalf("ToMySQL(NonNotFound) failed: %v", err)
		}
		if strings.Contains(myOther, "v_result_RowsAffected") {
			t.Errorf("MySQL must NOT map errors.Is(result.Error, gorm.ErrInvalidTransaction) to RowsAffected.\nGot:\n%s", myOther)
		}
		pgOther, err := ToPostgres(pOther, "be2")
		if err != nil {
			t.Fatalf("ToPostgres(NonNotFound) failed: %v", err)
		}
		if strings.Contains(pgOther, "v_result_RowsAffected") {
			t.Errorf("Postgres must NOT map errors.Is(result.Error, gorm.ErrInvalidTransaction) to RowsAffected.\nGot:\n%s", pgOther)
		}
	})

	t.Run("rows_cursor_with_inner_select_into_resets_done_before_fetch", func(t *testing.T) {
		p := procMap["GroupByRowsCursorWithInnerSelectInto"]
		mySQL, err := ToMySQL(p, "cur1")
		if err != nil {
			t.Fatalf("ToMySQL failed: %v", err)
		}
		myCompact := collapseSQLSpace(mySQL)
		for _, want := range []string{
			"DECLARE v_done_rows BOOLEAN DEFAULT FALSE;",
			"DECLARE cur_rows CURSOR FOR SELECT date(created_at) as date, sum(amount) as total FROM orders GROUP BY date(created_at) HAVING sum(amount) > 100;",
			"DECLARE CONTINUE HANDLER FOR NOT FOUND SET v_done_rows = TRUE;",
			"OPEN cur_rows;",
			"cur_rows_loop: LOOP",
			"SET v_done_rows = FALSE;",
			"FETCH cur_rows INTO v_dt, v_total;",
			"IF v_done_rows THEN",
			"LEAVE cur_rows_loop;",
			"SELECT amount INTO v_bonus FROM bonuses WHERE dt = v_dt;",
			"SET v_grandTotal = v_grandTotal + v_total + v_bonus;",
			"END LOOP cur_rows_loop;",
			"CLOSE cur_rows;",
			"SELECT v_grandTotal AS result;",
		} {
			if !strings.Contains(myCompact, collapseSQLSpace(want)) {
				t.Errorf("MySQL Rows cursor missing %q.\nGot:\n%s", want, mySQL)
			}
		}
		idxVar := strings.Index(mySQL, "DECLARE v_done_rows")
		idxCur := strings.Index(mySQL, "DECLARE cur_rows CURSOR")
		idxHandler := strings.Index(mySQL, "DECLARE CONTINUE HANDLER")
		idxLoop := strings.Index(mySQL, "cur_rows_loop: LOOP")
		idxReset := strings.Index(mySQL, "SET v_done_rows = FALSE;")
		idxFetch := strings.Index(mySQL, "FETCH cur_rows INTO")
		if !(idxVar < idxCur && idxCur < idxHandler && idxHandler < idxLoop && idxLoop < idxReset && idxReset < idxFetch) {
			t.Errorf("MySQL cursor ordering violated (var=%d, cur=%d, handler=%d, loop=%d, reset=%d, fetch=%d).\nGot:\n%s",
				idxVar, idxCur, idxHandler, idxLoop, idxReset, idxFetch, mySQL)
		}

		pgSQL, err := ToPostgres(p, "cur1")
		if err != nil {
			t.Fatalf("ToPostgres failed: %v", err)
		}
		assertPostgresReturnsTableParity(t, pgSQL)
		pgCompact := collapseSQLSpace(pgSQL)
		for _, want := range []string{
			"v_rec_rows RECORD;",
			"FOR v_rec_rows IN SELECT date(created_at) as date, sum(amount) as total FROM orders GROUP BY date(created_at) HAVING sum(amount) > 100 LOOP",
			"v_dt := v_rec_rows.date;",
			"v_total := v_rec_rows.total;",
			"SELECT amount INTO v_bonus FROM bonuses WHERE dt = v_dt;",
			"v_grandTotal := v_grandTotal + v_total + v_bonus;",
			"END LOOP;",
			"RETURN QUERY SELECT (v_grandTotal)::NUMERIC AS result;",
		} {
			if !strings.Contains(pgCompact, collapseSQLSpace(want)) {
				t.Errorf("Postgres Rows cursor missing %q.\nGot:\n%s", want, pgSQL)
			}
		}
	})

	t.Run("overwritten_return_slice_dedup_postgres", func(t *testing.T) {
		p := procMap["OverwrittenReturnSliceDedup"]
		pgSQL, err := ToPostgres(p, "ov1")
		if err != nil {
			t.Fatalf("ToPostgres failed: %v", err)
		}
		assertPostgresReturnsTableParity(t, pgSQL)
		if strings.Count(pgSQL, "RETURN QUERY SELECT") != 1 {
			t.Errorf("Postgres expected exactly 1 RETURN QUERY SELECT (overwritten calls must use PERFORM).\nGot:\n%s", pgSQL)
		}
		for _, want := range []string{
			"PERFORM id, name, age FROM users WHERE age > 10;",
			"PERFORM id, name, age FROM users WHERE age > 20;",
			"RETURN QUERY SELECT id::BIGINT, name::TEXT, age::SMALLINT FROM users WHERE age > 30;",
		} {
			if !strings.Contains(pgSQL, want) {
				t.Errorf("Postgres OverwrittenReturnSliceDedup missing %q.\nGot:\n%s", want, pgSQL)
			}
		}
	})

	t.Run("unscoped_suppresses_deleted_at", func(t *testing.T) {
		p := procMap["UnscopedSoftDelete"]
		mySQL, err := ToMySQL(p, "unsc")
		if err != nil {
			t.Fatalf("ToMySQL failed: %v", err)
		}
		if strings.Contains(mySQL, "deleted_at IS NULL") {
			t.Errorf("MySQL Unscoped() must not emit deleted_at IS NULL.\nGot:\n%s", mySQL)
		}
		pgSQL, err := ToPostgres(p, "unsc")
		if err != nil {
			t.Fatalf("ToPostgres failed: %v", err)
		}
		assertPostgresReturnsTableParity(t, pgSQL)
		if strings.Contains(pgSQL, "deleted_at IS NULL") {
			t.Errorf("Postgres Unscoped() must not emit deleted_at IS NULL.\nGot:\n%s", pgSQL)
		}
	})
}

// TestDeferValidationStrictness ensures defer rows.Close() is allowed while arbitrary defers
// (and non-*sql.Rows Close defers) are still strictly rejected, and ctx := context.Background() is elided.
func TestDeferValidationStrictness(t *testing.T) {
	badDeferSrc := `package testpkg
import (
	"context"
	"gorm.io/gorm"
)
type Svc struct { db *gorm.DB }
//gorm:procedure
func (s *Svc) BadDefer(ctx context.Context) error {
	defer func() {}()
	return nil
}
`
	procs, err := parser.ParseSource(map[string]string{"bad_defer.go": badDeferSrc})
	if err != nil {
		t.Fatalf("ParseSource failed: %v", err)
	}
	if err := parser.Validate(procs[0]); err == nil {
		t.Fatalf("expected Validate to reject arbitrary defer statement, got nil")
	}

	badFileCloseSrc := `package testpkg
import (
	"context"
	"os"
	"gorm.io/gorm"
)
type Svc struct { db *gorm.DB }
//gorm:procedure
func (s *Svc) BadFileClose(ctx context.Context, f *os.File) error {
	defer f.Close()
	return nil
}
`
	procs2, err := parser.ParseSource(map[string]string{"bad_file_close.go": badFileCloseSrc})
	if err != nil {
		t.Fatalf("ParseSource(bad_file_close) failed: %v", err)
	}
	if err := parser.Validate(procs2[0]); err == nil {
		t.Fatalf("expected Validate to reject defer f.Close() on non-*sql.Rows, got nil")
	}

	ctxBgSrc := `package testpkg
import (
	"context"
	"gorm.io/gorm"
)
type Item struct {
	ID   uint
	Name string
}
type Svc struct { db *gorm.DB }
//gorm:procedure
func (s *Svc) NoCtxParamProc() error {
	ctx := context.Background()
	item, err := gorm.G[Item](s.db).Where("id = ?", "uuid-str").First(ctx)
	if err != nil { return err }
	_ = item.Name
	return nil
}
`
	procs3, err := parser.ParseSource(map[string]string{"ctx_bg.go": ctxBgSrc})
	if err != nil {
		t.Fatalf("ParseSource(ctx_bg) failed: %v", err)
	}
	if err := parser.Validate(procs3[0]); err != nil {
		t.Fatalf("Validate(NoCtxParamProc) failed: %v", err)
	}
	myCtxBg, err := ToMySQL(procs3[0], "ctx1")
	if err != nil {
		t.Fatalf("ToMySQL(NoCtxParamProc) failed: %v", err)
	}
	if strings.Contains(myCtxBg, "v_ctx") {
		t.Errorf("MySQL must not emit v_ctx for ctx := context.Background().\nGot:\n%s", myCtxBg)
	}
	if !strings.Contains(myCtxBg, `SELECT id, name INTO v_item_ID, v_item_Name FROM items WHERE id = "uuid-str" ORDER BY id ASC LIMIT 1;`) {
		t.Errorf("MySQL NoCtxParamProc mismatch.\nGot:\n%s", myCtxBg)
	}
	pgCtxBg, err := ToPostgres(procs3[0], "ctx1")
	if err != nil {
		t.Fatalf("ToPostgres(NoCtxParamProc) failed: %v", err)
	}
	if strings.Contains(pgCtxBg, "v_ctx") {
		t.Errorf("Postgres must not emit v_ctx for ctx := context.Background().\nGot:\n%s", pgCtxBg)
	}
	if !strings.Contains(pgCtxBg, `SELECT id, name INTO v_item_ID, v_item_Name FROM items WHERE id = 'uuid-str' ORDER BY id ASC LIMIT 1;`) {
		t.Errorf("Postgres NoCtxParamProc mismatch.\nGot:\n%s", pgCtxBg)
	}
}
