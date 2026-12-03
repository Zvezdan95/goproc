package transpiler

import (
	"go/ast"
	goParser "go/parser"
	"go/token"
	"strings"
	"testing"

	"github.com/user/gormproc/pkg/parser"
)

func TestTranspilers(t *testing.T) {
	dir := "../../example/procedures"

	procs, err := parser.ParseDir(dir)
	if err != nil {
		t.Fatalf("ParseDir failed: %v", err)
	}

	if len(procs) == 0 {
		t.Fatalf("Expected at least 1 procedure, got 0")
	}

	procMap := make(map[string]*parser.Procedure)
	for _, p := range procs {
		procMap[p.Name] = p
	}

	// 1. Test ProcessBilling
	billingProc, ok := procMap["ProcessBilling"]
	if !ok {
		t.Fatalf("ProcessBilling procedure not found")
	}

	pgBilling, err := ToPostgres(billingProc, "testhash")
	if err != nil {
		t.Fatalf("ToPostgres(ProcessBilling) failed: %v", err)
	}
	if !strings.Contains(pgBilling, "processbilling_testhash(p_userID BIGINT, p_amount NUMERIC)") {
		t.Errorf("Postgres signature mismatch. Got:\n%s", pgBilling)
	}
	if !strings.Contains(pgBilling, "RAISE EXCEPTION 'amount must be greater than zero'") {
		t.Errorf("Postgres RAISE EXCEPTION missing. Got:\n%s", pgBilling)
	}
	if !strings.Contains(pgBilling, "SELECT id, total FROM invoices WHERE user_id = p_userID") {
		t.Errorf("Postgres query missing. Got:\n%s", pgBilling)
	}

	myBilling, err := ToMySQL(billingProc, "testhash")
	if err != nil {
		t.Fatalf("ToMySQL(ProcessBilling) failed: %v", err)
	}
	if !strings.Contains(myBilling, "CREATE PROCEDURE processbilling_testhash(IN p_userID BIGINT, IN p_amount DOUBLE)") {
		t.Errorf("MySQL signature mismatch. Got:\n%s", myBilling)
	}
	if !strings.Contains(myBilling, "SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = \"amount must be greater than zero\"") {
		t.Errorf("MySQL SIGNAL missing. Got:\n%s", myBilling)
	}
	if !strings.Contains(myBilling, "SELECT id, total FROM invoices WHERE user_id = p_userID") {
		t.Errorf("MySQL query missing. Got:\n%s", myBilling)
	}

	// 2. Test ComplexFormatTest
	complexProc, ok := procMap["ComplexFormatTest"]
	if !ok {
		t.Fatalf("ComplexFormatTest procedure not found")
	}

	pgComplex, err := ToPostgres(complexProc, "testhash")
	if err != nil {
		t.Fatalf("ToPostgres(ComplexFormatTest) failed: %v", err)
	}
	if !strings.Contains(pgComplex, "DECLARE") || !strings.Contains(pgComplex, "v_status TEXT := '';") || !strings.Contains(pgComplex, "v_i BIGINT := 0;") {
		t.Errorf("Postgres local variable declarations missing. Got:\n%s", pgComplex)
	}
	if !strings.Contains(pgComplex, "WHILE v_i < 5 LOOP") || !strings.Contains(pgComplex, "v_i := v_i + 1;") {
		t.Errorf("Postgres while loop syntax error. Got:\n%s", pgComplex)
	}
	if !strings.Contains(pgComplex, "IF v_status = 'START' THEN") {
		t.Errorf("Postgres local variable reference error in IF. Got:\n%s", pgComplex)
	}

	myComplex, err := ToMySQL(complexProc, "testhash")
	if err != nil {
		t.Fatalf("ToMySQL(ComplexFormatTest) failed: %v", err)
	}
	if !strings.Contains(myComplex, "DECLARE v_status TEXT DEFAULT '';") || !strings.Contains(myComplex, "DECLARE v_i BIGINT DEFAULT 0;") {
		t.Errorf("MySQL local variable declarations missing. Got:\n%s", myComplex)
	}
	if !strings.Contains(myComplex, "WHILE v_i < 5 DO") || !strings.Contains(myComplex, "SET v_i = v_i + 1;") {
		t.Errorf("MySQL while loop syntax error. Got:\n%s", myComplex)
	}

	// 3. Test TransferFunds
	transferProc, ok := procMap["TransferFunds"]
	if !ok {
		t.Fatalf("TransferFunds procedure not found")
	}

	pgTransfer, err := ToPostgres(transferProc, "testhash")
	if err != nil {
		t.Fatalf("ToPostgres(TransferFunds) failed: %v", err)
	}
	if !strings.Contains(pgTransfer, "v_success BOOLEAN := FALSE;") {
		t.Errorf("Postgres v_success declaration missing. Got:\n%s", pgTransfer)
	}
	if !strings.Contains(pgTransfer, "UPDATE accounts SET balance = balance - p_amount WHERE id = p_fromID") ||
		!strings.Contains(pgTransfer, "UPDATE accounts SET balance = balance + p_amount WHERE id = p_toID") {
		t.Errorf("Postgres UPDATE statements missing. Got:\n%s", pgTransfer)
	}

	myTransfer, err := ToMySQL(transferProc, "testhash")
	if err != nil {
		t.Fatalf("ToMySQL(TransferFunds) failed: %v", err)
	}
	if !strings.Contains(myTransfer, "DECLARE v_success BOOLEAN DEFAULT FALSE;") {
		t.Errorf("MySQL v_success declaration missing. Got:\n%s", myTransfer)
	}
	if !strings.Contains(myTransfer, "UPDATE accounts SET balance = balance - p_amount WHERE id = p_fromID") ||
		!strings.Contains(myTransfer, "UPDATE accounts SET balance = balance + p_amount WHERE id = p_toID") {
		t.Errorf("MySQL UPDATE statements missing. Got:\n%s", myTransfer)
	}
}

func parseCodeToProc(t *testing.T, name, code string) *parser.Procedure {
	fset := token.NewFileSet()
	f, err := goParser.ParseFile(fset, "test.go", code, 0)
	if err != nil {
		t.Fatalf("ParseFile failed: %v", err)
	}
	var fn *ast.FuncDecl
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == name {
			fn = fd
			break
		}
	}
	if fn == nil {
		t.Fatalf("Function %s not found in parsed code", name)
	}
	return &parser.Procedure{
		Name: name,
		Func: fn,
	}
}

