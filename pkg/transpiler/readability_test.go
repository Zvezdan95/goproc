package transpiler

import (
	"strings"
	"testing"

	"github.com/Zvezdan95/goproc/pkg/parser"
)

func TestSQLFormatHelpers(t *testing.T) {
	t.Run("split_preserves_between_parens_quotes_and_case", func(t *testing.T) {
		pred := "status = 'a AND b' AND age BETWEEN 18 AND 65 AND (role = 'admin' OR role = 'mod') AND CASE WHEN x = 1 AND y = 2 THEN 1 ELSE 0 END = 1 OR fallback = 1"
		terms := splitTopLevelBoolTerms(pred)
		want := []sqlBoolTerm{
			{op: "", expr: "status = 'a AND b'"},
			{op: "AND", expr: "age BETWEEN 18 AND 65"},
			{op: "AND", expr: "(role = 'admin' OR role = 'mod')"},
			{op: "AND", expr: "CASE WHEN x = 1 AND y = 2 THEN 1 ELSE 0 END = 1"},
			{op: "OR", expr: "fallback = 1"},
		}
		if len(terms) != len(want) {
			t.Fatalf("got %d terms %+v, want %d %+v", len(terms), terms, len(want), want)
		}
		for i := range want {
			if terms[i] != want[i] {
				t.Errorf("term[%d] = %+v, want %+v", i, terms[i], want[i])
			}
		}
	})

	t.Run("split_not_between_escaped_quotes_and_unicode", func(t *testing.T) {
		pred := "score NOT BETWEEN 10 AND 20 AND note = 'it''s AND hidden' AND esc = 'it\\'s AND hidden' AND trail = 'abc\\\\' AND city = 'ıstanbul' AND name = 'straße' AND ok = 1"
		terms := splitTopLevelBoolTerms(pred)
		want := []sqlBoolTerm{
			{op: "", expr: "score NOT BETWEEN 10 AND 20"},
			{op: "AND", expr: "note = 'it''s AND hidden'"},
			{op: "AND", expr: "esc = 'it\\'s AND hidden'"},
			{op: "AND", expr: "trail = 'abc\\\\'"},
			{op: "AND", expr: "city = 'ıstanbul'"},
			{op: "AND", expr: "name = 'straße'"},
			{op: "AND", expr: "ok = 1"},
		}
		if len(terms) != len(want) {
			t.Fatalf("got %d terms %+v, want %d %+v", len(terms), terms, len(want), want)
		}
		for i := range want {
			if terms[i] != want[i] {
				t.Errorf("term[%d] = %+v, want %+v", i, terms[i], want[i])
			}
		}
	})

	t.Run("collapse_preserves_quoted_newlines_and_spaces", func(t *testing.T) {
		in := "SELECT 'keep   spaces'\n    FROM items\n    WHERE a = 1\n      AND b = 2"
		got := collapseSQLWhitespace(in)
		want := "SELECT 'keep   spaces' FROM items WHERE a = 1 AND b = 2"
		if got != want {
			t.Errorf("collapseSQLWhitespace = %q, want %q", got, want)
		}
	})
}

