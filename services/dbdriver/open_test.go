package dbdriver

import (
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func TestFileDriverOptionsAndTimeBounds(t *testing.T) {
	type event struct {
		ID    int
		DueAt time.Time
	}
	for _, cfg := range []struct{ driver, dsn string }{{"sqlite", ":memory:"}, {"", "sqlite://:memory:"}} {
		db, err := Open(cfg.driver, cfg.dsn, nil)
		if err != nil {
			t.Fatal(err)
		}
		pool, err := db.DB()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = pool.Close() })
		if !SingleWriter(db) || pool.Stats().MaxOpenConnections != 1 {
			t.Fatal("file store must serialize writers")
		}
		if err := db.AutoMigrate(&event{}); err != nil {
			t.Fatal(err)
		}
		due := time.Date(2026, 12, 30, 1, 12, 0, 0, time.FixedZone("UTC+3", 10800))
		if err := db.Create(&event{DueAt: due}).Error; err != nil {
			t.Fatal(err)
		}
		var stored event
		if err := db.Where(clause.Lte{Column: "due_at", Value: due.UTC()}).Take(&stored).Error; err != nil || !stored.DueAt.Equal(due) {
			t.Fatalf("time bound failed, got %v, err %v", stored.DueAt, err)
		}
	}
}
func TestDriverSelectionRejectsAmbiguousConfiguration(t *testing.T) {
	for _, cfg := range []struct{ driver, dsn string }{
		{"", ""}, {"sqlite", "sqlite://"}, {"", "unrecognized://db"}, {"unsupported", ":memory:"}, {"sqlite", "postgresql://example.invalid/example"},
	} {
		if _, err := Open(cfg.driver, cfg.dsn, &gorm.Config{}); err == nil {
			t.Errorf("accepted invalid configuration %q", cfg.driver)
		}
	}
}