func TestReportDefectFixes(t *testing.T) {
	// 1. Defect 2: Blank Identifier Suppression (_ = a should emit nothing, never v__)
	codeBlank := `package test
import "context"
func BlankIdProc(ctx context.Context, m_id int64) {
	_ = m_id
}`
	procBlank := parseCodeToProc(t, "BlankIdProc", codeBlank)
	myBlank, err := ToMySQL(procBlank, "h1")
	if err != nil {
		t.Fatalf("ToMySQL failed: %v", err)
	}
	if strings.Contains(myBlank, "v__") {
		t.Errorf("MySQL output contains blank identifier variable v__:\n%s", myBlank)
	}
	pgBlank, err := ToPostgres(procBlank, "h1")
	if err != nil {
		t.Fatalf("ToPostgres failed: %v", err)
	}
	if strings.Contains(pgBlank, "v__") {
		t.Errorf("Postgres output contains blank identifier variable v__:\n%s", pgBlank)
	}

	// 2. Defect 3: Type Cast Unwrapping & Primitive Types (uint64(id), uint32(status))
	codeCast := `package test
import (
	"context"
	"gorm.io/gorm"
)
func CastProc(ctx context.Context, id uint64, status uint32) {
	var tx *gorm.DB
	tx.Exec("UPDATE tbl SET status = ? WHERE id = ?", uint32(status), uint64(id))
}`
	procCast := parseCodeToProc(t, "CastProc", codeCast)
	myCast, err := ToMySQL(procCast, "h2")
	if err != nil {
		t.Fatalf("ToMySQL failed: %v", err)
	}
	if !strings.Contains(myCast, "UPDATE tbl SET status = p_status WHERE id = p_id") {
		t.Errorf("MySQL did not unwrap type casts. Got:\n%s", myCast)
	}
	pgCast, err := ToPostgres(procCast, "h2")
	if err != nil {
		t.Fatalf("ToPostgres failed: %v", err)
	}
	if !strings.Contains(pgCast, "UPDATE tbl SET status = p_status WHERE id = p_id") {
		t.Errorf("Postgres did not unwrap type casts. Got:\n%s", pgCast)
	}

	// 3. Defect 1: Fatal Empty Control Blocks (IF v_err IS NOT NULL THEN END IF;)
	codeErrCheck := `package test
import (
	"context"
	"gorm.io/gorm"
)
type Svc struct{}
func (s *Svc) SubProc(ctx context.Context, id int64) error { return nil }
func ErrProc(ctx context.Context, id int64) error {
	var s Svc
	if err := s.SubProc(ctx, id); err != nil {
		return err
	}
	return nil
}`
	procErr := parseCodeToProc(t, "ErrProc", codeErrCheck)
	myErr, err := ToMySQL(procErr, "h3")
	if err != nil {
		t.Fatalf("ToMySQL failed: %v", err)
	}
	if strings.Contains(myErr, "IF") || strings.Contains(myErr, "END IF;") {
		t.Errorf("MySQL generated empty IF error block:\n%s", myErr)
	}
	if !strings.Contains(myErr, "CALL subproc(p_id);") {
		t.Errorf("MySQL missing CALL subproc:\n%s", myErr)
	}
	pgErr, err := ToPostgres(procErr, "h3")
	if err != nil {
		t.Fatalf("ToPostgres failed: %v", err)
	}
	if strings.Contains(pgErr, "IF") || strings.Contains(pgErr, "END IF;") {
		t.Errorf("Postgres generated empty IF error block:\n%s", pgErr)
	}
	if !strings.Contains(pgErr, "CALL subproc(p_id);") {
		t.Errorf("Postgres missing CALL subproc:\n%s", pgErr)
	}

	// 4. Defect 5: Multi-argument fmt.Sprintf -> CONCAT
	codeSprintf := `package test
import (
	"context"
	"fmt"
)
func SprintfProc(ctx context.Context, id int64, name string) {
	msg := fmt.Sprintf("order_%d_user_%s", id, name)
	_ = msg
}`
	procSprintf := parseCodeToProc(t, "SprintfProc", codeSprintf)
	mySprintf, err := ToMySQL(procSprintf, "h4")
	if err != nil {
		t.Fatalf("ToMySQL failed: %v", err)
	}
	if !strings.Contains(mySprintf, "SET v_msg = CONCAT('order_', p_id, '_user_', p_name);") {
		t.Errorf("MySQL Sprintf format mismatch. Got:\n%s", mySprintf)
	}
	pgSprintf, err := ToPostgres(procSprintf, "h4")
	if err != nil {
		t.Fatalf("ToPostgres failed: %v", err)
	}
	if !strings.Contains(pgSprintf, "v_msg := CONCAT('order_', p_id, '_user_', p_name);") {
		t.Errorf("Postgres Sprintf format mismatch. Got:\n%s", pgSprintf)
	}

	// 5. Defect 5: gormproc.LastInsertID polyfill transpilation
	codeLastInsert := `package test
import (
	"context"
	"github.com/user/gormproc"
	"gorm.io/gorm"
)
func LastInsertProc(ctx context.Context) {
	var tx *gorm.DB
	id := gormproc.LastInsertID(tx)
	_ = id
}`
	procLastInsert := parseCodeToProc(t, "LastInsertProc", codeLastInsert)
	myLast, err := ToMySQL(procLastInsert, "h5")
	if err != nil {
		t.Fatalf("ToMySQL failed: %v", err)
	}
	if !strings.Contains(myLast, "LAST_INSERT_ID()") {
		t.Errorf("MySQL LastInsertID missing. Got:\n%s", myLast)
	}
	pgLast, err := ToPostgres(procLastInsert, "h5")
	if err != nil {
		t.Fatalf("ToPostgres failed: %v", err)
	}
	if !strings.Contains(pgLast, "LASTVAL()") {
		t.Errorf("Postgres LastInsertID missing. Got:\n%s", pgLast)
	}

	// 6. Defect 7: Subquery inside SelectInto does not slice at inner FROM
	codeSubquery := `package test
import (
	"context"
	"github.com/user/gormproc"
	"gorm.io/gorm"
)
func SubqueryProc(ctx context.Context, userID int64) {
	var tx *gorm.DB
	var vID int64
	var vRole string
	gormproc.SelectInto(tx, "SELECT id, (SELECT name FROM roles WHERE id = 1) AS role_name FROM users WHERE user_id = ?", userID, &vID, &vRole)
}`
	procSubquery := parseCodeToProc(t, "SubqueryProc", codeSubquery)
	mySub, err := ToMySQL(procSubquery, "h6")
	if err != nil {
		t.Fatalf("ToMySQL failed: %v", err)
	}
	expectedSelect := "SELECT id, (SELECT name FROM roles WHERE id = 1) AS role_name INTO v_vID, v_vRole FROM users WHERE user_id = p_userID;"
	if !strings.Contains(mySub, expectedSelect) {
		t.Errorf("MySQL SelectInto subquery split incorrectly. Got:\n%s", mySub)
	}
	pgSub, err := ToPostgres(procSubquery, "h6")
	if err != nil {
		t.Fatalf("ToPostgres failed: %v", err)
	}
	if !strings.Contains(pgSub, expectedSelect) {
		t.Errorf("Postgres SelectInto subquery split incorrectly. Got:\n%s", pgSub)
	}

	// 7. Defect 4: Return Values and Output Result Sets populated outside transaction
	codeResField := `package test
import (
	"context"
	"gorm.io/gorm"
)
type BookResult struct {
	RoundID string
	Balance float64
}
type BookService struct {
	db *gorm.DB
}
func (s *BookService) Book(ctx context.Context, roundID string) (BookResult, error) {
	var res BookResult
	err := s.db.Transaction(func(tx *gorm.DB) error {
		tx.Exec("UPDATE rounds SET status = 'BOOKED' WHERE id = ?", roundID)
		return nil
	})
	res.RoundID = roundID
	return res, err
}`
	procRes := parseCodeToProc(t, "Book", codeResField)
	myRes, err := ToMySQL(procRes, "h7")
	if err != nil {
		t.Fatalf("ToMySQL failed: %v", err)
	}
	if !strings.Contains(myRes, "SELECT v_RoundID AS RoundID;") {
		t.Errorf("MySQL missing result projection SELECT v_RoundID AS RoundID. Got:\n%s", myRes)
	}
	pgRes, err := ToPostgres(procRes, "h7")
	if err != nil {
		t.Fatalf("ToPostgres failed: %v", err)
	}
	if !strings.Contains(pgRes, "SELECT v_RoundID AS RoundID;") {
		t.Errorf("Postgres missing result projection SELECT v_RoundID AS RoundID. Got:\n%s", pgRes)
	}

	// 8. Inlined function calls in binary expressions (e.g. if gormproc.JSONLength(...) == 1)
	codeInlined := `package test
import (
	"context"
	"github.com/user/gormproc"
)
func InlinedProc(ctx context.Context, m_book string, m_flags uint64) {
	if gormproc.JSONLength(m_book, "$") == 1 {
		_ = m_book
	}
	if pokermem.GlobHasBits(m_flags, 16) != 0 {
		_ = m_flags
	}
}`
	procInlined := parseCodeToProc(t, "InlinedProc", codeInlined)
	myInlined, err := ToMySQL(procInlined, "h8")
	if err != nil {
		t.Fatalf("ToMySQL failed: %v", err)
	}
	if !strings.Contains(myInlined, "IF JSON_LENGTH(p_m_book, \"$\") = 1 THEN") {
		t.Errorf("MySQL inlined JSONLength failed. Got:\n%s", myInlined)
	}
	if !strings.Contains(myInlined, "IF pokermem.GlobHasBits(p_m_flags, 16) != 0 THEN") {
		t.Errorf("MySQL inlined GlobHasBits failed. Got:\n%s", myInlined)
	}
	pgInlined, err := ToPostgres(procInlined, "h8")
	if err != nil {
		t.Fatalf("ToPostgres failed: %v", err)
	}
	if !strings.Contains(pgInlined, "IF jsonb_array_length((p_m_book)::jsonb) = 1 THEN") {
		t.Errorf("Postgres inlined JSONLength failed. Got:\n%s", pgInlined)
	}
	if !strings.Contains(pgInlined, "IF pokermem.GlobHasBits(p_m_flags, 16) != 0 THEN") {
		t.Errorf("Postgres inlined GlobHasBits failed. Got:\n%s", pgInlined)
	}

	// 9. Composite literal struct assignment (res = BookResult{...})
	codeComposite := `package test
import (
	"context"
	"gorm.io/gorm"
)
type BookResult struct {
	RoundID string
	Balance float64
}
func CompositeProc(ctx context.Context, roundID string) (BookResult, error) {
	var res BookResult
	var tx *gorm.DB
	tx.Exec("UPDATE rounds SET id = ?", roundID)
	res = BookResult{
		RoundID: roundID,
		Balance: 250.5,
	}
	return res, nil
}`
	procComposite := parseCodeToProc(t, "CompositeProc", codeComposite)
	myComp, err := ToMySQL(procComposite, "h9")
	if err != nil {
		t.Fatalf("ToMySQL failed: %v", err)
	}
	if !strings.Contains(myComp, "SET v_RoundID = p_roundID;") || !strings.Contains(myComp, "SET v_Balance = 250.5;") {
		t.Errorf("MySQL missing composite literal SET statements. Got:\n%s", myComp)
	}
	if !strings.Contains(myComp, "SELECT v_RoundID AS RoundID, v_Balance AS Balance;") {
		t.Errorf("MySQL missing composite literal SELECT projection. Got:\n%s", myComp)
	}
	pgComp, err := ToPostgres(procComposite, "h9")
	if err != nil {
		t.Fatalf("ToPostgres failed: %v", err)
	}
	if !strings.Contains(pgComp, "v_RoundID := p_roundID;") || !strings.Contains(pgComp, "v_Balance := 250.5;") {
		t.Errorf("Postgres missing composite literal assignment statements. Got:\n%s", pgComp)
	}
	// 10. Observation 1: Idiomatic Error Checking with SelectInto (err == nil && condition)
	codeSelectIntoErr := `package test
import (
	"context"
	"github.com/user/gormproc"
	"gorm.io/gorm"
)
func SelectIntoErrProc(ctx context.Context, id int64) error {
	var tx *gorm.DB
	var bonusID int64
	if err := gormproc.SelectInto(tx, "SELECT id FROM bonus WHERE user_id = ?", id, &bonusID); err == nil && bonusID != 0 {
		tx.Exec("UPDATE users SET bonus_id = ?", bonusID)
	}
	return nil
}`
	procSelectIntoErr := parseCodeToProc(t, "SelectIntoErrProc", codeSelectIntoErr)
	mySelectErr, err := ToMySQL(procSelectIntoErr, "h10")
	if err != nil {
		t.Fatalf("ToMySQL failed: %v", err)
	}
	if strings.Contains(mySelectErr, "v_err") {
		t.Errorf("MySQL emitted invalid v_err variable. Got:\n%s", mySelectErr)
	}
	if !strings.Contains(mySelectErr, "IF v_bonusID != 0 THEN") {
		t.Errorf("MySQL failed to simplify err == nil && bonusID != 0 condition. Got:\n%s", mySelectErr)
	}
	pgSelectErr, err := ToPostgres(procSelectIntoErr, "h10")
	if err != nil {
		t.Fatalf("ToPostgres failed: %v", err)
	}
	if strings.Contains(pgSelectErr, "v_err") {
		t.Errorf("Postgres emitted invalid v_err variable. Got:\n%s", pgSelectErr)
	}
	if !strings.Contains(pgSelectErr, "IF v_bonusID != 0 THEN") {
		t.Errorf("Postgres failed to simplify err == nil && bonusID != 0 condition. Got:\n%s", pgSelectErr)
	}

	// 11. Observation 2: Pointer variable declarations (var bAccID *uint32, var s *string)
	codePointers := `package test
import (
	"context"
	"gorm.io/gorm"
)
func PointerVarProc(ctx context.Context) error {
	var tx *gorm.DB
	var bAccID *uint32
	var sMsg *string
	tx.Exec("UPDATE test SET val = 1")
	_ = bAccID
	_ = sMsg
	return nil
}`
	procPointers := parseCodeToProc(t, "PointerVarProc", codePointers)
	myPointers, err := ToMySQL(procPointers, "h11")
	if err != nil {
		t.Fatalf("ToMySQL failed: %v", err)
	}
	if !strings.Contains(myPointers, "DECLARE v_bAccID BIGINT;") {
		t.Errorf("MySQL missing DECLARE v_bAccID BIGINT; for *uint32 pointer. Got:\n%s", myPointers)
	}
	if !strings.Contains(myPointers, "DECLARE v_sMsg TEXT;") {
		t.Errorf("MySQL missing DECLARE v_sMsg TEXT; for *string pointer. Got:\n%s", myPointers)
	}

	// 12. Short variable declaration (:=) and struct pointer assignment (res.BonusAccountID = &bAccID)
	codeShortDecl := `package test
import (
	"context"
	"gorm.io/gorm"
)
type ResultStruct struct {
	BonusAccountID *uint32
}
func ShortDeclProc(ctx context.Context) (ResultStruct, error) {
	var res ResultStruct
	var tx *gorm.DB
	bAccID := uint32(1001)
	count := 5
	tx.Exec("UPDATE test SET count = ?", count)
	res.BonusAccountID = &bAccID
	return res, nil
}`
	procShortDecl := parseCodeToProc(t, "ShortDeclProc", codeShortDecl)
	myShortDecl, err := ToMySQL(procShortDecl, "h12")
	if err != nil {
		t.Fatalf("ToMySQL failed: %v", err)
	}
	if !strings.Contains(myShortDecl, "DECLARE v_bAccID BIGINT DEFAULT 0;") {
		t.Errorf("MySQL missing DECLARE for := variable bAccID. Got:\n%s", myShortDecl)
	}
	if !strings.Contains(myShortDecl, "DECLARE v_count BIGINT") {
		t.Errorf("MySQL missing DECLARE for := variable count. Got:\n%s", myShortDecl)
	}
	if !strings.Contains(myShortDecl, "SET v_BonusAccountID = v_bAccID;") {
		t.Errorf("MySQL missing SET v_BonusAccountID = v_bAccID;. Got:\n%s", myShortDecl)
	}
	if !strings.Contains(myShortDecl, "DECLARE v_BonusAccountID BIGINT;") {
		t.Errorf("MySQL expected DECLARE v_BonusAccountID BIGINT; inferred from &bAccID (pointer). Got:\n%s", myShortDecl)
	}
}

