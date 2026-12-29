package dbmigrations

import (
	"fmt"
	"strings"
	"time"

	"core/models"
	pgmigrate "core/services/dbmigrations/postgres"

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
		{"ensure_network_operational_state_gate_schema", "postgres", []string{"blocks"}, ensureNetworkGate},
		{"gate_ambiguous_chains_for_authoritative_replay", "postgres", []string{"blocks", "network_operational_states"}, gateAmbiguousChains},
		{"reconcile_duplicate_canonical_heights", "postgres", []string{"blocks"}, reconcileCanonicalHeights},
		{"quarantine_duplicate_branch_chain_facts", "postgres", []string{"blocks", "chain_facts"}, quarantineOrphanFacts},
		{"quarantine_duplicate_branch_deposit_inbox", "postgres", []string{"chain_facts", "money_event_inboxes"}, quarantineOrphanInbox},
		{"backfill_money_event_aggregate_sequence", "postgres", []string{"money_event_outboxes"}, backfillOutboxSequences},
		{"snapshot_webhook_delivery_targets", "postgres", []string{"webhook_deliveries"}, snapshotWebhookTargets},
	}
}

// The migration must also work before the UUID extension and the rest of
// the application's models have been installed.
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
	if err := pgmigrate.LockWriters(tx, "blocks"); err != nil {
		return err
	}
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
		if !m.HasIndex(gate, index) {
			if err := m.CreateIndex(gate, index); err != nil {
				return err
			}
		}
	}
	return nil
}

type duplicateGroup struct{}

func (duplicateGroup) Build(b clause.Builder) {
	b.WriteString("COUNT(*) > ")
	b.AddVar(b, 1)
}

type blockHeight struct {
	ChainID int64
	Number  int64
}

func duplicateHeights(tx *gorm.DB) ([]blockHeight, error) {
	// Repeating a successful preparation must not rescan millions of blocks.
	if current, err := migrationIndexCurrent(tx, &models.Block{}, "ux_blocks_one_canonical_height"); err != nil || current {
		return nil, err
	}
	var rows []blockHeight
	group := clause.GroupBy{Columns: []clause.Column{{Name: "chain_id"}, {Name: "number"}}, Having: []clause.Expression{duplicateGroup{}}}
	err := tx.Table("blocks").Select("chain_id", "number").Where(clause.Eq{Column: "canonical", Value: true}).
		Clauses(group).Order(clause.OrderByColumn{Column: clause.Column{Name: "chain_id"}}).
		Order(clause.OrderByColumn{Column: clause.Column{Name: "number"}}).Find(&rows).Error
	return rows, err
}