func TestNamedConstPreservation(t *testing.T) {
	subpkgSrc := `package subconsts

const (
	MaxRetries  = 3
	ActionOrder = 99
)
`
	mainSrc := `package testpkg

import (
	"context"
	"fmt"

	"github.com/Zvezdan95/goproc"
	"github.com/Zvezdan95/goproc/_virtual_src_/subconsts"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	ActionOrder   = 11
	NegativeDelta = -5
	StatusActive  int32 = 2
	StatusZero    int32 = 0
	TierVIP       uint8 = 3
	DefaultRate   = 0.05
	MinFee        gormproc.Decimal = 1.25
	DefaultMeta   gormproc.JSON = "{}"
	RoleAdmin     = "admin"
	ErrDataMsg    = "invalid data"
	FeatureFlag   = true
	tblOrders     = "orders"
	noLimit       = -1
	fmtPattern    = "order_%d"
)

type OrderItem struct {
	ID     int64  ` + "`gorm:\"column:id;primaryKey\"`" + `
	Status int32  ` + "`gorm:\"column:status\"`" + `
	Role   string ` + "`gorm:\"column:role\"`" + `
	Tier   uint8  ` + "`gorm:\"column:tier\"`" + `
}

func (OrderItem) TableName() string { return "orders" }

type ConstSvc struct {
	gormproc.BaseService
	db *gorm.DB
}

func computeBonus(base int64) int64 {
	const helperOffset = 7
	return base + helperOffset
}

//gorm:procedure
func (s *ConstSvc) ProcessOrderConsts(ctx context.Context, action int64, retries int64) (int64, error) {
	const localThreshold = 50
	var outVal int64
	var item OrderItem
	var note string

	switch action {
	case ActionOrder:
		outVal = computeBonus(localThreshold) + NegativeDelta
	case subconsts.ActionOrder:
		outVal = int64(TierVIP)
	default:
		outVal = 0
	}

	if retries > subconsts.MaxRetries && FeatureFlag {
		rate := DefaultRate
		fee := MinFee
		var meta gormproc.JSON = DefaultMeta
		if rate > 0 && fee > 0 && meta != "" {
			note = fmt.Sprintf(fmtPattern, action)
		}
	}

	if note == ErrDataMsg {
		return 0, gormproc.SignalError(1001, ErrDataMsg)
	}

	_ = s.db.Table(tblOrders).
		Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
		Where("status = ? AND role = ?", StatusActive, RoleAdmin).
		Where(&OrderItem{Status: StatusZero}).
		Limit(10).
		Limit(noLimit).
		First(&item).Error

	_ = s.db.Create(&OrderItem{Status: StatusActive, Role: RoleAdmin, Tier: TierVIP}).Error
	_ = s.db.Model(&OrderItem{}).Where("id = ?", item.ID).Updates(OrderItem{Status: StatusActive}).Error

	return outVal, nil
}
`
	procs, err := parser.ParseSource(map[string]string{
		"subconsts/consts.go": subpkgSrc,
		"proc.go":             mainSrc,
	})
	if err != nil {
		t.Fatalf("ParseSource failed: %v", err)
	}
	if len(procs) != 1 {
		t.Fatalf("expected 1 procedure, got %d", len(procs))
	}

	mySQL, err := ToMySQL(procs[0], "c1")
	if err != nil {
		t.Fatalf("ToMySQL failed: %v", err)
	}
	myExpected := []string{
		"DECLARE v_ActionOrder BIGINT DEFAULT 11;",
		"DECLARE v_localThreshold BIGINT DEFAULT 50;",
		"DECLARE v_inl2_helperOffset BIGINT DEFAULT 7;",
		"DECLARE v_NegativeDelta BIGINT DEFAULT -5;",
		"DECLARE v_subconsts_ActionOrder BIGINT DEFAULT 99;",
		"DECLARE v_TierVIP TINYINT DEFAULT 3;",
		"DECLARE v_MaxRetries BIGINT DEFAULT 3;",
		"DECLARE v_FeatureFlag BOOLEAN DEFAULT TRUE;",
		"DECLARE v_DefaultRate DOUBLE DEFAULT 0.05;",
		"DECLARE v_MinFee DECIMAL(65,18) DEFAULT 1.25;",
		"DECLARE v_DefaultMeta JSON DEFAULT '{}';",
		"DECLARE v_ErrDataMsg TEXT DEFAULT 'invalid data';",
		"DECLARE v_StatusActive INT DEFAULT 2;",
		"DECLARE v_RoleAdmin TEXT DEFAULT 'admin';",
		"WHEN v_ActionOrder THEN",
		"WHEN v_subconsts_ActionOrder THEN",
		"IF p_retries > v_MaxRetries AND v_FeatureFlag THEN",
		"SET v_note = CONCAT('order_', p_action);",
		"FROM orders",
		"WHERE status = v_StatusActive",
		"AND role = v_RoleAdmin",
		"FOR UPDATE;",
		"INSERT INTO orders (status, role, tier) VALUES (v_StatusActive, v_RoleAdmin, v_TierVIP);",
		"UPDATE orders SET status = v_StatusActive WHERE id = v_item_ID;",
	}
	for _, want := range myExpected {
		if !strings.Contains(mySQL, want) {
			t.Errorf("MySQL missing %q.\nGot:\n%s", want, mySQL)
		}
	}
	myForbidden := []string{
		"WHEN 11 THEN",
		"WHEN 99 THEN",
		"DECLARE v_tblOrders",
		"DECLARE v_noLimit",
		"DECLARE v_fmtPattern",
		"DECLARE v_StatusZero",
		"DECLARE v_LockingStrengthUpdate",
		"DECLARE v_ErrDataMsg JSON",
		"SET v_localThreshold",
		"SET v_inl1_helperOffset",
	}
	for _, forbid := range myForbidden {
		if strings.Contains(mySQL, forbid) {
			t.Errorf("MySQL contains forbidden %q.\nGot:\n%s", forbid, mySQL)
		}
	}
	idxConst := strings.Index(mySQL, "DECLARE v_ActionOrder")
	idxVar := strings.Index(mySQL, "DECLARE v_outVal")
	idxHandler := strings.Index(mySQL, "DECLARE CONTINUE HANDLER")
	if !(idxConst > 0 && idxConst < idxVar && idxVar < idxHandler) {
		t.Errorf("MySQL DECLARE ordering violated (const=%d, var=%d, handler=%d).\nGot:\n%s", idxConst, idxVar, idxHandler, mySQL)
	}

	pgSQL, err := ToPostgres(procs[0], "c1")
	if err != nil {
		t.Fatalf("ToPostgres failed: %v", err)
	}
	pgExpected := []string{
		"v_ActionOrder CONSTANT BIGINT := 11;",
		"v_localThreshold CONSTANT BIGINT := 50;",
		"v_inl2_helperOffset CONSTANT BIGINT := 7;",
		"v_NegativeDelta CONSTANT BIGINT := -5;",
		"v_subconsts_ActionOrder CONSTANT BIGINT := 99;",
		"v_TierVIP CONSTANT SMALLINT := 3;",
		"v_MaxRetries CONSTANT BIGINT := 3;",
		"v_FeatureFlag CONSTANT BOOLEAN := TRUE;",
		"v_DefaultRate CONSTANT NUMERIC := 0.05;",
		"v_MinFee CONSTANT NUMERIC := 1.25;",
		"v_DefaultMeta CONSTANT JSONB := '{}';",
		"v_ErrDataMsg CONSTANT TEXT := 'invalid data';",
		"v_StatusActive CONSTANT INTEGER := 2;",
		"v_RoleAdmin CONSTANT TEXT := 'admin';",
		"WHEN v_ActionOrder THEN",
		"WHEN v_subconsts_ActionOrder THEN",
		"IF p_retries > v_MaxRetries AND v_FeatureFlag THEN",
		"v_note := CONCAT('order_', p_action);",
		"FROM orders",
		"WHERE status = v_StatusActive",
		"AND role = v_RoleAdmin",
		"FOR UPDATE;",
		"INSERT INTO orders (status, role, tier) VALUES (v_StatusActive, v_RoleAdmin, v_TierVIP);",
		"UPDATE orders SET status = v_StatusActive WHERE id = v_item_ID;",
	}
	for _, want := range pgExpected {
		if !strings.Contains(pgSQL, want) {
			t.Errorf("Postgres missing %q.\nGot:\n%s", want, pgSQL)
		}
	}
	pgForbidden := []string{
		"WHEN 11 THEN",
		"WHEN 99 THEN",
		"v_tblOrders CONSTANT",
		"v_noLimit CONSTANT",
		"v_fmtPattern CONSTANT",
		"v_StatusZero CONSTANT",
		"v_LockingStrengthUpdate CONSTANT",
	}
	for _, forbid := range pgForbidden {
		if strings.Contains(pgSQL, forbid) {
			t.Errorf("Postgres contains forbidden %q.\nGot:\n%s", forbid, pgSQL)
		}
	}
}

