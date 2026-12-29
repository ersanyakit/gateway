package dbmigrations

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"core/models"
	"core/services/dbschema"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	canonicalBlockMoneyEventSequenceMigrationID = "202607180014_canonical_block_money_event_sequence_invariants"
	canonicalBlockMaintenanceUpdatedBy          = "migration"
	canonicalBlockMaintenanceReason             = "migration " + canonicalBlockMoneyEventSequenceMigrationID + " detected duplicate canonical block history; authoritative scanner replay and money-state reconciliation must complete, and an authorized operator must acknowledge the evidence before explicitly reactivating this network"
	orphanBlockPrefix                           = "migration_duplicate_canonical_height:"
	orphanFactPrefix                            = "migration_orphan_duplicate_canonical_height:"
	legacyBatchSize                             = 500
)

func canonicalBlockMoneyEventSequencePreflight() []GORMStep {
	return []GORMStep{
		{Name: "ensure_network_operational_state_gate_schema", RequiredTables: []string{"blocks"}, Apply: ensureNetworkGate},
		{Name: "gate_ambiguous_chains_for_authoritative_replay", RequiredTables: []string{"blocks", "network_operational_states"}, Apply: gateAmbiguousChains},
		{Name: "reconcile_duplicate_canonical_heights", RequiredTables: []string{"blocks"}, Apply: reconcileCanonicalHeights},
		{Name: "quarantine_duplicate_branch_chain_facts", RequiredTables: []string{"blocks", "chain_facts"}, Apply: quarantineOrphanFacts},
		{Name: "quarantine_duplicate_branch_deposit_inbox", RequiredTables: []string{"chain_facts", "money_event_inboxes"}, Apply: quarantineOrphanInbox},
		{Name: "backfill_money_event_aggregate_sequence", RequiredTables: []string{"money_event_outboxes"}, Apply: backfillOutboxSequences},
		{Name: "snapshot_webhook_delivery_targets", RequiredTables: []string{"webhook_deliveries"}, Apply: snapshotWebhookTargets},
	}
}

// The gate must be available before reconciliation, even on a partial schema.
type migrationGate struct {
	ID        uuid.UUID `gorm:"type:uuid;primaryKey"`
	ChainID   int64     `gorm:"not null;uniqueIndex:ux_network_operational_states_chain_id"`
	Mode      string    `gorm:"size:32;not null;default:'active';index:idx_network_operational_states_mode;check:network_operational_states_mode_check,mode IN ('active','deposits_off','withdrawals_off','maintenance')"`
	Reason    string    `gorm:"size:500;not null;default:''"`
	UpdatedBy string    `gorm:"size:255;not null;default:''"`
	CreatedAt time.Time `gorm:"not null;default:CURRENT_TIMESTAMP"`
	UpdatedAt time.Time `gorm:"not null;default:CURRENT_TIMESTAMP"`
}

func (migrationGate) TableName() string { return "network_operational_states" }

func ensureNetworkGate(tx *gorm.DB) error {
	gate := &migrationGate{}
	m := tx.Migrator()
	if !m.HasTable(gate) {
		return m.CreateTable(gate)
	}
	// Fail closed on an incompatible partial installation. Never reconcile
	// ambiguous blocks without a working, durable per-network safety gate.
	for _, field := range []string{"ID", "ChainID", "Mode", "Reason", "UpdatedBy", "CreatedAt", "UpdatedAt"} {
		if !m.HasColumn(gate, field) {
			return fmt.Errorf("incomplete network operational gate, missing %s", field)
		}
	}
	for _, index := range []string{"ux_network_operational_states_chain_id", "idx_network_operational_states_mode"} {
		if err := dbschema.EnsureIndex(tx, gate, index); err != nil {
			return err
		}
	}
	return nil
}

type blockHeight struct {
	ChainID int64
	Number  int64
}