func TestRecursiveInliningAndLoopFixes(t *testing.T) {
	src := `package testpkg

import (
	"context"
	"github.com/user/gormproc"
	"gorm.io/gorm"
)

type RoundSummary struct {
	FinalBalance float64
	Processed    int64
}

type ExtSubProcs struct {
	gormproc.BaseService
}

//gorm:proc pokermem.TriggerWinnerFeed2
func (e *ExtSubProcs) TriggerWinnerFeed2(userID int64, amount float64) error {
	return nil
}

type LeafTaxCalculator interface {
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

type AccountRepo interface {
	CreditPlayer(tx *gorm.DB, userID int64, gross float64, outNewBal *float64) error
}

type sqlAccountRepo struct {
	tax LeafTaxCalculator
}

func (r *sqlAccountRepo) CreditPlayer(tx *gorm.DB, userID int64, gross float64, outNewBal *float64) error {
	net := r.tax.ComputeNet(gross)
	return applySqlCredit(tx, userID, net, outNewBal)
}

func applySqlCredit(tx *gorm.DB, userID int64, net float64, outBal *float64) error {
	if err := tx.Exec("UPDATE accounts SET balance = IFNULL(balance, 0) + ? WHERE id = ?", net, userID).Error; err != nil {
		return err
	}
	return gormproc.SelectInto(tx, "SELECT IF(balance > 0, balance, 0) FROM accounts WHERE id = ?", userID, outBal)
}

type UnmarkedHelper struct{}

func (u *UnmarkedHelper) ExecuteStep(tx *gorm.DB, repo AccountRepo, userID int64, amt float64, outBal *float64) error {
	return repo.CreditPlayer(tx, userID, amt, outBal)
}

type GameService struct {
	db  *gorm.DB
	ext *ExtSubProcs
}

//gorm:procedure
func (s *GameService) SettleBatch(ctx context.Context, userID int64, payload gormproc.JSON, stake gormproc.Decimal, count int64) (RoundSummary, error) {
	var res RoundSummary
	err := s.db.Transaction(func(tx *gorm.DB) error {
		var bal float64
		var processed int64
		var calc LeafTaxCalculator = &flatTaxCalc{rate: 0.1}
		var repo AccountRepo = &sqlAccountRepo{tax: calc}
		helper := UnmarkedHelper{}

		var idx int64
		for idx = 0; idx < count; idx++ {
			kind := gormproc.FromJsonInt64(payload, "$[0]")
			switch kind {
			case 0:
				continue
			case 99:
				break
			}
			if kind < 0 {
				break
			}
			if err := helper.ExecuteStep(tx, repo, userID, stake, &bal); err != nil {
				return err
			}
			processed++
		}

		if err := s.ext.TriggerWinnerFeed2(userID, bal); err != nil {
			return err
		}

		res.FinalBalance = bal
		res.Processed = processed
		return nil
	})
	return res, err
}
`

	procs, err := parser.ParseSource(map[string]string{"settle.go": src})
	if err != nil {
		t.Fatalf("ParseSource failed: %v", err)
	}
	if len(procs) != 1 || procs[0].Name != "SettleBatch" {
		t.Fatalf("expected exactly 1 procedure (SettleBatch), got %d", len(procs))
	}

	mySQL, err := ToMySQL(procs[0], "abcd1234")
	if err != nil {
		t.Fatalf("ToMySQL failed: %v", err)
	}

	// 1. Parameter types: JSON and DECIMAL(65,18) in MySQL
	if !strings.Contains(mySQL, "IN p_payload JSON, IN p_stake DECIMAL(65,18), IN p_count BIGINT") {
		t.Errorf("MySQL expected JSON and DECIMAL(65,18) parameter types. Got:\n%s", mySQL)
	}
	// 2. Helper functions & unmarked struct/interface methods must be inlined as SQL, NEVER emitted as CALL!
	for _, forbiddenCall := range []string{"CALL executestep", "CALL creditplayer", "CALL applysqlcredit", "CALL computenet", "CALL applymultiplier"} {
		if strings.Contains(strings.ToLower(mySQL), strings.ToLower(forbiddenCall)) {
			t.Errorf("MySQL emitted forbidden helper CALL %q instead of inlining:\n%s", forbiddenCall, mySQL)
		}
	}
	// 3. Inlined SQL & cross-schema CALL present
	if !strings.Contains(mySQL, "UPDATE accounts SET balance = IFNULL(balance, 0) +") {
		t.Errorf("MySQL missing inlined UPDATE from deep helper:\n%s", mySQL)
	}
	if !strings.Contains(mySQL, "INTO v_bal FROM accounts WHERE id = p_userID;") {
		t.Errorf("MySQL missing pointer out-param substitution INTO v_bal:\n%s", mySQL)
	}
	if !strings.Contains(mySQL, "CALL pokermem.TriggerWinnerFeed2(p_userID, v_bal);") {
		t.Errorf("MySQL missing schema-qualified external procedure CALL:\n%s", mySQL)
	}
	// 4. Loop label, pre-continue increment, ITERATE, and LEAVE
	if !strings.Contains(mySQL, "loop_1: WHILE v_idx < p_count DO") {
		t.Errorf("MySQL missing labeled WHILE loop:\n%s", mySQL)
	}
	if !strings.Contains(mySQL, "SET v_idx = v_idx + 1;\n\t\t\tITERATE loop_1;") {
		t.Errorf("MySQL continue did not increment loop counter before ITERATE:\n%s", mySQL)
	}
	// Switch break (case 99) must NOT emit LEAVE loop_1, while outer if break (kind < 0) MUST emit LEAVE loop_1
	if strings.Count(mySQL, "LEAVE loop_1;") != 1 {
		t.Errorf("MySQL expected exactly 1 LEAVE loop_1 (from outer break, not switch break). Got:\n%s", mySQL)
	}

	pgSQL, err := ToPostgres(procs[0], "abcd1234")
	if err != nil {
		t.Fatalf("ToPostgres failed: %v", err)
	}
	// 5. Postgres FUNCTION + RETURNS TABLE + RETURN QUERY + dialect normalization
	if !strings.Contains(pgSQL, "CREATE OR REPLACE FUNCTION\nsettlebatch_abcd1234(p_userID BIGINT, p_payload TEXT, p_stake NUMERIC, p_count BIGINT)\nRETURNS TABLE(FinalBalance NUMERIC, Processed BIGINT)") {
		t.Errorf("Postgres missing FUNCTION ... RETURNS TABLE header. Got:\n%s", pgSQL)
	}
	if !strings.Contains(pgSQL, "COALESCE(balance, 0)") || !strings.Contains(pgSQL, "(CASE WHEN balance > 0 THEN balance ELSE 0 END)") {
		t.Errorf("Postgres did not normalize IFNULL / IF(c,a,b) in raw SQL. Got:\n%s", pgSQL)
	}
	if !strings.Contains(pgSQL, "v_idx := v_idx + 1;\n\t\t\tCONTINUE loop_1;") {
		t.Errorf("Postgres continue did not increment loop counter before CONTINUE:\n%s", pgSQL)
	}
	if strings.Count(pgSQL, "EXIT loop_1;") != 1 {
		t.Errorf("Postgres expected exactly 1 EXIT loop_1. Got:\n%s", pgSQL)
	}
	if !strings.Contains(pgSQL, "RETURN QUERY SELECT v_FinalBalance AS FinalBalance, v_Processed AS Processed;") {
		t.Errorf("Postgres missing RETURN QUERY SELECT result projection. Got:\n%s", pgSQL)
	}
}

