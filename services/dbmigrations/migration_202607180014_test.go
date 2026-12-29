package dbmigrations

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"core/models"
	"core/services/dbmigrations/testdb"
	"core/services/dbschema"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Use the old shapes rather than current models. In particular the legacy
// schema has text IDs and lacks the indexes and columns being migrated.
type oldBlock struct {
	ID                   string `gorm:"primaryKey"`
	ChainID, Number      int64  `gorm:"not null"`
	Hash, ParentHash     string `gorm:"size:128;not null"`
	Processed, Canonical bool   `gorm:"not null"`
	Status               string `gorm:"size:32;not null"`
	ReorgedAt            *time.Time
	SupersededByHash     string `gorm:"size:128;not null"`
	CorrectionReason     string `gorm:"size:256;not null"`
	CreatedAt, UpdatedAt time.Time
}

type oldCheckpoint struct {
	ChainID                                    int64  `gorm:"primaryKey;autoIncrement:false"`
	LastProcessedBlock, LastConfirmedBlock     int64  `gorm:"not null"`
	LastProcessedHash, LastProcessedParentHash string `gorm:"size:128;not null"`
	ContinuityStatus                           string `gorm:"size:32;not null"`
	ContinuityReason                           string `gorm:"size:256;not null"`
	UpdatedAt                                  time.Time
}

type oldFact struct {
	ID                   string `gorm:"primaryKey"`
	EventID              string `gorm:"size:256;not null"`
	ChainID, BlockNumber int64  `gorm:"not null"`
	BlockHash            string `gorm:"size:128;not null"`
	Status               string `gorm:"size:32;not null"`
	Finalized            bool   `gorm:"not null"`
	ReorgedAt            *time.Time
	CorrectionReason     string `gorm:"size:256;not null"`
	UpdatedAt            time.Time
}

type oldInbox struct {
	ID                  string `gorm:"primaryKey"`
	EventID, ResourceID string `gorm:"size:256;not null"`
	ConsumerName        string `gorm:"size:120;not null"`
	Status              string `gorm:"size:32;not null"`
	LockedUntil         *time.Time
	LastError           string `gorm:"not null"`
	FailureCategory     string `gorm:"size:80;not null"`
	UpdatedAt           time.Time
}

type oldEvent struct {
	ID                   string    `gorm:"primaryKey"`
	MerchantID, DomainID string    `gorm:"not null"`
	AggregateType        string    `gorm:"size:64;not null"`
	AggregateID          string    `gorm:"size:256;not null"`
	CreatedAt            time.Time `gorm:"not null"`
}

type oldDelivery struct {
	ID        string    `gorm:"primaryKey"`
	DomainID  string    `gorm:"not null"`
	TargetURL string    `gorm:"size:500;not null"`
	CreatedAt time.Time `gorm:"not null"`
}

type oldDomain struct {
	ID               string `gorm:"primaryKey"`
	NotificationMode string `gorm:"size:16;not null"`
	NatsSubject      string `gorm:"size:255;not null"`
}

func seedLegacy[T any](t *testing.T, db *gorm.DB, table string, rows ...T) {
	t.Helper()
	if err := db.Table(table).Migrator().CreateTable(new(T)); err != nil {
		t.Fatalf("create legacy %s: %v", table, err)
	}
	if len(rows) > 0 {
		if err := db.Table(table).Create(&rows).Error; err != nil {
			t.Fatalf("seed legacy %s: %v", table, err)
		}
	}
}

func legacyDay(day int) time.Time { return time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC) }
func legacyBlock(id string, number int64, processed bool, day int) oldBlock {
	return oldBlock{ID: id, ChainID: 1, Number: number, Hash: "0x" + id, Processed: processed, Canonical: true, Status: "canonical", CreatedAt: legacyDay(day), UpdatedAt: legacyDay(day)}
}

