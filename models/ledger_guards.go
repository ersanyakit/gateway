package models

import (
	"reflect"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	LedgerCreateGuard = "gateway:ledger_create"
	LedgerUpdateGuard = "gateway:ledger_update"
	LedgerDeleteGuard = "gateway:ledger_delete"
)

// RegisterLedgerGuards installs the append-only policy once per GORM handle,
// before it is shared with workers. UpdateColumn(s), table-only operations and
// sessions with SkipHooks bypass model hooks but still run GORM callbacks.
func RegisterLedgerGuards(db *gorm.DB) error {
	if db == nil || db.Config == nil {
		return gorm.ErrInvalidDB
	}
	model := reflect.TypeOf(LedgerEntry{})
	table := db.NamingStrategy.TableName(model.Name())
	rejectMutation := func(tx *gorm.DB) {
		stmt := tx.Statement
		if (stmt.Schema != nil && stmt.Schema.ModelType == model) || strings.EqualFold(stmt.Table, table) {
			if !ledgerEntryMutationAllowed(tx) {
				tx.AddError(ErrLedgerEntryAppendOnly)
			}
		}
	}
	create := db.Callback().Create()
	if create.Get(LedgerCreateGuard) == nil {
		err := create.Before("gorm:before_create").Register(LedgerCreateGuard, func(tx *gorm.DB) {
			// A conflict may skip an insert, but must never modify a prior entry.
			if c, ok := tx.Statement.Clauses[clause.OnConflict{}.Name()]; ok {
				if conflict, ok := c.Expression.(clause.OnConflict); !ok || !conflict.DoNothing {
					rejectMutation(tx)
				}
			}
		})
		if err != nil {
			return err
		}
	}
	update := db.Callback().Update()
	if update.Get(LedgerUpdateGuard) == nil {
		if err := update.Before("gorm:before_update").Register(LedgerUpdateGuard, rejectMutation); err != nil {
			return err
		}
	}
	remove := db.Callback().Delete()
	if remove.Get(LedgerDeleteGuard) == nil {
		return remove.Before("gorm:before_delete").Register(LedgerDeleteGuard, rejectMutation)
	}
	return nil
}