func TestExternalFunctionMappingAndZeroValueSemantics(t *testing.T) {
	src := `package testpkg

import (
	"context"
	"github.com/user/gormproc"
	"gorm.io/gorm"
)

type ExtSubProc struct {
	gormproc.BaseService
}

//gorm:func pokermem.CustomFeeFn
func (s *ExtSubProc) CustomFeeFn(cgID int64) float64 {
	return 0
}

//gorm:func casinodb.StandaloneCalcFn
func standaloneCalcFn(a float64, b float64) float64 {
	return 0
}

type Svc struct {
	gormproc.BaseService
	sub *ExtSubProc
}

//gorm:procedure
func (s *Svc) CheckRound(ctx context.Context, roundID int64, amount float64) error {
	var tx *gorm.DB
	var m_round_id int64
	var m_amount float64
	var m_flag bool
	var m_note string

	if err := gormproc.SelectInto(tx, "SELECT id, amount FROM rounds WHERE id = ?", roundID, &m_round_id, &m_amount); err != nil {
		return err
	}
	if m_round_id == 0 {
		return nil
	}

	fee := gormproc.CasinogameFeeCurrent(m_round_id)
	jp := gormproc.CasinogameCalcJackpotContribution(fee, m_amount)
	custom := s.sub.CustomFeeFn(m_round_id)
	ext := standaloneCalcFn(custom, jp)

	tx.Exec("UPDATE rounds SET jp = ? WHERE id = ?", ext, m_round_id)
	_ = m_flag
	_ = m_note
	return nil
}
`
	procs, err := parser.ParseSource(map[string]string{"proc.go": src})
	if err != nil {
		t.Fatalf("ParseSource failed: %v", err)
	}
	if len(procs) != 1 {
		t.Fatalf("Expected 1 procedure, got %d", len(procs))
	}

	mySQL, err := ToMySQL(procs[0], "h1")
	if err != nil {
		t.Fatalf("ToMySQL failed: %v", err)
	}
	// 1. Exact DB function names
	if !strings.Contains(mySQL, "pokermem.CasinogameFeeCurrent(v_m_round_id)") {
		t.Errorf("MySQL expected pokermem.CasinogameFeeCurrent, got:\n%s", mySQL)
	}
	if !strings.Contains(mySQL, "casinodb.Casinogame_calcJackpotContribution(v_fee, v_m_amount)") {
		t.Errorf("MySQL expected casinodb.Casinogame_calcJackpotContribution, got:\n%s", mySQL)
	}
	if !strings.Contains(mySQL, "pokermem.CustomFeeFn(v_m_round_id)") {
		t.Errorf("MySQL expected //gorm:func pokermem.CustomFeeFn to preserve exact name, got:\n%s", mySQL)
	}
	if !strings.Contains(mySQL, "casinodb.StandaloneCalcFn(v_custom, v_jp)") {
		t.Errorf("MySQL expected //gorm:func casinodb.StandaloneCalcFn to preserve exact name, got:\n%s", mySQL)
	}
	// 2. Zero-value initialization
	for _, decl := range []string{
		"DECLARE v_m_round_id BIGINT DEFAULT 0;",
		"DECLARE v_m_amount DOUBLE DEFAULT 0;",
		"DECLARE v_m_flag BOOLEAN DEFAULT FALSE;",
		"DECLARE v_m_note TEXT DEFAULT '';",
	} {
		if !strings.Contains(mySQL, decl) {
			t.Errorf("MySQL missing zero-value declaration %q. Got:\n%s", decl, mySQL)
		}
	}

	pgSQL, err := ToPostgres(procs[0], "h1")
	if err != nil {
		t.Fatalf("ToPostgres failed: %v", err)
	}
	// 1. Exact DB function names
	if !strings.Contains(pgSQL, "pokermem.CasinogameFeeCurrent(v_m_round_id)") {
		t.Errorf("Postgres expected pokermem.CasinogameFeeCurrent, got:\n%s", pgSQL)
	}
	if !strings.Contains(pgSQL, "casinodb.Casinogame_calcJackpotContribution(v_fee, v_m_amount)") {
		t.Errorf("Postgres expected casinodb.Casinogame_calcJackpotContribution, got:\n%s", pgSQL)
	}
	if !strings.Contains(pgSQL, "pokermem.CustomFeeFn(v_m_round_id)") {
		t.Errorf("Postgres expected //gorm:func pokermem.CustomFeeFn to preserve exact name, got:\n%s", pgSQL)
	}
	if !strings.Contains(pgSQL, "casinodb.StandaloneCalcFn(v_custom, v_jp)") {
		t.Errorf("Postgres expected //gorm:func casinodb.StandaloneCalcFn to preserve exact name, got:\n%s", pgSQL)
	}
	// 2. Zero-value initialization
	for _, decl := range []string{
		"v_m_round_id BIGINT := 0;",
		"v_m_amount NUMERIC := 0;",
		"v_m_flag BOOLEAN := FALSE;",
		"v_m_note TEXT := '';",
	} {
		if !strings.Contains(pgSQL, decl) {
			t.Errorf("Postgres missing zero-value declaration %q. Got:\n%s", decl, pgSQL)
		}
	}
	// 3. Postgres SELECT ... INTO NOT FOUND guard preserving prior values
	for _, snippet := range []string{
		"_prev_0 v_m_round_id%TYPE := v_m_round_id;",
		"_prev_1 v_m_amount%TYPE := v_m_amount;",
		"SELECT id, amount INTO v_m_round_id, v_m_amount FROM rounds WHERE id = p_roundID;",
		"IF NOT FOUND THEN",
		"v_m_round_id := _prev_0;",
		"v_m_amount := _prev_1;",
	} {
		if !strings.Contains(pgSQL, snippet) {
			t.Errorf("Postgres missing SelectInto NOT FOUND preservation snippet %q. Got:\n%s", snippet, pgSQL)
		}
	}
}

func TestCommentsMultilineFormattingSignalAndMultiResultSet(t *testing.T) {
	src := `package testpkg

import (
	"context"
	"github.com/user/gormproc"
	"gorm.io/gorm"
)

type MultiRes struct {
	Balance float64
}

type SubSvc struct {
	gormproc.BaseService
}

//gorm:proc casinodb.BigSubProc
func (s *SubSvc) BigSubProc(a int64, b int64, c int64, d int64, e int64) error {
	return nil
}

type Svc2 struct {
	gormproc.BaseService
	db  *gorm.DB
	sub *SubSvc
}

// Procedure header comment
//gorm:procedure
func (s *Svc2) BookMulti(ctx context.Context, roundID int64, actionType int64, tags gormproc.JSON) (MultiRes, error) {
	var res MultiRes
	err := s.db.Transaction(func(tx *gorm.DB) error {
		var bal float64 // player balance
		var foundID int64

		// Fetch round details
		if err := gormproc.SelectInto(tx, ` + "`" + `
			SELECT
				id,
				balance
			FROM rounds
			WHERE id = ?
		` + "`" + `, roundID, &foundID, &bal); err != nil {
			return err
		}

		if foundID == 0 {
			return gormproc.SignalError(10001, "round not found")
		}

		if gormproc.JSONOverlaps(tags, "[]") {
			switch actionType {
			// Bet action
			case 1:
				tx.Exec(` + "`" + `
					UPDATE rounds
					SET status = 1
					WHERE id = ?
				` + "`" + `, roundID)
			}
		}

		if err := s.sub.BigSubProc(roundID, actionType, 3, 4, 5); err != nil {
			return err
		}

		res.Balance = bal
		// Emit second result set
		s.db.Raw("SELECT id, status FROM trans WHERE round_id = ?", roundID).Scan(&foundID)
		return nil
	})
	return res, err
}
`
	procs, err := parser.ParseSource(map[string]string{"bookmulti.go": src})
	if err != nil {
		t.Fatalf("ParseSource failed: %v", err)
	}
	if len(procs) != 1 {
		t.Fatalf("Expected 1 procedure, got %d", len(procs))
	}

	mySQL, err := ToMySQL(procs[0], "m1")
	if err != nil {
		t.Fatalf("ToMySQL failed: %v", err)
	}
	for _, want := range []string{
		"DECLARE EXIT HANDLER FOR SQLEXCEPTION BEGIN ROLLBACK AND NO CHAIN; RESIGNAL; END;",
		"DECLARE v_bal DOUBLE DEFAULT 0; /* player balance */",
		"-- Procedure header comment",
		"SET TRANSACTION ISOLATION LEVEL READ COMMITTED;",
		"START TRANSACTION;",
		"-- Fetch round details",
		"INTO v_foundID, v_bal\n\tFROM rounds\n\tWHERE id = p_roundID;",
		"SIGNAL SQLSTATE '45000' SET\n\t\t\tMYSQL_ERRNO = 10001,\n\t\t\tMESSAGE_TEXT = \"round not found\";",
		"-- Bet action\n\t\tWHEN 1 THEN",
		"CALL casinodb.BigSubProc(\n\t\tp_roundID,\n\t\tp_actionType,\n\t\t3,\n\t\t4,\n\t\t5\n\t);",
		"SELECT v_Balance AS Balance;",
		"SELECT id, status FROM trans WHERE round_id = p_roundID;",
		"COMMIT AND NO CHAIN;",
	} {
		if !strings.Contains(mySQL, want) {
			t.Errorf("MySQL missing expected snippet:\n%s\n\nGot:\n%s", want, mySQL)
		}
	}

	pgSQL, err := ToPostgres(procs[0], "m1")
	if err != nil {
		t.Fatalf("ToPostgres failed: %v", err)
	}
	for _, want := range []string{
		"v_bal NUMERIC := 0; /* player balance */",
		"-- Procedure header comment",
		"-- Fetch round details",
		"RAISE EXCEPTION 'round not found' USING ERRCODE = '45000';",
		"-- Bet action",
		"CALL casinodb.BigSubProc(",
		"PERFORM id, status FROM trans WHERE round_id = p_roundID;",
		"RETURN QUERY SELECT v_Balance AS Balance;",
	} {
		if !strings.Contains(pgSQL, want) {
			t.Errorf("Postgres missing expected snippet:\n%s\n\nGot:\n%s", want, pgSQL)
		}
	}
	if strings.Index(pgSQL, "RETURN QUERY SELECT v_Balance AS Balance;") > strings.Index(pgSQL, "PERFORM id, status FROM trans WHERE round_id = p_roundID;") {
		t.Errorf("Postgres expected RETURN QUERY SELECT before PERFORM. Got:\n%s", pgSQL)
	}
}

func TestPostgresRawQueryNormalizations(t *testing.T) {
	src := `package testpkg

import (
	"context"
	"github.com/user/gormproc"
	"gorm.io/gorm"
)

type NormSvc struct {
	gormproc.BaseService
	db *gorm.DB
}

//gorm:procedure
func (s *NormSvc) NormalizeProc(ctx context.Context, playerID int64, payload string) error {
	var tx *gorm.DB
	var accID int64
	var idsJSON string
	var cnt int64
	var extVal string

	gormproc.SelectInto(tx, "SELECT ACC_iID FROM pokermem.tbl_account USE INDEX(idx_ACC_PLY_ACP) WHERE ACC_PLY_iID = ?", playerID, &accID)
	gormproc.SelectInto(tx, "SELECT JSON_ARRAYAGG(id) FROM items WHERE player_id = ? ORDER BY id", playerID, &idsJSON)
	gormproc.SelectInto(tx, "SELECT CAST(JSON_EXTRACT(?, '$.count') AS UNSIGNED), JSON_LENGTH(?) FROM dual", payload, payload, &cnt, &extVal)
	return nil
}
`
	procs, err := parser.ParseSource(map[string]string{"norm.go": src})
	if err != nil {
		t.Fatalf("ParseSource failed: %v", err)
	}
	if len(procs) != 1 {
		t.Fatalf("Expected 1 procedure, got %d", len(procs))
	}

	mySQL, err := ToMySQL(procs[0], "n1")
	if err != nil {
		t.Fatalf("ToMySQL failed: %v", err)
	}
	if !strings.Contains(mySQL, "FROM pokermem.tbl_account USE INDEX(idx_ACC_PLY_ACP) WHERE") {
		t.Errorf("MySQL should preserve USE INDEX hint, got:\n%s", mySQL)
	}
	if !strings.Contains(mySQL, "DECLARE CONTINUE HANDLER FOR NOT FOUND BEGIN END;") {
		t.Errorf("MySQL missing CONTINUE HANDLER FOR NOT FOUND for SelectInto, got:\n%s", mySQL)
	}
	if !strings.Contains(mySQL, "SELECT JSON_ARRAYAGG(id) INTO v_idsJSON FROM items WHERE player_id = p_playerID;") {
		t.Errorf("MySQL should strip trailing ORDER BY on JSON_ARRAYAGG without GROUP BY, got:\n%s", mySQL)
	}

	pgSQL, err := ToPostgres(procs[0], "n1")
	if err != nil {
		t.Fatalf("ToPostgres failed: %v", err)
	}
	for _, want := range []string{
		"FROM pokermem.tbl_account WHERE ACC_PLY_iID = p_playerID;",
		"SELECT jsonb_agg(id ORDER BY id)::text INTO v_idsJSON FROM items WHERE player_id = p_playerID;",
		"CAST((jsonb_path_query_first((p_payload)::jsonb, ('$.count')::jsonpath) #>> '{}') AS BIGINT)",
		"jsonb_array_length((p_payload)::jsonb)",
	} {
		if !strings.Contains(pgSQL, want) {
			t.Errorf("Postgres missing expected normalization %q.\nGot:\n%s", want, pgSQL)
		}
	}
	if strings.Contains(pgSQL, "USE INDEX") {
		t.Errorf("Postgres should strip USE INDEX hint, got:\n%s", pgSQL)
	}
}