func legacyEvent(id, merchant string, day int) oldEvent {
	return oldEvent{ID: id, MerchantID: merchant, DomainID: "domain-a", AggregateType: "transaction", AggregateID: "aggregate-a", CreatedAt: legacyDay(day)}
}

func TestCanonicalBlockMoneyEventSequencePreflightUpgradesLegacyTables(t *testing.T) {
	db := testdb.Open(t)
	seedLegacy(t, db, "blocks", legacyBlock("older", 100, true, 1), legacyBlock("winner", 100, true, 2), legacyBlock("single", 101, true, 3), legacyBlock("older-two", 102, false, 1), legacyBlock("winner-two", 102, true, 2))
	seedLegacy(t, db, "chain_states", oldCheckpoint{ChainID: 1, LastProcessedBlock: 150, LastProcessedHash: "0xtip", LastProcessedParentHash: "0xparent", LastConfirmedBlock: 145, ContinuityStatus: "ok"})
	seedLegacy(t, db, "chain_facts",
		oldFact{ID: "loser-fact", EventID: "loser-event", ChainID: 1, BlockNumber: 100, BlockHash: "0xolder", Status: "observed", Finalized: true},
		oldFact{ID: "winner-fact", EventID: "winner-event", ChainID: 1, BlockNumber: 100, BlockHash: "0xwinner", Status: "observed", Finalized: true})
	seedLegacy(t, db, "money_event_inboxes",
		oldInbox{ID: "loser-inbox", EventID: "loser-event", ConsumerName: "deposit_fact_processor", ResourceID: "loser-fact", Status: "received"},
		oldInbox{ID: "winner-inbox", EventID: "winner-event", ConsumerName: "deposit_fact_processor", ResourceID: "winner-fact", Status: "received"})
	seedLegacy(t, db, "money_event_outboxes", legacyEvent("second", "merchant-a", 2), legacyEvent("first", "merchant-a", 1), legacyEvent("other-scope", "merchant-b", 3))
	seedLegacy(t, db, "domains", oldDomain{ID: "legacy-domain", NotificationMode: "nats", NatsSubject: "merchant.current.events"})
	seedLegacy(t, db, "webhook_deliveries", oldDelivery{ID: "legacy-delivery", DomainID: "legacy-domain", TargetURL: "https://original.example/webhook"}, oldDelivery{ID: "legacy-nats-delivery", DomainID: "legacy-domain", TargetURL: "tls://original-nats.example:4222"})
	if err := Prepare(t.Context(), db); err != nil {
		t.Fatalf("prepare migration: %v", err)
	}
	// A second pass must be harmless; production jobs can safely retry after
	// losing their post-migration evidence update.
	if err := Prepare(t.Context(), db); err != nil {
		t.Fatalf("prepare migration idempotently: %v", err)
	}

	type blockState struct {
		ID               string
		Canonical        bool
		Status           string
		SupersededByHash string
		CorrectionReason string
	}
	var blocks []blockState
	if err := db.Table("blocks").Where(map[string]any{"chain_id": 1, "number": 100}).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).Scan(&blocks).Error; err != nil {
		t.Fatalf("load reconciled blocks: %v", err)
	}
	if len(blocks) != 2 {
		t.Fatalf("reconciled blocks = %#v", blocks)
	}
	byID := make(map[string]blockState, len(blocks))
	for _, block := range blocks {
		byID[block.ID] = block
	}
	if !byID["winner"].Canonical {
		t.Fatalf("deterministic winner = %#v, want canonical", byID["winner"])
	}
	loser := byID["older"]
	if loser.Canonical || loser.Status != "reorged" || loser.SupersededByHash != "0xwinner" || !strings.Contains(loser.CorrectionReason, "migration_duplicate_canonical_height") {
		t.Fatalf("reconciled loser = %#v", loser)
	}
	var facts []struct {
		ID               string
		Status           string
		CorrectionReason string
	}
	if err := db.Table("chain_facts").Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).Scan(&facts).Error; err != nil {
		t.Fatalf("load reconciled chain facts: %v", err)
	}
	factsByID := make(map[string]struct {
		ID               string
		Status           string
		CorrectionReason string
	}, len(facts))
	for _, fact := range facts {
		factsByID[fact.ID] = fact
	}
	if loserFact := factsByID["loser-fact"]; loserFact.Status != "reorged" || !strings.Contains(loserFact.CorrectionReason, "migration_orphan_duplicate_canonical_height") {
		t.Fatalf("loser fact was not quarantined: %#v", loserFact)
	}
	if winnerFact := factsByID["winner-fact"]; winnerFact.Status != "observed" || winnerFact.CorrectionReason != "" {
		t.Fatalf("winner fact was changed: %#v", winnerFact)
	}
	var inboxes []struct {
		ID              string
		Status          string
		FailureCategory string
	}
	if err := db.Table("money_event_inboxes").Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).Scan(&inboxes).Error; err != nil {
		t.Fatalf("load reconciled deposit inbox: %v", err)
	}
	inboxByID := make(map[string]struct {
		ID              string
		Status          string
		FailureCategory string
	}, len(inboxes))
	for _, inbox := range inboxes {
		inboxByID[inbox.ID] = inbox
	}
	if loserInbox := inboxByID["loser-inbox"]; loserInbox.Status != "dead_letter" || loserInbox.FailureCategory != "migration_orphan_branch" {
		t.Fatalf("loser inbox was not quarantined: %#v", loserInbox)
	}
	if winnerInbox := inboxByID["winner-inbox"]; winnerInbox.Status != "received" {
		t.Fatalf("winner inbox was changed: %#v", winnerInbox)
	}

	var chainState struct {
		LastProcessedBlock      int64
		LastProcessedHash       string
		LastProcessedParentHash string
		LastConfirmedBlock      int64
		ContinuityStatus        string
		ContinuityReason        string
	}
	if err := db.Table("chain_states").Where(clause.Eq{Column: "chain_id", Value: 1}).Scan(&chainState).Error; err != nil {
		t.Fatalf("load rewound chain state: %v", err)
	}
	if chainState.LastProcessedBlock != 36 || chainState.LastConfirmedBlock != 36 || chainState.LastProcessedHash != "" || chainState.LastProcessedParentHash != "" || chainState.ContinuityStatus != "rollback_required" || !strings.Contains(chainState.ContinuityReason, "duplicate canonical height 100") {
		t.Fatalf("rewound chain state = %#v", chainState)
	}

	var operationalGate struct {
		ID        string
		ChainID   int64
		Mode      string
		Reason    string
		UpdatedBy string
		CreatedAt time.Time
		UpdatedAt time.Time
	}
	if err := db.Table("network_operational_states").Where(clause.Eq{Column: "chain_id", Value: 1}).Scan(&operationalGate).Error; err != nil {
		t.Fatalf("load migration maintenance gate: %v", err)
	}
	if operationalGate.ID == "" || operationalGate.ChainID != 1 || operationalGate.Mode != "maintenance" ||
		operationalGate.Reason != canonicalBlockMaintenanceReason ||
		operationalGate.UpdatedBy != canonicalBlockMaintenanceUpdatedBy ||
		operationalGate.CreatedAt.IsZero() || operationalGate.UpdatedAt.IsZero() {
		t.Fatalf("migration maintenance gate = %#v", operationalGate)
	}
	assertMigrationIndex(t, db, &migrationGate{}, "ux_network_operational_states_chain_id")
	assertMigrationIndex(t, db, &migrationGate{}, "idx_network_operational_states_mode")

	var sequences []struct {
		ID       string
		Sequence int64
	}
	if err := db.Table("money_event_outboxes").Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).Scan(&sequences).Error; err != nil {
		t.Fatalf("load outbox sequences: %v", err)
	}
	wantSequences := map[string]int64{"first": 1, "second": 2, "other-scope": 1}
	for _, row := range sequences {
		if row.Sequence != wantSequences[row.ID] {
			t.Fatalf("sequence for %s = %d, want %d", row.ID, row.Sequence, wantSequences[row.ID])
		}
	}

	assertMigrationColumns(t, db, &models.MoneyEventOutbox{}, "sequence", "lease_token")
	assertMigrationColumns(t, db, &models.WebhookDelivery{}, "notification_mode", "target_subject", "lease_token")
	var targetSnapshot struct {
		NotificationMode string
		TargetSubject    string
	}
	if err := db.Table("webhook_deliveries").Where(clause.Eq{Column: "id", Value: "legacy-delivery"}).Scan(&targetSnapshot).Error; err != nil {
		t.Fatalf("load legacy delivery target snapshot: %v", err)
	}
	if targetSnapshot.NotificationMode != "webhook" || targetSnapshot.TargetSubject != "" {
		t.Fatalf("legacy delivery target snapshot = %#v", targetSnapshot)
	}
	if err := db.Table("webhook_deliveries").Where(clause.Eq{Column: "id", Value: "legacy-nats-delivery"}).Scan(&targetSnapshot).Error; err != nil {
		t.Fatalf("load legacy NATS delivery target snapshot: %v", err)
	}
	if targetSnapshot.NotificationMode != "nats" || targetSnapshot.TargetSubject != "merchant.current.events" {
		t.Fatalf("legacy NATS target snapshot = %#v", targetSnapshot)
	}

	assertMigrationIndex(t, db, &models.MoneyEventOutbox{}, "idx_money_event_outbox_aggregate_sequence")
	assertMigrationIndex(t, db, &models.MoneyEventOutbox{}, "ux_money_event_outbox_aggregate_sequence")
	assertMigrationIndex(t, db, &models.Block{}, "ux_blocks_one_canonical_height")
	if err := db.Table("money_event_outboxes").Create(map[string]any{
		"id": "duplicate-sequence", "merchant_id": "merchant-a", "domain_id": "domain-a", "aggregate_type": "transaction", "aggregate_id": "aggregate-a", "sequence": 1, "created_at": time.Now(),
	}).Error; err == nil {
		t.Fatal("aggregate sequence unique index accepted a duplicate positive sequence")
	}
	forbidden := legacyBlock("forbidden", 100, true, 1)
	if err := db.Table("blocks").Create(&forbidden).Error; err == nil {
		t.Fatal("partial unique index accepted a second canonical block at one height")
	}

	// Applying the migration again must never clear the gate. Once an operator
	// has reviewed replay/reconciliation evidence and explicitly reactivates the
	// network, a later idempotent prepare with no ambiguity must preserve that
	// human decision rather than silently changing operational mode either way.
	if err := db.Table("network_operational_states").Where(clause.Eq{Column: "chain_id", Value: 1}).
		UpdateColumns(map[string]any{"mode": "active", "reason": "", "updated_by": "operator@example.com", "updated_at": time.Now()}).Error; err != nil {
		t.Fatalf("simulate privileged operator reactivation: %v", err)
	}
	if err := Prepare(t.Context(), db); err != nil {
		t.Fatalf("prepare after explicit operator reactivation: %v", err)
	}
	if err := db.Table("network_operational_states").Where(clause.Eq{Column: "chain_id", Value: 1}).Scan(&operationalGate).Error; err != nil {
		t.Fatalf("reload operator-reactivated state: %v", err)
	}
	if operationalGate.Mode != "active" || operationalGate.Reason != "" || operationalGate.UpdatedBy != "operator@example.com" {
		t.Fatalf("idempotent migration overwrote operator reactivation: %#v", operationalGate)
	}
}

