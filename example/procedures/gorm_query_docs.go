package procedures

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// QueryCompany is the Company model used across GORM Query documentation examples.
type QueryCompany struct {
	ID    uint   `gorm:"column:id;primaryKey"`
	Name  string `gorm:"column:name"`
	Alive bool   `gorm:"column:alive"`
}

func (QueryCompany) TableName() string { return "companies" }

// QueryUser is the User model (with gorm.DeletedAt soft-delete & Company association)
// matching https://gorm.io/docs/query.html.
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

// QueryUUIDUser is a string-PK model for UUID primary key queries (compatible with PostgreSQL TEXT = TEXT).
type QueryUUIDUser struct {
	ID        string         `gorm:"column:id;primaryKey"`
	Name      string         `gorm:"column:name"`
	DeletedAt gorm.DeletedAt `gorm:"column:deleted_at"`
}

func (QueryUUIDUser) TableName() string { return "uuid_users" }

// QueryLanguage has no primaryKey / id field so First/Last fall back to its first field (code).
type QueryLanguage struct {
	Code string `gorm:"column:code"`
	Name string `gorm:"column:name"`
}

func (QueryLanguage) TableName() string { return "languages" }

// QueryOrder is the Order model used for Group/Having/Rows/Derived-Table examples.
type QueryOrder struct {
	ID         uint      `gorm:"column:id;primaryKey"`
	UserID     uint      `gorm:"column:user_id"`
	Amount     float64   `gorm:"column:amount"`
	FinishedAt time.Time `gorm:"column:finished_at"`
	CreatedAt  time.Time `gorm:"column:created_at"`
}

func (QueryOrder) TableName() string { return "orders" }

// QueryOrderSummary holds aggregated Group By / Having scan results.
type QueryOrderSummary struct {
	Name  string  `gorm:"column:name"`
	Total float64 `gorm:"column:total"`
}

// QueryUserScanResult holds Scan() query builder & raw SQL results.
type QueryUserScanResult struct {
	Name  string `gorm:"column:name"`
	Age   int    `gorm:"column:age"`
	Email string `gorm:"column:email"`
}

// QueryDocsService demonstrates all official GORM Query documentation patterns.
type QueryDocsService struct {
	db *gorm.DB
}

func NewQueryDocsService(db *gorm.DB) *QueryDocsService {
	return &QueryDocsService{db: db}
}

// 1. Retrieving a single object (Generics API, Traditional API, First/Take/Last,
// no-PK Language struct, Table alias + Join + First vs Take, map destination).
//
//gorm:procedure
func (s *QueryDocsService) QuerySingleObject(ctx context.Context) error {
	// Generics API: First, Take, Last
	u1, err := gorm.G[QueryUser](s.db).First(ctx)
	if err != nil {
		return err
	}
	u2, err := gorm.G[QueryUser](s.db).Take(ctx)
	if err != nil {
		return err
	}
	u3, err := gorm.G[QueryUser](s.db).Last(ctx)
	if err != nil {
		return err
	}

	// Traditional API: First, Take, Last + map destination
	var user QueryUser
	result := s.db.First(&user)
	if errors.Is(result.Error, gorm.ErrRecordNotFound) {
		return nil
	}
	if result.Error != nil {
		return result.Error
	}
	_ = result.RowsAffected

	_ = s.db.Take(&user).Error
	_ = s.db.Last(&user).Error

	mapResult := map[string]interface{}{}
	_ = s.db.Model(&QueryUser{}).First(&mapResult).Error
	_ = s.db.Table("users").Take(&mapResult).Error

	// Model without primary key orders by first field (code)
	_ = s.db.First(&QueryLanguage{}).Error
	var lang QueryLanguage
	_ = s.db.Last(&lang).Error

	// Table alias + Join + explicit Order: First appends PK ordering, Take does not
	var joinFirst QueryLanguage
	var joinTake QueryLanguage
	_ = s.db.Table("languages l").
		Joins("JOIN user_languages ul ON ul.language_code = l.code").
		Order("l.name DESC").
		First(&joinFirst).Error
	_ = s.db.Table("languages l").
		Joins("JOIN user_languages ul ON ul.language_code = l.code").
		Order("l.name DESC").
		Take(&joinTake).Error

	_ = u1.Name
	_ = u2.Name
	_ = u3.Name
	_ = lang.Name
	_ = joinFirst.Name
	_ = joinTake.Name
	return nil
}

