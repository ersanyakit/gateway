// Package testdb creates isolated PostgreSQL schemas for integration tests.
package testdb

import (
	"net/url"
	"strings"
	"testing"

	pgmigrate "core/services/dbmigrations/postgres"

	"github.com/google/uuid"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Open registers cleanup immediately after each resource is acquired, including
// when a later setup step fails. Use a separate schema for every test.
func Open(t testing.TB, dsn string) *gorm.DB {
	t.Helper()
	if strings.TrimSpace(dsn) == "" {
		t.Skip("set TEST_DATABASE_URL to run PostgreSQL tests")
	}
	connect := func(dsn string) *gorm.DB {
		t.Helper()
		db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
		if err != nil {
			t.Fatalf("connect test postgres: %v", err)
		}
		pool, err := db.DB()
		if err != nil {
			t.Fatalf("get test connection pool: %v", err)
		}
		pool.SetMaxOpenConns(1)
		t.Cleanup(func() { _ = pool.Close() })
		return db
	}
	admin := connect(dsn)
	if err := pgmigrate.EnableExtension(admin, "uuid-ossp", "public"); err != nil {
		t.Fatalf("enable uuid extension: %v", err)
	}
	schema := "gateway_test_" + strings.ReplaceAll(uuid.NewString(), "-", "_")
	if err := pgmigrate.CreateSchema(admin, schema); err != nil {
		t.Fatalf("create test schema: %v", err)
	}
	t.Cleanup(func() {
		if err := pgmigrate.DropSchema(admin, schema); err != nil {
			t.Errorf("drop test schema: %v", err)
		}
	})
	if err := pgmigrate.CreateUUIDFunction(admin, schema); err != nil {
		t.Fatalf("create test uuid function: %v", err)
	}

	if strings.Contains(dsn, "://") {
		parsed, err := url.Parse(dsn)
		if err != nil {
			t.Fatalf("parse test postgres URL: %v", err)
		}
		query := parsed.Query()
		query.Set("search_path", schema)
		parsed.RawQuery = query.Encode()
		dsn = parsed.String()
	} else {
		dsn = strings.TrimSpace(dsn) + " search_path=" + schema
	}
	return connect(dsn)
}