func TestCanonicalBlockMigrationFailsClosedForIncompatiblePartialGateSchema(t *testing.T) {
	db := testdb.Open(t)
	seedLegacy(t, db, "blocks", legacyBlock("a", 10, false, 1), legacyBlock("b", 10, false, 1))
	type partialGate struct {
		ID      uuid.UUID `gorm:"type:uuid;primaryKey"`
		ChainID int64     `gorm:"not null"`
	}
	seedLegacy[partialGate](t, db, "network_operational_states")

	err := Prepare(t.Context(), db)
	if err == nil || !strings.Contains(err.Error(), "ensure_network_operational_state_gate_schema") {
		t.Fatalf("prepare error = %v, want explicit gate-schema failure", err)
	}
	var canonicalCount int64
	if err := db.Table("blocks").Where(map[string]any{"chain_id": 1, "number": 10, "canonical": true}).Count(&canonicalCount).Error; err != nil {
		t.Fatalf("count canonical rows after failed migration: %v", err)
	}
	if canonicalCount != 2 {
		t.Fatalf("failed gate preparation partially reconciled canonical history: count=%d", canonicalCount)
	}
}

func TestCanonicalBlockMigrationGatesExistingOperationalStateIncrementally(t *testing.T) {
	db := testdb.Open(t)
	existingID := uuid.New()
	seedLegacy(t, db, "blocks", legacyBlock("old", 44, false, 1), legacyBlock("new", 44, true, 2))
	type oldGate struct {
		ID                   uuid.UUID `gorm:"type:uuid;primaryKey"`
		ChainID              int64     `gorm:"not null"`
		Mode                 string    `gorm:"size:32;not null;default:'active'"`
		Reason               string    `gorm:"size:500;not null;default:''"`
		UpdatedBy            string    `gorm:"size:255;not null;default:''"`
		CreatedAt, UpdatedAt time.Time `gorm:"not null;default:CURRENT_TIMESTAMP"`
	}
	seedLegacy(t, db, "network_operational_states", oldGate{ID: existingID, ChainID: 1, Mode: "active", UpdatedBy: "operator-before-migration", CreatedAt: legacyDay(1), UpdatedAt: legacyDay(1)})

	if err := Prepare(t.Context(), db); err != nil {
		t.Fatalf("prepare existing incremental schema: %v", err)
	}
	var gate struct {
		ID        uuid.UUID
		Mode      string
		Reason    string
		UpdatedBy string
		CreatedAt time.Time
	}
	if err := db.Table("network_operational_states").Where(clause.Eq{Column: "chain_id", Value: 1}).Scan(&gate).Error; err != nil {
		t.Fatalf("load upgraded existing gate: %v", err)
	}
	if gate.ID != existingID || gate.Mode != "maintenance" || gate.Reason != canonicalBlockMaintenanceReason ||
		gate.UpdatedBy != canonicalBlockMaintenanceUpdatedBy ||
		!gate.CreatedAt.Equal(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("upgraded existing operational gate = %#v", gate)
	}
	var canonicalCount int64
	if err := db.Table("blocks").Where(map[string]any{"chain_id": 1, "number": 44, "canonical": true}).Count(&canonicalCount).Error; err != nil {
		t.Fatalf("count reconciled existing-schema blocks: %v", err)
	}
	if canonicalCount != 1 {
		t.Fatalf("canonical rows after existing-schema migration = %d, want one", canonicalCount)
	}

	if err := Prepare(t.Context(), db); err != nil {
		t.Fatalf("prepare existing incremental schema idempotently: %v", err)
	}
	var mode string
	if err := db.Table("network_operational_states").Where(clause.Eq{Column: "chain_id", Value: 1}).Select("mode").Scan(&mode).Error; err != nil {
		t.Fatalf("reload idempotent existing gate: %v", err)
	}
	if mode != "maintenance" {
		t.Fatalf("idempotent prepare cleared existing maintenance gate: mode=%q", mode)
	}
}