// A partial index can have the expected name and columns but an obsolete
// predicate. Check the rows themselves before enforcing the model's index.
// Comparing primary keys in one direction avoids counting each pair twice.
func duplicateRows(tx *gorm.DB, table string, keys ...string) *gorm.DB {
	join := clause.Join{Type: clause.InnerJoin, Table: clause.Table{Name: table, Alias: "other"}}
	for _, name := range keys {
		join.ON.Exprs = append(join.ON.Exprs, clause.Eq{
			Column: clause.Column{Table: "other", Name: name}, Value: clause.Column{Table: table, Name: name},
		})
	}
	join.ON.Exprs = append(join.ON.Exprs, clause.Gt{
		Column: clause.Column{Table: "other", Name: "id"}, Value: clause.Column{Table: table, Name: "id"},
	})
	return tx.Table(table).Clauses(clause.From{Joins: []clause.Join{join}})
}

func duplicateHeights(tx *gorm.DB) ([]blockHeight, error) {
	chain := clause.Column{Table: "blocks", Name: "chain_id"}
	number := clause.Column{Table: "blocks", Name: "number"}
	var rows []blockHeight
	err := duplicateRows(tx, "blocks", "chain_id", "number", "canonical").
		Clauses(clause.Select{Distinct: true, Columns: []clause.Column{chain, number}}).
		Where(clause.Eq{Column: clause.Column{Table: "blocks", Name: "canonical"}, Value: true}).
		Order(clause.OrderByColumn{Column: chain}).Order(clause.OrderByColumn{Column: number}).Find(&rows).Error
	return rows, err
}

func gateAmbiguousChains(tx *gorm.DB) error {
	dups, err := duplicateHeights(tx)
	if err != nil {
		return err
	}
	hasCheckpoints := tx.Migrator().HasTable("chain_states")
	for i, height := range dups {
		// Only the earliest ambiguity determines a chain's rewind point.
		if i > 0 && dups[i-1].ChainID == height.ChainID {
			continue
		}
		gate := migrationGate{
			ID: uuid.New(), ChainID: height.ChainID,
			Mode:   string(models.NetworkOperationalModeMaintenance),
			Reason: canonicalBlockMaintenanceReason, UpdatedBy: canonicalBlockMaintenanceUpdatedBy,
			CreatedAt: tx.NowFunc(), UpdatedAt: tx.NowFunc(),
		}
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "chain_id"}},
			DoUpdates: clause.AssignmentColumns([]string{"mode", "reason", "updated_by", "updated_at"}),
		}).Create(&gate).Error; err != nil {
			return err
		}
		if !hasCheckpoints {
			continue
		}
		var checkpoint struct{ LastProcessedBlock, LastConfirmedBlock *int64 }
		scope := func() *gorm.DB {
			return tx.Table("chain_states").Where(clause.Eq{Column: "chain_id", Value: height.ChainID})
		}
		result := scope().Select("last_processed_block", "last_confirmed_block").Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).Find(&checkpoint)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			continue
		}
		target := max(64, height.Number) - 64
		updates := map[string]any{
			"continuity_status": "rollback_required",
			"continuity_reason": fmt.Sprintf("migration 202607180014 detected duplicate canonical height %d; checkpoint rewound to %d", height.Number, target),
			"updated_at":        tx.NowFunc(),
		}
		if checkpoint.LastProcessedBlock == nil || *checkpoint.LastProcessedBlock > target {
			updates["last_processed_block"] = target
			updates["last_processed_hash"] = ""
			updates["last_processed_parent_hash"] = ""
		}
		if checkpoint.LastConfirmedBlock == nil || *checkpoint.LastConfirmedBlock > target {
			updates["last_confirmed_block"] = target
		}
		if err := scope().UpdateColumns(updates).Error; err != nil {
			return err
		}
	}
	return nil
}