// 2. Retrieving objects with primary key (Generics + Traditional + numeric/string/slice/UUID
// + pre-populated PK + gorm.DeletedAt soft-delete + Unscoped).
//
//gorm:procedure
func (s *QueryDocsService) QueryByPrimaryKey(ctx context.Context, uuid string) ([]QueryUser, error) {
	// Generics API
	u1, err := gorm.G[QueryUser](s.db).Where("id = ?", 10).First(ctx)
	if err != nil {
		return nil, err
	}
	u2, err := gorm.G[QueryUser](s.db).Where("id = ?", "10").First(ctx)
	if err != nil {
		return nil, err
	}
	u3, err := gorm.G[QueryUUIDUser](s.db).Where("id = ?", uuid).First(ctx)
	if err != nil {
		return nil, err
	}

	// Traditional API with numeric/string/UUID primary keys
	var user QueryUser
	var uuidUser QueryUUIDUser
	_ = s.db.First(&user, 10).Error
	_ = s.db.First(&user, "10").Error
	_ = s.db.First(&uuidUser, "id = ?", uuid).Error

	// Pre-populated PK on destination & Model(QueryUser{ID: 10})
	var preUser = QueryUser{ID: 10}
	_ = s.db.First(&preUser).Error
	var preUser2 = QueryUser{ID: 10}
	_ = s.db.Where("id = ?", 20).First(&preUser2).Error
	var preModelResult QueryUser
	_ = s.db.Model(QueryUser{ID: 10}).First(&preModelResult).Error

	// Unscoped bypasses gorm.DeletedAt filter
	_ = s.db.Unscoped().First(&user, 10).Error

	// Generics Find with slice IN ? (sole returned result set)
	users, err := gorm.G[QueryUser](s.db).Where("id IN ?", []int{1, 2, 3}).Find(ctx)
	if err != nil {
		return nil, err
	}

	_ = u1.Name
	_ = u2.Name
	_ = u3.Name
	_ = uuidUser.Name
	_ = preUser.Name
	_ = preUser2.Name
	_ = preModelResult.Name
	return users, nil
}

// 3. Retrieving all objects with Find(&users) + RowsAffected.
//
//gorm:procedure
func (s *QueryDocsService) QueryAllObjects(ctx context.Context) ([]QueryUser, error) {
	var users []QueryUser
	result := s.db.Find(&users)
	if result.Error != nil {
		return nil, result.Error
	}
	_ = result.RowsAffected
	return users, nil
}

// 4. Conditions: String (including BETWEEN ? AND ?), Struct & Map (including zero values
// & explicit search fields), Inline, Not, and Or conditions.
//
//gorm:procedure
func (s *QueryDocsService) QueryConditions(ctx context.Context, lastWeek time.Time, today time.Time) error {
	var user QueryUser
	var users []QueryUser

	// String conditions
	_ = s.db.Where("name = ?", "jinzhu").First(&user).Error
	_ = s.db.Where("name <> ?", "jinzhu").Find(&users).Error
	_ = s.db.Where("name IN ?", []string{"jinzhu", "jinzhu 2"}).Find(&users).Error
	_ = s.db.Where("name LIKE ?", "%jin%").Find(&users).Error
	_ = s.db.Where("name = ? AND age >= ?", "jinzhu", 22).Find(&users).Error
	_ = s.db.Where("updated_at > ?", lastWeek).Find(&users).Error
	_ = s.db.Where("updated_at BETWEEN ? AND ?", lastWeek, today).Find(&users).Error

	// Struct & Map conditions (struct skips zero values; map includes zero values; explicit struct search fields)
	_ = s.db.Where(&QueryUser{Name: "jinzhu", Age: 20}).First(&user).Error
	_ = s.db.Where(&QueryUser{Name: "jinzhu", Age: 0}).Find(&users).Error
	_ = s.db.Where(&QueryUser{Name: "jinzhu"}, "name", "Age").Find(&users).Error
	_ = s.db.Where(map[string]interface{}{"name": "jinzhu", "age": 0}).Find(&users).Error
	_ = s.db.Where([]int64{20, 21, 22}).Find(&users).Error

	// Inline conditions
	_ = s.db.Find(&users, "name <> ? AND age > ?", "jinzhu", 20).Error
	_ = s.db.Find(&users, QueryUser{Age: 20}).Error
	_ = s.db.Find(&users, map[string]interface{}{"age": 20}).Error

	// Not conditions
	_ = s.db.Not("name = ?", "jinzhu").First(&user).Error
	_ = s.db.Not(map[string]interface{}{"name": []string{"jinzhu", "jinzhu 2"}}).Find(&users).Error
	_ = s.db.Not(QueryUser{Name: "jinzhu", Age: 18}).First(&user).Error
	_ = s.db.Not([]int64{1, 2, 3}).First(&user).Error

	// Or conditions
	if err := s.db.Where("role = ?", "admin").
		Or("role = ?", "super_admin").
		Or(QueryUser{Name: "jinzhu 2", Age: 18}).
		Or(map[string]interface{}{"name": "jinzhu 3", "age": 19}).
		Find(&users).Error; err != nil {
		return err
	}

	_ = user.Name
	return nil
}