func TestPostgresReturnQueryTextTypeMatch(t *testing.T) {
	src := `package testpkg

import (
	"context"
	"github.com/user/gormproc"
	"gorm.io/gorm"
)

type BookOut struct {
	RoundID  uint32 ` + "`gorm:\"column:roundId\"`" + `
	Currency string ` + "`gorm:\"column:currency\"`" + `
}

type BookSvc struct {
	gormproc.BaseService
	db *gorm.DB
}

//gorm:procedure
func (s *BookSvc) GetBook(ctx context.Context, id int64) (BookOut, error) {
	var res BookOut
	cur := "EUR"
	res.RoundID = uint32(id)
	res.Currency = cur
	return res, nil
}
`
	procs, err := parser.ParseSource(map[string]string{"bookout.go": src})
	if err != nil {
		t.Fatalf("ParseSource failed: %v", err)
	}
	pgSQL, err := ToPostgres(procs[0], "b1")
	if err != nil {
		t.Fatalf("ToPostgres failed: %v", err)
	}
	if !strings.Contains(pgSQL, "RETURNS TABLE(RoundID BIGINT, Currency TEXT)") {
		t.Errorf("Postgres expected RETURNS TABLE(RoundID BIGINT, Currency TEXT), got:\n%s", pgSQL)
	}
	if !strings.Contains(pgSQL, "v_Currency TEXT :=") {
		t.Errorf("Postgres expected v_Currency TEXT (not VARCHAR) to match RETURNS TABLE, got:\n%s", pgSQL)
	}
	if strings.Contains(pgSQL, "v_Currency VARCHAR") {
		t.Errorf("Postgres must not declare v_Currency as VARCHAR when RETURNS TABLE is TEXT, got:\n%s", pgSQL)
	}
}

func TestAllNativeBuiltinFunctionsTranspilation(t *testing.T) {
	src := `package testpkg

import (
	"context"
	"math"

	"github.com/user/gormproc"
	"gorm.io/gorm"
)

type BuiltinSvc struct {
	gormproc.BaseService
	db *gorm.DB
}

//gorm:procedure
func (s *BuiltinSvc) ExerciseAllBuiltins(ctx context.Context, doc gormproc.JSON, amt float64, optPtr *int64) error {
	var tx *gorm.DB

	// 1. JSON Built-in Functions
	jObj := gormproc.JSONObject("k", "v", "n", 1)
	jArr := gormproc.JSONArray("a", 2)
	jSet := gormproc.JSONSet(doc, "$.a", "val")
	jIns := gormproc.JSONInsert(doc, "$.b", "val2")
	jRep := gormproc.JSONReplace(doc, "$.a", "val3")
	jRem := gormproc.JSONRemove(doc, "$.b")
	jCont := gormproc.JSONContains(doc, jObj)
	jContP := gormproc.JSONContainsPath(doc, "one", "$.a")
	jKeys := gormproc.JSONKeys(doc)
	jQuote := gormproc.JSONQuote("raw")
	jUnq := gormproc.JSONUnquote(jQuote)
	jExt := gormproc.JSONExtract(doc, "$.a")
	jTyp := gormproc.JSONType(doc)
	jVal := gormproc.JSONValid(doc)
	jSrch := gormproc.JSONSearch(doc, "one", "val%")

	// 2. Conditional & Null-Handling Built-in Functions
	condVal := gormproc.If(amt > 0, amt, 0.0)
	ifNullVal := gormproc.IfNull(optPtr, 10)
	coalVal := gormproc.Coalesce(optPtr, optPtr)
	nullIfVal := gormproc.NullIf(amt, 0.0)
	greatVal := gormproc.Greatest(amt, 10.0, 20.0)
	leastVal := gormproc.Least(amt, 10.0, 20.0)

	// 3. Math & Bitwise Built-in Functions (gormproc.* and math.*)
	mAbs := gormproc.Abs(amt)
	mRound := gormproc.Round(amt, 2)
	mFloor := gormproc.Floor(amt)
	mCeil := gormproc.Ceil(amt)
	mPow := gormproc.Pow(amt, 2.0)
	mMod := gormproc.Mod(17, 5)
	mBits := gormproc.BitCount(15)
	mRand := gormproc.Rand()

	stdAbs := math.Abs(amt)
	stdFloor := math.Floor(amt)
	stdCeil := math.Ceil(amt)
	stdRound := math.Round(amt)
	stdPow := math.Pow(amt, 3.0)
	var declInit float64 = gormproc.Abs(amt)

	// 4. String Built-in Functions
	sCat := gormproc.Concat("a", "b", "c")
	sCatWS := gormproc.ConcatWS("-", "a", "b")
	sLow := gormproc.Lower(sCat)
	sUp := gormproc.Upper(sCat)
	sTrim := gormproc.Trim(sCat)
	sLTrim := gormproc.LTrim(sCat)
	sRTrim := gormproc.RTrim(sCat)
	sTrimTr := gormproc.TrimTrailing(sCat, "x")
	sTrimLd := gormproc.TrimLeading(sCat, "x")
	sRep := gormproc.Replace(sCat, "a", "z")
	sSub := gormproc.Substring(sCat, 1, 2)
	sSubIdx := gormproc.SubstringIndex(sCat, ".", 1)
	sLeft := gormproc.Left(sCat, 2)
	sRight := gormproc.Right(sCat, 2)
	sLPad := gormproc.LPad(sCat, 5, "0")
	sRPad := gormproc.RPad(sCat, 5, "0")
	sCharLen := gormproc.CharLength(sCat)
	sByteLen := gormproc.ByteLength(sCat)
	sFind := gormproc.FindInSet("a", "a,b,c")
	sFmt := gormproc.Format(amt, 2)
	sLoc := gormproc.Locate("b", sCat)

	// 5. Date/Time, Crypto & Session Built-in Functions
	dNow := gormproc.CurDate()
	dUTC := gormproc.UTCDate()
	tsUTC := gormproc.UTCTimestamp()
	dFmt := gormproc.DateFormat(tsUTC, "%Y-%m-%d")
	dAdd := gormproc.DateAdd(tsUTC, 1, "DAY")
	dAddQ := gormproc.DateAdd(tsUTC, 2, "QUARTER")
	dSub := gormproc.DateSub(tsUTC, 2, "HOUR")
	dDiff := gormproc.DateDiff(dAdd, dSub)
	tsDiff := gormproc.TimestampDiff("SECOND", dSub, dAdd)
	uTs := gormproc.UnixTimestamp(tsUTC)
	fromU := gormproc.FromUnixTime(uTs)
	rowCnt := gormproc.RowCount(tx)
	uuidVal := gormproc.UUID()
	md5Val := gormproc.MD5(sCat)
	sha2Val := gormproc.SHA2(sCat, 256)

	_ = jArr
	_ = jSet
	_ = jIns
	_ = jRep
	_ = jRem
	_ = jCont
	_ = jContP
	_ = jKeys
	_ = jUnq
	_ = jExt
	_ = jTyp
	_ = jVal
	_ = jSrch
	_ = condVal
	_ = ifNullVal
	_ = coalVal
	_ = nullIfVal
	_ = greatVal
	_ = leastVal
	_ = mAbs
	_ = mRound
	_ = mFloor
	_ = mCeil
	_ = mPow
	_ = mMod
	_ = mBits
	_ = mRand
	_ = stdAbs
	_ = stdFloor
	_ = stdCeil
	_ = stdRound
	_ = stdPow
	_ = declInit
	_ = dAddQ
	_ = sCatWS
	_ = sLow
	_ = sUp
	_ = sTrim
	_ = sLTrim
	_ = sRTrim
	_ = sTrimTr
	_ = sTrimLd
	_ = sRep
	_ = sSub
	_ = sSubIdx
	_ = sLeft
	_ = sRight
	_ = sLPad
	_ = sRPad
	_ = sCharLen
	_ = sByteLen
	_ = sFind
	_ = sFmt
	_ = sLoc
	_ = dNow
	_ = dUTC
	_ = dFmt
	_ = dDiff
	_ = tsDiff
	_ = fromU
	_ = rowCnt
	_ = uuidVal
	_ = md5Val
	_ = sha2Val
	return nil
}
`
	procs, err := parser.ParseSource(map[string]string{"builtins.go": src})
	if err != nil {
		t.Fatalf("ParseSource failed: %v", err)
	}
	if len(procs) != 1 {
		t.Fatalf("Expected 1 procedure, got %d", len(procs))
	}

	mySQL, err := ToMySQL(procs[0], "b1")
	if err != nil {
		t.Fatalf("ToMySQL failed: %v", err)
	}
	myExpected := []string{
		`DECLARE v_condVal DOUBLE DEFAULT 0;`,
		`DECLARE v_ifNullVal BIGINT DEFAULT 0;`,
		`DECLARE v_coalVal BIGINT DEFAULT 0;`,
		`DECLARE v_nullIfVal DOUBLE DEFAULT 0;`,
		`DECLARE v_greatVal DOUBLE DEFAULT 0;`,
		`DECLARE v_leastVal DOUBLE DEFAULT 0;`,
		`DECLARE v_declInit DOUBLE DEFAULT 0;`,
		`SET v_declInit = ABS(p_amt);`,
		`JSON_OBJECT("k", "v", "n", 1)`,
		`JSON_ARRAY("a", 2)`,
		`JSON_SET(p_doc, "$.a", "val")`,
		`JSON_INSERT(p_doc, "$.b", "val2")`,
		`JSON_REPLACE(p_doc, "$.a", "val3")`,
		`JSON_REMOVE(p_doc, "$.b")`,
		`JSON_CONTAINS(p_doc, v_jObj)`,
		`JSON_CONTAINS_PATH(p_doc, "one", "$.a")`,
		`JSON_KEYS(p_doc)`,
		`JSON_QUOTE("raw")`,
		`JSON_UNQUOTE(v_jQuote)`,
		`JSON_EXTRACT(p_doc, "$.a")`,
		`JSON_TYPE(p_doc)`,
		`JSON_VALID(p_doc)`,
		`JSON_SEARCH(p_doc, "one", "val%")`,
		`IF(p_amt > 0, p_amt, 0.0)`,
		`IFNULL(p_optPtr, 10)`,
		`COALESCE(p_optPtr, p_optPtr)`,
		`NULLIF(p_amt, 0.0)`,
		`GREATEST(p_amt, 10.0, 20.0)`,
		`LEAST(p_amt, 10.0, 20.0)`,
		`SET v_mAbs = ABS(p_amt);`,
		`SET v_mRound = ROUND(p_amt, 2);`,
		`SET v_mFloor = FLOOR(p_amt);`,
		`SET v_mCeil = CEIL(p_amt);`,
		`SET v_mPow = POW(p_amt, 2.0);`,
		`SET v_mMod = MOD(17, 5);`,
		`SET v_mBits = BIT_COUNT(15);`,
		`SET v_mRand = RAND();`,
		`SET v_stdAbs = ABS(p_amt);`,
		`SET v_stdFloor = FLOOR(p_amt);`,
		`SET v_stdCeil = CEIL(p_amt);`,
		`SET v_stdRound = ROUND(p_amt);`,
		`SET v_stdPow = POW(p_amt, 3.0);`,
		`CONCAT("a", "b", "c")`,
		`CONCAT_WS("-", "a", "b")`,
		`LOWER(v_sCat)`,
		`UPPER(v_sCat)`,
		`TRIM(v_sCat)`,
		`LTRIM(v_sCat)`,
		`RTRIM(v_sCat)`,
		`TRIM(TRAILING "x" FROM v_sCat)`,
		`TRIM(LEADING "x" FROM v_sCat)`,
		`REPLACE(v_sCat, "a", "z")`,
		`SUBSTRING(v_sCat, 1, 2)`,
		`SUBSTRING_INDEX(v_sCat, ".", 1)`,
		`LEFT(v_sCat, 2)`,
		`RIGHT(v_sCat, 2)`,
		`LPAD(v_sCat, 5, "0")`,
		`RPAD(v_sCat, 5, "0")`,
		`CHAR_LENGTH(v_sCat)`,
		`LENGTH(v_sCat)`,
		`FIND_IN_SET("a", "a,b,c")`,
		`FORMAT(p_amt, 2)`,
		`LOCATE("b", v_sCat)`,
		`CURDATE()`,
		`UTC_DATE()`,
		`UTC_TIMESTAMP()`,
		`DATE_FORMAT(v_tsUTC, "%Y-%m-%d")`,
		`DATE_ADD(v_tsUTC, INTERVAL 1 DAY)`,
		`DATE_ADD(v_tsUTC, INTERVAL 2 QUARTER)`,
		`DATE_SUB(v_tsUTC, INTERVAL 2 HOUR)`,
		`DATEDIFF(v_dAdd, v_dSub)`,
		`TIMESTAMPDIFF(SECOND, v_dSub, v_dAdd)`,
		`UNIX_TIMESTAMP(v_tsUTC)`,
		`FROM_UNIXTIME(v_uTs)`,
		`ROW_COUNT()`,
		`UUID()`,
		`MD5(v_sCat)`,
		`SHA2(v_sCat, 256)`,
	}
	for _, exp := range myExpected {
		if !strings.Contains(mySQL, exp) {
			t.Errorf("MySQL missing expected builtin output %q.\nGot:\n%s", exp, mySQL)
		}
	}

	pgSQL, err := ToPostgres(procs[0], "b1")
	if err != nil {
		t.Fatalf("ToPostgres failed: %v", err)
	}
	pgExpected := []string{
		`v_condVal NUMERIC := 0;`,
		`v_ifNullVal BIGINT := 0;`,
		`v_coalVal BIGINT := 0;`,
		`v_nullIfVal NUMERIC := 0;`,
		`v_greatVal NUMERIC := 0;`,
		`v_leastVal NUMERIC := 0;`,
		`v_declInit NUMERIC := 0;`,
		`v_declInit := ABS(p_amt);`,
		`jsonb_build_object('k', 'v', 'n', 1)::text`,
		`jsonb_build_array('a', 2)::text`,
		`jsonb_set((p_doc)::jsonb, string_to_array(trim(leading '$.' from '$.a'), '.'), to_jsonb(('val')::text), true)::text`,
		`jsonb_set((p_doc)::jsonb, string_to_array(trim(leading '$.' from '$.b'), '.'), to_jsonb(('val2')::text), true)::text`,
		`jsonb_set((p_doc)::jsonb, string_to_array(trim(leading '$.' from '$.a'), '.'), to_jsonb(('val3')::text), false)::text`,
		`((p_doc)::jsonb #- string_to_array(trim(leading '$.' from '$.b'), '.'))::text`,
		`((p_doc)::jsonb @> (v_jObj)::jsonb)`,
		`jsonb_path_exists((p_doc)::jsonb, ('$.a')::jsonpath)`,
		`(SELECT COALESCE(jsonb_agg(k), '[]'::jsonb)::text FROM jsonb_object_keys((p_doc)::jsonb) AS k)`,
		`to_jsonb(('raw')::text)::text`,
		`((v_jQuote)::jsonb #>> '{}')`,
		`jsonb_path_query_first((p_doc)::jsonb, ('$.a')::jsonpath)::text`,
		`UPPER(jsonb_typeof((p_doc)::jsonb))`,
		`((p_doc) IS JSON)`,
		`(CASE WHEN p_amt > 0 THEN p_amt ELSE 0.0 END)`,
		`COALESCE(p_optPtr, 10)`,
		`COALESCE(p_optPtr, p_optPtr)`,
		`NULLIF(p_amt, 0.0)`,
		`GREATEST(p_amt, 10.0, 20.0)`,
		`LEAST(p_amt, 10.0, 20.0)`,
		`v_mAbs := ABS(p_amt);`,
		`v_mRound := ROUND(p_amt, 2);`,
		`v_mFloor := FLOOR(p_amt);`,
		`v_mCeil := CEIL(p_amt);`,
		`v_mPow := POW(p_amt, 2.0);`,
		`v_mMod := MOD(17, 5);`,
		`v_mBits := bit_count((15)::bit(64));`,
		`v_mRand := RANDOM();`,
		`v_stdAbs := ABS(p_amt);`,
		`v_stdFloor := FLOOR(p_amt);`,
		`v_stdCeil := CEIL(p_amt);`,
		`v_stdRound := ROUND(p_amt);`,
		`v_stdPow := POW(p_amt, 3.0);`,
		`CONCAT('a', 'b', 'c')`,
		`CONCAT_WS('-', 'a', 'b')`,
		`LOWER(v_sCat)`,
		`UPPER(v_sCat)`,
		`TRIM(v_sCat)`,
		`LTRIM(v_sCat)`,
		`RTRIM(v_sCat)`,
		`TRIM(TRAILING 'x' FROM v_sCat)`,
		`TRIM(LEADING 'x' FROM v_sCat)`,
		`REPLACE(v_sCat, 'a', 'z')`,
		`SUBSTRING(v_sCat, 1, 2)`,
		`split_part(v_sCat, '.', 1)`,
		`LEFT(v_sCat, 2)`,
		`RIGHT(v_sCat, 2)`,
		`LPAD(v_sCat, 5, '0')`,
		`RPAD(v_sCat, 5, '0')`,
		`CHAR_LENGTH(v_sCat)`,
		`OCTET_LENGTH(v_sCat)`,
		`COALESCE(array_position(string_to_array('a,b,c', ','), 'a'), 0)`,
		`ROUND((p_amt)::numeric, 2)::text`,
		`POSITION('b' IN v_sCat)`,
		`CURRENT_DATE::text`,
		`(CURRENT_TIMESTAMP AT TIME ZONE 'UTC')::date::text`,
		`(CURRENT_TIMESTAMP AT TIME ZONE 'UTC')::text`,
		`to_char((v_tsUTC)::timestamp, 'YYYY-MM-DD')`,
		`((v_tsUTC)::timestamp + ((1)::text || ' DAY')::interval)::text`,
		`((v_tsUTC)::timestamp + (((2) * 3)::text || ' MONTH')::interval)::text`,
		`((v_tsUTC)::timestamp - ((2)::text || ' HOUR')::interval)::text`,
		`((v_dAdd)::date - (v_dSub)::date)`,
		`EXTRACT(EPOCH FROM ((v_dAdd)::timestamp - (v_dSub)::timestamp))::bigint`,
		`EXTRACT(EPOCH FROM (v_tsUTC)::timestamp)::bigint`,
		`to_timestamp(v_uTs)::text`,
		`GET DIAGNOSTICS v_rowCnt = ROW_COUNT;`,
		`gen_random_uuid()::text`,
		`MD5(v_sCat)`,
		`encode(sha256((v_sCat)::bytea), 'hex')`,
	}
	for _, exp := range pgExpected {
		if !strings.Contains(pgSQL, exp) {
			t.Errorf("Postgres missing expected builtin output %q.\nGot:\n%s", exp, pgSQL)
		}
	}
}

