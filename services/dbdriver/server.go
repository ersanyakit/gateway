//go:build !sqliteonly

package dbdriver

import (
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// Preserve the storage format of existing JSON columns during AutoMigrate.
type serverDialect struct{ *postgres.Dialector }

func init() {
	serverDriver = func(dsn string) gorm.Dialector {
		return serverDialect{&postgres.Dialector{Config: &postgres.Config{DSN: dsn, PreferSimpleProtocol: true}}}
	}
}
func (d serverDialect) DataTypeOf(f *schema.Field) string {
	if f.DataType == "json" {
		return "jsonb"
	}
	return d.Dialector.DataTypeOf(f)
}
func (d serverDialect) Migrator(db *gorm.DB) gorm.Migrator {
	m := d.Dialector.Migrator(db).(postgres.Migrator)
	m.Dialector = d
	return m
}

// DropGeneratedKey upgrades historical generated keys whose type already
// matches. The generic AlterColumn implementation otherwise skips this case.
func (d serverDialect) DropGeneratedKey(db *gorm.DB, model any, column string) error {
	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(model); err != nil {
		return err
	}
	field := stmt.Schema.LookUpField(column)
	if field == nil {
		return gorm.ErrInvalidField
	}
	typ := *field
	typ.NotNull = false
	m := db.Migrator().(postgres.Migrator)
	return m.DeleteSequence(db, stmt, field, m.FullDataTypeOf(&typ))
}