// Sort missing attributes last on every driver. The same input must select
// the same candidate after a restart, including when timestamps are tied.
func canonicalOrder() clause.OrderBy {
	var terms []clause.Expression
	for _, name := range []string{"processed", "updated_at", "created_at"} {
		col := clause.Column{Name: name}
		terms = append(terms, clause.Eq{Column: col, Value: nil}, clause.OrderBy{
			Columns: []clause.OrderByColumn{{Column: col, Desc: true}},
		})
	}
	terms = append(terms, clause.OrderBy{Columns: []clause.OrderByColumn{
		{Column: clause.Column{Name: "hash"}}, {Column: clause.Column{Name: "id"}},
	}})
	return clause.OrderBy{Expression: clause.CommaExpression{Exprs: terms}}
}

// Keep the original reorg time for previously observed reorganizations.
// The two disjoint updates run inside the same migration transaction.
func markReorged(rows *gorm.DB, updates map[string]any) error {
	now := rows.NowFunc()
	updates["updated_at"] = now
	if err := rows.Session(&gorm.Session{}).Where(clause.Neq{Column: "reorged_at", Value: nil}).
		UpdateColumns(updates).Error; err != nil {
		return err
	}
	updates["reorged_at"] = now
	return rows.Where(clause.Eq{Column: "reorged_at", Value: nil}).UpdateColumns(updates).Error
}

func reconcileCanonicalHeights(tx *gorm.DB) error {
	const index = "ux_blocks_one_canonical_height"
	model := &models.Block{}
	dups, err := duplicateHeights(tx)
	if err != nil {
		return err
	}
	if len(dups) > 0 && tx.Migrator().HasIndex(model, index) {
		if err := tx.Migrator().DropIndex(model, index); err != nil {
			return err
		}
	}
	for _, height := range dups {
		filter := map[string]any{"canonical": true, "chain_id": height.ChainID, "number": height.Number}
		var winner struct{ ID, Hash string }
		if err := tx.Table("blocks").Select("id", "hash").Where(filter).
			Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).Order(canonicalOrder()).Take(&winner).Error; err != nil {
			return err
		}
		losers := tx.Table("blocks").Where(filter).Where(clause.Neq{Column: "id", Value: winner.ID})
		if err := markReorged(losers, map[string]any{
			"canonical": false, "status": models.BlockStatusReorged,
			"superseded_by_hash": winner.Hash, "correction_reason": orphanBlockPrefix + winner.Hash,
		}); err != nil {
			return err
		}
	}
	return dbschema.EnsureIndex(tx, model, index)
}

func quarantineOrphanFacts(tx *gorm.DB) error {
	var blocks []struct {
		ID                     string
		ChainID, Number        int64
		Hash, SupersededByHash string
		CorrectionReason       string
	}
	return tx.Table("blocks").Select("id", "chain_id", "number", "hash", "superseded_by_hash", "correction_reason").
		Where(map[string]any{"canonical": false, "status": models.BlockStatusReorged}).
		Where(clause.Like{Column: "correction_reason", Value: orphanBlockPrefix + "%"}).
		FindInBatches(&blocks, legacyBatchSize, func(batch *gorm.DB, _ int) error {
			for _, block := range blocks {
				// LIKE can treat underscores as wildcards or fold case. Only an
				// exact migration marker authorizes changing related records.
				if !strings.HasPrefix(block.CorrectionReason, orphanBlockPrefix) {
					continue
				}
				facts := batch.Table("chain_facts").Where(map[string]any{"chain_id": block.ChainID, "block_number": block.Number, "block_hash": block.Hash}).
					Where(clause.Or(clause.Eq{Column: "status", Value: nil}, clause.Neq{Column: "status", Value: []string{"reorged", "superseded"}}))
				if err := markReorged(facts, map[string]any{
					"status": "reorged", "correction_reason": orphanFactPrefix + block.SupersededByHash,
				}); err != nil {
					return err
				}
			}
			return nil
		}).Error
}