func TestLoop234PackageRequests(t *testing.T) {
	src := `package testpkg

import (
	"context"
	"fmt"

	"github.com/user/gormproc"
	"gorm.io/gorm"
)

type AddItemResult struct {
	ExtID        string ` + "`gorm:\"column:extId\"`" + `
	CasinogameID uint32 ` + "`gorm:\"column:casinogameId\"`" + `
}

type SanityResult struct {
	Sane     bool          ` + "`gorm:\"column:o_sane\"`" + `
	Errors   gormproc.JSON ` + "`gorm:\"column:o_errors\"`" + `
	Warnings gormproc.JSON ` + "`gorm:\"column:o_warnings\"`" + `
}

type LoopSvc struct {
	gormproc.BaseService
	db *gorm.DB
}

//gorm:procedure
func (s *LoopSvc) SubBonusCheck(ctx context.Context, i_bonusTemplateId uint32, i_vipLevel_name_old *string, io_errors *gormproc.JSON, o_status *uint32) error {
	var tx *gorm.DB
	var m_previousUpper *gormproc.Decimal
	var m_plus gormproc.Decimal = 0.000000000000000001
	var cConst_Limit uint64 = 100
	var eError_BadDomain int16 = 2
	var o_warnings gormproc.JSON = "[]"

	if i_bonusTemplateId == 0 {
		return gormproc.SignalError(int64(eError_BadDomain), "type is 'include', but empty")
	}

	msg := fmt.Sprintf("type 'fixed' limit %d prev %s", cConst_Limit, gormproc.IfNullString(m_previousUpper, "<NULL>"))
	*io_errors = gormproc.JSONArrayAppend(*io_errors, "$", msg)
	*io_errors = gormproc.JSONArrayAppend(*io_errors, "$", "literal err")
	*o_status = uint32(cConst_Limit)
	_ = tx
	_ = m_plus
	_ = i_vipLevel_name_old
	_ = o_warnings
	return nil
}

//gorm:procedure
func (s *LoopSvc) MainSanityAndVip(ctx context.Context, i_player_id uint64, i_streamTimestamp string, i_payload gormproc.JSON) (SanityResult, error) {
	var res SanityResult
	var tx *gorm.DB
	var m_streamDateHour string = gormproc.DateFormat(i_streamTimestamp, "%Y-%m-%d %H:00:00")
	var m_options *gormproc.JSON
	var m_logNotExists bool
	var m_pct gormproc.Decimal = 50.5
	var m_thresh uint64 = 25

	_ = gormproc.SelectInto(tx, "SELECT NOT EXISTS(SELECT 1 FROM vip_log WHERE player_id = ?)", i_player_id, &m_logNotExists)
	_ = gormproc.SelectInto(tx, "SELECT 1 FROM dual", &m_thresh)
	_ = gormproc.SelectInto(tx, "SELECT EXISTS(SELECT COUNT(*) AS cnt FROM bonus_crm2 WHERE bonusTemplate_id = ? GROUP BY tblPlayer_id HAVING cnt > 1)", i_player_id, &m_logNotExists)

	if m_options == nil {
		res.Sane = false
		res.Errors = gormproc.JSONArray("no such 'bonus' template")
		res.Warnings = "[]"
		return res, nil
	}

	if m_logNotExists && m_pct >= gormproc.Decimal(m_thresh) {
		var m_isBlocked bool
		_ = gormproc.SelectInto(tx, "SELECT is_blocked FROM players WHERE id = ?", i_player_id, &m_isBlocked)
		_ = s.db.Transaction(func(tx *gorm.DB) error {
			var i int64
			for i = 0; i < 2; i++ {
				var m_innerIdx int64 = 0
				m_innerIdx = m_innerIdx + 1
				_ = m_innerIdx
			}
			tx.Exec("DROP TEMPORARY TABLE IF EXISTS casinodb.tmp_Integration_Cg_Add")
			tx.Exec("CREATE TEMPORARY TABLE casinodb.tmp_Integration_Cg_Add (casinogameId INT UNSIGNED NOT NULL, extId VARCHAR(255) CHARACTER SET latin1 COLLATE latin1_bin)")
			tx.Exec("INSERT INTO vip_summary (player_id, hr, meta) VALUES (?, ?, JSON_OBJECT('k', 1)) ON DUPLICATE KEY UPDATE hr = hr", i_player_id, m_streamDateHour)
			tx.Exec("INSERT INTO pokermem.casinogames_currency (casinogames_id, currency) VALUES (?, ?) ON DUPLICATE KEY UPDATE casinogames_id = ?", i_player_id, m_streamDateHour, i_player_id)
			tx.Exec("INSERT INTO vip_points (player_id, pts) VALUES (?, 10) ON DUPLICATE KEY UPDATE pts = VALUES(pts) + 1", i_player_id)
			tx.Exec("INSERT INTO vip_player_pointhistory_summary (player_id, streamDateHour, vipActionRule_id, points, count) VALUES (?, ?, 1, 10, 1) ON DUPLICATE KEY UPDATE points = 10, count = count + 1", i_player_id, m_streamDateHour)
			return nil
		})
		tx.Exec("UPDATE players SET seen = 1 WHERE id = ?", i_player_id)
	}

	obj := gormproc.FromJsonObject(i_payload, "$.obj")
	u1 := gormproc.FromJsonUint64(i_payload, "$.u")
	u2 := gormproc.FromJsonUint64Optional(i_payload, "$.uopt")
	_ = obj
	_ = u1
	_ = u2

	res.Sane = true
	res.Errors = "[]"
	res.Warnings = "[]"
	return res, nil
}

//gorm:procedure
func (s *LoopSvc) ListAddedItems(ctx context.Context, i_id uint32) ([]AddItemResult, error) {
	s.db.Raw("SELECT extId, casinogameId FROM casinodb.tmp_Integration_Cg_Add WHERE casinogameId = ?", i_id)
	return nil, nil
}
`
	procs, err := parser.ParseSource(map[string]string{"loop234.go": src})
	if err != nil {
		t.Fatalf("ParseSource failed: %v", err)
	}
	procMap := make(map[string]*parser.Procedure)
	for _, p := range procs {
		procMap[p.Name] = p
	}

	// 1. SubBonusCheck: INOUT/OUT pointer params, *gormproc.Decimal, *io_errors = ..., cConst_/eError_ with v_, single quote escaping, IfNullString, skip var tx
	subProc := procMap["SubBonusCheck"]
	if subProc == nil {
		t.Fatalf("SubBonusCheck not found")
	}
	mySub, err := ToMySQL(subProc, "s1")
	if err != nil {
		t.Fatalf("ToMySQL(SubBonusCheck) failed: %v", err)
	}
	if strings.Contains(mySub, "v_tx") {
		t.Errorf("MySQL should not declare unused v_tx for *gorm.DB:\n%s", mySub)
	}
	for _, want := range []string{
		"CREATE PROCEDURE subbonuscheck_s1(IN p_i_bonusTemplateId BIGINT, IN p_i_vipLevel_name_old TEXT, INOUT p_io_errors JSON, OUT p_o_status BIGINT)",
		"DECLARE v_m_previousUpper DECIMAL(65,18);",
		"DECLARE v_m_plus DECIMAL(65,18) DEFAULT 0.000000000000000001;",
		"DECLARE v_cConst_Limit BIGINT DEFAULT 100;",
		"DECLARE v_eError_BadDomain SMALLINT DEFAULT 2;",
		"DECLARE v_o_warnings JSON;",
		"SET v_o_warnings = \"[]\";",
		"MYSQL_ERRNO = v_eError_BadDomain,",
		"IFNULL(v_m_previousUpper, \"<NULL>\")",
		"SET p_io_errors = JSON_ARRAY_APPEND(p_io_errors, \"$\", v_msg);",
		"SET p_o_status = v_cConst_Limit;",
	} {
		if !strings.Contains(mySub, want) {
			t.Errorf("MySQL SubBonusCheck missing %q.\nGot:\n%s", want, mySub)
		}
	}

	pgSub, err := ToPostgres(subProc, "s1")
	if err != nil {
		t.Fatalf("ToPostgres(SubBonusCheck) failed: %v", err)
	}
	if strings.Contains(pgSub, "v_tx") {
		t.Errorf("Postgres should not declare unused v_tx for *gorm.DB:\n%s", pgSub)
	}
	for _, want := range []string{
		"subbonuscheck_s1(p_i_bonusTemplateId BIGINT, p_i_vipLevel_name_old TEXT, INOUT p_io_errors TEXT, INOUT p_o_status BIGINT)",
		"v_m_previousUpper NUMERIC;",
		"RAISE EXCEPTION 'type is ''include'', but empty' USING ERRCODE = '45000';",
		"CONCAT('type ''fixed'' limit ', v_cConst_Limit, ' prev ', COALESCE((v_m_previousUpper)::text, '<NULL>'))",
		"p_io_errors := ((p_io_errors)::jsonb || jsonb_build_array(COALESCE(to_jsonb(v_msg), 'null'::jsonb)))::text;",
		"p_io_errors := ((p_io_errors)::jsonb || jsonb_build_array(to_jsonb(('literal err')::text)))::text;",
		"p_o_status := v_cConst_Limit;",
	} {
		if !strings.Contains(pgSub, want) {
			t.Errorf("Postgres SubBonusCheck missing %q.\nGot:\n%s", want, pgSub)
		}
	}

	// 2. MainSanityAndVip: early return (LEAVE proc / RETURN), return struct field types in MySQL (BOOLEAN, JSON),
	// SelectInto without FROM, nested Transaction inside IF, inner-loop var reset, non-literal var initializer, gormproc.Decimal(x)
	mainProc := procMap["MainSanityAndVip"]
	if mainProc == nil {
		t.Fatalf("MainSanityAndVip not found")
	}
	myMain, err := ToMySQL(mainProc, "m1")
	if err != nil {
		t.Fatalf("ToMySQL(MainSanityAndVip) failed: %v", err)
	}
	for _, want := range []string{
		"proc: BEGIN",
		"DECLARE v_Sane BOOLEAN DEFAULT FALSE;",
		"DECLARE v_Errors JSON;",
		"DECLARE v_Warnings JSON;",
		"SET v_m_streamDateHour = DATE_FORMAT(p_i_streamTimestamp, \"%Y-%m-%d %H:00:00\");",
		"SELECT NOT EXISTS(SELECT 1 FROM vip_log WHERE player_id = p_i_player_id) INTO v_m_logNotExists;",
		"IF v_m_options IS NULL THEN",
		"LEAVE proc;",
		"IF v_m_logNotExists AND v_m_pct >= v_m_thresh THEN",
		"SELECT is_blocked INTO v_m_isBlocked FROM players WHERE id = p_i_player_id;",
		"START TRANSACTION;",
		"SET v_m_innerIdx = 0;",
		"COMMIT AND NO CHAIN;",
		"UPDATE players SET seen = 1 WHERE id = p_i_player_id;",
		"pokermem.FromJson_object(p_i_payload, \"$.obj\")",
		"pokermem.FromJson_uint64(p_i_payload, \"$.u\")",
		"pokermem.FromJson_uint64_optional(p_i_payload, \"$.uopt\")",
		"END proc;",
	} {
		if !strings.Contains(myMain, want) {
			t.Errorf("MySQL MainSanityAndVip missing %q.\nGot:\n%s", want, myMain)
		}
	}

	pgMain, err := ToPostgres(mainProc, "m1")
	if err != nil {
		t.Fatalf("ToPostgres(MainSanityAndVip) failed: %v", err)
	}
	for _, want := range []string{
		"RETURNS TABLE(Sane BOOLEAN, Errors TEXT, Warnings TEXT)",
		"v_m_streamDateHour := to_char((p_i_streamTimestamp)::timestamp, 'YYYY-MM-DD HH24:00:00');",
		"SELECT NOT EXISTS(SELECT 1 FROM vip_log WHERE player_id = p_i_player_id) INTO v_m_logNotExists;",
		"SELECT 1 INTO v_m_thresh;",
		"RETURN QUERY SELECT v_Sane AS Sane, v_Errors AS Errors, v_Warnings AS Warnings;\n\t\tRETURN;",
		"IF v_m_logNotExists AND v_m_pct >= v_m_thresh THEN",
		"v_m_innerIdx := 0;",
		"DROP TABLE IF EXISTS tmp_Integration_Cg_Add;",
		"CREATE TEMPORARY TABLE tmp_Integration_Cg_Add (casinogameId BIGINT NOT NULL, extId TEXT);",
		"jsonb_build_object('k', 1)::text) ON CONFLICT DO NOTHING;",
		"INSERT INTO pokermem.casinogames_currency (casinogames_id, currency) VALUES (p_i_player_id, v_m_streamDateHour) ON CONFLICT DO NOTHING;",
		"ON CONFLICT (player_id) DO UPDATE SET pts = EXCLUDED.pts + 1;",
		"ON CONFLICT (player_id, streamDateHour, vipActionRule_id) DO UPDATE SET points = 10, count = vip_player_pointhistory_summary.count + 1;",
		"HAVING COUNT(*) > 1)",
		"UPDATE players SET seen = 1 WHERE id = p_i_player_id;",
	} {
		if !strings.Contains(pgMain, want) {
			t.Errorf("Postgres MainSanityAndVip missing %q.\nGot:\n%s", want, pgMain)
		}
	}
	if strings.Contains(pgMain, "FROM dual") {
		t.Errorf("Postgres should strip FROM dual:\n%s", pgMain)
	}

	// 3. ListAddedItems: slice return type ([]AddItemResult, error) -> RETURNS TABLE(extId TEXT, casinogameId BIGINT)
	listProc := procMap["ListAddedItems"]
	if listProc == nil {
		t.Fatalf("ListAddedItems not found")
	}
	pgList, err := ToPostgres(listProc, "l1")
	if err != nil {
		t.Fatalf("ToPostgres(ListAddedItems) failed: %v", err)
	}
	if !strings.Contains(pgList, "RETURNS TABLE(extId TEXT, casinogameId BIGINT)") {
		t.Errorf("Postgres slice return type expected RETURNS TABLE(extId TEXT, casinogameId BIGINT), got:\n%s", pgList)
	}
	if !strings.Contains(pgList, "FROM tmp_Integration_Cg_Add WHERE") {
		t.Errorf("Postgres expected casinodb.tmp_ schema prefix stripped, got:\n%s", pgList)
	}
}