func gateAmbiguousChains(tx *gorm.DB) error {
	if err := pgmigrate.LockWriters(tx, "network_operational_states"); err != nil {
		return err
	}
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

// PostgreSQL orders nulls first for DESC. Explicitly put missing data last
// when choosing the deterministic replay candidate for a duplicate height.
type canonicalOrder struct{}

func (canonicalOrder) Build(b clause.Builder) {
	for _, name := range []string{"processed", "updated_at", "created_at"} {
		b.WriteQuoted(name)
		b.WriteString(" DESC NULLS LAST, ")
	}
	clause.OrderBy{Columns: []clause.OrderByColumn{{Column: clause.Column{Name: "hash"}}, {Column: clause.Column{Name: "id"}}}}.Build(b)
}

type reorgTime struct{ now time.Time }

func (r reorgTime) Build(b clause.Builder) {
	b.WriteString("COALESCE(")
	b.AddVar(b, clause.Column{Name: "reorged_at"}, r.now)
	b.WriteByte(')')
}

func reconcileCanonicalHeights(tx *gorm.DB) error {
	dups, err := duplicateHeights(tx)
	if err != nil {
		return err
	}
	for _, height := range dups {
		filter := map[string]any{"canonical": true, "chain_id": height.ChainID, "number": height.Number}
		var winner struct{ ID, Hash string }
		if err := tx.Table("blocks").Select("id", "hash").Where(filter).
			Order(clause.OrderBy{Expression: canonicalOrder{}}).Take(&winner).Error; err != nil {
			return err
		}
		now := tx.NowFunc()
		if err := tx.Table("blocks").Where(filter).Where(clause.Neq{Column: "id", Value: winner.ID}).
			UpdateColumns(map[string]any{
				"canonical": false, "status": models.BlockStatusReorged, "reorged_at": reorgTime{now},
				"superseded_by_hash": winner.Hash, "correction_reason": orphanBlockPrefix + winner.Hash, "updated_at": now,
			}).Error; err != nil {
			return err
		}
	}
	return ensureMigrationIndex(tx, &models.Block{}, "ux_blocks_one_canonical_height")
}

func quarantineOrphanFacts(tx *gorm.DB) error {
	var blocks []struct {
		ID                     string
		ChainID, Number        int64
		Hash, SupersededByHash string
	}
	return tx.Table("blocks").Select("id", "chain_id", "number", "hash", "superseded_by_hash").
		Where(map[string]any{"canonical": false, "status": models.BlockStatusReorged}).
		Where(clause.Like{Column: "correction_reason", Value: strings.ReplaceAll(orphanBlockPrefix, "_", `\_`) + "%"}).
		FindInBatches(&blocks, legacyBatchSize, func(batch *gorm.DB, _ int) error {
			for _, block := range blocks {
				now := batch.NowFunc()
				if err := batch.Table("chain_facts").Where(map[string]any{"chain_id": block.ChainID, "block_number": block.Number, "block_hash": block.Hash}).
					Where(clause.Or(clause.Eq{Column: "status", Value: nil}, clause.Neq{Column: "status", Value: []string{"reorged", "superseded"}})).
					UpdateColumns(map[string]any{"status": "reorged", "reorged_at": reorgTime{now}, "updated_at": now, "correction_reason": orphanFactPrefix + block.SupersededByHash}).Error; err != nil {
					return err
				}
			}
			return nil
		}).Error
}

func quarantineOrphanInbox(tx *gorm.DB) error {
	var facts []struct{ ID, EventID string }
	return tx.Table("chain_facts").Select("id", "event_id").Where(clause.Eq{Column: "status", Value: "reorged"}).
		Where(clause.Like{Column: "correction_reason", Value: strings.ReplaceAll(orphanFactPrefix, "_", `\_`) + "%"}).
		FindInBatches(&facts, legacyBatchSize, func(batch *gorm.DB, _ int) error {
			ids, events := make([]string, len(facts)), make([]string, len(facts))
			for i, fact := range facts {
				ids[i] = fact.ID
				events[i] = fact.EventID
			}
			return batch.Table("money_event_inboxes").Where(clause.Eq{Column: "consumer_name", Value: "deposit_fact_processor"}).
				Where(clause.Neq{Column: "status", Value: "dead_letter"}).
				Where(clause.Or(clause.Eq{Column: "event_id", Value: events}, clause.Eq{Column: "resource_id", Value: ids})).
				UpdateColumns(map[string]any{"status": "dead_letter", "locked_until": nil, "last_error": "canonical block migration quarantined an orphan branch chain fact", "failure_category": "migration_orphan_branch", "updated_at": batch.NowFunc()}).Error
		}).Error
}

func migrationIndexCurrent(tx *gorm.DB, model any, name string) (bool, error) {
	stmt := &gorm.Statement{DB: tx}
	if err := stmt.Parse(model); err != nil {
		return false, err
	}
	spec := stmt.Schema.LookIndex(name)
	if spec == nil {
		return false, fmt.Errorf("missing GORM index %s", name)
	}
	index, found, err := pgmigrate.LookupIndex(tx, stmt.Table, name)
	if err != nil || !found {
		return false, err
	}
	cols := make([]string, len(spec.Fields))
	for i, f := range spec.Fields {
		cols[i] = f.DBName
	}
	return index.Unique == (spec.Class == "UNIQUE") && index.Columns == strings.Join(cols, ", ") && strings.Trim(index.Predicate, "()") == spec.Where, nil
}

func ensureMigrationIndex(tx *gorm.DB, model any, name string) error {
	if current, err := migrationIndexCurrent(tx, model, name); err != nil || current {
		return err
	}
	m := tx.Migrator()
	if m.HasIndex(model, name) {
		if err := m.DropIndex(model, name); err != nil {
			return err
		}
	}
	return m.CreateIndex(model, name)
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

func aggregateColumns() []clause.Column {
	return []clause.Column{{Name: "merchant_id"}, {Name: "domain_id"}, {Name: "aggregate_type"}, {Name: "aggregate_id"}}
}

// aggregateRank is a GORM projection for the PostgreSQL window function.
// A single set-based update keeps historical outboxes out of Go memory.
// Already published sequence numbers must survive retries and retention.
type aggregateRank struct{ repairDuplicates bool }

func (r aggregateRank) Build(b clause.Builder) {
	partition := clause.GroupBy{Columns: aggregateColumns()}
	if r.repairDuplicates {
		partition.Columns = append(partition.Columns, clause.Column{Name: "sequence"})
	} else {
		b.WriteString("GREATEST(MAX(")
		b.WriteQuoted("sequence")
		b.WriteString(") OVER (PARTITION BY ")
		partition.Build(b)
		b.WriteString("), 0) + ")
	}
	b.WriteString("ROW_NUMBER() OVER (PARTITION BY ")
	partition.Build(b)
	b.WriteString(" ORDER BY ")
	if !r.repairDuplicates {
		// Number missing rows first, appending them after the existing max.
		b.WriteString("COALESCE(")
		b.WriteQuoted("sequence")
		b.WriteString(", 0) > 0, ")
	}
	b.WriteQuoted("created_at")
	b.WriteString(", ")
	b.WriteQuoted("id")
	b.WriteString(") AS ")
	b.WriteQuoted("position")
}

type rankedEvents struct{ query *gorm.DB }

func (rankedEvents) Name() string                   { return "FROM" }
func (r rankedEvents) MergeClause(c *clause.Clause) { c.Expression = r }
func (r rankedEvents) Build(b clause.Builder) {
	b.WriteByte('(')
	b.AddVar(b, r.query)
	b.WriteString(") AS ")
	b.WriteQuoted("ranked")
}

// rankOutboxRows identifies collisions within a scope or assigns missing
// sequences. No event payload or delivery state is read into the application.
func rankOutboxRows(tx *gorm.DB, repairDuplicates bool) *gorm.DB {
	const table = "money_event_outboxes"
	projection := clause.CommaExpression{Exprs: []clause.Expression{
		clause.Select{Columns: []clause.Column{{Name: "id"}}}, aggregateRank{repairDuplicates: repairDuplicates},
	}}
	ranked := tx.Table(table).Clauses(clause.Select{Expression: projection})
	if repairDuplicates {
		ranked = ranked.Where(clause.Gt{Column: "sequence", Value: 0})
	}
	return tx.Table(table).Clauses(rankedEvents{ranked}).
		Where(clause.Eq{Column: clause.Column{Table: table, Name: "id"}, Value: clause.Column{Table: "ranked", Name: "id"}})
}

func backfillOutboxSequences(tx *gorm.DB) error {
	const table = "money_event_outboxes"
	const uniqueIndex = "ux_money_event_outbox_aggregate_sequence"
	if err := pgmigrate.LockWriters(tx, table); err != nil {
		return err
	}
	model := &models.MoneyEventOutbox{}
	if err := addLegacyColumns(tx, model, "Sequence", "LeaseToken"); err != nil {
		return err
	}

	position := clause.Column{Table: "ranked", Name: "position"}
	// In interrupted upgrades keep the first occurrence of every positive
	// sequence, and only reassign duplicate rows. Leave other scopes intact.
	current, err := migrationIndexCurrent(tx, model, uniqueIndex)
	if err != nil {
		return err
	}
	if !current {
		if tx.Migrator().HasIndex(model, uniqueIndex) {
			if err := tx.Migrator().DropIndex(model, uniqueIndex); err != nil {
				return err
			}
		}
		if err := rankOutboxRows(tx, true).Where(clause.Gt{Column: position, Value: 1}).UpdateColumn("sequence", 0).Error; err != nil {
			return err
		}
	}
	missing := clause.Or(clause.Lte{Column: "sequence", Value: 0}, clause.Eq{Column: "sequence", Value: nil})
	var pending []struct{ ID string }
	if err := tx.Table(table).Select("id").Where(missing).Limit(1).Find(&pending).Error; err != nil {
		return err
	}
	if len(pending) > 0 {
		if err := rankOutboxRows(tx, false).Where(missing).UpdateColumn("sequence", position).Error; err != nil {
			return err
		}
	}
	if err := tx.Migrator().AlterColumn(model, "Sequence"); err != nil {
		return err
	}
	for _, index := range []string{"idx_money_event_outbox_aggregate_sequence", uniqueIndex} {
		if err := ensureMigrationIndex(tx, model, index); err != nil {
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
	if err := pgmigrate.LockWriters(tx, table); err != nil {
		return err
	}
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
		FindInBatches(&deliveries, legacyBatchSize, func(batch *gorm.DB, _ int) error {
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
	for _, field := range []string{"NotificationMode", "TargetSubject"} {
		if err := m.AlterColumn(model, field); err != nil {
			return err
		}
	}
	return nil
}