func quarantineOrphanInbox(tx *gorm.DB) error {
	var facts []struct{ ID, EventID, CorrectionReason string }
	return tx.Table("chain_facts").Select("id", "event_id", "correction_reason").Where(clause.Eq{Column: "status", Value: "reorged"}).
		Where(clause.Like{Column: "correction_reason", Value: orphanFactPrefix + "%"}).
		FindInBatches(&facts, legacyBatchSize, func(batch *gorm.DB, _ int) error {
			var ids, events []string
			for _, fact := range facts {
				if strings.HasPrefix(fact.CorrectionReason, orphanFactPrefix) {
					ids = append(ids, fact.ID)
					events = append(events, fact.EventID)
				}
			}
			if len(ids) == 0 {
				return nil
			}
			return batch.Table("money_event_inboxes").Where(clause.Eq{Column: "consumer_name", Value: "deposit_fact_processor"}).
				Where(clause.Neq{Column: "status", Value: "dead_letter"}).
				Where(clause.Or(clause.Eq{Column: "event_id", Value: events}, clause.Eq{Column: "resource_id", Value: ids})).
				UpdateColumns(map[string]any{"status": "dead_letter", "locked_until": nil, "last_error": "canonical block migration quarantined an orphan branch chain fact", "failure_category": "migration_orphan_branch", "updated_at": batch.NowFunc()}).Error
		}).Error
}

func addLegacyColumns(tx *gorm.DB, model any, names ...string) error {
	m := tx.Migrator()
	for _, name := range names {
		if !m.HasColumn(model, name) {
			if err := m.AddColumn(model, name); err != nil {
				return err
			}
		}
	}
	return nil
}

// Tighten partially installed columns only after their nulls are repaired.
// Avoid unconditional AlterColumn, which can rebuild tables on some drivers.
func migrateLegacyColumns(tx *gorm.DB, model any, names ...string) error {
	m := tx.Migrator()
	stmt := &gorm.Statement{DB: tx}
	if err := stmt.Parse(model); err != nil {
		return err
	}
	columns, err := m.ColumnTypes(model)
	if err != nil {
		return err
	}
	for _, name := range names {
		field := stmt.Schema.LookUpField(name)
		if field == nil {
			return fmt.Errorf("unknown migration field %s", name)
		}
		found := slices.IndexFunc(columns, func(col gorm.ColumnType) bool { return col.Name() == field.DBName })
		if found < 0 {
			return fmt.Errorf("missing migration column %s.%s", stmt.Table, field.DBName)
		}
		column := columns[found]
		// AutoMigrate does not always tighten a nullable column to NOT NULL.
		if nullable, known := column.Nullable(); known && nullable && field.NotNull {
			if err := m.AlterColumn(model, name); err != nil {
				return err
			}
		} else if err := m.MigrateColumn(model, field, column); err != nil {
			return err
		}
	}
	return nil
}

type sequenceScope struct {
	MerchantID, DomainID, AggregateType, AggregateID string
}

type sequenceCandidate struct {
	ID        string
	CreatedAt *time.Time
	Sequence  int64
}

// The input is already in primary-key order. Preserve that tie-breaker for
// simultaneous events, including legacy events with no creation timestamp.
func collectSequenceChanges(events []sequenceCandidate, changes map[int64][]string) error {
	slices.SortStableFunc(events, func(a, b sequenceCandidate) int {
		switch {
		case a.CreatedAt == nil && b.CreatedAt == nil:
			return 0
		case a.CreatedAt == nil:
			return 1
		case b.CreatedAt == nil:
			return -1
		default:
			return a.CreatedAt.Compare(*b.CreatedAt)
		}
	})
	var highest int64
	for _, event := range events {
		highest = max(highest, event.Sequence)
	}
	seen := make(map[int64]bool)
	for _, event := range events {
		// Retention can leave gaps. Keep the first occurrence of every
		// positive number and append missing or colliding events after the max.
		if event.Sequence > 0 && !seen[event.Sequence] {
			seen[event.Sequence] = true
			continue
		}
		if highest == math.MaxInt64 {
			return fmt.Errorf("outbox aggregate sequence exhausted")
		}
		highest++
		changes[highest] = append(changes[highest], event.ID)
	}
	return nil
}