func TestMultilineGormSQLFormatting(t *testing.T) {
	src := `package testpkg

import (
	"context"

	"github.com/Zvezdan95/goproc"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type RewardChip struct {
	Assigned int64 ` + "`gorm:\"column:assigned\"`" + `
	Played   int64 ` + "`gorm:\"column:played\"`" + `
	StatusID int64 ` + "`gorm:\"column:status_id\"`" + `
}

func (RewardChip) TableName() string { return "game_db.reward_chips" }

type SimpleUser struct {
	ID   int64  ` + "`gorm:\"column:id;primaryKey\"`" + `
	Name string ` + "`gorm:\"column:name\"`" + `
}

func (SimpleUser) TableName() string { return "users" }

type SummaryRow struct {
	Dept  string ` + "`gorm:\"column:dept\"`" + `
	Total int64  ` + "`gorm:\"column:total\"`" + `
}

type FormatSvc struct {
	gormproc.BaseService
	db *gorm.DB
}

//gorm:procedure
func (s *FormatSvc) FormattedQueries(ctx context.Context, intID, partnerID, accID, minAge, maxAge int64) error {
	var chip RewardChip
	var u SimpleUser
	var summary SummaryRow

	// 1. Multi-WHERE SELECT ... INTO (exact user target style)
	_ = s.db.Table("game_db.reward_chips").
		Select("assigned, played, status_id").
		Where("integration_id = ?", intID).
		Where("partner_id = ?", partnerID).
		Where("account_id = ?", accID).
		Scan(&chip).Error

	// 2. Short single-clause SELECT ... INTO (<= 100 chars -> stays compact 1-line)
	_ = s.db.Table("users").
		Select("id, name").
		Where("id = ?", accID).
		Scan(&u).Error

	// 3. Complex JOIN + BETWEEN + GROUP BY + HAVING + ORDER BY + LIMIT/OFFSET + FOR UPDATE
	_ = s.db.Table("employees e").
		Select("e.dept, COUNT(*) AS total").
		Joins("INNER JOIN departments d ON d.id = e.dept_id").
		Where("e.active = ?", true).
		Where("e.age BETWEEN ? AND ?", minAge, maxAge).
		Group("e.dept").
		Having("COUNT(*) > ? AND SUM(e.score) > ?", 2, 100).
		Order("total DESC").
		Limit(20).
		Offset(5).
		Clauses(clause.Locking{Strength: "UPDATE"}).
		Scan(&summary).Error

	return nil
}

//gorm:procedure
func (s *FormatSvc) ReturnMultilineRows(ctx context.Context, minAge, maxAge int64) ([]SimpleUser, error) {
	var users []SimpleUser
	err := s.db.Table("users").
		Select("id, name").
		Where("active = ?", true).
		Where("age BETWEEN ? AND ?", minAge, maxAge).
		Order("id ASC").
		Find(&users).Error
	return users, err
}

//gorm:procedure
func (s *FormatSvc) MultiReturnJSONBFormat(ctx context.Context, minAge int64) (int64, []SimpleUser, error) {
	var users []SimpleUser
	err := s.db.Table("users").
		Select("id, name").
		Where("active = ?", true).
		Where("age >= ?", minAge).
		Find(&users).Error
	return int64(1), users, err
}
`
	procs, err := parser.ParseSource(map[string]string{"format.go": src})
	if err != nil {
		t.Fatalf("ParseSource failed: %v", err)
	}
	byName := make(map[string]*parser.Procedure, len(procs))
	for _, p := range procs {
		byName[p.Name] = p
	}

	myFmt, err := ToMySQL(byName["FormattedQueries"], "f1")
	if err != nil {
		t.Fatalf("ToMySQL(FormattedQueries) failed: %v", err)
	}
	wantMyReward := strings.Join([]string{
		"\tSELECT assigned, played, status_id",
		"\t    INTO v_chip_Assigned, v_chip_Played, v_chip_StatusID",
		"\t    FROM game_db.reward_chips",
		"\t    WHERE integration_id = p_intID",
		"\t      AND partner_id = p_partnerID",
		"\t      AND account_id = p_accID;",
	}, "\n")
	if !strings.Contains(myFmt, wantMyReward) {
		t.Errorf("MySQL multi-WHERE SELECT INTO mismatch.\nWant:\n%s\n\nGot:\n%s", wantMyReward, myFmt)
	}
	wantMyShort := "\tSELECT id, name INTO v_u_ID, v_u_Name FROM users WHERE id = p_accID;"
	if !strings.Contains(myFmt, wantMyShort) {
		t.Errorf("MySQL short single-clause query should stay 1-line.\nWant:\n%s\n\nGot:\n%s", wantMyShort, myFmt)
	}
	wantMyComplex := strings.Join([]string{
		"\tSELECT e.dept, COUNT(*) AS total",
		"\t    INTO v_summary_Dept, v_summary_Total",
		"\t    FROM employees e",
		"\t    INNER JOIN departments d ON d.id = e.dept_id",
		"\t    WHERE e.active = 1",
		"\t      AND e.age BETWEEN p_minAge AND p_maxAge",
		"\t    GROUP BY e.dept",
		"\t    HAVING COUNT(*) > 2",
		"\t      AND SUM(e.score) > 100",
		"\t    ORDER BY total DESC",
		"\t    LIMIT 20 OFFSET 5",
		"\t    FOR UPDATE;",
	}, "\n")
	if !strings.Contains(myFmt, wantMyComplex) {
		t.Errorf("MySQL complex multi-clause query mismatch.\nWant:\n%s\n\nGot:\n%s", wantMyComplex, myFmt)
	}

	pgFmt, err := ToPostgres(byName["FormattedQueries"], "f1")
	if err != nil {
		t.Fatalf("ToPostgres(FormattedQueries) failed: %v", err)
	}
	wantPGReward := strings.Join([]string{
		"\t\t\tSELECT assigned, played, status_id",
		"\t\t\t    INTO v_chip_Assigned, v_chip_Played, v_chip_StatusID",
		"\t\t\t    FROM game_db.reward_chips",
		"\t\t\t    WHERE integration_id = p_intID",
		"\t\t\t      AND partner_id = p_partnerID",
		"\t\t\t      AND account_id = p_accID;",
	}, "\n")
	if !strings.Contains(pgFmt, wantPGReward) {
		t.Errorf("Postgres multi-WHERE SELECT INTO mismatch.\nWant:\n%s\n\nGot:\n%s", wantPGReward, pgFmt)
	}
	wantPGShort := "\t\t\tSELECT id, name INTO v_u_ID, v_u_Name FROM users WHERE id = p_accID;"
	if !strings.Contains(pgFmt, wantPGShort) {
		t.Errorf("Postgres short single-clause query should stay 1-line.\nWant:\n%s\n\nGot:\n%s", wantPGShort, pgFmt)
	}
	wantPGComplex := strings.Join([]string{
		"\t\t\tSELECT e.dept, COUNT(*) AS total",
		"\t\t\t    INTO v_summary_Dept, v_summary_Total",
		"\t\t\t    FROM employees e",
		"\t\t\t    INNER JOIN departments d ON d.id = e.dept_id",
		"\t\t\t    WHERE e.active = TRUE",
		"\t\t\t      AND e.age BETWEEN p_minAge AND p_maxAge",
		"\t\t\t    GROUP BY e.dept",
		"\t\t\t    HAVING COUNT(*) > 2",
		"\t\t\t      AND SUM(e.score) > 100",
		"\t\t\t    ORDER BY total DESC",
		"\t\t\t    LIMIT 20 OFFSET 5",
		"\t\t\t    FOR UPDATE;",
	}, "\n")
	if !strings.Contains(pgFmt, wantPGComplex) {
		t.Errorf("Postgres complex multi-clause query mismatch.\nWant:\n%s\n\nGot:\n%s", wantPGComplex, pgFmt)
	}

	pgRet, err := ToPostgres(byName["ReturnMultilineRows"], "f2")
	if err != nil {
		t.Fatalf("ToPostgres(ReturnMultilineRows) failed: %v", err)
	}
	wantPGRet := strings.Join([]string{
		"\tRETURN QUERY SELECT id::BIGINT, name::TEXT",
		"\t    FROM users",
		"\t    WHERE active = TRUE",
		"\t      AND age BETWEEN p_minAge AND p_maxAge",
		"\t    ORDER BY id ASC;",
	}, "\n")
	if !strings.Contains(pgRet, wantPGRet) {
		t.Errorf("Postgres RETURN QUERY multiline formatting mismatch.\nWant:\n%s\n\nGot:\n%s", wantPGRet, pgRet)
	}

	pgJSONB, err := ToPostgres(byName["MultiReturnJSONBFormat"], "f3")
	if err != nil {
		t.Fatalf("ToPostgres(MultiReturnJSONBFormat) failed: %v", err)
	}
	wantPGJSONB := "SELECT COALESCE(jsonb_agg(to_jsonb(_gp_q)), '[]'::jsonb) INTO v__slice_users FROM (SELECT id, name FROM users WHERE active = TRUE AND age >= p_minAge) AS _gp_q;"
	if !strings.Contains(pgJSONB, wantPGJSONB) {
		t.Errorf("Postgres JSONB subquery should be compact single-line.\nWant:\n%s\n\nGot:\n%s", wantPGJSONB, pgJSONB)
	}
}