func TestPostgresPGToJsonbConversions(t *testing.T) {
	src := `package testpkg

import (
	"context"

	"github.com/user/gormproc"
	"gorm.io/gorm"
)

type JsonbSvc struct {
	gormproc.BaseService
	db *gorm.DB
}

//gorm:procedure
func (s *JsonbSvc) ExerciseJsonb(ctx context.Context, arr gormproc.JSON, doc gormproc.JSON, msg string) error {
	// 1. JSONArrayAppend: string literal (incl. escaped single quote), nested JSONObject/JSONArray/JSONSet/JSONMergePreserve/JSONKeys/JSONExtract/JSONRemove, nil, scalars/vars, binary comparison
	a1 := gormproc.JSONArrayAppend(arr, "$", "it's bad")
	a2 := gormproc.JSONArrayAppend(arr, "$", gormproc.JSONObject("msg", "bad", "code", 1))
	a3 := gormproc.JSONArrayAppend(arr, "$", gormproc.JSONArray("x", 2))
	a4 := gormproc.JSONArrayAppend(arr, "$", gormproc.JSONSet(doc, "$.k", "v"))
	a5 := gormproc.JSONArrayAppend(arr, "$", gormproc.JSONMergePreserve(arr, doc))
	a6 := gormproc.JSONArrayAppend(arr, "$", gormproc.JSONKeys(doc))
	a7 := gormproc.JSONArrayAppend(arr, "$", gormproc.JSONExtract(doc, "$.k"))
	a8 := gormproc.JSONArrayAppend(arr, "$", gormproc.JSONRemove(doc, "$.k"))
	a9 := gormproc.JSONArrayAppend(arr, "$", nil)
	a10 := gormproc.JSONArrayAppend(arr, "$", msg)
	a11 := gormproc.JSONArrayAppend(arr, "$", 123)
	a12 := gormproc.JSONArrayAppend(arr, "$", true)
	a13 := gormproc.JSONArrayAppend(arr, "$", "a" == "b")

	// 2. JSONSet / JSONInsert / JSONReplace: string literal, nested JSONObject/JSONExtract, JSONQuote, binary comparison, nil, var
	s1 := gormproc.JSONSet(doc, "$.a", "lit_set")
	s2 := gormproc.JSONSet(doc, "$.obj", gormproc.JSONObject("nested", 1))
	s3 := gormproc.JSONSet(doc, "$.nul", nil)
	s4 := gormproc.JSONSet(doc, "$.v", msg)
	s5 := gormproc.JSONSet(doc, "$.ext", gormproc.JSONExtract(doc, "$.missing"))
	s6 := gormproc.JSONSet(doc, "$.quoted", gormproc.JSONQuote("hello"))
	s7 := gormproc.JSONSet(doc, "$.cmp", "a" == "b")
	r1 := gormproc.JSONReplace(doc, "$.a", "lit_rep")
	r2 := gormproc.JSONReplace(doc, "$.obj", gormproc.JSONObject("nested", 2))
	r3 := gormproc.JSONReplace(doc, "$.nul", nil)
	i1 := gormproc.JSONInsert(doc, "$.b", "lit_ins")

	// 3. JSONQuote: string literal, variable, nested JSONObject (must remain quoted as JSON string)
	q1 := gormproc.JSONQuote("hello")
	q2 := gormproc.JSONQuote(msg)
	q3 := gormproc.JSONQuote(gormproc.JSONObject("k", "v"))

	// 4. Nested JSONObject / JSONArray (incl. JSONQuote which must NOT be cast ::jsonb)
	n1 := gormproc.JSONObject("inner", gormproc.JSONObject("x", 1))
	n2 := gormproc.JSONArray(gormproc.JSONObject("x", 1))
	n3 := gormproc.JSONArray(gormproc.JSONQuote("hello"))

	_ = a1
	_ = a2
	_ = a3
	_ = a4
	_ = a5
	_ = a6
	_ = a7
	_ = a8
	_ = a9
	_ = a10
	_ = a11
	_ = a12
	_ = a13
	_ = s1
	_ = s2
	_ = s3
	_ = s4
	_ = s5
	_ = s6
	_ = s7
	_ = r1
	_ = r2
	_ = r3
	_ = i1
	_ = q1
	_ = q2
	_ = q3
	_ = n1
	_ = n2
	_ = n3
	return nil
}
`
	procs, err := parser.ParseSource(map[string]string{"jsonb.go": src})
	if err != nil {
		t.Fatalf("ParseSource failed: %v", err)
	}
	if len(procs) != 1 {
		t.Fatalf("Expected 1 procedure, got %d", len(procs))
	}

	pgSQL, err := ToPostgres(procs[0], "j1")
	if err != nil {
		t.Fatalf("ToPostgres failed: %v", err)
	}

	expected := []string{
		`v_a1 := ((p_arr)::jsonb || jsonb_build_array(to_jsonb(('it''s bad')::text)))::text;`,
		`v_a2 := ((p_arr)::jsonb || jsonb_build_array(COALESCE((jsonb_build_object('msg', 'bad', 'code', 1)::text)::jsonb, 'null'::jsonb)))::text;`,
		`v_a3 := ((p_arr)::jsonb || jsonb_build_array(COALESCE((jsonb_build_array('x', 2)::text)::jsonb, 'null'::jsonb)))::text;`,
		`v_a4 := ((p_arr)::jsonb || jsonb_build_array(COALESCE((jsonb_set((p_doc)::jsonb, string_to_array(trim(leading '$.' from '$.k'), '.'), to_jsonb(('v')::text), true)::text)::jsonb, 'null'::jsonb)))::text;`,
		`v_a5 := ((p_arr)::jsonb || jsonb_build_array(COALESCE((((p_arr)::jsonb || (p_doc)::jsonb)::text)::jsonb, 'null'::jsonb)))::text;`,
		`v_a6 := ((p_arr)::jsonb || jsonb_build_array(COALESCE(((SELECT COALESCE(jsonb_agg(k), '[]'::jsonb)::text FROM jsonb_object_keys((p_doc)::jsonb) AS k))::jsonb, 'null'::jsonb)))::text;`,
		`v_a7 := ((p_arr)::jsonb || jsonb_build_array(COALESCE((jsonb_path_query_first((p_doc)::jsonb, ('$.k')::jsonpath)::text)::jsonb, 'null'::jsonb)))::text;`,
		`v_a8 := ((p_arr)::jsonb || jsonb_build_array(COALESCE((((p_doc)::jsonb #- string_to_array(trim(leading '$.' from '$.k'), '.'))::text)::jsonb, 'null'::jsonb)))::text;`,
		`v_a9 := ((p_arr)::jsonb || jsonb_build_array('null'::jsonb))::text;`,
		`v_a10 := ((p_arr)::jsonb || jsonb_build_array(COALESCE(to_jsonb(p_msg), 'null'::jsonb)))::text;`,
		`v_a11 := ((p_arr)::jsonb || jsonb_build_array(to_jsonb(123)))::text;`,
		`v_a12 := ((p_arr)::jsonb || jsonb_build_array(to_jsonb(TRUE)))::text;`,
		`v_a13 := ((p_arr)::jsonb || jsonb_build_array(COALESCE(to_jsonb('a' = 'b'), 'null'::jsonb)))::text;`,
		`v_s1 := jsonb_set((p_doc)::jsonb, string_to_array(trim(leading '$.' from '$.a'), '.'), to_jsonb(('lit_set')::text), true)::text;`,
		`v_s2 := jsonb_set((p_doc)::jsonb, string_to_array(trim(leading '$.' from '$.obj'), '.'), COALESCE((jsonb_build_object('nested', 1)::text)::jsonb, 'null'::jsonb), true)::text;`,
		`v_s3 := jsonb_set((p_doc)::jsonb, string_to_array(trim(leading '$.' from '$.nul'), '.'), 'null'::jsonb, true)::text;`,
		`v_s4 := jsonb_set((p_doc)::jsonb, string_to_array(trim(leading '$.' from '$.v'), '.'), COALESCE(to_jsonb(p_msg), 'null'::jsonb), true)::text;`,
		`v_s5 := jsonb_set((p_doc)::jsonb, string_to_array(trim(leading '$.' from '$.ext'), '.'), COALESCE((jsonb_path_query_first((p_doc)::jsonb, ('$.missing')::jsonpath)::text)::jsonb, 'null'::jsonb), true)::text;`,
		`v_s6 := jsonb_set((p_doc)::jsonb, string_to_array(trim(leading '$.' from '$.quoted'), '.'), COALESCE(to_jsonb(to_jsonb(('hello')::text)::text), 'null'::jsonb), true)::text;`,
		`v_s7 := jsonb_set((p_doc)::jsonb, string_to_array(trim(leading '$.' from '$.cmp'), '.'), COALESCE(to_jsonb('a' = 'b'), 'null'::jsonb), true)::text;`,
		`v_r1 := jsonb_set((p_doc)::jsonb, string_to_array(trim(leading '$.' from '$.a'), '.'), to_jsonb(('lit_rep')::text), false)::text;`,
		`v_r2 := jsonb_set((p_doc)::jsonb, string_to_array(trim(leading '$.' from '$.obj'), '.'), COALESCE((jsonb_build_object('nested', 2)::text)::jsonb, 'null'::jsonb), false)::text;`,
		`v_r3 := jsonb_set((p_doc)::jsonb, string_to_array(trim(leading '$.' from '$.nul'), '.'), 'null'::jsonb, false)::text;`,
		`v_i1 := jsonb_set((p_doc)::jsonb, string_to_array(trim(leading '$.' from '$.b'), '.'), to_jsonb(('lit_ins')::text), true)::text;`,
		`v_q1 := to_jsonb(('hello')::text)::text;`,
		`v_q2 := to_jsonb(p_msg)::text;`,
		`v_q3 := to_jsonb(jsonb_build_object('k', 'v')::text)::text;`,
		`v_n1 := jsonb_build_object('inner', (jsonb_build_object('x', 1)::text)::jsonb)::text;`,
		`v_n2 := jsonb_build_array((jsonb_build_object('x', 1)::text)::jsonb)::text;`,
		`v_n3 := jsonb_build_array(to_jsonb(('hello')::text)::text)::text;`,
	}
	for _, want := range expected {
		if !strings.Contains(pgSQL, want) {
			t.Errorf("Postgres JSONB conversion missing %q.\nGot:\n%s", want, pgSQL)
		}
	}

	// Ensure untyped string literals, bare NULL, binary comparisons, and JSONQuote are handled accurately
	for _, forbidden := range []string{
		`to_jsonb('it''s bad')`,
		`to_jsonb('lit_set')`,
		`to_jsonb('lit_rep')`,
		`to_jsonb('lit_ins')`,
		`to_jsonb('hello')`,
		`to_jsonb(NULL)`,
		`to_jsonb(('a' = 'b')::text)`,
		`(to_jsonb(('hello')::text)::text)::jsonb`,
		`to_jsonb(jsonb_build_object('msg'`,
	} {
		if strings.Contains(pgSQL, forbidden) {
			t.Errorf("Postgres JSONB output contains forbidden pattern %q.\nGot:\n%s", forbidden, pgSQL)
		}
	}
}







