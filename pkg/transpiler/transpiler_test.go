package transpiler

import (
	"go/ast"
	goParser "go/parser"
	"go/token"
	"strings"
	"testing"

	"github.com/Zvezdan95/goproc/pkg/parser"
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
	if !strings.Contains(pgBilling, "ProcessBilling_testhash(p_userID BIGINT, p_amount NUMERIC)") {
		t.Errorf("Postgres signature mismatch. Got:\n%s", pgBilling)
	}
	if !strings.Contains(pgBilling, "RAISE EXCEPTION 'amount must be greater than zero'") {
		t.Errorf("Postgres RAISE EXCEPTION missing. Got:\n%s", pgBilling)
	}
	if !strings.Contains(pgBilling, "SELECT id::BIGINT, total::NUMERIC FROM invoices WHERE user_id = p_userID") {
		t.Errorf("Postgres query missing. Got:\n%s", pgBilling)
	}

	myBilling, err := ToMySQL(billingProc, "testhash")
	if err != nil {
		t.Fatalf("ToMySQL(ProcessBilling) failed: %v", err)
	}
	if !strings.Contains(myBilling, "CREATE PROCEDURE ProcessBilling_testhash(IN p_userID BIGINT, IN p_amount DOUBLE)") {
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
	"github.com/Zvezdan95/goproc"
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
	"github.com/Zvezdan95/goproc"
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
	"github.com/Zvezdan95/goproc"
)
func InlinedProc(ctx context.Context, m_book string, m_flags uint64) {
	if gormproc.JSONLength(m_book, "$") == 1 {
		_ = m_book
	}
	if appdb.HasFlags(m_flags, 16) != 0 {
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
	if !strings.Contains(myInlined, "IF appdb.HasFlags(p_m_flags, 16) != 0 THEN") {
		t.Errorf("MySQL inlined HasFlags failed. Got:\n%s", myInlined)
	}
	pgInlined, err := ToPostgres(procInlined, "h8")
	if err != nil {
		t.Fatalf("ToPostgres failed: %v", err)
	}
	if !strings.Contains(pgInlined, "IF jsonb_array_length((p_m_book)::jsonb) = 1 THEN") {
		t.Errorf("Postgres inlined JSONLength failed. Got:\n%s", pgInlined)
	}
	if !strings.Contains(pgInlined, "IF appdb.HasFlags(p_m_flags, 16) != 0 THEN") {
		t.Errorf("Postgres inlined HasFlags failed. Got:\n%s", pgInlined)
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
	"github.com/Zvezdan95/goproc"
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
	"github.com/Zvezdan95/goproc"
	"gorm.io/gorm"
)

type RoundSummary struct {
	FinalBalance float64
	Processed    int64
}

type ExtSubProcs struct {
	gormproc.BaseService
}

//gorm:proc appdb.NotifyOrderEvent
func (e *ExtSubProcs) NotifyOrderEvent(userID int64, amount float64) error {
	return nil
}

//gorm:func appdb.ParseJsonInt64
func (e *ExtSubProcs) ParseJsonInt64(doc gormproc.JSON, path string) int64 {
	return 0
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
			kind := s.ext.ParseJsonInt64(payload, "$[0]")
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

		if err := s.ext.NotifyOrderEvent(userID, bal); err != nil {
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
	if !strings.Contains(mySQL, "CALL appdb.NotifyOrderEvent(p_userID, v_bal);") {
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
	if !strings.Contains(pgSQL, "CREATE OR REPLACE FUNCTION\nSettleBatch_abcd1234(p_userID BIGINT, p_payload TEXT, p_stake NUMERIC, p_count BIGINT)\nRETURNS TABLE(FinalBalance NUMERIC, Processed BIGINT)") {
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
	"github.com/Zvezdan95/goproc"
	"gorm.io/gorm"
)

type ExtSubProc struct {
	gormproc.BaseService
}

//gorm:func appdb.CustomFeeFn
func (s *ExtSubProc) CustomFeeFn(orderID int64) float64 {
	return 0
}

//gorm:func ledger.StandaloneCalcFn
func standaloneCalcFn(a float64, b float64) float64 {
	return 0
}

//gorm:func appdb.ParseJsonObject
func (s *ExtSubProc) ParseJsonObject(doc gormproc.JSON, path string) gormproc.JSON {
	return "{}"
}

//gorm:func appdb.ParseJsonUint64Optional
func (s *ExtSubProc) ParseJsonUint64Optional(doc gormproc.JSON, path string) *uint64 {
	return nil
}

//gorm:func appdb.HasFlags
func (s *ExtSubProc) HasFlags(flags uint64, mask uint64) bool {
	return false
}

type Svc struct {
	gormproc.BaseService
	sub *ExtSubProc
}

//gorm:procedure
func (s *Svc) CheckRound(ctx context.Context, roundID int64, amount float64, payload gormproc.JSON) error {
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

	custom := s.sub.CustomFeeFn(m_round_id)
	ext := standaloneCalcFn(custom, m_amount)
	obj := s.sub.ParseJsonObject(payload, "$.meta")
	optNum := s.sub.ParseJsonUint64Optional(payload, "$.opt")
	hasBit := s.sub.HasFlags(uint64(m_round_id), 16)

	tx.Exec("UPDATE rounds SET total = ? WHERE id = ?", ext, m_round_id)
	_ = m_flag
	_ = m_note
	_ = obj
	_ = optNum
	_ = hasBit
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
	// 1. Exact DB function names & automatic //gorm:func return-type inference
	if !strings.Contains(mySQL, "appdb.CustomFeeFn(v_m_round_id)") {
		t.Errorf("MySQL expected //gorm:func appdb.CustomFeeFn to preserve exact name, got:\n%s", mySQL)
	}
	if !strings.Contains(mySQL, "ledger.StandaloneCalcFn(v_custom, v_m_amount)") {
		t.Errorf("MySQL expected //gorm:func ledger.StandaloneCalcFn to preserve exact name, got:\n%s", mySQL)
	}
	if !strings.Contains(mySQL, "appdb.ParseJsonObject(p_payload, \"$.meta\")") || !strings.Contains(mySQL, "DECLARE v_obj JSON;") {
		t.Errorf("MySQL expected //gorm:func ParseJsonObject with JSON type inference, got:\n%s", mySQL)
	}
	if !strings.Contains(mySQL, "appdb.ParseJsonUint64Optional(p_payload, \"$.opt\")") || !strings.Contains(mySQL, "DECLARE v_optNum BIGINT;") {
		t.Errorf("MySQL expected //gorm:func ParseJsonUint64Optional with nullable BIGINT inference, got:\n%s", mySQL)
	}
	if !strings.Contains(mySQL, "appdb.HasFlags(v_m_round_id, 16)") || !strings.Contains(mySQL, "DECLARE v_hasBit BOOLEAN DEFAULT FALSE;") {
		t.Errorf("MySQL expected //gorm:func HasFlags with BOOLEAN inference, got:\n%s", mySQL)
	}
	// 2. Zero-value initialization
	for _, decl := range []string{
		"DECLARE v_m_round_id BIGINT DEFAULT 0;",
		"DECLARE v_m_amount DOUBLE DEFAULT 0;",
		"DECLARE v_m_flag BOOLEAN DEFAULT FALSE;",
		"DECLARE v_m_note TEXT DEFAULT '';",
		"DECLARE v_custom DOUBLE DEFAULT 0;",
		"DECLARE v_ext DOUBLE DEFAULT 0;",
	} {
		if !strings.Contains(mySQL, decl) {
			t.Errorf("MySQL missing zero-value declaration %q. Got:\n%s", decl, mySQL)
		}
	}

	pgSQL, err := ToPostgres(procs[0], "h1")
	if err != nil {
		t.Fatalf("ToPostgres failed: %v", err)
	}
	// 1. Exact DB function names & automatic //gorm:func return-type inference
	if !strings.Contains(pgSQL, "appdb.CustomFeeFn(v_m_round_id)") {
		t.Errorf("Postgres expected //gorm:func appdb.CustomFeeFn to preserve exact name, got:\n%s", pgSQL)
	}
	if !strings.Contains(pgSQL, "ledger.StandaloneCalcFn(v_custom, v_m_amount)") {
		t.Errorf("Postgres expected //gorm:func ledger.StandaloneCalcFn to preserve exact name, got:\n%s", pgSQL)
	}
	if !strings.Contains(pgSQL, "appdb.ParseJsonObject(p_payload, '$.meta')") || !strings.Contains(pgSQL, "v_obj TEXT := '';") {
		t.Errorf("Postgres expected //gorm:func ParseJsonObject with TEXT type inference, got:\n%s", pgSQL)
	}
	if !strings.Contains(pgSQL, "appdb.ParseJsonUint64Optional(p_payload, '$.opt')") || !strings.Contains(pgSQL, "v_optNum BIGINT;") {
		t.Errorf("Postgres expected //gorm:func ParseJsonUint64Optional with nullable BIGINT inference, got:\n%s", pgSQL)
	}
	if !strings.Contains(pgSQL, "appdb.HasFlags(v_m_round_id, 16)") || !strings.Contains(pgSQL, "v_hasBit BOOLEAN := FALSE;") {
		t.Errorf("Postgres expected //gorm:func HasFlags with BOOLEAN inference, got:\n%s", pgSQL)
	}
	// 2. Zero-value initialization
	for _, decl := range []string{
		"v_m_round_id BIGINT := 0;",
		"v_m_amount NUMERIC := 0;",
		"v_m_flag BOOLEAN := FALSE;",
		"v_m_note TEXT := '';",
		"v_custom NUMERIC := 0;",
		"v_ext NUMERIC := 0;",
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
	"github.com/Zvezdan95/goproc"
	"gorm.io/gorm"
)

type MultiRes struct {
	Balance float64
}

type SubSvc struct {
	gormproc.BaseService
}

//gorm:proc ledger.BigSubProc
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
		"CALL ledger.BigSubProc(\n\t\tp_roundID,\n\t\tp_actionType,\n\t\t3,\n\t\t4,\n\t\t5\n\t);",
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
		"CALL ledger.BigSubProc(",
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
	"github.com/Zvezdan95/goproc"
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

	gormproc.SelectInto(tx, "SELECT account_id FROM appdb.accounts USE INDEX(idx_accounts_user_id) WHERE user_id = ?", playerID, &accID)
	gormproc.SelectInto(tx, "SELECT JSON_ARRAYAGG(id) FROM items WHERE user_id = ? ORDER BY id", playerID, &idsJSON)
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
	if !strings.Contains(mySQL, "FROM appdb.accounts USE INDEX(idx_accounts_user_id) WHERE") {
		t.Errorf("MySQL should preserve USE INDEX hint, got:\n%s", mySQL)
	}
	if !strings.Contains(mySQL, "DECLARE CONTINUE HANDLER FOR NOT FOUND BEGIN END;") {
		t.Errorf("MySQL missing CONTINUE HANDLER FOR NOT FOUND for SelectInto, got:\n%s", mySQL)
	}
	if !strings.Contains(mySQL, "SELECT JSON_ARRAYAGG(id) INTO v_idsJSON FROM items WHERE user_id = p_playerID;") {
		t.Errorf("MySQL should strip trailing ORDER BY on JSON_ARRAYAGG without GROUP BY, got:\n%s", mySQL)
	}

	pgSQL, err := ToPostgres(procs[0], "n1")
	if err != nil {
		t.Fatalf("ToPostgres failed: %v", err)
	}
	for _, want := range []string{
		"FROM appdb.accounts WHERE user_id = p_playerID;",
		"SELECT jsonb_agg(id ORDER BY id)::text INTO v_idsJSON FROM items WHERE user_id = p_playerID;",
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
	"github.com/Zvezdan95/goproc"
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

	"github.com/Zvezdan95/goproc"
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
		`DECLARE v_nullIfVal DOUBLE;`,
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
		`v_nullIfVal NUMERIC;`,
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

	"github.com/Zvezdan95/goproc"
	"gorm.io/gorm"
)

type AddItemResult struct {
	ExtID  string ` + "`gorm:\"column:extId\"`" + `
	ItemID uint32 ` + "`gorm:\"column:itemId\"`" + `
}

type SanityResult struct {
	Sane     bool          ` + "`gorm:\"column:o_sane\"`" + `
	Errors   gormproc.JSON ` + "`gorm:\"column:o_errors\"`" + `
	Warnings gormproc.JSON ` + "`gorm:\"column:o_warnings\"`" + `
}

type ExtJsonFuncs struct {
	gormproc.BaseService
}

//gorm:func appdb.ParseJsonObject
func (e *ExtJsonFuncs) ParseJsonObject(doc gormproc.JSON, path string) gormproc.JSON { return "{}" }

//gorm:func appdb.ParseJsonUint64
func (e *ExtJsonFuncs) ParseJsonUint64(doc gormproc.JSON, path string) uint64 { return 0 }

//gorm:func appdb.ParseJsonUint64Optional
func (e *ExtJsonFuncs) ParseJsonUint64Optional(doc gormproc.JSON, path string) *uint64 { return nil }

type LoopSvc struct {
	gormproc.BaseService
	db  *gorm.DB
	ext *ExtJsonFuncs
}

//gorm:procedure
func (s *LoopSvc) SubOrderCheck(ctx context.Context, i_templateId uint32, i_tier_name_old *string, io_errors *gormproc.JSON, o_status *uint32) error {
	var tx *gorm.DB
	var m_previousUpper *gormproc.Decimal
	var m_plus gormproc.Decimal = 0.000000000000000001
	var cConst_Limit uint64 = 100
	var eError_BadDomain int16 = 2
	var o_warnings gormproc.JSON = "[]"

	if i_templateId == 0 {
		return gormproc.SignalError(int64(eError_BadDomain), "type is 'include', but empty")
	}

	msg := fmt.Sprintf("type 'fixed' limit %d prev %s", cConst_Limit, gormproc.IfNullString(m_previousUpper, "<NULL>"))
	*io_errors = gormproc.JSONArrayAppend(*io_errors, "$", msg)
	*io_errors = gormproc.JSONArrayAppend(*io_errors, "$", "literal err")
	*o_status = uint32(cConst_Limit)
	_ = tx
	_ = m_plus
	_ = i_tier_name_old
	_ = o_warnings
	return nil
}

//gorm:procedure
func (s *LoopSvc) MainSanityAndLedger(ctx context.Context, i_user_id uint64, i_streamTimestamp string, i_payload gormproc.JSON) (SanityResult, error) {
	var res SanityResult
	var tx *gorm.DB
	var m_streamDateHour string = gormproc.DateFormat(i_streamTimestamp, "%Y-%m-%d %H:00:00")
	var m_options *gormproc.JSON
	var m_logNotExists bool
	var m_pct gormproc.Decimal = 50.5
	var m_thresh uint64 = 25

	_ = gormproc.SelectInto(tx, "SELECT NOT EXISTS(SELECT 1 FROM audit_log WHERE user_id = ?)", i_user_id, &m_logNotExists)
	_ = gormproc.SelectInto(tx, "SELECT 1 FROM dual", &m_thresh)
	_ = gormproc.SelectInto(tx, "SELECT EXISTS(SELECT COUNT(*) AS cnt FROM order_rules WHERE template_id = ? GROUP BY user_id HAVING cnt > 1)", i_user_id, &m_logNotExists)

	if m_options == nil {
		res.Sane = false
		res.Errors = gormproc.JSONArray("no such 'order' template")
		res.Warnings = "[]"
		return res, nil
	}

	if m_logNotExists && m_pct >= gormproc.Decimal(m_thresh) {
		var m_isBlocked bool
		_ = gormproc.SelectInto(tx, "SELECT is_blocked FROM users WHERE id = ?", i_user_id, &m_isBlocked)
		_ = s.db.Transaction(func(tx *gorm.DB) error {
			var i int64
			for i = 0; i < 2; i++ {
				var m_innerIdx int64 = 0
				m_innerIdx = m_innerIdx + 1
				_ = m_innerIdx
			}
			tx.Exec("DROP TEMPORARY TABLE IF EXISTS ledger.tmp_Batch_Items_Add")
			tx.Exec("CREATE TEMPORARY TABLE ledger.tmp_Batch_Items_Add (itemId INT UNSIGNED NOT NULL, extId VARCHAR(255) CHARACTER SET latin1 COLLATE latin1_bin)")
			tx.Exec("INSERT INTO order_summary (user_id, hr, meta) VALUES (?, ?, JSON_OBJECT('k', 1)) ON DUPLICATE KEY UPDATE hr = hr", i_user_id, m_streamDateHour)
			tx.Exec("INSERT INTO appdb.item_currencies (item_id, currency) VALUES (?, ?) ON DUPLICATE KEY UPDATE item_id = ?", i_user_id, m_streamDateHour, i_user_id)
			tx.Exec("INSERT INTO user_points (user_id, pts) VALUES (?, 10) ON DUPLICATE KEY UPDATE pts = VALUES(pts) + 1", i_user_id)
			tx.Exec("INSERT INTO user_points_summary (user_id, streamDateHour, rule_id, points, count) VALUES (?, ?, 1, 10, 1) ON DUPLICATE KEY UPDATE points = 10, count = count + 1", i_user_id, m_streamDateHour)
			return nil
		})
		tx.Exec("UPDATE users SET seen = 1 WHERE id = ?", i_user_id)
	}

	obj := s.ext.ParseJsonObject(i_payload, "$.obj")
	u1 := s.ext.ParseJsonUint64(i_payload, "$.u")
	u2 := s.ext.ParseJsonUint64Optional(i_payload, "$.uopt")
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
	s.db.Raw("SELECT extId, itemId FROM ledger.tmp_Batch_Items_Add WHERE itemId = ?", i_id)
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

	// 1. SubOrderCheck: INOUT/OUT pointer params, *gormproc.Decimal, *io_errors = ..., cConst_/eError_ with v_, single quote escaping, IfNullString, skip var tx
	subProc := procMap["SubOrderCheck"]
	if subProc == nil {
		t.Fatalf("SubOrderCheck not found")
	}
	mySub, err := ToMySQL(subProc, "s1")
	if err != nil {
		t.Fatalf("ToMySQL(SubOrderCheck) failed: %v", err)
	}
	if strings.Contains(mySub, "v_tx") {
		t.Errorf("MySQL should not declare unused v_tx for *gorm.DB:\n%s", mySub)
	}
	for _, want := range []string{
		"CREATE PROCEDURE SubOrderCheck_s1(IN p_i_templateId BIGINT, IN p_i_tier_name_old TEXT, INOUT p_io_errors JSON, OUT p_o_status BIGINT)",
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
			t.Errorf("MySQL SubOrderCheck missing %q.\nGot:\n%s", want, mySub)
		}
	}

	pgSub, err := ToPostgres(subProc, "s1")
	if err != nil {
		t.Fatalf("ToPostgres(SubOrderCheck) failed: %v", err)
	}
	if strings.Contains(pgSub, "v_tx") {
		t.Errorf("Postgres should not declare unused v_tx for *gorm.DB:\n%s", pgSub)
	}
	for _, want := range []string{
		"SubOrderCheck_s1(p_i_templateId BIGINT, p_i_tier_name_old TEXT, INOUT p_io_errors TEXT, INOUT p_o_status BIGINT)",
		"v_m_previousUpper NUMERIC;",
		"RAISE EXCEPTION 'type is ''include'', but empty' USING ERRCODE = '45000';",
		"CONCAT('type ''fixed'' limit ', v_cConst_Limit, ' prev ', COALESCE((v_m_previousUpper)::text, '<NULL>'))",
		"p_io_errors := ((p_io_errors)::jsonb || jsonb_build_array(COALESCE(to_jsonb(v_msg), 'null'::jsonb)))::text;",
		"p_io_errors := ((p_io_errors)::jsonb || jsonb_build_array(to_jsonb(('literal err')::text)))::text;",
		"p_o_status := v_cConst_Limit;",
	} {
		if !strings.Contains(pgSub, want) {
			t.Errorf("Postgres SubOrderCheck missing %q.\nGot:\n%s", want, pgSub)
		}
	}

	// 2. MainSanityAndLedger: early return (LEAVE proc / RETURN), return struct field types in MySQL (BOOLEAN, JSON),
	// SelectInto without FROM, nested Transaction inside IF, inner-loop var reset, non-literal var initializer, gormproc.Decimal(x)
	mainProc := procMap["MainSanityAndLedger"]
	if mainProc == nil {
		t.Fatalf("MainSanityAndLedger not found")
	}
	myMain, err := ToMySQL(mainProc, "m1")
	if err != nil {
		t.Fatalf("ToMySQL(MainSanityAndLedger) failed: %v", err)
	}
	for _, want := range []string{
		"proc: BEGIN",
		"DECLARE v_Sane BOOLEAN DEFAULT FALSE;",
		"DECLARE v_Errors JSON;",
		"DECLARE v_Warnings JSON;",
		"SET v_m_streamDateHour = DATE_FORMAT(p_i_streamTimestamp, \"%Y-%m-%d %H:00:00\");",
		"SELECT NOT EXISTS(SELECT 1 FROM audit_log WHERE user_id = p_i_user_id) INTO v_m_logNotExists;",
		"IF v_m_options IS NULL THEN",
		"LEAVE proc;",
		"IF v_m_logNotExists AND v_m_pct >= v_m_thresh THEN",
		"SELECT is_blocked INTO v_m_isBlocked FROM users WHERE id = p_i_user_id;",
		"START TRANSACTION;",
		"SET v_m_innerIdx = 0;",
		"COMMIT AND NO CHAIN;",
		"UPDATE users SET seen = 1 WHERE id = p_i_user_id;",
		"appdb.ParseJsonObject(p_i_payload, \"$.obj\")",
		"appdb.ParseJsonUint64(p_i_payload, \"$.u\")",
		"appdb.ParseJsonUint64Optional(p_i_payload, \"$.uopt\")",
		"END proc;",
	} {
		if !strings.Contains(myMain, want) {
			t.Errorf("MySQL MainSanityAndLedger missing %q.\nGot:\n%s", want, myMain)
		}
	}

	pgMain, err := ToPostgres(mainProc, "m1")
	if err != nil {
		t.Fatalf("ToPostgres(MainSanityAndLedger) failed: %v", err)
	}
	for _, want := range []string{
		"RETURNS TABLE(Sane BOOLEAN, Errors TEXT, Warnings TEXT)",
		"v_m_streamDateHour := to_char((p_i_streamTimestamp)::timestamp, 'YYYY-MM-DD HH24:00:00');",
		"SELECT NOT EXISTS(SELECT 1 FROM audit_log WHERE user_id = p_i_user_id) INTO v_m_logNotExists;",
		"SELECT 1 INTO v_m_thresh;",
		"RETURN QUERY SELECT v_Sane AS Sane, v_Errors AS Errors, v_Warnings AS Warnings;\n\t\tRETURN;",
		"IF v_m_logNotExists AND v_m_pct >= v_m_thresh THEN",
		"v_m_innerIdx := 0;",
		"DROP TABLE IF EXISTS tmp_Batch_Items_Add;",
		"CREATE TEMPORARY TABLE tmp_Batch_Items_Add (itemId BIGINT NOT NULL, extId TEXT);",
		"jsonb_build_object('k', 1)::text) ON CONFLICT DO NOTHING;",
		"INSERT INTO appdb.item_currencies (item_id, currency) VALUES (p_i_user_id, v_m_streamDateHour) ON CONFLICT DO NOTHING;",
		"ON CONFLICT (user_id) DO UPDATE SET pts = EXCLUDED.pts + 1;",
		"ON CONFLICT (user_id, streamDateHour, rule_id) DO UPDATE SET points = 10, count = user_points_summary.count + 1;",
		"HAVING COUNT(*) > 1)",
		"UPDATE users SET seen = 1 WHERE id = p_i_user_id;",
	} {
		if !strings.Contains(pgMain, want) {
			t.Errorf("Postgres MainSanityAndLedger missing %q.\nGot:\n%s", want, pgMain)
		}
	}
	if strings.Contains(pgMain, "FROM dual") {
		t.Errorf("Postgres should strip FROM dual:\n%s", pgMain)
	}

	// 3. ListAddedItems: slice return type ([]AddItemResult, error) -> RETURNS TABLE(extId TEXT, itemId BIGINT)
	listProc := procMap["ListAddedItems"]
	if listProc == nil {
		t.Fatalf("ListAddedItems not found")
	}
	pgList, err := ToPostgres(listProc, "l1")
	if err != nil {
		t.Fatalf("ToPostgres(ListAddedItems) failed: %v", err)
	}
	if !strings.Contains(pgList, "RETURNS TABLE(extId TEXT, itemId BIGINT)") {
		t.Errorf("Postgres slice return type expected RETURNS TABLE(extId TEXT, itemId BIGINT), got:\n%s", pgList)
	}
	if !strings.Contains(pgList, "FROM tmp_Batch_Items_Add WHERE") {
		t.Errorf("Postgres expected ledger.tmp_ schema prefix stripped, got:\n%s", pgList)
	}
}

func TestPostgresPGToJsonbConversions(t *testing.T) {
	src := `package testpkg

import (
	"context"

	"github.com/Zvezdan95/goproc"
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

func TestIdiomaticGormQueryBuilderAndSelectInto(t *testing.T) {
	src := `package testpkg

import (
	"context"

	"github.com/Zvezdan95/goproc"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type AccountRecord struct {
	ID        uint64           ` + "`gorm:\"column:account_id;primaryKey\"`" + `
	Balance   gormproc.Decimal ` + "`gorm:\"column:balance\"`" + `
	AccTypeID uint64           ` + "`gorm:\"column:account_type_id\"`" + `
	Note      *string          ` + "`gorm:\"column:note\"`" + `
}

func (AccountRecord) TableName() string {
	return "appdb.accounts"
}

type SimpleOrder struct {
	ID     uint64  ` + "`gorm:\"column:id;primaryKey\"`" + `
	Amount float64 ` + "`gorm:\"column:amount\"`" + `
}

type AddedItemRow struct {
	ExtID  string ` + "`gorm:\"column:extId\"`" + `
	ItemID uint32 ` + "`gorm:\"column:itemId\"`" + `
}

type BuilderSvc struct {
	gormproc.BaseService
	db *gorm.DB
}

//gorm:procedure
func (s *BuilderSvc) AccountOperations(ctx context.Context, accID uint64, minBal float64) error {
	var bal float64
	var accTypeID uint64
	var cnt int64
	var notExists bool
	var acct AccountRecord
	var ord SimpleOrder

	// 1. Table + Select + Where + Scan(&scalar)
	if err := s.db.Table("appdb.accounts").
		Select("balance").
		Where("account_id = ?", accID).
		Scan(&bal).Error; err != nil {
		return err
	}

	// 2. Table + multi-arg Select + Clauses(FOR UPDATE) + Row().Scan(&a, &b)
	if err := s.db.Table("appdb.accounts").
		Select("balance", "account_type_id").
		Where("account_id = ?", accID).
		Clauses(clause.Locking{Strength: "UPDATE"}).
		Row().Scan(&bal, &accTypeID); err != nil {
		return err
	}

	// 3. Model(&AccountRecord{}) with TableName() + First(&localStruct) + subsequent field reads/writes
	if err := s.db.Model(&AccountRecord{}).
		Where("account_id = ?", accID).
		First(&acct).Error; err != nil {
		return err
	}
	if acct.Balance > gormproc.Decimal(minBal) {
		acct.Balance = acct.Balance + 10
		s.db.Exec("UPDATE appdb.accounts SET balance = ? WHERE account_id = ?", acct.Balance, acct.ID)
	}

	// 4. Model(&SimpleOrder{}) without TableName() (default snake_case plural: simple_orders) + Take(&ord)
	if err := s.db.Model(&SimpleOrder{}).
		Select("amount").
		Where("id = ?", accID).
		Take(&ord).Error; err != nil {
		return err
	}

	// 5. Pluck & Count
	if err := s.db.Table("appdb.accounts").
		Where("account_id = ?", accID).
		Pluck("balance", &bal).Error; err != nil {
		return err
	}
	if err := s.db.Table("appdb.domain_configs").
		Where("active = ?", 1).
		Count(&cnt).Error; err != nil {
		return err
	}

	// 6. Raw().Row().Scan(&a, &b) with and without FROM
	if err := s.db.Raw("SELECT balance, account_type_id FROM appdb.accounts WHERE account_id = ?", accID).
		Row().Scan(&bal, &accTypeID); err != nil {
		return err
	}
	if err := s.db.Raw("SELECT NOT EXISTS(SELECT 1 FROM audit_log WHERE user_id = ?)", accID).
		Row().Scan(&notExists); err != nil {
		return err
	}

	// 7. Raw().Scan(&localScalar) (1 col -> SELECT INTO) and Raw().Scan(&localStruct)
	if err := s.db.Raw("SELECT balance FROM appdb.accounts WHERE account_id = ?", accID).
		Scan(&bal).Error; err != nil {
		return err
	}
	if err := s.db.Raw("SELECT balance, account_type_id FROM appdb.accounts WHERE account_id = ?", accID).
		Scan(&acct).Error; err != nil {
		return err
	}

	// 8. Complex clauses: Distinct, Joins, multiple Where, Or, Not, Group, Having, Order, Limit, Offset, FOR SHARE
	if err := s.db.Table("appdb.accounts a").
		Distinct("a.balance").
		Joins("INNER JOIN appdb.account_types t ON t.id = a.account_type_id").
		Where("a.account_id = ?", accID).
		Where("a.balance >= ?", minBal).
		Or("t.code = ?", 7).
		Not("a.status = ?", 0).
		Group("a.balance").
		Having("COUNT(*) > ?", 1).
		Order("a.balance DESC").
		Limit(10).
		Offset(5).
		Clauses(clause.Locking{Strength: "SHARE"}).
		Scan(&bal).Error; err != nil {
		return err
	}

	_ = cnt
	_ = notExists
	_ = ord.Amount
	return nil
}

//gorm:procedure
func (s *BuilderSvc) ListItemsWithBuilder(ctx context.Context, itemID uint32) ([]AddedItemRow, error) {
	var items []AddedItemRow
	if err := s.db.Table("ledger.tmp_Batch_Items_Add").
		Select("extId, itemId").
		Where("itemId = ?", itemID).
		Order("itemId ASC").
		Find(&items).Error; err != nil {
		return nil, err
	}
	return items, nil
}

//gorm:procedure
func (s *BuilderSvc) ListItemsWithRawScan(ctx context.Context, itemID uint32) ([]AddedItemRow, error) {
	var res []AddedItemRow
	if err := s.db.Raw("SELECT extId, itemId FROM ledger.tmp_Batch_Items_Add WHERE itemId = ?", itemID).
		Scan(&res).Error; err != nil {
		return nil, err
	}
	return res, nil
}
`
	procs, err := parser.ParseSource(map[string]string{"builder.go": src})
	if err != nil {
		t.Fatalf("ParseSource failed: %v", err)
	}
	procMap := make(map[string]*parser.Procedure)
	for _, p := range procs {
		procMap[p.Name] = p
	}

	// --- Test 1: AccountOperations ---
	opsProc := procMap["AccountOperations"]
	if opsProc == nil {
		t.Fatalf("AccountOperations not found")
	}

	myOps, err := ToMySQL(opsProc, "gb1")
	if err != nil {
		t.Fatalf("ToMySQL(AccountOperations) failed: %v", err)
	}
	myOpsExpected := []string{
		`DECLARE CONTINUE HANDLER FOR NOT FOUND BEGIN END;`,
		`DECLARE v_acct_ID BIGINT DEFAULT 0;`,
		`DECLARE v_acct_Balance DECIMAL(65,18) DEFAULT 0;`,
		`DECLARE v_acct_AccTypeID BIGINT DEFAULT 0;`,
		`DECLARE v_acct_Note TEXT;`,
		`DECLARE v_ord_Amount DOUBLE DEFAULT 0;`,
		`SELECT balance INTO v_bal FROM appdb.accounts WHERE account_id = p_accID;`,
		`SELECT balance, account_type_id INTO v_bal, v_accTypeID FROM appdb.accounts WHERE account_id = p_accID FOR UPDATE;`,
		`SELECT account_id, balance, account_type_id, note INTO v_acct_ID, v_acct_Balance, v_acct_AccTypeID, v_acct_Note FROM appdb.accounts WHERE account_id = p_accID ORDER BY account_id ASC LIMIT 1;`,
		`IF v_acct_Balance > p_minBal THEN`,
		`SET v_acct_Balance = v_acct_Balance + 10;`,
		`UPDATE appdb.accounts SET balance = v_acct_Balance WHERE account_id = v_acct_ID;`,
		`SELECT amount INTO v_ord_Amount FROM simple_orders WHERE id = p_accID LIMIT 1;`,
		`SELECT balance INTO v_bal FROM appdb.accounts WHERE account_id = p_accID;`,
		`SELECT COUNT(*) INTO v_cnt FROM appdb.domain_configs WHERE active = 1;`,
		`SELECT balance, account_type_id INTO v_bal, v_accTypeID FROM appdb.accounts WHERE account_id = p_accID;`,
		`SELECT NOT EXISTS(SELECT 1 FROM audit_log WHERE user_id = p_accID) INTO v_notExists;`,
		`SELECT balance, account_type_id INTO v_acct_Balance, v_acct_AccTypeID FROM appdb.accounts WHERE account_id = p_accID;`,
		`SELECT DISTINCT a.balance INTO v_bal FROM appdb.accounts a INNER JOIN appdb.account_types t ON t.id = a.account_type_id WHERE (a.account_id = p_accID AND a.balance >= p_minBal OR t.code = 7) AND NOT (a.status = 0) GROUP BY a.balance HAVING COUNT(*) > 1 ORDER BY a.balance DESC LIMIT 10 OFFSET 5 FOR SHARE;`,
	}
	myOpsCompact := collapseSQLSpace(myOps)
	for _, want := range myOpsExpected {
		if !strings.Contains(myOpsCompact, collapseSQLSpace(want)) {
			t.Errorf("MySQL AccountOperations missing %q.\nGot:\n%s", want, myOps)
		}
	}
	for _, forbidden := range []string{`DECLARE v_acct `, `DECLARE v_ord `} {
		if strings.Contains(myOps, forbidden) {
			t.Errorf("MySQL AccountOperations must not emit raw struct var declaration %q.\nGot:\n%s", forbidden, myOps)
		}
	}

	pgOps, err := ToPostgres(opsProc, "gb1")
	if err != nil {
		t.Fatalf("ToPostgres(AccountOperations) failed: %v", err)
	}
	pgOpsExpected := []string{
		`v_acct_ID BIGINT := 0;`,
		`v_acct_Balance NUMERIC := 0;`,
		`v_acct_AccTypeID BIGINT := 0;`,
		`v_acct_Note TEXT;`,
		`v_ord_Amount NUMERIC := 0;`,
		`SELECT balance INTO v_bal FROM appdb.accounts WHERE account_id = p_accID;`,
		`SELECT balance, account_type_id INTO v_bal, v_accTypeID FROM appdb.accounts WHERE account_id = p_accID FOR UPDATE;`,
		`SELECT account_id, balance, account_type_id, note INTO v_acct_ID, v_acct_Balance, v_acct_AccTypeID, v_acct_Note FROM appdb.accounts WHERE account_id = p_accID ORDER BY account_id ASC LIMIT 1;`,
		`IF v_acct_Balance > p_minBal THEN`,
		`v_acct_Balance := v_acct_Balance + 10;`,
		`UPDATE appdb.accounts SET balance = v_acct_Balance WHERE account_id = v_acct_ID;`,
		`SELECT amount INTO v_ord_Amount FROM simple_orders WHERE id = p_accID LIMIT 1;`,
		`SELECT COUNT(*) INTO v_cnt FROM appdb.domain_configs WHERE active = 1;`,
		`SELECT NOT EXISTS(SELECT 1 FROM audit_log WHERE user_id = p_accID) INTO v_notExists;`,
		`SELECT balance, account_type_id INTO v_acct_Balance, v_acct_AccTypeID FROM appdb.accounts WHERE account_id = p_accID;`,
		`SELECT DISTINCT a.balance INTO v_bal FROM appdb.accounts a INNER JOIN appdb.account_types t ON t.id = a.account_type_id WHERE (a.account_id = p_accID AND a.balance >= p_minBal OR t.code = 7) AND NOT (a.status = 0) GROUP BY a.balance HAVING COUNT(*) > 1 ORDER BY a.balance DESC LIMIT 10 OFFSET 5 FOR SHARE;`,
		`IF NOT FOUND THEN`,
	}
	pgOpsCompact := collapseSQLSpace(pgOps)
	for _, want := range pgOpsExpected {
		if !strings.Contains(pgOpsCompact, collapseSQLSpace(want)) {
			t.Errorf("Postgres AccountOperations missing %q.\nGot:\n%s", want, pgOps)
		}
	}
	for _, forbidden := range []string{`v_acct TEXT`, `v_ord TEXT`} {
		if strings.Contains(pgOps, forbidden) {
			t.Errorf("Postgres AccountOperations must not emit raw struct var declaration %q.\nGot:\n%s", forbidden, pgOps)
		}
	}

	// --- Test 2: ListItemsWithBuilder (Find(&items) -> result-set projection) ---
	listBuilderProc := procMap["ListItemsWithBuilder"]
	if listBuilderProc == nil {
		t.Fatalf("ListItemsWithBuilder not found")
	}
	myListB, err := ToMySQL(listBuilderProc, "gb2")
	if err != nil {
		t.Fatalf("ToMySQL(ListItemsWithBuilder) failed: %v", err)
	}
	if !strings.Contains(myListB, `SELECT extId, itemId FROM ledger.tmp_Batch_Items_Add WHERE itemId = p_itemID ORDER BY itemId ASC;`) {
		t.Errorf("MySQL ListItemsWithBuilder mismatch.\nGot:\n%s", myListB)
	}
	if strings.Contains(myListB, `DECLARE v_items`) || strings.Contains(myListB, `INTO v_items`) {
		t.Errorf("MySQL ListItemsWithBuilder must not declare or INTO v_items.\nGot:\n%s", myListB)
	}

	pgListB, err := ToPostgres(listBuilderProc, "gb2")
	if err != nil {
		t.Fatalf("ToPostgres(ListItemsWithBuilder) failed: %v", err)
	}
	for _, want := range []string{
		`RETURNS TABLE(extId TEXT, itemId BIGINT)`,
		`RETURN QUERY SELECT extId::TEXT, itemId::BIGINT FROM tmp_Batch_Items_Add WHERE itemId = p_itemID ORDER BY itemId ASC;`,
	} {
		if !strings.Contains(pgListB, want) {
			t.Errorf("Postgres ListItemsWithBuilder missing %q.\nGot:\n%s", want, pgListB)
		}
	}
	if strings.Contains(pgListB, `v_items`) {
		t.Errorf("Postgres ListItemsWithBuilder must not declare or reference v_items.\nGot:\n%s", pgListB)
	}

	// --- Test 3: ListItemsWithRawScan (Raw(...).Scan(&res) -> result-set projection) ---
	listRawProc := procMap["ListItemsWithRawScan"]
	if listRawProc == nil {
		t.Fatalf("ListItemsWithRawScan not found")
	}
	myListR, err := ToMySQL(listRawProc, "gb3")
	if err != nil {
		t.Fatalf("ToMySQL(ListItemsWithRawScan) failed: %v", err)
	}
	if !strings.Contains(myListR, `SELECT extId, itemId FROM ledger.tmp_Batch_Items_Add WHERE itemId = p_itemID;`) {
		t.Errorf("MySQL ListItemsWithRawScan mismatch.\nGot:\n%s", myListR)
	}
	pgListR, err := ToPostgres(listRawProc, "gb3")
	if err != nil {
		t.Fatalf("ToPostgres(ListItemsWithRawScan) failed: %v", err)
	}
	if !strings.Contains(pgListR, `RETURN QUERY SELECT extId::TEXT, itemId::BIGINT FROM tmp_Batch_Items_Add WHERE itemId = p_itemID;`) {
		t.Errorf("Postgres ListItemsWithRawScan mismatch.\nGot:\n%s", pgListR)
	}
}

func TestGormQueryBuilderEdgeCases(t *testing.T) {
	src := `package testpkg

import (
	"context"

	"github.com/Zvezdan95/goproc"
	"gorm.io/gorm"
)

type EdgeAccount struct {
	ID      uint64  ` + "`gorm:\"column:account_id;primaryKey\"`" + `
	Balance float64 ` + "`gorm:\"column:balance\"`" + `
	End     int64   ` + "`gorm:\"column:end_val\"`" + `
	Note    *string ` + "`gorm:\"column:note\"`" + `
}

func (EdgeAccount) TableName() string {
	return "appdb.accounts"
}

type EdgeUser struct {
	ID   string ` + "`gorm:\"column:id;primaryKey\"`" + `
	Name string ` + "`gorm:\"column:name\"`" + `
}

type EdgeItemRow struct {
	ExtID  string ` + "`gorm:\"column:extId\"`" + `
	ItemID uint32 ` + "`gorm:\"column:itemId\"`" + `
}

func loadAccountHelper(tx *gorm.DB, accID uint64, outBal *float64) error {
	var helperAcct EdgeAccount
	if err := tx.Model(&EdgeAccount{}).First(&helperAcct, accID).Error; err != nil {
		return err
	}
	*outBal = helperAcct.Balance
	return nil
}

type EdgeBuilderSvc struct {
	gormproc.BaseService
	db *gorm.DB
}

//gorm:procedure
func (s *EdgeBuilderSvc) EdgeQueryOps(ctx context.Context, accID uint64) error {
	var acct EdgeAccount
	var usr EdgeUser
	var initAcct = &EdgeAccount{ID: 1}
	var helperBal float64

	// 1. First (ORDER BY account_id ASC LIMIT 1), Take (no ORDER BY), Last (ORDER BY account_id DESC LIMIT 1)
	_ = s.db.Model(&EdgeAccount{}).Where("note != 'why?' AND account_id = ?", accID).First(&acct).Error
	_ = s.db.Model(&EdgeAccount{}).Where("account_id = ?", accID).Take(&acct).Error
	_ = s.db.Model(&EdgeAccount{}).Where("account_id = ?", accID).Last(&acct).Error

	// 2. Inline conditions on First: numeric PK, plain string PK, and SQL condition
	_ = s.db.Model(&EdgeAccount{}).First(&acct, accID).Error
	_ = s.db.Model(&EdgeUser{}).First(&usr, "uuid-123").Error
	_ = s.db.Model(&EdgeAccount{}).First(&acct, "account_id = ?", accID).Error

	// 3. Qualified wildcard Select("a.*") expanding to a.<col> + ORDER BY a.account_id ASC
	_ = s.db.Table("appdb.accounts a").
		Joins("LEFT JOIN appdb.account_types t ON t.id = a.account_id").
		Select("a.*").
		First(&acct).Error

	// 4. CASE ... END AS balance (matched) vs unaliased CASE ... END (must NOT match End field; fallback rebuilds selectExpr!)
	_ = s.db.Model(&EdgeAccount{}).
		Select("CASE WHEN balance > 0 THEN balance ELSE 0 END AS balance").
		Where("account_id = ?", accID).
		Take(&acct).Error
	_ = s.db.Model(&EdgeAccount{}).
		Select("CASE WHEN balance > 0 THEN balance ELSE 0 END").
		Where("account_id = ?", accID).
		Take(&acct).Error

	// 5. Inlined helper executing GORM query builder
	if err := loadAccountHelper(s.db, accID, &helperBal); err != nil {
		return err
	}

	_ = initAcct.ID
	_ = usr.Name
	_ = helperBal
	return nil
}

//gorm:procedure
func (s *EdgeBuilderSvc) EarlyReturnSlice(ctx context.Context, itemID uint32) ([]EdgeItemRow, error) {
	var items []EdgeItemRow
	if itemID == 0 {
		return items, nil
	}
	if err := s.db.Table("ledger.tmp_Batch_Items_Add").
		Select("extId, itemId").
		Where("itemId = ?", itemID).
		Find(&items).Error; err != nil {
		return nil, err
	}
	return items, nil
}
`
	procs, err := parser.ParseSource(map[string]string{"edge_builder.go": src})
	if err != nil {
		t.Fatalf("ParseSource failed: %v", err)
	}
	procMap := make(map[string]*parser.Procedure)
	for _, p := range procs {
		procMap[p.Name] = p
	}

	edgeProc := procMap["EdgeQueryOps"]
	if edgeProc == nil {
		t.Fatalf("EdgeQueryOps not found")
	}

	myEdge, err := ToMySQL(edgeProc, "eg1")
	if err != nil {
		t.Fatalf("ToMySQL(EdgeQueryOps) failed: %v", err)
	}
	myEdgeExpected := []string{
		`SET v_initAcct_ID = 1;`,
		`SELECT account_id, balance, end_val, note INTO v_acct_ID, v_acct_Balance, v_acct_End, v_acct_Note FROM appdb.accounts WHERE note != 'why?' AND account_id = p_accID ORDER BY account_id ASC LIMIT 1;`,
		`SELECT account_id, balance, end_val, note INTO v_acct_ID, v_acct_Balance, v_acct_End, v_acct_Note FROM appdb.accounts WHERE account_id = p_accID LIMIT 1;`,
		`SELECT account_id, balance, end_val, note INTO v_acct_ID, v_acct_Balance, v_acct_End, v_acct_Note FROM appdb.accounts WHERE account_id = p_accID ORDER BY account_id DESC LIMIT 1;`,
		`SELECT id, name INTO v_usr_ID, v_usr_Name FROM edge_users WHERE id = "uuid-123" ORDER BY id ASC LIMIT 1;`,
		`SELECT a.account_id, a.balance, a.end_val, a.note INTO v_acct_ID, v_acct_Balance, v_acct_End, v_acct_Note FROM appdb.accounts a LEFT JOIN appdb.account_types t ON t.id = a.account_id ORDER BY a.account_id ASC LIMIT 1;`,
		`SELECT CASE WHEN balance > 0 THEN balance ELSE 0 END AS balance INTO v_acct_Balance FROM appdb.accounts WHERE account_id = p_accID LIMIT 1;`,
		`SELECT account_id, balance, end_val, note INTO v_inl1_helperAcct_ID, v_inl1_helperAcct_Balance, v_inl1_helperAcct_End, v_inl1_helperAcct_Note FROM appdb.accounts WHERE account_id = p_accID ORDER BY account_id ASC LIMIT 1;`,
		`SET v_helperBal = v_inl1_helperAcct_Balance;`,
	}
	myEdgeCompact := collapseSQLSpace(myEdge)
	for _, want := range myEdgeExpected {
		if !strings.Contains(myEdgeCompact, collapseSQLSpace(want)) {
			t.Errorf("MySQL EdgeQueryOps missing %q.\nGot:\n%s", want, myEdge)
		}
	}
	for _, forbidden := range []string{
		`INTO v_acct_End FROM`,
		`WHERE uuid-123`,
		`SELECT CASE WHEN balance > 0 THEN balance ELSE 0 END INTO v_acct_ID`,
		`DECLARE v_initAcct `,
		`DECLARE v_inl1_helperAcct `,
	} {
		if strings.Contains(myEdge, forbidden) || (strings.TrimSpace(forbidden) == forbidden && strings.Contains(myEdgeCompact, forbidden)) {
			t.Errorf("MySQL EdgeQueryOps contains forbidden pattern %q.\nGot:\n%s", forbidden, myEdge)
		}
	}

	pgEdge, err := ToPostgres(edgeProc, "eg1")
	if err != nil {
		t.Fatalf("ToPostgres(EdgeQueryOps) failed: %v", err)
	}
	pgEdgeExpected := []string{
		`v_initAcct_ID := 1;`,
		`SELECT account_id, balance, end_val, note INTO v_acct_ID, v_acct_Balance, v_acct_End, v_acct_Note FROM appdb.accounts WHERE note != 'why?' AND account_id = p_accID ORDER BY account_id ASC LIMIT 1;`,
		`SELECT account_id, balance, end_val, note INTO v_acct_ID, v_acct_Balance, v_acct_End, v_acct_Note FROM appdb.accounts WHERE account_id = p_accID LIMIT 1;`,
		`SELECT account_id, balance, end_val, note INTO v_acct_ID, v_acct_Balance, v_acct_End, v_acct_Note FROM appdb.accounts WHERE account_id = p_accID ORDER BY account_id DESC LIMIT 1;`,
		`SELECT id, name INTO v_usr_ID, v_usr_Name FROM edge_users WHERE id = 'uuid-123' ORDER BY id ASC LIMIT 1;`,
		`SELECT a.account_id, a.balance, a.end_val, a.note INTO v_acct_ID, v_acct_Balance, v_acct_End, v_acct_Note FROM appdb.accounts a LEFT JOIN appdb.account_types t ON t.id = a.account_id ORDER BY a.account_id ASC LIMIT 1;`,
		`SELECT CASE WHEN balance > 0 THEN balance ELSE 0 END AS balance INTO v_acct_Balance FROM appdb.accounts WHERE account_id = p_accID LIMIT 1;`,
		`SELECT account_id, balance, end_val, note INTO v_inl1_helperAcct_ID, v_inl1_helperAcct_Balance, v_inl1_helperAcct_End, v_inl1_helperAcct_Note FROM appdb.accounts WHERE account_id = p_accID ORDER BY account_id ASC LIMIT 1;`,
		`v_helperBal := v_inl1_helperAcct_Balance;`,
	}
	pgEdgeCompact := collapseSQLSpace(pgEdge)
	for _, want := range pgEdgeExpected {
		if !strings.Contains(pgEdgeCompact, collapseSQLSpace(want)) {
			t.Errorf("Postgres EdgeQueryOps missing %q.\nGot:\n%s", want, pgEdge)
		}
	}
	for _, forbidden := range []string{
		`INTO v_acct_End FROM`,
		`WHERE uuid-123`,
		`SELECT CASE WHEN balance > 0 THEN balance ELSE 0 END INTO v_acct_ID`,
		`v_initAcct TEXT`,
		`v_inl1_helperAcct TEXT`,
	} {
		if strings.Contains(pgEdge, forbidden) || (strings.TrimSpace(forbidden) == forbidden && strings.Contains(pgEdgeCompact, forbidden)) {
			t.Errorf("Postgres EdgeQueryOps contains forbidden pattern %q.\nGot:\n%s", forbidden, pgEdge)
		}
	}

	// Early return of slice variable must NEVER emit SELECT v_items / RETURN QUERY SELECT v_items
	earlyProc := procMap["EarlyReturnSlice"]
	if earlyProc == nil {
		t.Fatalf("EarlyReturnSlice not found")
	}
	myEarly, err := ToMySQL(earlyProc, "eg2")
	if err != nil {
		t.Fatalf("ToMySQL(EarlyReturnSlice) failed: %v", err)
	}
	if strings.Contains(myEarly, "v_items") {
		t.Errorf("MySQL EarlyReturnSlice must never reference undeclared v_items.\nGot:\n%s", myEarly)
	}
	if !strings.Contains(myEarly, "LEAVE proc;") {
		t.Errorf("MySQL EarlyReturnSlice expected early LEAVE proc;.\nGot:\n%s", myEarly)
	}

	pgEarly, err := ToPostgres(earlyProc, "eg2")
	if err != nil {
		t.Fatalf("ToPostgres(EarlyReturnSlice) failed: %v", err)
	}
	if strings.Contains(pgEarly, "v_items") {
		t.Errorf("Postgres EarlyReturnSlice must never reference undeclared v_items.\nGot:\n%s", pgEarly)
	}
	if !strings.Contains(pgEarly, "RETURN;") || !strings.Contains(pgEarly, "RETURN QUERY SELECT extId::TEXT, itemId::BIGINT FROM tmp_Batch_Items_Add WHERE itemId = p_itemID;") {
		t.Errorf("Postgres EarlyReturnSlice mismatch.\nGot:\n%s", pgEarly)
	}
}

func TestBoilerplateErrRecordNotFoundChecks(t *testing.T) {
	src := `package testpkg

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Zvezdan95/goproc"
	"gorm.io/gorm"
)

type UserFlagRow struct {
	Flags uint64 ` + "`gorm:\"column:user_flags\"`" + `
}

func loadFlagsHelper(tx *gorm.DB, userID uint64, outFlags *uint64) error {
	var row UserFlagRow
	if err := tx.Table("appdb.users").Select("user_flags").Where("user_id = ?", userID).Take(&row).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	*outFlags = row.Flags
	return nil
}

type ErrCheckSvc struct {
	gormproc.BaseService
	db *gorm.DB
}

//gorm:procedure
func (s *ErrCheckSvc) CheckUserFlags(ctx context.Context, userID uint64) error {
	var row UserFlagRow
	var flags uint64

	// 1. err != nil && !errors.Is(err, gorm.ErrRecordNotFound)
	if err := s.db.Table("appdb.users").Select("user_flags").Where("user_id = ?", userID).Take(&row).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}

	// 2. Reversed operand order: !errors.Is(err, gorm.ErrRecordNotFound) && err != nil
	if err := s.db.Table("appdb.users").Select("user_flags").Where("user_id = ?", userID).Take(&row).Error; !errors.Is(err, gorm.ErrRecordNotFound) && err != nil {
		return err
	}

	// 3. err != nil && !errors.Is(err, sql.ErrNoRows) on Row().Scan
	if err := s.db.Raw("SELECT user_flags FROM appdb.users WHERE user_id = ?", userID).Row().Scan(&flags); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	// 4. Direct inequality: err != nil && err != gorm.ErrRecordNotFound
	if err := s.db.Table("appdb.users").Select("user_flags").Where("user_id = ?", userID).Take(&row).Error; err != nil && err != gorm.ErrRecordNotFound {
		return err
	}

	// 5. Standalone two-line err check with sql.ErrNoRows
	err := s.db.Raw("SELECT user_flags FROM appdb.users WHERE user_id = ?", userID).Row().Scan(&flags)
	if err != nil && err != sql.ErrNoRows {
		return err
	}

	// 6. Inside inlined helper
	if err := loadFlagsHelper(s.db, userID, &flags); err != nil {
		return err
	}

	_ = row.Flags
	_ = flags
	return nil
}
`
	procs, err := parser.ParseSource(map[string]string{"errcheck.go": src})
	if err != nil {
		t.Fatalf("ParseSource failed: %v", err)
	}
	if len(procs) != 1 {
		t.Fatalf("expected 1 procedure, got %d", len(procs))
	}

	stripSQLComments := func(s string) string {
		var lines []string
		for _, line := range strings.Split(s, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "--") {
				continue
			}
			lines = append(lines, line)
		}
		return strings.Join(lines, "\n")
	}

	mySQL, err := ToMySQL(procs[0], "ec1")
	if err != nil {
		t.Fatalf("ToMySQL failed: %v", err)
	}
	mySQLCode := stripSQLComments(mySQL)
	for _, forbidden := range []string{"v_err", "errors.Is", "ErrRecordNotFound", "ErrNoRows", "IF "} {
		if strings.Contains(mySQLCode, forbidden) {
			t.Errorf("MySQL output must not contain boilerplate error check %q.\nGot:\n%s", forbidden, mySQL)
		}
	}
	if !strings.Contains(mySQL, "SELECT user_flags INTO v_row_Flags FROM appdb.users WHERE user_id = p_userID LIMIT 1;") ||
		!strings.Contains(mySQL, "SELECT user_flags INTO v_flags FROM appdb.users WHERE user_id = p_userID;") {
		t.Errorf("MySQL output missing expected SELECT INTO statements.\nGot:\n%s", mySQL)
	}

	pgSQL, err := ToPostgres(procs[0], "ec1")
	if err != nil {
		t.Fatalf("ToPostgres failed: %v", err)
	}
	pgSQLCode := stripSQLComments(pgSQL)
	for _, forbidden := range []string{"v_err", "errors.Is", "ErrRecordNotFound", "ErrNoRows"} {
		if strings.Contains(pgSQLCode, forbidden) {
			t.Errorf("Postgres output must not contain boilerplate error check %q.\nGot:\n%s", forbidden, pgSQL)
		}
	}
	if !strings.Contains(pgSQL, "SELECT user_flags INTO v_row_Flags FROM appdb.users WHERE user_id = p_userID LIMIT 1;") ||
		!strings.Contains(pgSQL, "SELECT user_flags INTO v_flags FROM appdb.users WHERE user_id = p_userID;") {
		t.Errorf("Postgres output missing expected SELECT INTO statements.\nGot:\n%s", pgSQL)
	}
}
