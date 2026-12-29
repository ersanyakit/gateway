// Package dbdriver keeps connection settings and driver-specific storage types
// outside the models, persistence layer and migration logic.
package dbdriver

import (
	"errors"
	"strings"

	"core/models"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

var serverDriver func(string) gorm.Dialector

// Open accepts legacy server URLs and keyword DSNs, or sqlite:// followed by
// a file name. A misspelled driver must never create an empty local database.
func Open(driver, dsn string, config *gorm.Config) (*gorm.DB, error) {
	driver = strings.ToLower(strings.TrimSpace(driver))
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return nil, errors.New("DATABASE_URL is required")
	}
	if driver == "" {
		if scheme, _, ok := strings.Cut(dsn, "://"); ok {
			driver = strings.ToLower(scheme)
		} else if dsn == ":memory:" || strings.HasPrefix(dsn, "file:") {
			driver = "sqlite"
		} else {
			driver = "postgres"
		}
	}
	var dialect gorm.Dialector
	switch driver {
	case "postgres", "postgresql":
		if serverDriver == nil {
			return nil, errors.New("server database driver unavailable in this build")
		}
		dialect = serverDriver(dsn)
	case "sqlite":
		file := strings.TrimPrefix(dsn, "sqlite://")
		if file == "" || strings.Contains(file, "://") || strings.HasPrefix(file, "host=") {
			return nil, errors.New("invalid SQLite database path")
		}
		sep := "?"
		if strings.Contains(file, "?") {
			sep = "&"
		}
		dialect = fileDialect{&sqlite.Dialector{DSN: file + sep + "_busy_timeout=10000&_txlock=immediate&_foreign_keys=on&_journal_mode=WAL"}}
	default:
		return nil, errors.New("unsupported DATABASE_DRIVER or DATABASE_URL scheme")
	}
	if config == nil {
		config = &gorm.Config{}
	}
	// Keep generated identifiers identical on every supported backend.
	if config.NamingStrategy == nil {
		config.NamingStrategy = schema.NamingStrategy{IdentifierMaxLength: 63}
	}
	db, err := gorm.Open(dialect, config)
	if err != nil {
		return nil, err
	}
	pool, err := db.DB()
	if err != nil {
		return nil, err
	}
	if SingleWriter(db) {
		pool.SetMaxOpenConns(1)
		pool.SetMaxIdleConns(1)
	}
	if err := models.RegisterLedgerGuards(db); err != nil {
		_ = pool.Close()
		return nil, err
	}
	return db, nil
}

func SingleWriter(db *gorm.DB) bool { return db.Dialector.Name() == "sqlite" }