// 5, 6, 7, 9. Select (strings, slice, COALESCE), Order (single, chained, clause.OrderBy/Expr),
// Limit & Offset (including -1 cancel in chained queries), and Distinct (Find, Pluck, Count).
//
//gorm:procedure
func (s *QueryDocsService) QuerySelectOrderLimitDistinct(ctx context.Context) error {
	var users []QueryUser
	var users1 []QueryUser
	var users2 []QueryUser
	var names []string
	var distinctNameCnt int64
	var distinctPairCnt int64

	// Selecting specific fields
	_ = s.db.Select("name", "age").Find(&users).Error
	_ = s.db.Select([]string{"name", "age"}).Find(&users).Error
	_ = s.db.Table("users").Select("COALESCE(age, ?)", 42).Find(&users).Error

	// Order (single, chained, clause.OrderBy with clause.Expr)
	_ = s.db.Order("age desc, name").Find(&users).Error
	_ = s.db.Order("age desc").Order("name").Find(&users).Error
	_ = s.db.Clauses(clause.OrderBy{
		Expression: clause.Expr{SQL: "FIELD(id,?)", Vars: []interface{}{[]int{1, 2, 3}}, WithoutParentheses: true},
	}).Find(&users).Error

	// Limit & Offset including -1 reset in chained queries
	_ = s.db.Limit(3).Find(&users).Error
	_ = s.db.Limit(10).Find(&users1).Limit(-1).Find(&users2).Error
	_ = s.db.Offset(3).Find(&users).Error
	_ = s.db.Limit(10).Offset(5).Find(&users).Error
	_ = s.db.Offset(10).Find(&users1).Offset(-1).Find(&users2).Error

	// Distinct with Find, Pluck, and Count (single & multi-column)
	_ = s.db.Distinct("name", "age").Order("name, age desc").Find(&users).Error
	_ = s.db.Model(&QueryUser{}).Distinct("name").Pluck("name", &names).Error
	_ = s.db.Model(&QueryUser{}).Distinct("name").Count(&distinctNameCnt).Error
	_ = s.db.Model(&QueryUser{}).Distinct("name", "age").Count(&distinctPairCnt).Error

	_ = distinctNameCnt
	_ = distinctPairCnt
	return nil
}

// 8a. Group By & Having returning aggregated summary rows.
//
//gorm:procedure
func (s *QueryDocsService) QueryGroupByHaving(ctx context.Context) ([]QueryOrderSummary, error) {
	var summaries []QueryOrderSummary
	if err := s.db.Model(&QueryUser{}).
		Select("name, sum(age) as total").
		Group("name").
		Having("name = ?", "group").
		Find(&summaries).Error; err != nil {
		return nil, err
	}
	return summaries, nil
}

