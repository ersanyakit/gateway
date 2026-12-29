package models

import (
	"core/constants"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

func modelDB(t *testing.T, tables ...any) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = pool.Close() })
	if err := RegisterLedgerGuards(db); err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(tables...); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestUUIDsOnCreatePreserveExplicitIDsAndHooks(t *testing.T) {
	db := modelDB(t, &Admin{}, &NetworkOperationalState{})
	explicit := uuid.New()
	admins := []Admin{
		{Email: "one@example.test", Role: " SECURITY "},
		{Email: "two@example.test", ID: explicit},
		{Email: "three@example.test"},
	}
	if err := db.CreateInBatches(&admins, 2).Error; err != nil {
		t.Fatal(err)
	}
	if admins[0].Role != AdminRoleSecurity || admins[1].ID != explicit {
		t.Fatal("role normalization or explicit ID was lost")
	}
	seen := map[uuid.UUID]bool{}
	for _, admin := range admins {
		if admin.ID == uuid.Nil || seen[admin.ID] {
			t.Fatalf("invalid batch ID %v", admin.ID)
		}
		seen[admin.ID] = true
		var loaded Admin
		if err := db.First(&loaded, &Admin{ID: admin.ID}).Error; err != nil || loaded.Email != admin.Email {
			t.Fatalf("reading ID %s: %v, email %s", admin.ID, err, loaded.Email)
		}
	}
	state := NetworkOperationalState{ChainID: constants.Bitcoin}
	if err := db.Create(&state).Error; err != nil || state.ID == uuid.Nil || state.Mode != NetworkOperationalModeActive {
		t.Fatalf("network create: %+v, %v", state, err)
	}
}

func TestChainStateSupportedIDs(t *testing.T) {
	db := modelDB(t, &ChainState{})
	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(&ChainState{}); err != nil {
		t.Fatal(err)
	}
	check := stmt.Schema.ParseCheckConstraints()["chain_states_supported_chain_id_check_v2"]
	ids := constants.AllChainIDs()
	slices.Sort(ids)
	values := make([]string, len(ids))
	for i, id := range ids {
		values[i] = strconv.FormatInt(int64(id), 10)
		state := ChainState{ChainID: id}
		if err := db.Create(&state).Error; err != nil || state.ChainID != id {
			t.Fatalf("insert chain %d: got %d, %v", id, state.ChainID, err)
		}
	}
	if want := "chain_id IN (" + strings.Join(values, ",") + ")"; check.Constraint != want {
		t.Fatalf("chain constraint %q, want %q", check.Constraint, want)
	}
	if err := db.Create(&ChainState{ChainID: -1}).Error; err == nil {
		t.Fatal("accepted unsupported chain")
	}
	if err := db.Model(&ChainState{}).Create(map[string]any{"last_processed_block": 10}).Error; err == nil {
		t.Fatal("missing chain ID was generated")
	}
}

func TestTransactionLockKey(t *testing.T) {
	db := modelDB(t, &TransactionLock{})
	if !db.Migrator().HasTable("transaction_locks") {
		t.Fatal("missing transaction_locks table")
	}
	key := strings.Repeat("k", 255)
	if err := db.Create(&TransactionLock{Key: key}).Error; err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{key, key + "x"} {
		if err := db.Create(&TransactionLock{Key: invalid}).Error; err == nil {
			t.Fatalf("accepted duplicate or oversized lock key (%d bytes)", len(invalid))
		}
	}
}

func TestJSONPayloadRoundTrip(t *testing.T) {
	db := modelDB(t, &MoneyEventOutbox{}, &ReconciliationJob{})
	const payload = `{"amount":"10000000000000000","items":[true,null]}`
	event := MoneyEventOutbox{EventID: "created", PayloadJSON: payload}
	if err := db.Create(&event).Error; err != nil {
		t.Fatal(err)
	}
	var loaded MoneyEventOutbox
	if err := db.First(&loaded).Error; err != nil || loaded.PayloadJSON != payload || loaded.ID == uuid.Nil {
		t.Fatalf("loaded payload %q, %v", loaded.PayloadJSON, err)
	}
	for _, invalid := range []string{"", "null", "[]", "{broken}"} {
		row := MoneyEventOutbox{EventID: "invalid", IdempotencyKey: "other", PayloadJSON: invalid}
		if err := db.Create(&row).Error; err == nil {
			t.Fatalf("accepted invalid payload %q", invalid)
		}
	}
	if err := db.Model(&event).UpdateColumn("payload_json", "[]").Error; err == nil {
		t.Fatal("outbox object constraint did not protect column updates")
	}
	job := ReconciliationJob{}
	if err := db.Create(&job).Error; err != nil || job.AffectedResourceIDsJSON != "[]" || job.EvidenceJSON != "{}" {
		t.Fatalf("reconciliation defaults: %+v, %v", job, err)
	}
}

func TestLedgerMutationGuards(t *testing.T) {
	db := modelDB(t, &LedgerEntry{})
	if err := RegisterLedgerGuards(db); err != nil {
		t.Fatal("repeated registration:", err)
	}
	row := LedgerEntry{
		EntryType: LedgerEntryTypeDepositAvailable, Account: LedgerAccountMerchantAvailable,
		Direction: LedgerDirectionCredit, Status: LedgerStatusPosted, AmountRaw: "123",
	}
	if err := db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
		t.Fatal("idempotent insert:", err)
	}
	changed := row
	changed.AmountRaw = "456"
	for name, err := range map[string]error{
		"columns":          db.Model(&row).UpdateColumns(map[string]any{"amount_raw": "456"}).Error,
		"table":            db.Table("ledger_entries").Where(map[string]any{"id": row.ID}).UpdateColumn("amount_raw", "456").Error,
		"skip hooks":       db.Session(&gorm.Session{SkipHooks: true}).Delete(&row).Error,
		"delete":           db.Unscoped().Delete(&row).Error,
		"save":             db.Save(&changed).Error,
		"upsert":           db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&changed).Error,
		"invalid override": db.Set(LedgerEntryMutationContextKey, "true").Model(&row).UpdateColumn("amount_raw", "456").Error,
	} {
		if !errors.Is(err, ErrLedgerEntryAppendOnly) {
			t.Errorf("%s returned %v, want append-only error", name, err)
		}
	}
	if err := db.Set(LedgerEntryMutationContextKey, true).Model(&row).UpdateColumn("description", "repair").Error; err != nil {
		t.Fatal("repair:", err)
	}
	if err := db.Model(&row).UpdateColumn("description", "second change").Error; !errors.Is(err, ErrLedgerEntryAppendOnly) {
		t.Fatalf("override leaked: %v", err)
	}
	var stored LedgerEntry
	if err := db.First(&stored).Error; err != nil || stored.AmountRaw != "123" || stored.Description != "repair" {
		t.Fatalf("stored entry %+v, %v", stored, err)
	}
}
