package postgres

import (
	"core/models"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const mutationSetting = "app." + models.LedgerEntryMutationContextKey

// PostgreSQL runs this PL/pgSQL guard even for writers that bypass model
// hooks. The body is fixed and never interpolates user data.
const ledgerGuardBody = `
BEGIN
	IF current_setting('` + mutationSetting + `', true) IN ('1', 'on', 'true') THEN
		IF TG_OP = 'DELETE' THEN
			RETURN OLD;
		END IF;
		RETURN NEW;
	END IF;
	RAISE EXCEPTION 'ledger_entries is append-only';
END;
`

func InstallLedgerGuard(tx *gorm.DB, trigger, function string) error {
	if err := migrate(tx, func(b clause.Builder) {
		b.WriteString("CREATE OR REPLACE FUNCTION ")
		b.WriteQuoted(function)
		b.WriteString("() RETURNS trigger AS $$")
		b.WriteString(ledgerGuardBody)
		b.WriteString("$$ LANGUAGE plpgsql")
	}, function); err != nil {
		return err
	}
	table := clause.Table{Name: "ledger_entries"}
	if err := migrate(tx, func(b clause.Builder) {
		b.WriteString("DROP TRIGGER IF EXISTS ")
		b.WriteQuoted(trigger)
		b.WriteString(" ON ")
		b.WriteQuoted(table)
	}, trigger); err != nil {
		return err
	}
	return migrate(tx, func(b clause.Builder) {
		b.WriteString("CREATE TRIGGER ")
		b.WriteQuoted(trigger)
		b.WriteString(" BEFORE UPDATE OR DELETE ON ")
		b.WriteQuoted(table)
		b.WriteString(" FOR EACH ROW EXECUTE FUNCTION ")
		b.WriteQuoted(function)
		b.WriteString("()")
	}, trigger, function)
}

func setting(tx *gorm.DB, call catalogCall) (string, error) {
	var value *string
	q := tx.Session(&gorm.Session{NewDB: true}).Clauses(clause.Select{Expression: call})
	q.Statement.BuildClauses = []string{"SELECT"}
	if err := q.Row().Scan(&value); err != nil {
		return "", err
	}
	if value == nil {
		return "", nil
	}
	return *value, nil
}

// WithLedgerMutation restores the previous setting even when the caller is
// already in a transaction. SET LOCAL alone would survive a nested savepoint.
func WithLedgerMutation(tx *gorm.DB, fn func(*gorm.DB) error) error {
	previous, err := setting(tx, catalogCall{name: "current_setting", args: []any{mutationSetting, true}})
	if err != nil {
		return err
	}
	set := func(value string) error {
		_, err := setting(tx, catalogCall{name: "set_config", args: []any{mutationSetting, value, true}})
		return err
	}
	if err := set("true"); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err // caller rolls back this transaction or savepoint
	}
	return set(previous)
}