func assertMigrationColumns(t *testing.T, db *gorm.DB, model any, names ...string) {
	t.Helper()
	m := db.Migrator()
	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(model); err != nil {
		t.Fatal(err)
	}
	columns, err := m.ColumnTypes(model)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		i := slices.IndexFunc(columns, func(col gorm.ColumnType) bool { return col.Name() == name })
		if i < 0 {
			t.Fatalf("missing %s.%s", stmt.Table, name)
		}
		col := columns[i]
		field := stmt.Schema.LookUpField(name)
		actual := strings.ToLower(col.DatabaseTypeName())
		expected, _, _ := strings.Cut(strings.ToLower(db.Dialector.DataTypeOf(field)), "(")
		if actual != expected && !slices.Contains(m.GetTypeAliases(actual), expected) {
			t.Errorf("%s.%s type=%s, want %s", stmt.Table, name, actual, expected)
		}
		if nullable, known := col.Nullable(); !known || nullable == field.NotNull {
			t.Errorf("%s.%s nullable=%v known=%v, want %v", stmt.Table, name, nullable, known, !field.NotNull)
		}
		if value, set := col.DefaultValue(); set != field.HasDefaultValue || strings.Trim(value, `'"`) != field.DefaultValue {
			t.Errorf("%s.%s default=%q set=%v, want %q set=%v", stmt.Table, name, value, set, field.DefaultValue, field.HasDefaultValue)
		}
		if size, known := col.Length(); known && field.Size > 0 && size != int64(field.Size) {
			t.Errorf("%s.%s size=%d, want %d", stmt.Table, name, size, field.Size)
		}
	}
}