// 8b. Group By + First(&summary) & Rows() cursor loop with defer rows.Close().
//
//gorm:procedure
func (s *QueryDocsService) QueryGroupByHavingAndRows(ctx context.Context) (float64, error) {
	var summary QueryOrderSummary
	_ = s.db.Model(&QueryUser{}).
		Select("name, sum(age) as total").
		Where("name LIKE ?", "group%").
		Group("name").
		First(&summary).Error

	// Rows() cursor iteration with Group + Having + defer rows.Close()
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

	_ = summary.Total
	_ = dt
	return grandTotal, nil
}

// 10. Joins: Generics Joins (clause.Has, clause.LeftJoin.Association, AssociationFrom),
// Traditional string Joins, Association Preloading Joins (Joins/InnerJoins + conditional),
// and Derived-Table Subquery Joins.
//
//gorm:procedure
func (s *QueryDocsService) QueryJoinsAllPatterns(ctx context.Context) error {
	var users []QueryUser
	var scanRes []QueryUserScanResult

	// Generics Joins API
	company := QueryCompany{Name: "Acme"}
	u := QueryUser{Name: "Alice", Company: QueryCompany{Name: "Acme"}}
	_, err := gorm.G[QueryUser](s.db).Joins(clause.Has("Company"), nil).Find(ctx)
	if err != nil {
		return err
	}
	joinedUser, err := gorm.G[QueryUser](s.db).
		Joins(clause.LeftJoin.Association("Company"), func(db gorm.JoinBuilder, joinTable clause.Table, curTable clause.Table) error {
			db.Where(map[string]any{"name": company.Name})
			return nil
		}).
		Where(map[string]any{"name": u.Name}).
		First(ctx)
	if err != nil {
		return err
	}
	_, err = gorm.G[QueryUser](s.db).
		Joins(clause.LeftJoin.AssociationFrom("Company", gorm.G[QueryCompany](s.db).Select("Name")).As("t"), func(db gorm.JoinBuilder, joinTable clause.Table, curTable clause.Table) error {
			db.Where("?.name = ?", joinTable, u.Company.Name)
			return nil
		}).
		Find(ctx)
	if err != nil {
		return err
	}

	// Traditional raw string joins & parameterized joins
	_ = s.db.Model(&QueryUser{}).
		Select("users.name, emails.email").
		Joins("left join emails on emails.user_id = users.id").
		Scan(&scanRes).Error
	_ = s.db.Table("users").
		Select("users.name, emails.email").
		Joins("left join emails on emails.user_id = users.id").
		Joins("left join credit_cards on credit_cards.user_id = users.id AND credit_cards.number = ?", "411111111111").
		Scan(&scanRes).Error

	// Association Preloading Joins: Joins("Company"), InnerJoins("Company"), conditional Joins
	_ = s.db.Joins("Company").Find(&users).Error
	_ = s.db.InnerJoins("Company").Find(&users).Error
	_ = s.db.Joins("Company", s.db.Where(&QueryCompany{Alive: true})).Find(&users).Error

	// Joins a Derived Table (using non-reserved alias `u` for PostgreSQL 16 compatibility)
	var orderResults []QueryOrder
	query := s.db.Table("orders").
		Select("MAX(orders.finished_at) as latest").
		Joins("left join users u on orders.user_id = u.id").
		Where("u.age > ?", 18).
		Group("orders.user_id")
	_ = s.db.Model(&QueryOrder{}).
		Joins("join (?) q on orders.finished_at = q.latest", query).
		Scan(&orderResults).Error

	_ = joinedUser.Name
	return nil
}

// 11. Scan: Query Builder + Raw SQL.
//
//gorm:procedure
func (s *QueryDocsService) QueryScanExamples(ctx context.Context) ([]QueryUserScanResult, error) {
	var single QueryUserScanResult
	_ = s.db.Table("users").Select("name", "age").Where("name = ?", "Antonio").Scan(&single).Error

	var results []QueryUserScanResult
	if err := s.db.Raw("SELECT name, age, email FROM users WHERE name = ?", "Antonio").Scan(&results).Error; err != nil {
		return nil, err
	}
	_ = single.Name
	return results, nil
}
