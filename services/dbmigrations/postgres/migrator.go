// Package postgres extends GORM's migrator for PostgreSQL-specific objects
// such as extensions, schemas and triggers. Application queries and ordinary
// schema changes belong in GORM's model and Migrator APIs.
package postgres

import (
	"fmt"
	"regexp"
	"strconv"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// GORM has no portable clause for these commands. Keep the grammar private
// and give each operation a typed API, with identifiers quoted by the dialect.
type migrationClause func(clause.Builder)

func (c migrationClause) Name() string           { return "POSTGRES_MIGRATION" }
func (c migrationClause) Build(b clause.Builder) { c(b) }
func (c migrationClause) MergeClause(dst *clause.Clause) {
	dst.Name = ""
	dst.Expression = c
}

var identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,62}$`)

func migrate(db *gorm.DB, command migrationClause, names ...string) error {
	if db == nil || db.Dialector == nil || db.Dialector.Name() != "postgres" {
		return gorm.ErrInvalidDB
	}
	for _, name := range names {
		if !identifier.MatchString(name) {
			return fmt.Errorf("invalid PostgreSQL identifier %q", name)
		}
	}
	// This command is a complete clause, so exclude GORM's default SELECT,
	// FROM and other query clauses. Drain the driver's command completion,
	// including errors returned when the statement finishes.
	tx := db.Session(&gorm.Session{NewDB: true}).Clauses(command)
	tx.Statement.BuildClauses = []string{command.Name()}
	rows, err := tx.Rows()
	if err != nil {
		return err
	}
	return rows.Close()
}

func EnableExtension(db *gorm.DB, name, schema string) error {
	ids := []string{name}
	if schema != "" {
		ids = append(ids, schema)
	}
	return migrate(db, func(b clause.Builder) {
		b.WriteString("CREATE EXTENSION IF NOT EXISTS ")
		b.WriteQuoted(name)
		if schema != "" {
			b.WriteString(" WITH SCHEMA ")
			b.WriteQuoted(schema)
		}
	}, ids...)
}

func CreateSchema(db *gorm.DB, name string) error {
	return migrate(db, func(b clause.Builder) {
		b.WriteString("CREATE SCHEMA ")
		b.WriteQuoted(name)
	}, name)
}

func DropSchema(db *gorm.DB, name string) error {
	return migrate(db, func(b clause.Builder) {
		b.WriteString("DROP SCHEMA IF EXISTS ")
		b.WriteQuoted(name)
		b.WriteString(" CASCADE")
	}, name)
}

// CreateUUIDFunction exposes the extension in isolated test schemas without
// making tables in the public schema visible to migration tests.
func CreateUUIDFunction(db *gorm.DB, schema string) error {
	return migrate(db, func(b clause.Builder) {
		b.WriteString("CREATE FUNCTION ")
		b.WriteQuoted(schema)
		b.WriteString(".uuid_generate_v4() RETURNS uuid LANGUAGE plpgsql VOLATILE PARALLEL SAFE AS $$ BEGIN RETURN public.uuid_generate_v4(); END; $$")
	}, schema)
}

func LockWriters(tx *gorm.DB, table string) error {
	return migrate(tx, func(b clause.Builder) {
		b.WriteString("LOCK TABLE ")
		b.WriteQuoted(clause.Table{Name: table})
		b.WriteString(" IN SHARE ROW EXCLUSIVE MODE")
	}, table)
}

const chainIDCheckName = "chain_states_supported_chain_id_check"

// ConfigureChainIDs handles the old serial primary key (GORM's AlterColumn
// treats it as a bigint and skips that default) and the runtime chain list.
// PostgreSQL does not accept bind parameters in this DDL, only numeric IDs.
func ConfigureChainIDs(tx *gorm.DB, ids []int64) error {
	if len(ids) == 0 {
		return gorm.ErrInvalidData
	}
	if current, err := ChainIDsCurrent(tx, ids); err != nil || current {
		return err
	}
	if tx.Migrator().HasConstraint("chain_states", chainIDCheckName) {
		if err := tx.Migrator().DropConstraint("chain_states", chainIDCheckName); err != nil {
			return err
		}
	}
	return migrate(tx, func(b clause.Builder) {
		b.WriteString("ALTER TABLE ")
		b.WriteQuoted(clause.Table{Name: "chain_states"})
		b.WriteString(" ALTER COLUMN ")
		b.WriteQuoted("chain_id")
		b.WriteString(" DROP DEFAULT, ADD CONSTRAINT ")
		b.WriteQuoted(chainIDCheckName)
		b.WriteString(" CHECK (")
		b.WriteQuoted("chain_id")
		b.WriteString(" IN (")
		for i, id := range ids {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(strconv.FormatInt(id, 10))
		}
		b.WriteString("))")
	})
}
