package repositories

import (
	"errors"
	"strings"
	"testing"
	"time"

	"core/models"
	"core/services/dbmigrations/testdb"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func TestRepositoryExpressionsRejectUnknownOperations(t *testing.T) {
	for _, expr := range []clause.Expression{
		aggregate{},
		scalarFunction{},
		scalarFunction{kind: 255, args: []any{"value"}},
		comparison{left: field("name")},
		comparison{left: field("name"), operator: 255, right: "value"},
		comparison{operator: opEqual, right: "value"},
	} {
		stmt := &gorm.Statement{DB: &gorm.DB{Config: &gorm.Config{}}}
		expr.Build(stmt)
		if !errors.Is(stmt.Error, gorm.ErrInvalidData) || stmt.SQL.Len() != 0 || len(stmt.Vars) != 0 {
			t.Fatalf("%#v wrote a statement or did not reject the operation: %v", expr, stmt.Error)
		}
	}
}

func TestRepositoryExpressionOperands(t *testing.T) {
	db := openRepositoryTestDB(t)
	type item struct {
		ID       int
		Name     string
		Label    string
		Attempts int
	}
	if err := db.Migrator().CreateTable(&item{}); err != nil {
		t.Fatal(err)
	}
	rows := []item{{Name: "O'Brien", Label: " O'Brien "}, {Name: "Other", Label: "other"}}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	update := db.Model(&item{}).
		Where(lowerIn("name", []string{"o'brien", "other"})).
		Where(nonBlank("label")).
		Where(likeFold("name", "O'%")).
		Where(comparison{trimmed("name"), opEqual, trimmed("label")}).
		Update("attempts", increment("attempts"))
	if update.Error != nil || update.RowsAffected != 1 {
		t.Fatalf("updated %d rows: %v", update.RowsAffected, update.Error)
	}
	var got item
	if err := db.Where(lowerEq("name", "o'brien")).Take(&got).Error; err != nil || got.Attempts != 1 {
		t.Fatalf("attempts=%d, error=%v", got.Attempts, err)
	}
	var count int64
	if err := db.Model(&item{}).Where(lowerIn("name", nil)).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("empty list matched %d rows: %v", count, err)
	}
}

func TestLockTransactionKeyRollsBackAndReusesIdentity(t *testing.T) {
	db := testdb.Open(t)
	key := "merchant:email:" + strings.Repeat("a", 280) + "@example.test"
	abort := errors.New("rollback test")
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := lockTransactionKey(t.Context(), tx, key); err != nil {
			return err
		}
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatal(err)
	}
	var count int64
	if err := db.Model(&models.TransactionLock{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("rolled-back lock count = %d, err=%v", count, err)
	}
	for range 2 {
		if err := db.Transaction(func(tx *gorm.DB) error {
			return lockTransactionKey(t.Context(), tx, key)
		}); err != nil {
			t.Fatal(err)
		}
	}
	var locks []models.TransactionLock
	if err := db.Find(&locks).Error; err != nil || len(locks) != 1 || len(locks[0].Key) != 64 || strings.Contains(locks[0].Key, "@") {
		t.Fatalf("expected one bounded, opaque lock identity, count=%d, err=%v", len(locks), err)
	}
}

// Row-locking databases can skip another worker's locked row. A single-writer
// database must wait for the first transaction to release its write lock.
func claimWithHeldLock[T any](t *testing.T, tx *gorm.DB, claim func() ([]T, error)) []T {
	t.Helper()
	type result struct {
		rows []T
		err  error
	}
	started, done := make(chan struct{}), make(chan result, 1)
	go func() {
		close(started)
		rows, err := claim()
		done <- result{rows, err}
	}()
	<-started
	if testdb.SingleWriter(tx) {
		select {
		case r := <-done:
			t.Fatalf("second writer did not wait for the first, err=%v", r.err)
		case <-time.After(100 * time.Millisecond):
		}
		if err := tx.Rollback().Error; err != nil {
			t.Fatal(err)
		}
	}
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatal(r.err)
		}
		if !testdb.SingleWriter(tx) {
			if err := tx.Rollback().Error; err != nil {
				t.Fatal(err)
			}
		}
		return r.rows
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not claim an eligible row")
		return nil
	}
}
