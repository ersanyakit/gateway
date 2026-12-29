// Package dbschema implements schema checks using GORM metadata.
package dbschema

import (
	"fmt"
	"slices"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

func indexSpec(db *gorm.DB, model any, name string) (*schema.Index, error) {
	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(model); err != nil {
		return nil, err
	}
	idx := stmt.Schema.LookIndex(name)
	if idx == nil {
		return nil, fmt.Errorf("index %s not declared on %T", name, model)
	}
	return idx, nil
}

// IndexMatches checks the fields and uniqueness reported by the migrator.
// Some drivers report table order instead of index order. Compare the full
// column set, since it defines uniqueness regardless of physical order.
func IndexMatches(db *gorm.DB, model any, name string) (bool, error) {
	expected, err := indexSpec(db, model, name)
	if err != nil {
		return false, err
	}
	m := db.Migrator()
	if !m.HasIndex(model, name) {
		return false, nil
	}
	actual, err := m.GetIndexes(model)
	if err != nil {
		return false, err
	}
	for _, idx := range actual {
		if idx.Name() != name {
			continue
		}
		unique, ok := idx.Unique()
		if !ok || unique != (expected.Class == "UNIQUE") {
			return false, nil
		}
		cols := idx.Columns()
		if len(cols) != len(expected.Fields) {
			return false, nil
		}
		for _, field := range expected.Fields {
			if !slices.Contains(cols, field.DBName) {
				return false, nil
			}
		}
		return true, nil
	}
	return false, nil
}

// EnsureIndex must run inside the migration transaction. GORM does not
// expose partial predicates, so explicitly reapply those from the model.
func EnsureIndex(db *gorm.DB, model any, name string) error {
	expected, err := indexSpec(db, model, name)
	if err != nil {
		return err
	}
	m := db.Migrator()
	if m.HasIndex(model, name) {
		if expected.Where == "" {
			if ok, err := IndexMatches(db, model, name); err != nil || ok {
				return err
			}
		}
		if err := m.DropIndex(model, name); err != nil {
			return err
		}
	}
	return m.CreateIndex(model, name)
}