// Page on immutable columns so writing sequences cannot move the cursor.
// Keep only the current aggregate and a batch of keys in memory. No event
// payload or delivery state is needed to reconcile historical ordering.
func rankOutboxRows(tx *gorm.DB) error {
	const table = "money_event_outboxes"
	key := []clause.Column{{Name: "merchant_id"}, {Name: "domain_id"}, {Name: "aggregate_type"}, {Name: "aggregate_id"}, {Name: "id"}}
	var order clause.OrderBy
	for _, column := range key {
		order.Columns = append(order.Columns, clause.OrderByColumn{Column: column})
	}
	var after []any
	var scope sequenceScope
	var events []sequenceCandidate
	for {
		var rows []struct {
			Scope sequenceScope     `gorm:"embedded"`
			Event sequenceCandidate `gorm:"embedded"`
		}
		query := tx.Table(table).Select("merchant_id", "domain_id", "aggregate_type", "aggregate_id", "id", "created_at", "sequence").
			Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).Order(order).Limit(legacyBatchSize)
		if after != nil {
			query = query.Where(clause.Gt{Column: key, Value: after})
		}
		if err := query.Find(&rows).Error; err != nil {
			return err
		}

		changes := make(map[int64][]string)
		for _, row := range rows {
			if len(events) > 0 && scope != row.Scope {
				if err := collectSequenceChanges(events, changes); err != nil {
					return err
				}
				events = events[:0]
			}
			scope = row.Scope
			events = append(events, row.Event)
		}
		lastPage := len(rows) < legacyBatchSize
		if lastPage {
			if err := collectSequenceChanges(events, changes); err != nil {
				return err
			}
		}
		// Aggregates usually share the same small sequence numbers. Write
		// one batch per assigned number instead of issuing one update per row.
		for number, ids := range changes {
			if err := tx.Table(table).Where(clause.Eq{Column: "id", Value: ids}).UpdateColumn("sequence", number).Error; err != nil {
				return err
			}
		}
		if lastPage {
			return nil
		}
		after = []any{scope.MerchantID, scope.DomainID, scope.AggregateType, scope.AggregateID, rows[len(rows)-1].Event.ID}
	}
}

func backfillOutboxSequences(tx *gorm.DB) error {
	const table = "money_event_outboxes"
	const index = "idx_money_event_outbox_aggregate_sequence"
	const uniqueIndex = "ux_money_event_outbox_aggregate_sequence"
	model := &models.MoneyEventOutbox{}
	if err := addLegacyColumns(tx, model, "Sequence", "LeaseToken"); err != nil {
		return err
	}

	current, err := dbschema.IndexMatches(tx, model, uniqueIndex)
	if err != nil {
		return err
	}
	if !current && tx.Migrator().HasIndex(model, uniqueIndex) {
		if err := tx.Migrator().DropIndex(model, uniqueIndex); err != nil {
			return err
		}
	}
	if err := dbschema.EnsureIndex(tx, model, index); err != nil {
		return err
	}
	var pending []struct{ ID string }
	if current {
		missing := clause.Or(clause.Lte{Column: "sequence", Value: 0}, clause.Eq{Column: "sequence", Value: nil})
		if err := tx.Table(table).Select("id").Where(missing).Limit(1).Find(&pending).Error; err != nil {
			return err
		}
	}
	if current && len(pending) == 0 {
		collisions := duplicateRows(tx, table, "merchant_id", "domain_id", "aggregate_type", "aggregate_id", "sequence")
		if err := collisions.Clauses(clause.Select{Columns: []clause.Column{{Table: table, Name: "id"}}}).
			Limit(1).Find(&pending).Error; err != nil {
			return err
		}
	}
	if !current || len(pending) > 0 {
		if err := rankOutboxRows(tx); err != nil {
			return err
		}
	}
	if err := migrateLegacyColumns(tx, model, "Sequence"); err != nil {
		return err
	}
	for _, name := range []string{index, uniqueIndex} {
		if err := dbschema.EnsureIndex(tx, model, name); err != nil {
			return err
		}
	}
	return nil
}

