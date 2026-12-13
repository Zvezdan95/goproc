package procedures

import (
	"context"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// SummaryA holds user-level metrics for Mode A native multi-return examples.
type SummaryA struct {
	ActiveUsers int64  `gorm:"column:active_users"`
	TopRole     string `gorm:"column:top_role"`
}

// SummaryB holds order-level metrics for Mode A native multi-return examples.
type SummaryB struct {
	OrderCount   int64   `gorm:"column:order_count"`
	TotalRevenue float64 `gorm:"column:total_revenue"`
}

// 1. GORM Traditional Write Builders (*gorm.DB): Create (auto-ID writeback & batch),
// Clauses(clause.OnConflict{...}), Save, Update/UpdateColumn (with gorm.Expr),
// Updates/UpdateColumns (struct & map), and Soft Delete vs Unscoped Hard Delete.
//
//gorm:procedure
func (s *QueryDocsService) WriteTraditionalAndOnConflict(ctx context.Context, name string, age uint8) (uint, error) {
	// Single-row Create with automatic primary-key writeback (LAST_INSERT_ID / RETURNING) and timestamps
	user := QueryUser{
		Name:      name,
		Age:       age,
		Role:      "member",
		CompanyID: 1,
	}
	if err := s.db.Create(&user).Error; err != nil {
		return 0, err
	}

	// Multi-row batch Create
	if err := s.db.Create(&[]QueryCompany{
		{Name: "Northwind", Alive: true},
		{Name: "Contoso", Alive: true},
	}).Error; err != nil {
		return 0, err
	}

	// Upsert via clause.OnConflict (DoNothing, AssignmentColumns, and Assignments with gorm.Expr)
	if err := s.db.Clauses(clause.OnConflict{DoNothing: true}).Create(&QueryLanguage{
		Code: "EN",
		Name: "English",
	}).Error; err != nil {
		return 0, err
	}
	if err := s.db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "id"}},
		DoUpdates: clause.Assignments(map[string]any{"age": gorm.Expr("age + ?", 1), "role": "verified"}),
	}).Create(&QueryUser{ID: user.ID, Name: name, Age: age, Role: "member", CompanyID: 1}).Error; err != nil {
		return 0, err
	}

	// Save (conditional INSERT vs full-record UPDATE based on user.ID)
	user.Role = "senior"
	if err := s.db.Save(&user).Error; err != nil {
		return 0, err
	}

	// Update (sets updated_at) vs UpdateColumn (skips updated_at)
	if err := s.db.Model(&user).Update("age", gorm.Expr("age + ?", 1)).Error; err != nil {
		return 0, err
	}
	if err := s.db.Model(&user).UpdateColumn("role", "lead").Error; err != nil {
		return 0, err
	}

	// Updates (struct skips zero values; map includes zero values) vs UpdateColumns
	if err := s.db.Model(&user).Updates(QueryUser{Name: name}).Error; err != nil {
		return 0, err
	}
	if err := s.db.Model(&user).UpdateColumns(map[string]any{"role": "staff"}).Error; err != nil {
		return 0, err
	}

	// Soft Delete (gorm.DeletedAt -> UPDATE ... SET deleted_at = NOW...) vs Unscoped Hard Delete
	if err := s.db.Delete(&QueryUser{}, 999991).Error; err != nil {
		return 0, err
	}
	if err := s.db.Unscoped().Delete(&QueryUser{}, 999992).Error; err != nil {
		return 0, err
	}

	return user.ID, nil
}

// 2. GORM v1.31+ Generics Write API (gorm.G[T]): Create, OnConflict Create, CreateInBatches,
// Update, Updates, Soft/Hard Delete (returning rowsAffected), and Exec.
//
//gorm:procedure
func (s *QueryDocsService) WriteGenericsGormG(ctx context.Context, userID uint, newName string) (int, error) {
	u := QueryUser{Name: newName, Age: 25, Role: "starter", CompanyID: 1}
	if err := gorm.G[QueryUser](s.db).Create(ctx, &u); err != nil {
		return 0, err
	}

	lang := QueryLanguage{Code: "DE", Name: "German"}
	if err := gorm.G[QueryLanguage](s.db, clause.OnConflict{
		Columns:   []clause.Column{{Name: "code"}},
		UpdateAll: true,
	}).Create(ctx, &lang); err != nil {
		return 0, err
	}

	companies := []QueryCompany{
		{Name: "Globex", Alive: true},
		{Name: "Initech", Alive: false},
	}
	if err := gorm.G[QueryCompany](s.db).CreateInBatches(ctx, &companies, 50); err != nil {
		return 0, err
	}

	ra1, err := gorm.G[QueryUser](s.db).Where("id = ?", userID).Update(ctx, "name", newName)
	if err != nil {
		return 0, err
	}
	ra2, err := gorm.G[QueryUser](s.db).Where("id = ?", userID).Updates(ctx, QueryUser{Role: "editor"})
	if err != nil {
		return 0, err
	}
	ra3, err := gorm.G[QueryUser](s.db).Where("id = ?", 999993).Delete(ctx)
	if err != nil {
		return 0, err
	}
	ra4, err := gorm.G[QueryUser](s.db.Unscoped()).Where("id = ?", 999994).Delete(ctx)
	if err != nil {
		return 0, err
	}
	if err := gorm.G[QueryOrder](s.db).Exec(ctx, "UPDATE orders SET amount = amount WHERE user_id = ?", userID); err != nil {
		return 0, err
	}

	return ra1 + ra2 + ra3 + ra4, nil
}

// 3. Multi-Return Hybrid Mode A: (SummaryA, SummaryB, error) — no slice slots, so PostgreSQL
// emits a single flattened native RETURNS TABLE row (1 RTT, zero JSON) and MySQL emits 2 ordered SELECTs.
//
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

// 4. Multi-Return Hybrid Mode B: ([]QueryUser, []QueryOrder, error) — contains slice slots, so
// PostgreSQL emits a single-RTT RETURNS JSONB payload (decoded via gormproc.ScanMultiJSON) and
// MySQL emits ordered multi-result-set SELECTs.
//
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

// 5. Top-Level INOUT Pointer Parameters + Schema-Qualified Procedure Name:
// Mutated pointer parameters (*runningTotal and activeUsers) become native SQL INOUT parameters
// executed via gormproc.CallInOut (pinned *sql.Conn on MySQL without multiStatements; 1-RTT CALL on Postgres).
//
//gorm:procedure billing.SyncCompanyQuota
func (s *QueryDocsService) SyncCompanyQuotaInOut(ctx context.Context, companyID uint, bonus int64, runningTotal *int64, activeUsers *int64) error {
	*runningTotal += bonus
	return s.db.Model(&QueryUser{}).Where("company_id = ?", companyID).Count(activeUsers).Error
}