func assertMigrationIndex(t *testing.T, db *gorm.DB, model any, name string) {
	t.Helper()
	if ok, err := dbschema.IndexMatches(db, model, name); err != nil || !ok {
		t.Fatalf("index %s does not match declared columns and uniqueness: %v", name, err)
	}
}

func TestSequenceMigrationPreservesPublishedNumbersAfterRetention(t *testing.T) {
	db := testdb.Open(t)
	const table = "money_event_outboxes"
	seedLegacy(t, db, table, legacyEvent("first", "merchant", 1), legacyEvent("second", "merchant", 2))
	if err := Prepare(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	if err := db.Table(table).Where(clause.Eq{Column: "id", Value: "first"}).Delete(&oldEvent{}).Error; err != nil {
		t.Fatal(err)
	}
	// The imported event predates the retained one. Its assigned sequence
	// must not move an already published event back to sequence one.
	events := []oldEvent{legacyEvent("imported", "merchant", 1), legacyEvent("later", "merchant", 3)}
	if err := db.Table(table).Create(&events).Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := Prepare(t.Context(), db); err != nil {
			t.Fatal(err)
		}
	}
	assertSequences(t, db, map[string]int64{"second": 2, "imported": 3, "later": 4})
}

func assertSequences(t *testing.T, db *gorm.DB, expected map[string]int64) {
	t.Helper()
	var events []struct {
		ID       string
		Sequence int64
	}
	if err := db.Table("money_event_outboxes").Select("id", "sequence").Find(&events).Error; err != nil {
		t.Fatal(err)
	}
	if len(events) != len(expected) {
		t.Fatalf("unexpected sequences %+v", events)
	}
	for _, event := range events {
		if want, ok := expected[event.ID]; !ok || event.Sequence != want {
			t.Errorf("sequence for %s = %d, want %d", event.ID, event.Sequence, want)
		}
	}
}