type targetSnapshot struct{ NotificationMode, TargetSubject string }
type legacyDelivery struct {
	ID, DomainID, TargetURL         string
	NotificationMode, TargetSubject string
}

func snapshotWebhookTargets(tx *gorm.DB) error {
	const table = "webhook_deliveries"
	model := &models.WebhookDelivery{}
	if err := addLegacyColumns(tx, model, "NotificationMode", "TargetSubject", "LeaseToken"); err != nil {
		return err
	}
	m := tx.Migrator()
	haveDomains := m.HasTable("domains") && m.HasColumn("domains", "notification_mode") && m.HasColumn("domains", "nats_subject")
	var deliveries []legacyDelivery
	missing := clause.Or(clause.Eq{Column: "notification_mode", Value: nil}, clause.Eq{Column: "target_subject", Value: nil},
		clause.Eq{Column: "notification_mode", Value: ""}, clause.And(clause.Eq{Column: "notification_mode", Value: models.DomainNotificationNATS}, clause.Eq{Column: "target_subject", Value: ""}))
	err := tx.Table(table).Select("id", "domain_id", "target_url", "notification_mode", "target_subject").Where(missing).
		Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).FindInBatches(&deliveries, legacyBatchSize, func(batch *gorm.DB, _ int) error {
		domains := make(map[string]models.Domain)
		if haveDomains {
			ids := make([]string, 0, len(deliveries))
			for _, delivery := range deliveries {
				if delivery.DomainID != "" {
					ids = append(ids, delivery.DomainID)
				}
			}
			var snapshots []struct{ ID, NotificationMode, NatsSubject string }
			if err := batch.Table("domains").Select("id", "notification_mode", "nats_subject").
				Where(clause.Eq{Column: "id", Value: ids}).Find(&snapshots).Error; err != nil {
				return err
			}
			for _, d := range snapshots {
				domains[d.ID] = models.Domain{NotificationMode: d.NotificationMode, NATSSubject: d.NatsSubject}
			}
		}
		updates := make(map[targetSnapshot][]string)
		for _, delivery := range deliveries {
			domain, known := domains[delivery.DomainID]
			target := targetSnapshot{delivery.NotificationMode, delivery.TargetSubject}
			// The persisted URL is the source of truth. Domain settings can
			// change between dispatch and migration.
			if target.NotificationMode == "" {
				url := strings.ToLower(strings.TrimSpace(delivery.TargetURL))
				switch {
				case strings.HasPrefix(url, "http://"), strings.HasPrefix(url, "https://"):
					target.NotificationMode = models.DomainNotificationWebhook
				case strings.HasPrefix(url, "tls://"), strings.HasPrefix(url, "nats://"):
					target.NotificationMode = models.DomainNotificationNATS
				case known:
					target.NotificationMode = domain.EffectiveNotificationMode()
				}
			}
			if known && target.NotificationMode == models.DomainNotificationNATS && target.TargetSubject == "" {
				target.TargetSubject = domain.EffectiveNATSSubject()
			}
			updates[target] = append(updates[target], delivery.ID)
		}
		for target, ids := range updates {
			if err := batch.Table(table).Where(clause.Eq{Column: "id", Value: ids}).
				UpdateColumns(map[string]any{"notification_mode": target.NotificationMode, "target_subject": target.TargetSubject}).Error; err != nil {
				return err
			}
		}
		return nil
	}).Error
	if err != nil {
		return err
	}
	return migrateLegacyColumns(tx, model, "NotificationMode", "TargetSubject")
}
