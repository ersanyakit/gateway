// Package testdb gives each test an isolated database. The default suite needs
// no database service. TEST_DATABASE_URL selects a separate integration server.
package testdb

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"core/models"
	"core/services/dbdriver"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func Open(t testing.TB) *gorm.DB {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if dsn == "" || dsn == "sqlite" || strings.HasPrefix(dsn, "sqlite://") {
		dsn = "sqlite://" + filepath.Join(t.TempDir(), "test.db")
	} else {
		dsn = isolatedDatabase(t, dsn)
	}
	db, err := dbdriver.Open("", dsn, &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("connect isolated test database: %v", err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = pool.Close() })
	if err := db.AutoMigrate(&models.TransactionLock{}); err != nil {
		t.Fatal(err)
	}
	return db
}

func SingleWriter(db *gorm.DB) bool { return dbdriver.SingleWriter(db) }