func TestSequenceMigrationOnlyRepairsCollidingRows(t *testing.T) {
	db := testdb.Open(t)
	type partialEvent struct {
		Event    oldEvent `gorm:"embedded"`
		Sequence *int64
	}
	seven, fortyTwo := int64(7), int64(42)
	seedLegacy(t, db, "money_event_outboxes",
		partialEvent{Event: legacyEvent("retained", "merchant-a", 1), Sequence: &seven},
		partialEvent{Event: legacyEvent("duplicate", "merchant-a", 2), Sequence: &seven},
		partialEvent{Event: legacyEvent("missing", "merchant-a", 3)},
		partialEvent{Event: legacyEvent("other", "merchant-b", 1), Sequence: &fortyTwo})
	if err := Prepare(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	assertSequences(t, db, map[string]int64{"retained": 7, "duplicate": 8, "missing": 9, "other": 42})
}

func TestSequenceMigrationReconcilesAcrossPageBoundaries(t *testing.T) {
	db := testdb.Open(t)
	events := make([]oldEvent, 0, legacyBatchSize+2)
	want := make(map[string]int64)
	for i := 0; i < legacyBatchSize; i++ {
		id := fmt.Sprintf("event-%04d", i)
		events = append(events, legacyEvent(id, "merchant-a", 2))
		want[id] = int64(i) + 2
	}
	// The earliest event is in the next page of immutable keys.
	events = append(events, legacyEvent("last", "merchant-a", 1), legacyEvent("other", "merchant-b", 1))
	want["last"], want["other"] = 1, 1
	seedLegacy(t, db.Session(&gorm.Session{CreateBatchSize: 100}), "money_event_outboxes", events...)
	for range 2 {
		if err := Prepare(t.Context(), db); err != nil {
			t.Fatal(err)
		}
		assertSequences(t, db, want)
	}
}

func TestSequenceMigrationOverflowRollsBackEarlierRepairs(t *testing.T) {
	db := testdb.Open(t)
	seedLegacy(t, db, "blocks", legacyBlock("a", 100, true, 1), legacyBlock("b", 100, true, 2))
	type event struct {
		Event    oldEvent `gorm:"embedded"`
		Sequence int64
	}
	seedLegacy(t, db, "money_event_outboxes", event{legacyEvent("max", "merchant", 1), math.MaxInt64}, event{legacyEvent("new", "merchant", 2), 0})
	if err := Prepare(t.Context(), db); err == nil || !strings.Contains(err.Error(), "sequence exhausted") {
		t.Fatalf("expected sequence exhaustion, got %v", err)
	}
	var count int64
	if err := db.Table("blocks").Where(clause.Eq{Column: "canonical", Value: true}).Count(&count).Error; err != nil || count != 2 {
		t.Fatalf("incomplete rollback, canonical count=%d err=%v", count, err)
	}
	if db.Migrator().HasTable("network_operational_states") || db.Migrator().HasColumn("money_event_outboxes", "lease_token") {
		t.Fatal("migration schema changes survived rollback")
	}
}

func TestCanonicalBlockMigrationRepairsStalePartialIndex(t *testing.T) {
	db := testdb.Open(t)
	first := legacyBlock("a", 9, true, 1)
	second := legacyBlock("b", 9, true, 1)
	original := legacyDay(2)
	second.ReorgedAt = &original
	seedLegacy(t, db, "blocks", first, second, legacyBlock("c", 9, true, 1))
	type staleBlock struct {
		ChainID int64 `gorm:"uniqueIndex:ux_blocks_one_canonical_height,priority:1,where:canonical = false"`
		Number  int64 `gorm:"uniqueIndex:ux_blocks_one_canonical_height,priority:2,where:canonical = false"`
	}
	if err := db.Table("blocks").Migrator().CreateIndex(&staleBlock{}, "ux_blocks_one_canonical_height"); err != nil {
		t.Fatal(err)
	}
	if err := Prepare(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	var rows []oldBlock
	if err := db.Table("blocks").Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}}).Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || !rows[0].Canonical || rows[1].Canonical || rows[2].Canonical || rows[1].ReorgedAt == nil || !rows[1].ReorgedAt.Equal(original) || rows[2].ReorgedAt == nil {
		t.Fatalf("incorrect reconciliation: %+v", rows)
	}
}