func TestNamedConstEdgeCases(t *testing.T) {
	src := `package testpkg

import (
	"context"

	"github.com/Zvezdan95/goproc"
	"gorm.io/gorm"
)

const (
	QuoteStr   = "don't"
	WinPath    = "C:\\Users\\bob"
	TrailSlash = "abc\\"
	MultiLine  = "a\nb"
	NegFloat   = -1.5
	ConstA     = 10
	ConstB     = 20
	ConstC     = 30
	Status     = 1
)

type EdgeConstSvc struct {
	gormproc.BaseService
	db *gorm.DB
}

//gorm:procedure
func (s *EdgeConstSvc) ConstEdgeCases(ctx context.Context, code int64) (int64, error) {
	var status int64
	var msg string
	var delta float64

	status = Status
	delta = NegFloat
	if delta < 0 {
		msg = QuoteStr
		if msg != WinPath && msg != TrailSlash && msg != MultiLine {
			status = status + 1
		}
	}

	switch code {
	case ConstA, ConstB:
		status = status + 10
	case ConstC:
		status = status + 20
	default:
		status = 0
	}

	return status, nil
}
`
	procs, err := parser.ParseSource(map[string]string{"const_edge.go": src})
	if err != nil {
		t.Fatalf("ParseSource failed: %v", err)
	}
	if len(procs) != 1 {
		t.Fatalf("expected 1 procedure, got %d", len(procs))
	}

	mySQL, err := ToMySQL(procs[0], "ce1")
	if err != nil {
		t.Fatalf("ToMySQL failed: %v", err)
	}
	myExpected := []string{
		"DECLARE v_Status_const BIGINT DEFAULT 1;",
		"DECLARE v_NegFloat DOUBLE DEFAULT -1.5;",
		"DECLARE v_QuoteStr TEXT DEFAULT 'don''t';",
		"DECLARE v_WinPath TEXT DEFAULT 'C:\\\\Users\\\\bob';",
		"DECLARE v_TrailSlash TEXT DEFAULT 'abc\\\\';",
		"DECLARE v_MultiLine TEXT DEFAULT 'a\\nb';",
		"DECLARE v_ConstA BIGINT DEFAULT 10;",
		"DECLARE v_ConstB BIGINT DEFAULT 20;",
		"DECLARE v_ConstC BIGINT DEFAULT 30;",
		"DECLARE v_status BIGINT DEFAULT 0;",
		"SET v_status = v_Status_const;",
		strings.Join([]string{
			"\tCASE",
			"\tWHEN p_code IN (v_ConstA, v_ConstB) THEN",
			"\t\tSET v_status = v_status + 10;",
			"\tWHEN p_code = v_ConstC THEN",
			"\t\tSET v_status = v_status + 20;",
			"\tELSE",
			"\t\tSET v_status = 0;",
			"\tEND CASE;",
		}, "\n"),
	}
	for _, want := range myExpected {
		if !strings.Contains(mySQL, want) {
			t.Errorf("MySQL missing %q.\nGot:\n%s", want, mySQL)
		}
	}
	for _, forbid := range []string{"DECLARE v_Status BIGINT", "WHEN v_ConstA, v_ConstB THEN"} {
		if strings.Contains(mySQL, forbid) {
			t.Errorf("MySQL contains forbidden %q.\nGot:\n%s", forbid, mySQL)
		}
	}

	pgSQL, err := ToPostgres(procs[0], "ce1")
	if err != nil {
		t.Fatalf("ToPostgres failed: %v", err)
	}
	pgExpected := []string{
		"v_Status_const CONSTANT BIGINT := 1;",
		"v_NegFloat CONSTANT NUMERIC := -1.5;",
		"v_QuoteStr CONSTANT TEXT := 'don''t';",
		"v_WinPath CONSTANT TEXT := 'C:\\Users\\bob';",
		"v_TrailSlash CONSTANT TEXT := 'abc\\';",
		"v_MultiLine CONSTANT TEXT := E'a\\nb';",
		"v_ConstA CONSTANT BIGINT := 10;",
		"v_ConstB CONSTANT BIGINT := 20;",
		"v_ConstC CONSTANT BIGINT := 30;",
		"v_status BIGINT := 0;",
		"v_status := v_Status_const;",
		strings.Join([]string{
			"\tCASE p_code",
			"\tWHEN v_ConstA, v_ConstB THEN",
			"\t\tv_status := v_status + 10;",
			"\tWHEN v_ConstC THEN",
			"\t\tv_status := v_status + 20;",
			"\tELSE",
			"\t\tv_status := 0;",
			"\tEND CASE;",
		}, "\n"),
	}
	for _, want := range pgExpected {
		if !strings.Contains(pgSQL, want) {
			t.Errorf("Postgres missing %q.\nGot:\n%s", want, pgSQL)
		}
	}
	if strings.Contains(pgSQL, "v_Status CONSTANT") {
		t.Errorf("Postgres must not collide case-insensitively with v_status.\nGot:\n%s", pgSQL)
	}
}

func TestPreserveProcedureNameCasing(t *testing.T) {
	src := `package testcasing

import (
	"context"

	"gorm.io/gorm"
)

type Svc struct {
	db *gorm.DB
}

//gorm:procedure
func (s *Svc) SOME_PROC(ctx context.Context, id int64) error {
	return s.db.Exec("UPDATE items SET active = 1 WHERE id = ?", id).Error
}
`
	procs, err := parser.ParseSource(map[string]string{"proc.go": src})
	if err != nil {
		t.Fatalf("ParseSource failed: %v", err)
	}
	if len(procs) != 1 {
		t.Fatalf("expected 1 proc, got %d", len(procs))
	}
	p := procs[0]
	if err := parser.Validate(p); err != nil {
		t.Fatalf("Validate failed: %v", err)
	}
	if p.SQLBaseName() != "SOME_PROC" {
		t.Errorf("SQLBaseName = %q, want SOME_PROC", p.SQLBaseName())
	}
	if p.SQLFileBase() != "SOME_PROC" {
		t.Errorf("SQLFileBase = %q, want SOME_PROC", p.SQLFileBase())
	}
	if p.SQLFullName("abcd1234") != "SOME_PROC_abcd1234" {
		t.Errorf("SQLFullName = %q, want SOME_PROC_abcd1234", p.SQLFullName("abcd1234"))
	}
	mySQL, err := ToMySQL(p, "abcd1234")
	if err != nil {
		t.Fatalf("ToMySQL failed: %v", err)
	}
	if !strings.Contains(mySQL, "CREATE PROCEDURE SOME_PROC_abcd1234(") {
		t.Errorf("MySQL did not preserve SOME_PROC casing:\n%s", mySQL)
	}
	pgSQL, err := ToPostgres(p, "abcd1234")
	if err != nil {
		t.Fatalf("ToPostgres failed: %v", err)
	}
	if !strings.Contains(pgSQL, "CREATE OR REPLACE PROCEDURE\nSOME_PROC_abcd1234(") {
		t.Errorf("Postgres did not preserve SOME_PROC casing:\n%s", pgSQL)
	}
}
